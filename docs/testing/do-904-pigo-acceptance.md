# DO-904 Pi 适配层独立验收测试（TO · pigo 进程内后端）

本文件记录 DO-904「Pi 适配层 + 工具桥」（**进程内 pigo SDK 后端**，PR #76 + fork 重集成 PR #81，头 `dbbae44`）的独立验收测试设计、执行方式与结论证据，与开发方自测（`internal/pi/session_test.go` + `internal/tools/pi_test.go` 管道级用例）互为交叉验证。

> 沿革：第一轮验收针对已删除的子进程 `pi --mode rpc` 后端（PR #73，当时通过）；镜像缺 Node 运行时导致部署阻塞后，实现改为 pigo 进程内方案。第二轮验收发现 `pi_bash` 与 reaper 的并发竞态（退回已修复）。第三轮 dolfly 指令 fork pigo 修依赖层竞态：`dolfly/pigo` 公开 `proc` 接缝（tag `v0.5.47-fix.1` = 上游 v0.5.47 + 接缝），runvm `init()` 注入 `proc.Default = reaperProc{}`，pigo 内建 bash 工具子进程同样走 runvm reaper。本文为第四轮（fork 集成版）验收。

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
| 阻断（已修复） | `pi_bash` 裸 `exec.Command`+`cmd.Run()` 与主进程 reaper（SIGCHLD `wait4(-1)`）抢子进程，并发 100 次实测 31/100 报 `waitid: no child processes`（TO 真二进制探针复现） | `e236625` 修复；修复后探针 0/200，全链路 E2E 0/80 |
| 阻断（已修复） | pigo 库内部 agent bash 工具同为裸 exec，模型自主跑 bash 时有同类竞态 | fork `dolfly/pigo` `v0.5.47-fix.1` 公开 `proc` 接缝 + runvm `reaperProc` 注入。TO 双轮 LLM 桩（首轮发 `tool_calls` 驱动 agent 跑 bash、次轮回显工具输出）实测：两会话 20 并发 agent bash 全部经接缝执行（旁证文件逐条核对，无丢失/重复/跨界）且 **0 waitid**；混合 60 直连 `pi_bash` + 6 agent bash 0 失败 |
| 语义变更（接受） | `pi_wait` 修预存 flake 后契约改为「会话已 settle 且空闲即返回」：已 settle 的空闲会话立即返回 `{settled:true}`；有 turn 在飞仍等下一次 settle；全新会话无 settle 仍 `timeout` | 已核实三条路径均符合新契约（这正是第一轮建议的 settle 竞态修复方向） |
| 建议 | `Bash` 未接 ctx 取消（pi_bash 工具面）；drain 等 EOF 对「留孙进程继承管道」的命令会等孙进程退出（pigo 内建 bash 路径已带进程组 SIGKILL watcher，无此问题） | 记录备查 |
| 残留（另卡建议） | pigo 内其余裸 `os/exec` 路径：`grep_ripgrep`/`verification`/git `FileSnapshotRecorder`（进程外命令与 reaper 同样有理论竞争窗口，频率低） | 开发方已在 docs/architecture.md 列出，建议另卡跟进 |
| 设计提示 | 有界事件缓冲（500）在有消费者 drain 时稳态 | 符合预期 |

## 5. 环境证据

- Go 1.27.3 linux/amd64；`make build-plain` 通过；`go vet ./...` 无输出；`gofmt -l .` 无输出。
- `go test ./...` 15 个测试包全绿；`go test -race ./internal/pi ./internal/tools ./internal/reaper` 绿；本文件测试 `-race -count=5` 绿。
- 真二进制 MCP E2E（TO 独立 Node 回声端点 + 双 worktree，21 项断言）：全 PASS，含并发 0 串话、api_key 不回显、FIFO、错误码矩阵、`pi_wait` 新契约三路径。
- agent 驱动 bash E2E（双轮 tool_calls 桩）：20 并发 agent bash 0 waitid、旁证文件逐条核对无丢失/重复/跨界；混合负载 0 失败。
- 边界探针：256 KiB 截断（`len=262144 truncated=true`）、stderr 109KB 无死锁（36ms）、`kill -TERM $$` → `command_failed: signal: terminated`、`exit 42` → `exit_code 42`。
- fork 核对：`dolfly/pigo` tag `v0.5.47-fix.1`（`4e53575`）= 上游 `v0.5.47` + 仅 6 文件接缝改动（`proc` 包、`bash_tool` 前/后台路径、`killBashCmd` 进程组杀、proc 注入测试）；`go list -m` 确认经 replace 解析到 fork。
- PR #76 CI 7/7 全 pass（合并 `09c1388`）；PR #81 CI 以 PR 页实时状态为准（本文件提交时 build/contract/web 等已绿，platforms 在跑）。

## 6. 结论

**通过**。三条验收标准经独立测试与真二进制实测验证通过；两处 reaper 竞态（工具面 + 依赖层）修复后均经原探针复测归零；`pi_wait` 语义变更核实为预存 flake 的合理修复；残留裸 exec 路径（grep/verification/git snapshot）建议另卡跟进。
