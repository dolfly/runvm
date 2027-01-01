# DO-904 Pi 适配层独立验收测试（TO · pigo 进程内后端）

本文件记录 DO-904「Pi 适配层 + 工具桥」（**进程内 pigo SDK 后端**，PR #76，头 `e236625`）的独立验收测试设计、执行方式与结论证据，与开发方自测（`internal/pi/session_test.go` + `internal/tools/pi_test.go` 管道级用例）互为交叉验证。

> 沿革：第一轮验收针对已删除的子进程 `pi --mode rpc` 后端（PR #73，当时通过）；镜像缺 Node 运行时导致部署阻塞后，实现改为 pigo 进程内方案。第二轮验收发现 `pi_bash` 与 reaper 的并发竞态（退回已修复）。本文为第三轮（修复版）验收。

## 1. 验收标准与测试用例对照

| 验收标准 | TO 独立测试（本 PR） | 交叉验证实测 |
|---|---|---|
| ① 同进程内两个不同 worktree 的 Pi 会话同时活动时互不串话 | `TestAcceptancePigoTwoSessionsIsolatedEndpoints`：两会话各挂**独立回声端点**（不同 marker），8 轮并发 `pi_prompt(wait:true)` + 交错 `pi_bash` | 真二进制 MCP E2E：20 并发 prompt + 60 交错 bash，0 串话 |
| ② 工具失败返回稳定错误码，不吞异常 | `TestAcceptancePigoStableErrorCodesToolLayer`：经真实工具 handler 触发 `spawn_failed`/`command_failed`（provider 500 原文保留）/`timeout`/`closed` | 真二进制：死端点 `command_failed` 保留 provider 原文；`pi_wait` 50ms `timeout`；关闭后调用报 `closed` |
| ③ worktree 从零可复现 | `examples/pi/demo.mjs` 在 `env -i` 裸环境（无 HOME 配置/无 key/无 pi CLI/无 Node）实测跑通，输出与 examples/pi/README 一致 | 部署阻塞（镜像无 Node）确认解除：pigo 编译进二进制 |

开发方自测未覆盖、由 TO 补充的边界：

- `TestAcceptancePigoPromptFIFOToolLayer`：延迟回声下定住飞行中的 turn，验证 `started→queued` 处置与两个 `agent_settled`/`message_end` 严格按提交顺序。
- `TestAcceptancePigoBashOutputCapAndStderrDrain`：>256 KiB 输出截断 + `truncated` 标志；stderr 重输出（>64 KiB 管道缓冲）不死锁 drain 协程（20s 看门狗）。
- `TestAcceptancePigoBashSignalDeathCoded`：信号死亡是 `command_failed`（不伪造退出码）；`exit 42` 退出码经 reaper 原样保留。
- `TestAcceptancePigoAPIKeyNotEchoed`：`api_key` 不经 `pi_state`/`pi_events`/会话台账任何面回显。

## 2. 测试 Doubles 设计

- **marker 回声服务**：自写 OpenAI SSE 端点（`marker:<最后一条真实 user 消息>`，过滤 pigo 注入的 `<system-reminder>`）。AC1 用**每会话一个端点**，串话会表现为外来 marker——比开发方共享单端点的测法更敏感。
- **500 故障端点**：返回 OpenAI 风格错误体 `provider exploded`，验证 provider 原文穿透到 `command_failed`。
- 工作目录用 `os.MkdirTemp` 而非 `t.TempDir()`：Windows 上会话 bash 子进程可能仍持有目录，`TempDir` 清理会误伤（沿用第一轮教训）。

## 3. 重跑方法

```bash
make build-plain
go test -count=1 -run TestAcceptancePigo -v ./internal/tools/
go test -race -count=1 ./internal/pi/ ./internal/tools/ ./internal/reaper/
env -i PATH=/usr/local/bin:/usr/bin:/bin HOME=/tmp/nohome RUNVM_POLICY_DEFAULT=allow node examples/pi/demo.mjs <worktree>
```

## 4. 发现的问题

| 级别 | 问题 | 状态 |
|---|---|---|
| 阻断（已修复） | `pi_bash` 裸 `exec.Command`+`cmd.Run()` 与主进程 reaper（SIGCHLD `wait4(-1)`）抢子进程，并发 100 次实测 31/100 报 `waitid: no child processes`（TO 真二进制探针复现） | `e236625` 修复：改走 `reaper.StartCmd/Wait`，新增 `reaper.ExitError{Code,Signal}` 类型化错误与 `TestConcurrentBashNoReaperRace`；修复后探针 0/100（顺序）+ 0/100（并发），全链路 E2E 0/80 |
| 一般（已知受限） | pigo 库内部 agent bash 工具（`internal/agenttool/bash_tool.go`）同为裸 exec——模型自主跑 bash 时在多子进程活动下有同类间歇失败风险 | 开发方决策：接受并文档化（不 fork 依赖，BAN-1），已写入 PR 描述「剩余风险」与 `docs/architecture.md`/`docs/tools.md`；建议另开卡跟进 |
| 建议 | `Bash` 未接 ctx 取消（挂死命令等不到中止）；drain 等待 EOF，子进程留的孙进程若继承管道会撑住 EOF（与旧实现语义一致，非回归） | 记录备查 |
| 设计提示 | 有界事件缓冲（500）在有消费者 drain 时稳态 | 符合预期 |

## 5. 环境证据

- Go 1.27.3 linux/amd64；`make build-plain` 通过；`go vet ./...` 无输出；`gofmt -l .` 无输出。
- `go test ./...` 15 个测试包全绿；`go test -race ./internal/pi ./internal/tools ./internal/reaper` 绿；本文件测试 `-race -count=5` 绿。
- 真二进制 MCP E2E（TO 独立 Node 回声端点 + 双 worktree，21 项断言）：全 PASS，含并发 0 串话、api_key 不回显、FIFO、错误码矩阵。
- 边界探针：256 KiB 截断（`len=262144 truncated=true`）、stderr 109KB 无死锁（36ms）、`kill -TERM $$` → `command_failed: signal: terminated`、`exit 42` → `exit_code 42`。
- PR #76 CI：build / console-e2e / contract / e2e / platforms(macos+windows) / web 7/7 全 pass。

## 6. 结论

**通过**。三条验收标准经独立测试与真二进制实测验证通过；阻断缺陷（reaper 竞态）修复后经原探针复测归零；pigo 依赖层 bash 竞态作为已知受限文档化，建议后续另卡跟进。
