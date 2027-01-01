---
title: 工具参考
layout: page
---

# 工具参考

传输是 JSON-RPC 2.0：stdio 一行一条消息；HTTP 走 `POST /mcp`。协议版本 `2025-06-18`（兼容 `2025-03-26`、`2024-11-05`）。

约定：工具执行失败返回 `result.isError = true` 与一段可读文本（模型能读、能自己修）；协议层错误才用 JSON-RPC error。单次调用上限 120 秒。会话 ID 形如 `android-1`、`ios-2`、`h5-3`。

## 通用

| 工具 | 作用 |
|---|---|
| `runvm_status` | 后端可用性、限制、活跃会话；h5 会话逐条给 `target`/`last_used`/存活状态，`reclaimed` 记录被自动回收的会话，`persistence` 报运行态台账（哪些记录已恢复、哪些已失效及原因）。不启动任何东西 |
| `runvm_upload` | 把本机文件上传进可写资源空间（`runvm://files/`），返回 URI / 字节数 / sha256 |
| `runvm_write` | 把文本或 base64 二进制内容写/覆盖到一个可写资源，返回 URI / 字节数 / sha256 |
| `runvm_close_all` | 一次关闭指定后端（`android`/`ios`/`h5`）或全部会话，批量释放 `RUNVM_MAX_SESSIONS` 配额 |

`runvm_status` 的 `sessions.h5` 是逐会话明细（`session`、`target`、`last_used`、`state`——`alive`/`dead`，以及 `profile`/`ephemeral`）；`sessions.android` 保持原有的明细，`sessions.ios` 仍是 ID 列表，两个键都不变。顶层 `reclaimed` 是服务端自动关闭的会话历史（`session`、`backend`、`reason`、`at`），`reason` 取值：`idle`（空闲回收）、`dead`（页面宿主进程已退出）、`close_all`（`runvm_close_all`）。

顶层 `persistence` 是**落盘状态**（见下节）：`enabled`、`data_dir`、`profiles_dir`、`ledger`（`ok` 或 `ledger_error`），以及 `sessions`——每条带 `state`：`restored`（进程重启后又活过来了，id 不变、可直接寻址）或 `stale`（只剩记录，附 `reason` 和 `reopen` 参数）。`stale` 永远不等于 `restored`：前者没有任何句柄可用。

**可写资源与失败语义**：`runvm_upload` 的参数是 `path`（本机文件路径，必填）+ `target`（可选相对路径/名字，默认取源文件 base name）；`runvm_write` 的参数是 `target`（必填）+ `content`（文本）或 `base64`（二进制），两者二选一。两者都返回 `{"uri", "bytes", "sha256", "name"}`，不是一句 "ok"。

失败时是 `result.isError = true` 的可读错误，不假装成功：

- 路径穿越（`..`、绝对路径、符号链接逃出资源根）→ `resource path escapes the resources root`；
- 超限 → `resource exceeds the size limit`（默认 64MiB，可配 `RUNVM_RESOURCES_MAX_SIZE`）；
- 资源存储未配置 → `resource store is not configured`。

写入落在资源根内，目录 0700、文件 0600；空文件与二进制文件都按原样处理。

## Android

| 工具 | 关键参数 | 作用 |
|---|---|---|
| `android_open` | `so`、`engine`、`dex`、`pool`、`max_uses` | 加载 `.so`，跑 init，返回会话 |
| `android_symbols` | `session`、`filter`、`limit` | 列导出函数（直接读 ELF） |
| `android_hook` | `session`、`symbol`、`returns` | 把函数换成返回常量的桩 |
| `android_java_stub` | `session`、`class`、`method`、`returns` | 应答 JNI 上行调用 |
| `android_java_stubs` | `session` | 列出已注册的 Java 桩 |
| `android_call` | `session`、`symbol`、`args` | 调导出函数 |
| `android_close` | `session` | 释放 emulator |

`android_call` 的参数：整数、字符串（`char*`）、`{"buffer": n}`（出参，调用后读回 hex/ascii），最多 8 个。负数按补码传。

`android_open` 可以开**引擎池**（`"pool": 4`）：多个 AArch64 引擎共享 `.so` 的只读页，同一会话的调用可并行。默认 1。

`android_open` 按**容器格式**分流：传进来的文件是 Mach-O（dylib）时，它不会去碰 bionic sysroot 和 JNI，而是按下面的 iOS 语义打开并返回 `ios-N` 会话，结果里带 `routed_to: "ios"`。

## iOS

| 工具 | 关键参数 | 作用 |
|---|---|---|
| `ios_open` | `dylib`、`engine`、`pool`、`max_uses` | 加载 Mach-O arm64 dylib，跑 init，返回会话（含 `system_libs`：`LC_LOAD_DYLIB` 声明的依赖） |
| `ios_symbols` | `session`、`filter`、`limit` | 列导出符号与导入符号（读磁盘上的 Mach-O，但仍要会话 id 定位文件） |
| `ios_imports` | `session` | 列 dylib 需要的外部符号 + 声明的依赖库——这些都没有实现 |
| `ios_call` | `session`、`symbol`、`args` | 调导出函数 |
| `ios_close` | `session` | 释放 ios 会话 |

`ios_call` 的 `args` 与 `android_call` 相同：整数、字符串（`char*`）、`{"buffer": n}`，最多 8 个。符号名**不带前导下划线**（Mach-O 的 `_add` 在这里是 `add`）。

**导入名是怎么读出来的**：`LC_SYMTAB` 的未定义符号表是 `nm` 的视图，不是 loader 的——dyld 实际按 `LC_DYLD_INFO` 的 bind 流或 `LC_DYLD_CHAINED_FIXUPS` 的导入表绑定，那里的符号串还可能是 zlib 压缩的。两张表通常一致，但符号表缺失或只写了一半时，只读它会把“不缺”当结论，调用方对着 `not found` 以为是自己拼错了符号名。所以两处都读，和 golem 自己解析的来源对齐。`system_libs` 则是 `LC_LOAD_DYLIB` 的字面声明，所以它总该是 `/usr/lib/libSystem.B.dylib` 这样的真实路径，而不是从符号名反推的猜测。

**读不出来要说读不出来**：导入表解析失败时，`ios_open` / `ios_symbols` 会带上 `imports_error`（依赖库同理是 `system_libs_error`），而不是把它当成「这个 dylib 没有导入」——空的 `imports: []` 和读失败的 `imports: []` 在返回里必须是两回事。

**边界，写在这里而不是藏在错误里**：只有 dylib 自己定义的符号可调用。它从 libSystem / Foundation / Objective-C 导入的东西（`malloc`、`memcpy`、`objc_msgSend` …）既没有 guest 实现，也注册不了宿主桩——golem 的 Darwin `ReplaceFns` 还在 `internal` 里——所以要分两种情形：

- 直接 `ios_call` 这些名字：报 `imported by the dylib but has no implementation`，不返回数字；
- dylib 内部调它：golem 绑的是乐观桩，拿到 0（例如包了 `strlen` 的函数返回 0 而不是长度），不报错。

第二种是设计上的取舍而不是 bug，想提前知道缺什么就看 `ios_imports`。这条边界是第二阶段的入口（`ios_hook`），第一阶段不做。

**加载限制**：golem 不模拟 dyld 的 lazy stub binder，带 lazy/weak bind 流的 dylib 会被拒；`clang -Wl,-bind_at_load` 能绕开，runvm 会把这个建议直接接在错误信息后面。

## H5

| 工具 | 关键参数 | 作用 |
|---|---|---|
| `h5_open` | `target`、`env`、`ephemeral`、`profile`、`visible`、`webbrain`、`width`/`height` | 打开页面，返回会话 |
| `h5_eval` | `session`、`js`、`timeout_ms` | 执行 JS，Promise 会被 await |
| `h5_wait_for` | `session`、`expression` 或 `selector`、`timeout_ms` | 轮询到条件成立 |
| `h5_console` | `session`、`clear` | 取回 console 与页面异常 |
| `h5_screenshot` | `session`、`path` | 截图（PNG），可同时落盘 |
| `h5_pdf` | `session`、`path` | 导出单页 PDF：macOS 矢量打印，其余平台栅格；结果里 `vector` 说明精度 |
| `h5_close` | `session` | 关掉页面宿主进程 |
| `webbrain` | `session`、`action`、`ref_id`、`text`、… | 用 WebBrain 的页面控制脚本驱动页面（见下） |

`h5_open` 的 `env` 会以 `webframe.env` 暴露给页面；`ephemeral` 默认 `true`，cookie/存储/缓存只留内存。

### 运行态持久化（会话台账 + 浏览器 profile）

数据目录由 `RUNVM_DATA_DIR` 指定（默认 `/work/runvm`，容器外是 `<用户配置目录>/runvm`），0700；台账 `sessions.json` 0600，每个 profile 在 `profiles/<名字>/` 下，0700。

- **台账跟随活跃会话**：每次开/关会话都会重写 `sessions.json`（临时文件 + rename，读到的永远是完整文件）。它记 `id`/`backend`/`target`/`profile`/`created_at`/`last_used_at`，h5 条目还带 `reopen`（重开需要的参数）。台账损坏不会让服务起不来：坏文件被改名成 `sessions.json.bad-<ts>` 保留，`runvm_status` 的 `ledger_error` 如实报错；版本比本构建新的台账只读不覆盖。
- **profile 才有登录态**：`h5_open {"target": …, "ephemeral": false, "profile": "shop"}` 把 cookie / localStorage / 缓存落到 `profiles/shop/`，重启后按同名 profile 打开还是登录状态。`ephemeral: true` 永远赢：同时传 `profile` 时 profile 被丢弃，结果里给 `profile_ignored: "ephemeral"`，不假装持久化。
- **默认不翻**：不传 `profile` 时即使 `ephemeral: false` 也只是内存态，除非服务端设了 `RUNVM_H5_PERSIST`（`1`/`true` 用 `default`，或直接给名字）。默认值翻转是部署决定，不是代码偷偷改的。
- **重启不自动重开**：启动只把 id 计数器推过台账里已用的号（避免 `h5-1` 撞车），不启动任何浏览器；`runvm_status` 的 `persistence.sessions` 会说明哪些记录已经 `restored`、哪些 `stale` 以及为什么。
- **平台差异（不替引擎吹牛）**：Linux 用 `XDG_DATA_HOME`/`XDG_CACHE_HOME` 重定向（WebKitGTK 实测重启后 cookie 还在）；Windows 用 `APPDATA`（WebView2 的用户数据目录）；macOS 的 WKWebView 没有选目录的 API，只能改 `HOME`——**未在真机验证**，且会连带移动进程读写的其它 home 路径。
- **边界**：台账是记录不是句柄。优雅重启（`SIGTERM`）保留最后一次活跃快照，重启后这些会话以 `stale` + `reopen` 出现，id 不复用；`kill -9` 拿不到关机动作，但台账内容一样。android/ios 的模拟器状态从不落盘，台账里只留记录，`stale` 原因写的就是这句话。

页面宿主进程自己退出（页面 `exit()`、崩溃、被杀）时，会话会被自动从注册表移除并释放配额，不需要手动 `h5_close`；这类回收会记进 `runvm_status` 的 `reclaimed`（`reason: "dead"`）。

`h5_eval` 返回的是格式化文本：字符串带引号，对象是 JSON。要结构化数据就在 JS 里 `JSON.stringify`。

`h5_screenshot` 返回的图片 caption 会写清坐标口径：截图像素尺寸、页面视口（CSS）尺寸；两者一致时明说「坐标一致」（不给假换算），不一致时给一句可直接照做的换算（`x_视口 = x_像素 / DPR`，有裁剪偏移时先加偏移再除）。目前不提供 `scale`/`clip` 参数。

### webbrain 工具（WebBrain 页面控制能力）

`h5_open` 传 `"webbrain": true` 时，会在页面加载后自动注入 WebBrain 浏览器扩展的两份内容脚本
（`assets/h5/webbrain/`，从 [webbrain-one/webbrain](https://github.com/webbrain-one/webbrain)
v49.1.2 原样提取：`accessibility-tree.js` + `content.js`，GPL-3.0-or-later；`shim.js` 是 runvm 自己的
MIT 驱动，负责把扩展消息路由桩掉并暴露 `window.__webbrainRun`）。注入后 `webbrain` 工具用同一套
感知/控制栈驱动页面——与 WebBrain 扩展 agent 在浏览器里用的是同一份代码：

| action | 作用 | 关键参数 |
|---|---|---|
| `page` | 页面信息：标题、描述、表单、链接 | — |
| `tree` | 扁平可访问性树，节点带 `ref_id` | `filter`（all/visible/interactive）、`max_depth`、`max_chars`、`ref_id` |
| `interactive` | 可交互元素清单（role/name/ref） | — |
| `snapshot` | `page` + 紧凑 `tree` 一次调用，模型首看常用 | `max_chars` |
| `click` | 点击：优先 `ref_id`（`click_ax`），或 `text`/`selector`/`x`+`y` | `ref_id`、`text`、`text_match`、`selector`、`x`、`y` |
| `type` | 输入文本，可先清空 | `ref_id`、`text`、`clear` |
| `press` | 按键：Escape/Tab/Enter/方向键/分号 | `key`、`repeat` |
| `scroll` | 滚动：`ref_id` 定位或视口 `x`/`y` | `ref_id`、`x`、`y` |
| `check` | 勾选/取消复选框 | `ref_id`、`checked` |
| `batch` | 同屏多步一次页内 eval 跑完（1–20 步），每步字段与单动作一致 | `steps`、`stop_on_error`（默认 true）、`snapshot_at_end`（默认 false） |

`batch` 的每步是一个与单动作同构的对象（`action` + `ref_id`/`text`/`clear`/`key`/`repeat`/`checked`/`x`/`y`/`selector`/`text_match`/`timeout_ms`）；`action` 取值同单动作（`page`/`tree`/`interactive`/`snapshot`/`click`/`type`/`press`/`scroll`/`check`），另加一个批内专用步 `{"action":"delay","milliseconds":N}`（N 上限 10000，页内 `setTimeout` 等待，不是 webbrain 的动作）。整批在**一次 `s.Eval`** 里顺序 `await`，结果一次返回：`{"steps":[{index,action,ok,result|error}], "stopped_at":N, "snapshot":…}`；单步失败写进 `ok=false`+`error`，不返 JSON-RPC error。空 steps / 嵌套 batch / 超 20 步 / delay 超限 / 未知 action 在进页前就报错，不产生 eval。

`ref_id` 来自最近一次 `tree` / `interactive` / `snapshot` 读取，**只在最近一次读取的页面快照下有效**
（在元素存活期间由 WeakRef 注册表维持稳定）。它是点击/输入/滚动/勾选的首选寻址方式，但**不是跨页句柄**：
页面导航、`EnsureWebbrain` 重新注入、或元素被替换/销毁后，旧 `ref_id` 即失效，**导航/重新注入后必须重读**
才能拿到新的 id。`click`/`scroll` 的 `x`/`y` 为视口坐标（CSS 像素），不是截图像素；截图坐标换算见
`h5_screenshot` 的 caption。页面整页导航后注入的全局会被清掉，`webbrain` 工具会在下一次控制动作**前**自动重新注入
（`EnsureWebbrain` 先探测 `__webbrainReady`，缺失才重注入），且**注入先于结构守卫采样**——所以整页跳转后的
**第一次**控制动作（含无 `ref_id` 的 `text`/`selector`/坐标点击）也会被结构守卫拒绝，而不是在 nil 指纹上漏过
（DO-498）。重新注入不等于旧 `ref_id` 继续有效。

**结构守卫（DO-493，执行前第二道闸）**：上面的 ref 契约只覆盖「路由/文档变化后 ref 解析不到」的情况；当页面结构变了但 ref 仍能解析时，动作会**静默点错地方**。为此每次控制动作（`click`/`type`/`press`/`scroll`/`check`）派发前，工具会取当前 DOM 的**结构指纹**与上一次感知读取（`tree`/`interactive`/`snapshot`）时记录的指纹比对，相似度过低就拒绝派发并按 `ref_stale` 同族错误返回（文案含「页面结构已变，请重新 snapshot」）。整页导航会清空注入的全局，守卫**先重新注入再采样**（DO-498）：否则采样拿到 nil 指纹，跳转后的第一次控制动作会在无守卫状态下漏过；现在第一次动作同样被拒。

指纹 = `origin` + `path`（SPA 回退同 app 根）+ 交互元素（可点/可输入）的 `tag#id.class[role]` 集合。相似度用 **Jaccard**（`|A∩B| / |A∪B|`，取值 0~1）：结构未变或同页仅文字变化时集合不变、相似度 ≈1 放行；换页/结构大变时集合几乎不相交、相似度 ≈0 拒绝。**为什么用 Jaccard 而不是哈希全等**：哈希要求逐字节一致，任何一次动态渲染、懒加载或元素顺序微调都会让全等失配，把「同屏仅文字变化」误杀；Jaccard 衡量的是「交互结构的重叠程度」，对少量元素增删有容差，只在结构发生实质漂移时才拒绝。

阈值默认 **0.6**（偏保守：相似度 < 0.6 即拒绝，0.3~0.6 灰色地带按拒绝处理），可用环境变量 `RUNVM_WEBBRAIN_GUARD_THRESHOLD`（0~1，非法值回退默认）覆盖。SPA 的 app 根由页面侧探测 `#root`/`#app`/`#__next`/`#nuxt`（命中其一即视为 SPA）：path 变化但 app 根不变时视为同屏路由、交由元素 Jaccard 判定；未命中任一时 path 必须严格一致，避免共享 `<body>` 让跨页导航漏过。

面向 `ref_id` 的控制动作（`click`/`type`/`scroll`/`check`）派发前先过一次**可操作性判定**（element 级，DO-494），不通过就带
错误码失败而不是硬点：`occluded`（被弹层/固定底栏/键盘盖住）、`not_actionable`（`display:none` /
`visibility:hidden` / 尺寸 0 / `opacity:0`）、`out_of_viewport`（先滚动再点，滚不动才失败）、
`stale_epoch`（来自更早 snapshot 的 ref；每次树读取递增一个 epoch）。文本匹配前做全半角 + 空白归一化。
完整规则表、fixture 与差分门的「不移植」说明见 [webbrain 可操作性与 ref 契约](webbrain-contract.md)。

两道守卫互补、先后执行：结构守卫在前（管「ref 还在但屏幕变了」），可操作性判定在后（管「这次快照下这个元素能不能点」）。

**batch 的 ref 边界**：`batch` 只适用于**同一屏内的多步动作**（填表、连点、连续输入）。跨页导航后 `ref_id` 失效，必须分次调用、每次重新读树——batch 不会替你在页间导航或自动重读。含控制步的 batch 会在整批 eval 前先过同一道结构守卫；`snapshot_at_end` 的批内快照会刷新守卫基线；批内不挂 element 级可操作性守卫（该守卫只作用于单次面向 `ref_id` 的动作）。

## Pi（coding agent 适配层）

`pi_*` 工具把 **pigo**（Pi 的 Go 重实现，编译进 runvm 二进制）作为进程内 agent 驱动，一个会话一个 `agent.Session`。MCP 仍是唯一入口，pigo 只是又一个后端——镜像无需 Node 或 `pi` CLI。

| 工具 | 关键参数 | 作用 |
|---|---|---|
| `pi_open` | `cwd`、`model`、`provider`、`base_url`、`protocol`、`api_key`、`name` | 建一个进程内 agent 会话，返回会话 id（启动即校验目录与模型/provider） |
| `pi_prompt` | `session`、`message`、`wait` | 发提示词，返回 `started`/`queued`；`wait:true` 同步等到 settle 并带回最后文本（`handled`） |
| `pi_bash` | `session`、`command` | 在会话 `cwd` 里跑 shell 命令，返回 `output`/`exit_code`/`cancelled`/`truncated` |
| `pi_wait` | `session`、`timeout_ms` | 阻塞到 agent settle（没有更多自主工作） |
| `pi_state` | `session` | model / provider / working_dir / tools / busy（是否排队或在跑） |
| `pi_events` | `session`、`clear` | 取回里程碑事件（message_end、工具运行、usage、settle、error）并清缓冲 |
| `pi_close` | `session` | 关会话、释放 agent 资源（幂等） |

要点：

- **worktree**：`cwd` 指向一个 git worktree，agent 就在那个 checkout 里读写；`pi_bash` 的 `exit_code` 非零是数据不是异常。
- **自定义端点**：默认模型 `openrouter/free`；传 `base_url` + `protocol`（`openai` 或 `anthropic`）指向自建端点，`api_key` 覆盖 provider 的环境变量（不落日志）。
- **长轮次**：`pi_prompt` 立即被接受、agent 异步推进（`started`/`queued`，FIFO 派发）；单次工具调用受全局 120 秒上限，长任务用 `wait:false` + 轮询 `pi_wait`/`pi_state`（会话在后台继续跑，不会因一次调用超时而丢）。
- **错误码稳定**：失败从 `spawn_failed` / `closed` / `command_failed` / `timeout` 中出，不吞异常、不伪成功；pigo 内部 panic 转 `command_failed`。
- **子进程收割**：`pi_bash` 的 shell 子进程走 `reaper`（裸 `cmd.Run()` 会与 runvm 的 SIGCHLD 收割循环抢子进程、并发下间歇报 `waitid: no child processes`）。已知限制：pigo 内建 agent bash 工具（模型在 `pi_prompt` 里自主跑 bash 时触发）仍是裸 `exec.CommandContext`+`Wait`，依赖层未修；要跑命令请优先用显式 `pi_bash`。
- **无进程退出即出栈**：pi 是进程内 agent，没有宿主进程可崩；会话靠 `pi_close` 或空闲回收关闭，服务重启后台账只留记录，`stale` 原因附 `target`。

## 资源

| URI | MIME | 说明 |
|---|---|---|
| `runvm://status` | application/json | 后端、限制、会话 |
| `runvm://tools` | application/json | 工具目录与 schema |
| `runvm://files/<相对路径>` | 按内容探测 | 可写资源：文本走 `text`，二进制走 `blob`；上传/写入后才出现 |
| `runvm://screenshot/<session>` | image/png | 最近一次截图，截过才存在 |
| `runvm://pdf/<session>` | application/pdf | 最近一次 PDF，导出过才存在 |

`runvm://files/` 是给 HTTP 控制台（阶段 2）定下的契约：`resources/list` 会列出磁盘上真实存在的可写资源（带大小与修改时间），`resources/read` 每次从磁盘读，所以改写后立即反映新内容。

## 提示词

| 名称 | 参数 | 内容 |
|---|---|---|
| `smoke-test-page` | `url`、`expectation` | 打开 → wait_for → 断言 → 截图 → 收 console → 关闭 |
| `inspect-native-lib` | `so`、`symbol` | 加载 .so → 列导出 → 调用 → 必要时 hook → 关闭 |
| `webbrain-automate` | `task`、`url`、`max_steps` | 多步浏览器自动化：打开 → 感知(snapshot/tree) → 按 ref_id 逐步 act → 验证 → 报告 → 关闭 |

提示词参数都是字符串（MCP 协议约定）：`max_steps` 传字符串（如 `"8"`，默认 `"6"`），传数字会报解析错误。

编排：`webbrain-automate` 把上面的感知-计划-行动-验证循环实例化成一段可直接执行的工作流指令。配套的代理技能在 `skills/webbrain/SKILL.md`（可导入任意 MCP 客户端，指挥 LLM 调用 `webbrain` / `h5_*` 工具做多步页面自动化，替代人工点击）。

## 进度与取消

请求带 `_meta.progressToken` 就会收到 `notifications/progress`。stdio 直接交织在输出里；HTTP 会把该次 POST 升级成 SSE 流。不带 token 完全静默。

`h5_open` 报四个阶段（定位二进制 → 启动宿主 → 等待页面 → ready）；`android_open` 与 `ios_open` 报"引擎启动"和"就绪"。

`notifications/cancelled` 会真的中断在跑的调用：`android_call` 在 `pool.Do` 里停下，`h5_eval` 停止等待。

## HTTP 传输

| 路径 | 行为 |
|---|---|
| `POST /mcp` | 单条或批量 JSON-RPC；纯通知返回 `202` 空体 |
| `GET /mcp` | `405` —— 本服务不推送服务端发起的消息 |
| `DELETE /mcp` | `200`（会话由 close 工具关） |
| `GET /healthz` | `ok` |

`initialize` 返回 `Mcp-Session-Id`，本服务不强制回传。

## HTTP 控制台

`runvm http` 在 `/` 下提供 SPA 控制台（`go:embed` 内嵌，不依赖外网）。控制台与 MCP 传输共用端口，但鉴权相互独立：`/mcp` 走 Bearer token，控制台走 `RUNVM_CONSOLE_USER` / `RUNVM_CONSOLE_PASSWORD`（未设密码时启动生成随机密码并打到 stderr，无内置默认密码）的会话 cookie。

控制台的数据接口（未登录一律 401）：

| 路径 | 作用 |
|---|---|
| `POST /api/login` | 登录，下发 `HttpOnly` + `SameSite` 会话 cookie |
| `POST /api/logout` | 登出，使会话失效 |
| `GET /api/status` | 实时运行状态（与 `runvm_status` 同源） |
| `GET /api/resources` | 列出资源（带 `writable` 标记；`runvm://files/*` 项另带 `sha256` 与 `mod_time`） |
| `GET /api/resources/read?uri=…` | 读资源内容（文本 `text`，二进制 `blob`） |
| `PUT /api/resources/file` | 保存可写文本资源（复用 `Store.Write`） |
| `POST /api/upload` | 上传文件（复用 `Store.Upload`，同一套校验与上限） |
| `GET /api/debug/catalog` | 调试页目录：24 工具（带 `callable`）+ 5 种资源形态 + 3 提示词 + 连接信息（`initialize` 返回的 serverInfo / 协议版本 / capabilities） |
| `GET /api/debug/lint` | schema 可移植性检查（4 条 Inspector 规则） |
| `POST /api/debug` | 只读 JSON-RPC 代理：请求/响应原文，写工具与状态变更工具无调用入口 |

调试页的「只读」由服务端强制：`tools/call` 走**白名单**（`debugCallableTools`），只有确实只读的工具（`runvm_status` / `android_symbols` / `android_java_stubs` / `ios_symbols` / `ios_imports` / `h5_console`）可调；写工具（`runvm_write`/`runvm_upload`）与所有状态变更工具（含 `runvm_close_all`）返回 JSON-RPC 错误，不提供调用入口。

schema 可移植性检查按 Inspector 的 4 条规则实现：`boolean-schema`（裸布尔 schema）、`type-union`（`type` 为数组）、`untyped-schema`（无任何约束性 keyword）、`remote-ref`（`$ref` 指向远程 URL）。当前 runvm 基线为 **0 error / 3 warning**，3 个 warning 分别在 `ios_call.properties.args.items`、`android_call.properties.args.items`、`android_java_stub.properties.returns`（都是 `type` 数组）。
