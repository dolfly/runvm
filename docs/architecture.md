---
title: 技术架构
layout: page
---

# 技术架构

## 三层 + 一条桥

```
模型 / MCP 客户端
   │ JSON-RPC 2.0（stdio 或 HTTP）
   ▼
runvm（MCP 服务，进程常驻）
   ├── internal/mcp       传输、进度、取消、资源、提示词（零依赖）
   ├── internal/tools     31 个工具的参数校验与编排
   ├── internal/session   会话注册表（泛型 + last_used）
   ├── internal/persist   会话台账 + 浏览器 profile（RUNVM_DATA_DIR）
   ├── internal/resources 可写资源存储（runvm://files/ 背后的磁盘根）
   ├── internal/android   golem 会话池 + ELF 导出表 + JNI 桩
   ├── internal/ios       golem 会话池 + Mach-O 符号表 / bind 流解析（无 JNI）
   ├── internal/h5        webframe 宿主（子进程）+ 平台截图
   ├── internal/pi        pigo 宿主（进程内 Go 版 Pi coding agent）
   └── internal/worktree  base ref 解析 / .worktreeinclude / 端口分配 + 探活
```

## 为什么 H5 要出进程

webframe 的 `Frame` 必须建在主 goroutine 上，`Run()` 会一直占着它——**一个页面锁死一个进程**。而 MCP 服务要长期存活并同时服务多个会话，两者无法共处一个主线程。

所以每个页面是一个 `runvm web-host` 子进程，父子之间走一行一个 JSON 的管道：

```
runvm（主进程，MCP 读循环 + 每请求一个 goroutine）
  │ JSONL：eval / snapshot / close
  ▼
runvm web-host（子进程，主 goroutine = WebView 事件循环）
  └── Xvfb（Linux，无 DISPLAY 时；Pdeathsig 绑在宿主主线程）
```

好处：页面崩了不带倒服务器；坏处：一个页面 = 一个进程 + 一次冷启动（0.5–1.5 秒）。

## 会话生命周期

会话注册表是泛型的（`session.Store[T]`），四个后端共用同一套 id 分配、上限、空闲回收和 add/remove 钩子：

- **id**：`h5-N` / `android-N` / `ios-N` / `pi-N`，进程内自增；启动时 `Restore()` 把计数器推过台账里已记录的最大号，避免重启后撞号。
- **上限**：`RUNVM_MAX_SESSIONS`（默认 8）是所有后端活跃会话的总数，超了报 `too many sessions`。
- **空闲回收**：后台 reaper 按 `last_used` 扫，`RUNVM_IDLE_TIMEOUT`（默认 30m）到点就关；h5 还会即时发现宿主进程退出并出栈。两者都记进 `reclaimed`，`runvm_status` 能看到“为什么这个会话不见了”。
- **落盘**：钩子把活跃集同步进 `RUNVM_DATA_DIR/sessions.json`（0600，临时文件 + rename）。台账是**记录不是句柄**：进程被 `kill -9` 后重启，`persistence.sessions` 把记录分成 `restored`（同 id 已重新活过来）和 `stale`（只剩记录，附 `reason` 与 `reopen` 参数），从不把 `stale` 当成 `restored`。优雅退出（`SIGTERM`）走 `Shutdown()` 而不是 `CloseAll()`：它只关会话、**不重写台账**，所以 `docker restart` 与 `kill -9` 看到的内容一致，id 计数器也不会从 `h5-1` 重来。
- **浏览器 profile**：`h5_open {"ephemeral": false, "profile": "name"}` 把 cookie/localStorage 落到 `profiles/name/`（0700），平台重定向见 `internal/persist/profile.go`（Linux `XDG_DATA_HOME`、Windows `APPDATA`、macOS `HOME`）。`ephemeral: true` 永远优先，profile 会被丢弃并在结果里报 `profile_ignored`。

## 并发模型

- **请求**并发处理（上限 32 在飞），响应可能乱序——JSON-RPC 允许，客户端按 `id` 对。
- **同一页面**的 `h5_eval` 串行：页面是单线程的，交错会让副作用顺序不可预测。
- **Android** 用 golem 的引擎池：引擎借给一个调用者独占，并发靠引擎数（`"pool": N`），`.so` 只读页零拷贝共享。

## 两条数据路径

**页面 → 模型**：`console.log` / 异常 / `webframe.exit` → 注入的 hooks → Go 回调 → JSONL 一行 → 父进程环形缓冲（上限 500 行）→ `h5_console` 取走。

**模型 → 页面**：`h5_eval` 分配 id、挂 pending、写一行 → 子进程 `Frame.Eval` → 回调带回结果 → 父进程按 id 唤醒等待者。三条退出路径都覆盖：结果、页面关闭、超时。

## Pi 适配层（进程内 pigo）

Pi coding agent 不走子进程：runvm 把 **pigo**（Pi 的 Go 重实现，`github.com/smallnest/pigo`，经 `replace` 指向 fork `github.com/dolfly/pigo v0.5.47-fix.1`）直接编译进二进制，一个 `pi_open` = 一个进程内的 `agent.Session`，根目录（`cwd`）通常指向一个 git worktree。MCP 仍是唯一入口，pigo 只是又一个后端——Docker 镜像因此不再需要 Node 或 `pi` CLI，`pi_*` 不会再因缺运行时返回 `spawn_failed`。

```
runvm（主进程，MCP 读循环 + 每请求一个 goroutine）
  └── pi.Session ── agent.Session（pigo，进程内）
        ├── Prompt / PromptWait → StreamEvents → 里程碑事件进环形缓冲（上限 500）
        └── Bash（sh -c / cmd /C，跑在 cwd）→ reaper → output / exit_code / truncated
```

三个设计点对应三条验收：

- **并发不串话**：一个 `pi.Session` 只装一个 `agent.Session`（pigo 的 Session 不是并发安全的），所有 Prompt/Bash/Close 经内部锁串行；prompt 按 FIFO 票据派发（`queued` 一定排在已提交的 prompt 之后），`StreamEvents` 在后台 goroutine 跑、MCP 调用立即返回。两个会话就是两个实例，事件缓冲、last_text、settle 代数各自独立；单测用两个会话交错跑 `pi_bash`、并让两个会话并发 `PromptWait` 指向同一个回声服务，断言各自的回文互不串。
- **稳定错误码**：失败只从固定集合里出——`spawn_failed`（会话建不起来：目录不存在 / 模型或 provider 解析失败）、`closed`（已关或回前退出）、`command_failed`（模型/provider 报错，原文保留）、`timeout`。`bash` 的非零退出码是**数据不是异常**（`exit_code` 字段），与 h5 的 `isError` 语义一致；pigo 内部 panic 会被 recover 转成 `command_failed`，不带倒整个服务。
- **worktree 从零可复现**：`pi_open {"cwd": <worktree>}` 启动即校验（目录存在、模型/provider 可解析），不假等。见 `examples/pi/README.md`。

**子进程收割**：`pi_bash` 的 shell 子进程必须走 `reaper.StartCmd`/`reaper.Wait`（runvm 主进程装了 SIGCHLD + `wait4(-1)` 收割循环，裸 `cmd.Run()`/`cmd.Wait()` 会与它抢同一个子进程、并发下间歇报 `waitid: no child processes`）。stdout/stderr 走两条 `StdoutPipe` 并发 drain（否则 stderr 写满管道会死锁）。pigo **内建 agent bash 工具**（模型在 `pi_prompt` 内自主跑 bash 时触发）走 fork 加的 `proc` 接缝：`dolfly/pigo` 的 `BashTool` 前台/后台子进程改经 `proc.Proc` 接口 `Start`/`Wait`，runvm 在 `internal/pi/reaper_proc.go` 的 `init()` 里把 `proc.Default` 换成 reaper 实现，因此内建 bash 同样走 `reaper.StartCmd`/`reaper.Wait`，不再与收割循环抢子进程。**仍用裸 `os/exec` 的残留路径**：`grep_ripgrep`、`verification`、git 快照 `FileSnapshotRecorder`——未接缝，多子进程活动下理论上有同类竞态，建议另开卡跟进。

Pi 会话像 android/ios 一样是**不可复原**的：agent 状态在进程内，随服务终止，台账只留记录 + `target`（worktree 路径），`stale` 原因写明「pi agent is in-process and never persisted; call pi_open with cwd …」。

## worktree 生命周期（Paseo 三件之二）

`pi_open` 的 `cwd` 需要一个可复现的 worktree。`internal/worktree`（DO-911）搬了 Paseo 三条规则而不是它 3428 行的 `worktree.ts`：**base ref 解析**（不带限定的分支名先 `origin/<name>` 再 `refs/heads/<name>`，避免未推送提交漏进新 worktree）、**`.worktreeinclude` 复制**（只带「git 已忽略 + 未跟踪」且匹配的文件，符号链接/嵌套仓库报错回收）、**端口分配 + 探活**（OS 要空闲端口 + 每 3 秒 TCP 探活，渲染 `PASEO_*` 环境变量）。设计取舍与验收对照见 [worktree 生命周期](worktree.md)。本包是纯库，尚未接到 MCP 工具面。

## 三个 fork

| fork | 加了什么 | 为什么必须 fork |
|---|---|---|
| `dolfly/glaze` | `Snapshotter` 旁路接口 + macOS `takeSnapshotWithConfiguration:` | 上游没有截图 API |
| `dolfly/webframe` | `Frame.Snapshot()` / `Frame.PrintPDF()` | `Frame` 把 `glaze.WebView` 藏着 |
| `dolfly/pigo` | 公开 `proc` 接缝（`Proc`/`ExitError`/`Default`），内建 bash 工具子进程可注入执行器 | 把 pigo 内建 bash 子进程也导到 runvm 的 reaper，规避 SIGCHLD 收割竞态 |

`Snapshotter` **不是** `WebView` 的方法——加在接口上会让 Linux/Windows 后端编译不过。两者都按 tag 钉住，runvm 只保留一条 `replace`。

## 截图的三条路

| 平台 | 做法 | 前提 |
|---|---|---|
| Linux | 私有 Xvfb（屏幕=视口）+ `xwd` 抓根窗口 + Go 解 XWD | 页面 `visible: true` |
| Windows | `PrintWindow` + `PW_RENDERFULLCONTENT` 抓**宿主子进程**的窗口 | 同上 |
| macOS | WKWebView 自己栅格化 → NSImage → TIFF → PNG | 无 |

Windows 那条踩过一个坑：窗口在子进程里，而抓取在父进程里按自己的 pid 枚举，永远是 0。把宿主 pid 传下去就解决了。

## 失败语义

不做"假装健康"：工具失败是 `isError` + 人话；页面加载失败立刻返回并带上页面自己的异常；`h5_open` 30 秒没 ready 就杀宿主再报错；会话 ID 不存在会告诉你用哪个工具开。

## 它不是什么

**不是安全沙箱**。加载的 `.so` 在你进程里被模拟执行，页面在真实 WebView 里跑。只跑可信代码。`RUNVM_TOKEN` 保护的是 MCP 端口，不是页面。

更多细节：[Windows 抓取的诊断过程](research/windows-capture.md)、[macOS snapshot 的可行性评估](research/macos-snapshot.md)。
