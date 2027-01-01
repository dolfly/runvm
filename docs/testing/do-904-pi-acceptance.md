# DO-904 Pi 后端验收测试（TO 独立测试件）

本页记录 DO-904「Pi JSONL RPC 适配层 + 工具桥」的验收测试设计、执行方式与结论证据。
测试件与开发实现分开提交（本文件与 `internal/tools/pi_acceptance_test.go` 由 TO 提独立 PR），
与开发方 `internal/pi/session_test.go` 的管道级单测互为交叉验证。

## 验收标准 → 测试用例对照

| 验收标准 | 用例 | 层级 | 结论 |
|---|---|---|---|
| 1. 两个并发会话互不串台 | `TestTOPiConcurrentSessionsDoNotCrossTalk`：两个会话（不同 cwd 的假 pi 子进程），2×25 路交错并发 `pi_bash`，断言每条回复带自己子进程的 cwd 标记与自己的 token，无对方内容 | 工具层（真进程） | 通过 |
| 1. 同上，MCP 全链路 | TO E2E（`runvm` 二进制 + 真 `pi` 1.6.0，MCP stdio）：两个 worktree 两会话，60 次交错 `pi_bash` 无串台；两会话并发 `pi_prompt(wait:true)` 各自返回自己 worktree 的目录名 | MCP 端到端 | 通过 |
| 2. 工具失败有稳定错误码，不吞异常 | `TestTOPiErrorCodesSurfaceAtToolLayer`：`spawn_failed`（缺二进制）、`not_ready`（子进程即死）、`command_failed` 且保留子进程原文（errmodel）、`timeout`（ready-only 静默子进程 + `pi_wait` 100ms）、bash 非零退出是数据不是异常（exit_code=42 原样返回） | 工具层 | 通过 |
| 2. 参数校验与未知会话 | `TestTOPiToolValidationAndUnknownSession`：6 个工具对 `pi-404` 均报 unknown session；空 message / 非法 streaming_behavior / 空 command / `no_session:false` 缺 session_dir 均被拒 | 工具层 | 通过 |
| 3. worktree 场景从零复现 | 手工按 `examples/pi/README.md`：`make build-plain` → `git worktree add /tmp/pi-demo-{a,b}` → `node examples/pi/demo.mjs /tmp/pi-demo-a`，输出与 README 样例逐字一致；随后两会话各在独立 worktree 跑通一个最小 prompt（均 `settled:true`） | 端到端 | 通过 |
| 生命周期（附带验证） | `TestTOPiSessionLifecycle`：配额计入 pi 会话且错误文案提示 `pi_close`；子进程死亡被 watcher 清扫；`pi_close` 幂等（二次关闭报 unknown）；`runvm_close_all` 覆盖 pi 后端 | 工具层 | 通过 |
| 落盘台账（附带验证） | `TestTOPiLedgerEntries`：pi 会话台账 `backend=pi`、`Ephemeral=true`、`Target=worktree`；stale 提示指向 `pi_open` | 工具层 | 通过 |
| 事件缓冲语义 | `TestTOPiEventsClearSemantics`：`pi_events` 默认读后清空，`clear:false` 保留 | 工具层 | 通过 |
| prompt→settle→last_text | `TestTOPiPromptWaitReturnsSettledText`：`wait:true` 阻塞到 `agent_settled` 并带回本会话的 last_text | 工具层 | 通过 |

## 测试 Doubles 设计

`internal/tools/pi_acceptance_test.go` 用 Go 经典的 helper-process 模式：`TestMain` 在
`TO_FAKE_PI=1` 时把测试二进制自身变成假 pi 子进程（经 `RUNVM_PI_BIN` 注入），按
`TO_FAKE_PI_BEHAVIOR` 分饰四角：`echo`（正常应答，bash 输出带 cwd 标记）、`die`（立即退出）、
`ready-only`（只答探活）、默认分支对未知命令回 `success:false`。假子进程在 prompt 应答
50ms 后才发 `agent_settled`，模拟真实时序。

## 如何重跑

```bash
go test -count=1 -run 'TestTO' ./internal/tools/ -v   # 本页全部工具层用例
go test -race ./internal/tools/ ./internal/pi/        # 并发竞态
make build-plain && node examples/pi/demo.mjs <dir>   # worktree 从零复现（需真 pi）
```

## 发现的问题

- **一般（非阻断）**：`pi_prompt(wait:true)` 存在理论上的 settle 竞态——`WaitForSettle`
  在进入等待时才记录 settle 代际，若 agent 在 `prompt` 应答与 `WaitForSettle` 进入之间极快
  settle（如立即 handled/中止的轮次），这次 wait 会错过该事件并挂到 120s 调用上限报
  `timeout`（TO 实测：把假子进程的 settle 延迟降到 0 即可复现挂起）。真实模型时延下概率
  极低。建议后续在发送 prompt 时原子记录代际（如 `PromptAndWait` 合一），本卡不阻断。
- **建议**：`pi_events` 的 `count` 与事件内容只保留最近 500 条里程碑，超长轮次的早期事件
  会被截断——属设计文档已声明的有界缓冲行为，仅提示使用方注意。

## 环境证据（2027-01-01）

- Go 1.27.3 linux/amd64；Node v22.23.5；pi 1.6.0（/usr/local/bin/pi）。
- `go test ./...` 全绿（15 个包）；`go test -race ./internal/pi ./internal/tools` 全绿。
- PR #73 CI（build / console-e2e / contract / e2e / platforms×2 / web）7/7 pass，mergeable=CLEAN。
- 真 pi E2E：60 次交错 `pi_bash` 0 串台；错误路径 12/12 符合预期；两 worktree 并发 prompt
  均 settled 且各回各的目录名。
