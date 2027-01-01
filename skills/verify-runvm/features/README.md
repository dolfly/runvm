# runvm 功能地图

runvm 用户可见行为的验证清单。agent 用它决定 drive 什么、什么证据算数；人拿它当回归清单。drive 前先读本索引，再按对应功能文件执行。

## 基线前置条件

- 二进制：`make build-plain`（或 `make build` 带 unicorn 引擎）。无引擎时 android/ios 后端不可用，MCP/h5 面可用。
- 起 harness：`skills/verify-runvm/runvm-mcp.sh start --policy allow`，读回 `PORT`。
- 先跑 `runvm-mcp.sh doctor` + `healthz`：`bionic sysroot ✓` 且 `healthz` 返回 `ok` 再 drive。
- 每个 run 用一次性数据目录（`start` 自动建），并发 run 不共享状态。
- 绝不 drive 一个不是本轮 `start` 的实例。

## 驱动约定

- 走 HTTP MCP：`tools/call` 传工具名 + 参数，`resources/read` 读资源，`runvm-mcp.sh rpc '<json>'` 单发一条。
- 工具执行失败返回 `result.isError = true` + 可读文本，不是 JSON-RPC error；断言时看 `result.isError`。
- 写工具（`runvm_write`/`runvm_upload`）默认受审批门约束：无策略时返回 `approval_pending` + `approval_id`，重发带 `approval_id` 才执行。本地图用 `--policy allow` 走一轮放行的快乐路径；审批门本身见 `resources.md` 的 Gotchas。
- 变更后恢复种子数据；cleanup 不删证明产物。

## 证明与跳过上报

- 抓「动作 + 结果状态」；写资源必须用 `resources/read` 二次读回 + sha256 一致证明。
- 每个产物记录功能 ID 与所用入口；不可达路径报「尝试的命令 + 未满足的前置」。
- 不可达 ≠ 已验证：`cpu engine` / `webview` 报 ✗ 时，native / h5 的驱动入口按前置缺失跳过并写明原因，不得当作通过。

## 功能

- [会话状态与生命周期](./session-status.md)：`runvm_status` 的后端/会话/回收/台账、`runvm_close_all`、会话治理。
- [可写资源空间](./resources.md)：`runvm_upload` / `runvm_write` / `resources/read`，`runvm://user/` 命名空间与审批门。
- [H5 页面驱动](./h5-web.md)：`h5_open`/`h5_eval`/`h5_wait_for`/`h5_console`/`h5_screenshot`/`h5_close` 与 `webbrain`。
- [原生库调用](./native-libs.md)：`android_*`（ELF 加载/调用/hook/JNI 桩）与 `ios_*`（Mach-O 加载/符号/导入/调用）。
- [HTTP 远程访问与控制台](./http-console.md)：`runvm http` 的 `/mcp` `/healthz` 四道入站门 + 控制台 SPA 登录与资源页。

## 入口契约

每个功能文件以 H1 标题 + 一段用户可见行为描述开头，之后**恰好四个 H2**，顺序固定：

1. `Sub-features`
2. `How to get to it (user POV)`
3. `Driving it with runvm-mcp`
4. `Gotchas`

实现细节不进地图。只写用户路径、稳定句柄、所需状态、命令、可观察证明。
