# H5 页面驱动

用户在系统 WebKit 里打开 URL / 本地文件 / `about:blank`，执行 JS、轮询等待、取 console、截图，再用 `webbrain` 做多步页面自动化。

## Sub-features

- `h5-open` 开页面，返回 `h5-N`；`profile` + `ephemeral:false` 可落登录态。
- `h5-eval` 执行 JS，自动 await Promise。
- `h5-wait-for` 轮询到表达式为真或选择器命中。
- `h5-console` 取缓冲的 console 与页面异常。
- `h5-screenshot` 截 PNG（Linux 需 `visible:true`）。
- `h5-close` 关页面宿主进程。
- `webbrain` 可访问性树 + 按 `ref_id` 点击/输入/滚动/勾选。

## How to get to it (user POV)

- MCP `tools/call h5_open {target, webbrain?}` 再按会话 id 调 `h5_eval`/`h5_wait_for`/`h5_screenshot`/`webbrain`。
- 提示词 `prompts/get smoke-test-page {url, expectation}` 把「打开→断言→截图→收 console→关闭」实例化成一段工作流。
- 桌面环境（macOS/Windows/Linux+显示）下 `runvm selftest` 开两色页面、截图、数颜色。

## Driving it with runvm-mcp

Preconditions:

- 环境有可用显示 + WebKitGTK（Linux `libwebkit2gtk-4.1-0` + Xvfb）；`runvm-mcp.sh doctor` 的 `webview` 报 `✓`。否则此功能整体按前置缺失跳过。

- **开页面。** 跑 `tools/call h5_open`，参数 `{"target":"data:text/html,<h1 id=hello>hi</h1>","visible":true,"ephemeral":true}`。拿回 `h5-N`。
- **eval。** 跑 `tools/call h5_eval`，参数 `{"session":"h5-N","js":"document.getElementById('hello').textContent"}`。结果为 `hi`。
- **wait_for。** 跑 `tools/call h5_wait_for`，参数 `{"session":"h5-N","selector":"#hello","timeout_ms":5000}`。`matched:true`，`value` 非空。
- **console。** 先 `h5_eval` 打一条 `console.log("verify-<RUN_ID>")`，再 `tools/call h5_console {"session":"h5-N"}`，缓冲区含该字符串。
- **截图。** 跑 `tools/call h5_screenshot {"session":"h5-N"}`。返回 PNG blob，落到 `artifacts/h5-web/page.png`，非空且头部 `\x89PNG`。
- **webbrain。** `h5_open {"target":"...","webbrain":true}` 后 `tools/call webbrain {"session":"h5-N","action":"tree","filter":"interactive"}`，返回带 `ref_id` 的可访问性树；再 `action":"click","ref_id":"<最新快照的 ref>"`。
- **关闭。** 跑 `tools/call h5_close {"session":"h5-N"}`。
- **证明。** 存 `artifacts/h5-web/eval.json`、`wait.json`、`console.json`、`page.png`、`tree.json`；eval 结果与 wait 命中与 console 日志互证。

## Gotchas

- `ref_id` 是**最近一次** `tree`/`interactive`/`snapshot` 读到的页面快照坐标，不是跨页句柄：导航、重新注入或元素替换后立即失效，必须重读；旧 epoch 的 ref 一律拒（`stale_epoch`）。第一次控制动作即使不带 ref_id（用 text/selector/坐标）在整页导航后也可能被结构守卫拒（`ref_stale`）——重读树再重试。
- `h5_screenshot` 在 Linux 需 `visible:true`，且拒绝抓「继承来的共享显示」，只抓本进程自起的私有 Xvfb——别在已有 `DISPLAY` 的桌面会话下指望截图。
- `webbrain` 面向 `ref_id` 的动作先过可操作性判定：被遮挡 `occluded`、屏外 `out_of_viewport`、`display:none`/尺寸 0 `not_actionable`，硬点不兜底。
- 整页导航后注入的全局脚本没了，`webbrain` 会自动重新注入，但树必须重读——不要猜页面是否变了。
- 页面 `exit()`/崩溃会自己出栈：`h5_close` 之外会话也可能消失。
- `runvm selftest` 的 h5 两色截图在**无引擎构建上到不了**（iOS 探针先以退出码 1 终止），要证明截图用本功能的 `h5_open {visible:true}` + `h5_screenshot`，别依赖 selftest。
