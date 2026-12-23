---
title: runvm:// 资源命名空间规约
layout: page
---

# runvm:// 资源命名空间规约

> 本文件是 DO-715「runvm 控制台调整」子卡 DO-716 的系统设计文档：定义 `runvm://` 资源命名空间的收口方案（四类顶层命名空间）、文件前缀到真实路径的映射，以及业务产出（截图/PDF）的落盘与兼容方案。

## 1. 目标与背景

runvm 的资源 URI 此前是「按类型平铺」的：`runvm://status`、`runvm://tools`、`runvm://files/<path>`、`runvm://screenshot/<session>`、`runvm://pdf/<session>`。随着资源种类增加，需要一个统一、可扩展的命名空间规约，参照 `chrome://` 的「第一段选命名空间、其后是命名空间内路径」的模型。

经 dolfly 确认，顶层收口为**四类**：

```text
runvm://
├── user/        用户文件（上传/编辑）          — 旧 runvm://files/<path> ≡ runvm://user/<path>
├── resources/   业务产出（可引用）            — screenshot/<session>、pdf/<session>
├── agent/       Agent 能力                    — tools/、prompts/
└── system/      系统内置（只读）              — status、monitor、sessions、profiles、flags、gpu
```

旧 URI（status / tools / files / screenshot / pdf）保留为别名，契约不破。

## 2. 四类命名空间

| 命名空间 | 语义 | 可写 | 内容 |
| --- | --- | --- | --- |
| `user/` | 用户文件（上传/编辑） | 是 | `runvm://user/<path>`，映射 `RUNVM_RESOURCES_DIR` |
| `resources/` | 业务产出（可引用） | 否（服务端写，客户端浏览） | `runvm://resources/screenshot/<session>`、`runvm://resources/pdf/<session>` |
| `agent/` | Agent 能力（只读） | 否 | `runvm://agent/tools`、`runvm://agent/prompts` |
| `system/` | 系统内置（只读） | 否 | `runvm://system/status`、`monitor`、`sessions`、`profiles`、`flags`、`gpu` |

系统/agent 子节点的判定与顺序集中在 `internal/namespace` 包（`SystemReserved`、`AgentReserved`、`ResourceSources`、`Overview()`），新增/删除一个只读子节点只需改这一处，`resources/list` 的 `namespaces` 分组与控制台左侧树自动跟随。

## 3. 别名与契约兼容

`internal/namespace.Resolve` 在解析时把旧 URI 规范化到四类布局：

| 旧 URI | 规范 URI |
| --- | --- |
| `runvm://files/<path>` | `runvm://user/<path>` |
| `runvm://status` | `runvm://system/status` |
| `runvm://tools` | `runvm://agent/tools` |
| `runvm://screenshot/<session>` | `runvm://resources/screenshot/<session>` |
| `runvm://pdf/<session>` | `runvm://resources/pdf/<session>` |

- `runvm_upload` / `runvm_write` 的返回值保持不变（仍为 `runvm://files/<path>`）。
- `resources/read` 在匹配前调用 `Resolve` 规范化 URI（`mcp.readResource` 的 `canonicalReadURI`），旧客户端照旧可读写同一份数据。
- `resources/list` 只列规范化后的 URI，避免同一资源出现两个条目。

`Resolve` 是幂等的：规范 URI 解析回自身。

## 4. 业务产出落盘（截图 / PDF）

截图与 PDF 此前只在内存里（`Session.LastScreenshot` / `LastPDF`），进程重启即丢。本期落地到磁盘：

- `h5_screenshot` 成功后，除写可选 `path` 外，追加落盘到 `<data_dir>/artifacts/screenshot/<session>/<unixnano>.png`，URI 为 `runvm://resources/screenshot/<session>/<file>`。
- `h5_pdf` 成功后，追加落盘到 `<data_dir>/artifacts/pdf/<session>/<unixnano>.pdf`，URI 为 `runvm://resources/pdf/<session>/<file>`。
- 落盘是最佳努力（`Set.landArtifact`）：失败不影响工具返回值——功能性入口 `runvm://resources/screenshot|pdf/<session>` 仍从内存读「最新」产出。

落盘目录是 `<data_dir>/artifacts/`（`RUNVM_DATA_DIR` 下）。当 persistence 不可用时（无数据目录），`Set.Artifacts` 为 nil，落盘跳过，功能性入口照常工作。

## 5. 控制台资源浏览

`/api/resources` 返回：

- `resources`：扁平目录，每项带 `namespace` 键（`user` / `resources` / `agent` / `system`）与 `writable` 标记；`user/` 的 `name` 为 store 相对路径，`resources/` 的 `name` 为 artifact 相对路径。
- `namespaces`：四类分组；`agent/`、`system/` 组带只读子节点（URI + 描述），`user/`、`resources/` 组为文件树（由 `resources` 扁平项构建）。

左侧树按四类组织：`user/` 可写文件树、`resources/` 业务产出文件树（只读浏览）、`agent/` 与 `system/` 只读子节点（点击右侧展示 JSON/元数据）。

## 6. 安全边界

- `agent/`、`system/` 全部只读；控制台对 `user/` 之外的条目不渲染编辑入口。
- `system/profiles` 只暴露元数据（名称、目录、字节数、最近修改、活跃会话数），**不读取** cookie / localStorage 内容；目录大小统计跳过 symlink（不跟随、不外泄）。字节数带短 TTL 缓存（默认 5s，因 SQLite/WAL 原地覆写不改目录 mtime），命中缓存时附 `size_stale: true` 陈旧标识，过期后重算。
- `resources/` 是服务端写、客户端只读：控制台与 MCP 客户端都没有写入口。
- 路径校验沿用 `resources.Store` 的 `cleanRel` / symlink 校验，artifact store 与 user store 复用同一套安全属性。
