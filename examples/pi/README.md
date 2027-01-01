# Pi × runvm — 用 MCP 工具驱动 Pi coding agent（worktree 场景）

本示例演示 runvm 的 `pi_*` 工具族：把 [Pi](https://github.com/earendil-works/pi) coding agent 作为
长活子进程（`pi --mode rpc`）挂在 runvm 的 MCP 服务下，一个会话一个进程，`cwd` 指向一个 git
worktree，agent 就在那个 checkout 里读写。MCP 仍是唯一入口，Pi 只是又一个后端。

不需要任何模型配置也能跑通全链路：`pi_open`（启动即 `get_state` 探活）→ `pi_bash`（经 Pi 自己的
bash 工具在 worktree 里跑命令）→ `pi_state` → `pi_close` 都是模型无关的。`pi_prompt` 才需要一台
配好了默认模型的 Pi。

## 从零复现

**最省事**：用仓库自带的顺序驱动脚本（每步等上一步返回，不会有会话 id 竞争）：

```bash
# 0. 前置：Pi 在 PATH 里
pi --version

# 1. 编译 runvm（pi 后端不依赖 unicorn 引擎，用 build-plain 即可）
make build-plain

# 2. 从零造一个 worktree（对已有仓库；或直接 mkdir 一个新目录）
git -C /path/to/your/repo worktree add /tmp/pi-demo --detach HEAD

# 3. 跑一遍完整链路
node examples/pi/demo.mjs /tmp/pi-demo
```

输出形如（worktree 是 detached HEAD 时 `git rev-parse --abbrev-ref HEAD` 返回 `HEAD`）：

```
pi_open      -> {"cwd":"/tmp/pi-demo","no_session":true,"session":"pi-1"}
pi_bash      -> {"cancelled":false,"exit_code":0,"output":"worktree:\nHEAD\n","truncated":false}
pi_state     -> session present: true
pi_close     -> {"closed":"pi-1"}
```

**看原始线路**（JSON-RPC 2.0，一行一个）。`RUNVM_POLICY_DEFAULT=allow` 只为本机示例放开审批门
（`pi_close` 属于 `commit` 动作，默认 `ask` 会返回 `approval_pending`），生产别这么开：

```bash
RUNVM_POLICY_DEFAULT=allow ./bin/runvm <<'EOF'
{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"pi-example","version":"0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pi_open","arguments":{"cwd":"/tmp/pi-demo"}}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pi_bash","arguments":{"session":"pi-1","command":"echo running-in && git rev-parse --abbrev-ref HEAD 2>/dev/null || pwd"}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pi_state","arguments":{"session":"pi-1"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"pi_close","arguments":{"session":"pi-1"}}}
EOF
```

预期：

- `id:1`（`pi_open`）返回 `{"session":"pi-1","cwd":"/tmp/pi-demo","no_session":true}`——启动即探活，
  起不来/不答话会直接报 `not_ready`，不假等。
- `id:2`（`pi_bash`）返回 `{"output":"running-in\\n…","exit_code":0,"cancelled":false,"truncated":false}`
  ——命令在 worktree 里执行，非零退出码是**数据不是异常**。
- `id:3`（`pi_state`）返回 Pi 的当前状态（队列 / 活动轮次 / 空闲态）。
- `id:4`（`pi_close`）返回 `{"closed":"pi-1"}`，子进程退出、配额释放。`pi_close` 与
  `h5_close`/`android_close` 一样是 `commit` 动作，默认策略会 `ask`——示例里用
  `RUNVM_POLICY_DEFAULT=allow` 放开，生产环境请写 grant / 规则或处理 ask（见 `docs/policy.md`）。

> heredoc 把四行一口气塞进 stdio 时，服务器会并发处理请求、响应乱序，`pi_bash` 可能赶在 `pi_open`
> 注册会话之前执行而报 `unknown session`——这是演示线路写死了 `pi-1`，不是适配层的问题。真实 MCP
> 客户端拿 `pi_open` 的返回再调 `pi_bash`（`demo.mjs` 就是这么做的），不存在这个竞争。

## 会话是进程：并发不串话

一个 `pi_open` = 一个 `pi` 子进程 = 两根独立管道。两个会话可以并行推进，命令按 `id` 关联到各自的
等待者，互不串话：

```bash
RUNVM_POLICY_DEFAULT=allow ./bin/runvm <<'EOF'
{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"pi-example","version":"0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pi_open","arguments":{"cwd":"/tmp/pi-demo-a"}}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pi_open","arguments":{"cwd":"/tmp/pi-demo-b"}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pi_bash","arguments":{"session":"pi-1","command":"echo A"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"pi_bash","arguments":{"session":"pi-2","command":"echo B"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"pi_close","arguments":{"session":"pi-1"}}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"pi_close","arguments":{"session":"pi-2"}}}
EOF
```

`id:3` 的输出里只有 `A`，`id:4` 的输出里只有 `B`。注意：这里的会话 id（`pi-1`/`pi-2`）来自
`pi_open` 的返回，两个 open 必须先于两个 bash 完成——真实 MCP 客户端是拿 `pi_open` 的返回再调
`pi_bash` 的；把六行一口气塞进 stdio 时，服务器会并发处理，`pi_bash` 可能赶在 `pi_open` 注册会话
之前执行。想要按序执行就用一个客户端逐条等待返回。

## 让 agent 干活：pi_prompt（需要配置模型）

```bash
RUNVM_POLICY_DEFAULT=allow ./bin/runvm <<'EOF'
{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"pi-example","version":"0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pi_open","arguments":{"cwd":"/tmp/pi-demo"}}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pi_prompt","arguments":{"session":"pi-1","message":"告诉我这个仓库的默认分支，只回一个词。","wait":true}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pi_close","arguments":{"session":"pi-1"}}}
EOF
```

`pi_prompt` 立即被接受并返回 `disposition`（`started`/`queued`/`handled`），agent 异步推进；
`"wait": true` 会让这次调用阻塞到 `agent_settled` 并带回 `last_text`。长轮次超过单次调用的 120 秒
上限时，改用 `"wait": false` + 轮询 `pi_wait` / `pi_state`——会话在后台继续跑，不会因一次超时而丢。
Pi 未配模型时 `pi_prompt` 会带 `command_failed` 错误码返回，消息里保留 Pi 自己的报错文本。

## 错误码

`pi_*` 的失败只从固定集合里出，不吞异常、不伪成功：

| 码 | 含义 |
|---|---|
| `spawn_failed` | 进程起不来（缺 pi 二进制等） |
| `not_ready` | 进程起了但 `get_state` 探活失败，已回收 |
| `closed` | 会话已关，或子进程在回答前退出 |
| `write_failed` | 命令写不进子进程 |
| `command_failed` | 子进程回 `success:false`（含模型报错） |
| `parse_failed` | 子进程的回复无法解码 |
| `timeout` | 操作超过时限 |

完整设计与单元测试见 [`internal/pi/`](../../internal/pi/) 与
[`docs/architecture.md`](../../docs/architecture.md#pi-适配层jsonl-rpc)。
