# HTTP 远程访问与控制台

用户在不拉进程的场景（网页客户端、别的机器、容器外）用 Streamable HTTP 访问 runvm 的 MCP 工具，并用内嵌单页控制台浏览资源、调试 MCP。

## Sub-features

- `http-mcp` `POST /mcp` 单条/批量 JSON-RPC；通知返回 `202` 空体。
- `healthz` `GET /healthz` 返回 `ok`。
- `http-methods` `GET /mcp` 返回 `405`（不推送服务端消息）；`DELETE /mcp` 返回 `200`。
- `inbound-gates` 四道入站门：来源只认回环/私网、`Origin` 一律拒、`Host` 白名单、bearer 常量时间比较 + 连续失败 429。
- `console-login` 控制台 `/` 未登录访问任意路径渲染登录页，登录成功下发 `HttpOnly`+`SameSite` cookie，登出失效。
- `console-resources` 资源管理四页（检索/工具/截图/文件）+ MCP 调试页（只读白名单）。
- `console-i18n` 中英文切换（localStorage + cookie）。

## How to get to it (user POV)

- `runvm http -addr <host:port>` 起服务；无 token 只能绑回环，`-addr 0.0.0.0` + 无 token 直接拒绝。
- 浏览器开 `http://<host>/` 进控制台；MCP 客户端把 `type:"http"` 指向 `http://<host>/mcp`。

## Driving it with runvm-mcp

Preconditions:

- `runvm-mcp.sh start` 已起（回环、无 token）。

- **healthz。** 跑 `runvm-mcp.sh healthz`。stdout 是 `ok`。
- **tools/list。** 跑 `runvm-mcp.sh rpc '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'`。`tools` 数组 ≥24 个名字，且含 `runvm_status`、`webbrain`、`h5_pdf`。
- **tools/call。** 跑 `runvm_status`（见 session-status.md）。`result.isError` 为假。
- **method gate。** 跑 `runvm-mcp.sh rpc '{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"runvm://agent/tools"}}'`。返回全部工具 schema。
- **登录页。** 浏览器 GET `http://127.0.0.1:<PORT>/`（未登录）→ 渲染登录页而非资源内容；`/api/*` 数据接口未登录返回 `401`。
- **登录。** `POST /api/login` `{"username":"<RUNVM_CONSOLE_USER>","password":"<RUNVM_CONSOLE_PASSWORD>"}` → `Set-Cookie` 会话 cookie；再 GET `/resources/files` 返回文件浏览器数据。
- **证明。** 存 `artifacts/http-console/healthz.txt`、`tools.json`、`agent-tools.json`；`healthz=ok`、`tools` 计数 ≥24 且含 `webbrain`/`h5_pdf`、登录后 cookie 命中。

## Gotchas

- `GET /mcp` 是 `405` 不是 `200`：本服务不推送服务端消息，长连接会白等——别用 `GET /mcp` 当健康检查（用 `/healthz`）。
- 无 token 只监听回环：`-addr 0.0.0.0` + 无 token 会被**拒绝启动**。回环 + token 场景的四道入站门默认零配置不变，阈值见 `docs/operations.md`。
- 控制台登录与 MCP Bearer token **相互独立**：控制台不是绕过 MCP 鉴权的入口；控制台密码未设时启动生成随机密码打到 stderr。
- 调试页 `tools/call` 走白名单（`debugCallableTools`），只有只读工具可调；写工具与状态变更工具不给调用入口——别指望调试页驱动写动作。
- 控制台 `tools/call`/`resources/read` 走进程内直调，无 SSE 进度流，界面明确标注。
