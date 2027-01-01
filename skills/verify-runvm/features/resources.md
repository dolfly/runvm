# 可写资源空间

用户把本机文件或文本写进 runvm 的可写资源空间（`runvm://user/<路径>`），再按 URI 读回，得到字节数、sha256 与内容。

## Sub-features

- `upload` 把本机文件上传进 `runvm://files/`，返回 `uri/bytes/sha256/name`。
- `write` 把文本或 base64 二进制写/覆盖到一个可写资源，返回同上。
- `read-back` 经 `resources/read` 按 URI 读回，内容与写入一致（sha256 由本地重算比对）。
- `namespace` `runvm://user/<路径>` 与旧 `runvm://files/<路径>` 等价；截图/PDF 另有 `runvm://resources/screenshot|pdf/<session>`。
- `approval-gate` 写动作默认受审批门约束：无策略时返回 `approval_pending` + `approval_id`，重发带 `approval_id` 才执行。

## How to get to it (user POV)

- MCP `tools/call runvm_upload` / `runvm_write`，然后 `resources/read runvm://user/<路径>`。
- HTTP 控制台「资源管理-文件」页 `/resources/files`：拖拽上传、按格式打开/编辑/下载，同一套校验与上限。

## Driving it with runvm-mcp

Preconditions:

- `runvm-mcp.sh start --policy allow` 已起（`allow` 让写动作一轮放行；测审批门则用 `--policy ask`）。

- **写文本。** 跑 `runvm-mcp.sh rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runvm_write","arguments":{"target":"verify/hello.txt","content":"runvm-verify-<RUN_ID>"}}}'`。`result.isError` 为假，返回 `uri`（`runvm://files/verify/hello.txt`，与 `runvm://user/verify/hello.txt` 同一命名空间）、`bytes`、`sha256`、`name`。
- **读回。** 跑 `runvm-mcp.sh resource 'runvm://user/verify/hello.txt'`。`content[0].text` 等于写入内容；`resources/read` 响应不含 `sha256` 字段，用本地 `sha256sum` 重算与写响应对照。
- **覆盖。** 再 `runvm_write` 同 `target` 不同 `content`。返回新 `sha256`；`resources/read` 读回新内容——证明覆盖不是追加。
- **上传。** 造一个本地文件后 `tools/call runvm_upload`，参数 `{"path":"<本地绝对路径>"}`。返回 `bytes` 等于文件大小、`sha256` 与 `sha256sum` 一致。
- **审批门（ask 档）。** `--policy ask` 下 `runvm_write` 返回 `approval_pending` + `approval_id` 且**不落盘**；把同一调用加 `"approval_id":"<id>"` 重发，这次执行并返回 `uri/sha256`。
- **证明。** 把写/读回响应存 `artifacts/resources/write.json`、`read.json`、`overwrite.json`、`upload.json`；写响应的 `sha256` 与本地 `sha256sum` 一致；`overwrite` 返回新 `sha256`（与前一次不同）。

## Gotchas

- 返回的是 `uri/bytes/sha256/name`，不是一句 "ok"——只断言「无 isError」会漏掉「写错位置/内容为空」。
- 路径穿越（`..`、绝对路径、符号链接逃出资源根）→ `resource path escapes the resources root`；超限 → `resource exceeds the size limit`（默认 64MiB）。
- 写动作落在资源根内，目录 0700、文件 0600；`runvm://user/` 与旧 `runvm://files/` 是同一命名空间的两个名字，别当两个独立空间。
- 默认策略是 `ask`（不是 `allow`）：不配 `RUNVM_POLICY_DEFAULT`/策略文件时，第一条 `runvm_write` 会先拿 `approval_pending`。`--policy allow` 只是本地图一轮放行的验证配置，生产部署按 `docs/policy.md` 配。
