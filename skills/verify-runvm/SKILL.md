---
name: verify-runvm
description: >-
  驱动 runvm 这个 MCP 服务器本身并证明其行为：构建二进制、runvm doctor 自检、起 HTTP MCP、
  用 runvm_status / runvm_write / resources/read / runvm_close_all 走通「状态 → 写资源 → 读回 →
  清理」的真实用户路径并留证据。用于「验证 runvm 改动真的能用」「证明 runvm 的行为」等场景。
---

# Verify runvm

runvm 的验证技能：把 runvm 当作被验证的应用，用它的 MCP 协议（HTTP 传输）驱动它、证明行为。runvm 有三种后端（android / ios / h5）与 ≥24 个 MCP 工具（含 `webbrain`、`h5_pdf`）；本技能聚焦**不依赖原生引擎/浏览器就能走的 MCP 面**（状态、可写资源、清理），native 与 h5 后端的能力探测交给 `runvm doctor` 与 `runvm selftest`。

harness 是 `./runvm-mcp.sh`（本目录），它包住 `bin/runvm http` + `curl`；先 `make build-plain` 出二进制。

## Launch

```bash
cd <仓库根>
make build-plain                    # -> bin/runvm（无 unicorn 引擎；android/ios 后端报不可用，h5/MCP 面可用）
skills/verify-runvm/runvm-mcp.sh start --policy allow
```

`start` 在回环端口起一个 `runvm http`，把 `PORT`/`PID`/`DIR` 写进本目录 `.runvm-mcp.state`，并把 `RUNVM_RESOURCES_DIR`/`RUNVM_DATA_DIR` 指向一次性目录。就绪判据是 log 里出现 `MCP over HTTP on http://127.0.0.1:<port>/mcp`（脚本会等这一行）。回环监听不需要 token；`--policy allow` 只是让 `runvm_write` 这类写动作一轮放行，省去 mint approval 再重发。

## Doctor

```bash
skills/verify-runvm/runvm-mcp.sh doctor      # runvm doctor：真起 emulator + WebView 探测
skills/verify-runvm/runvm-mcp.sh healthz     # HTTP 就绪探针，期望 ok
skills/verify-runvm/runvm-mcp.sh rpc '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

`doctor` 输出 `✓/✗` 逐项：`bionic sysroot`、`cpu engine`、`ios probe`、`webview`。在没装 libunicorn、没有可用显示/浏览器进程的环境里，`cpu engine`/`webview` 会报 ✗ 并给 hint——这不是 runvm 的 bug，是环境缺依赖；只有 `bionic sysroot ✓` 和 HTTP 面（`healthz`/`tools/list`/`runvm_status`）都通，才继续 drive。

## Drive

drive 走 HTTP MCP 的 JSON-RPC：`tools/call` 传工具名 + 参数，`resources/read` 读资源。单发一条：

```bash
skills/verify-runvm/runvm-mcp.sh rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runvm_status","arguments":{}}}'
```

- `runvm_status`：后端可用性、会话、限制、`reclaimed`、`persistence`，**不启动任何东西**——先确认实例「值得 drive」。
- `runvm_write`：`{"name":"runvm_write","arguments":{"target":"<名字>","content":"<文本>"}}`，写进 `runvm://user/<名字>`，返回 `uri/bytes/sha256/name`。
- `resources/read`：`{"method":"resources/read","params":{"uri":"runvm://user/<名字>"}}`，把刚写的内容读回来——这是「写进去了」的二次只读证明。
- `runvm_close_all`：`{"arguments":{"backend":"h5"}}` 或空参全关，批量释放配额。

每个功能的一步一步配方见 [`features/`](features/)，先读索引再按功能文件执行。

## Evidence

一次证明抓「动作 + 结果状态」，不是只抓最后一屏：

- **doctor 输出**：整段 `✓/✗` 抄录到 `artifacts/doctor.txt`。
- **healthz**：`artifacts/healthz.txt`，内容 `ok`。
- **tools/list**：`artifacts/tools.json`，断言 `tools` 数组 ≥24 个且含必需工具（`webbrain`、`h5_pdf`）——不写死总数，工具增删不失效。
- **写资源**：`runvm_write` 的响应（`uri/bytes/sha256`）落到 `artifacts/write.json`；随后 `resources/read` 读回同一内容，落到 `artifacts/read.json`，**两处 sha256 一致**才算「写 + 持久化」成立。
- **清理后证据仍在**：`runvm_close_all` + `runvm-mcp.sh stop` 之后，`artifacts/` 里这些文件必须还在——cleanup 吃掉证据即失败。

产物统一放 `artifacts/<feature>/`，每个产物带功能 ID 与所用入口。mocks 只用在生产边界本就隔离外部系统的位置；驱动真实 HTTP MCP，不调内部 setter。

## Cleanup

```bash
skills/verify-runvm/runvm-mcp.sh stop
```

只杀 harness 自己 `start` 的 PID（记在 `.runvm-mcp.state`），**绝不按进程名杀**。`stop` 删 `.runvm-mcp.state`，但 `start` 起的一次性 `DIR`（含 resources/data）留给调用方决定去留；证据在 `artifacts/` 之外，永远不随 cleanup 删除。若 drive 中途失败，先 `stop` 再重来，别留孤儿进程占端口。

## Helpers

- `runvm-mcp.sh`（本目录，可执行）：`start` / `rpc` / `resource` / `healthz` / `doctor` / `stop`。调用方式见上文；`start` 会打印 `PORT/PID/DIR` 并写 `.runvm-mcp.state`。
- `runvm doctor` / `runvm selftest` 是 runvm 自带的探测入口（`selftest` 开两色页面、截图、数颜色，白屏判失败）。
