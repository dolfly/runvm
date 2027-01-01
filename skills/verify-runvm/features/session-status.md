# 会话状态与生命周期

用户（MCP 客户端）查看 runvm 当前能跑哪些后端、开着哪些会话、限额与自动回收历史，以及一次性释放会话配额。

## Sub-features

- `status-backends` 报 android/ios/h5 三后端可用性（顶层 `android`/`h5`/`ios` 键，各带 assets/sessions 信息）。
- `status-sessions` 逐会话报 `session`/`target`/`last_used`/`state`（h5 明细，android/ios 各自形态）。
- `status-reclaimed` 报服务端自动回收的历史（`session`/`backend`/`reason`/`at`）。
- `status-persistence` 报落盘台账（`restored` 可寻址 vs `stale` 只剩记录）。
- `close-all` 一次性关闭指定后端或全部会话，释放 `RUNVM_MAX_SESSIONS` 配额。

## How to get to it (user POV)

- MCP 客户端 `tools/call` 传 `runvm_status`（空参）或 `runvm_close_all`（可带 `backend`）。
- HTTP 模式：`POST /mcp` 发对应 JSON-RPC；调试控制台 `/debug` 页也可白名单只读调用 `runvm_status`。

## Driving it with runvm-mcp

Preconditions:

- `runvm-mcp.sh start --policy allow` 已起，`doctor` 的 `bionic sysroot ✓`，`healthz` 返回 `ok`。

- **读状态。** 跑 `runvm-mcp.sh rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runvm_status","arguments":{}}}'`。`result.isError` 为假，`content[0].text` 是 JSON，含 `android`/`h5`/`ios`（后端与各后端会话数）、`limits`、`sessions`（按后端分组的会话清单）、`monitor`、`reclaimed`、`persistence`、`policy`。
- **确认限额。** 同一响应里 `limits.max_sessions` 是正整数（默认 8），`limits.idle_timeout` 非空。
- **开一个 h5 会话。** 跑 `tools/call h5_open`，参数 `{"target":"about:blank","ephemeral":true}`。拿回 `h5-N` 会话 id；若环境无可用显示/webview，这一步 `isError:true` 且带 hint——记录为前置缺失，不继续 h5 断言。
- **再读状态。** 重跑 `runvm_status`。`sessions.h5` 里出现 `h5-N`，`state` 为 `alive`。
- **批量释放。** 跑 `tools/call runvm_close_all`，参数 `{"backend":"h5"}`。返回清点已关会话；重跑 `runvm_status`，`sessions.h5` 不再含 `h5-N`。
- **证明。** 把两次 `runvm_status` 与 `runvm_close_all` 响应存 `artifacts/session-status/status-before.json`、`status-after.json`、`close-all.json`；`status-before` 有会话、`status-after` 没有，`close-all` 报出释放数量。

## Gotchas

- `runvm_status` 不启动任何东西：不能用它判断「页面能开」，只判断「后端/会话/台账」。
- h5 页面宿主进程自己退出（`exit()`/崩溃/被杀）会**自动出栈**并释放配额——`status-after` 里会话消失也可能是因为这个，不是 `close_all`；断言用 `close_all` 的返回清点 + `reclaimed.reason` 区分。
- `sessions.h5` 是逐会话明细，`sessions.android` 是明细、`sessions.ios` 是 ID 列表，形状不同，别用同一断言。
- `reclaimed.reason` 取值 `idle`/`dead`/`close_all`：只有 `close_all` 才是主动批量释放。
