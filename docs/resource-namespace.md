---
title: runvm:// 资源命名空间规约
layout: page
---

# runvm:// 资源命名空间规约

> 本文件是 DO-715「runvm 控制台调整」子卡 DO-716 的系统设计文档：定义 `runvm://` 资源命名空间的收口方案、文件前缀到真实路径的映射，以及业务产出（截图/PDF）的落盘与兼容方案。

## 1. 目标与背景

runvm 的资源 URI 此前是「按类型平铺」的：`runvm://status`、`runvm://tools`、`runvm://files/<path>`、`runvm://screenshot/<session>`、`runvm://pdf/<session>`。随着资源种类增加（monitor、sessions、profiles、flags、gpu），需要一个统一、可扩展的命名空间规约，参照 `chrome://` 的「第一段选命名空间、其后是命名空间内路径」的模型。

收口后的规则只有两类一级命名空间：

- **系统保留路径**：功能性、只读、返回实时 JSON/元数据。
- **files 文件前缀**：文件类型，映射到真实系统路径。

功能性入口（screenshot / pdf）作为「最新产出」快捷入口保留，指向 files/artifact 下的最新落盘文件。

## 2. 系统保留路径

| URI | 语义 | 数据来源 | 状态 |
| --- | --- | --- | --- |
| `runvm://status` | 后端、限额、活跃会话、版本 | `status()` | 已有 |
| `runvm://resources` | 资源目录总览（命名空间分组） | `namespace.Overview()` + 描述 | 新增 |
| `runvm://monitor` | 监控指标：活跃会话、累计会话、累计调用、回收数 | 实时会话数 + 预留计数器 | 新增（计数逻辑归子卡 2） |
| `runvm://sessions` | 会话列表 + 明细 | `status().sessions` + reclaimed | 新增 |
| `runvm://profiles` | 浏览器 profile 元数据（目录/大小/最近修改/活跃会话） | `<data_dir>/profiles/` | 新增，仅元数据不含 cookie/localStorage |
| `runvm://tools` | 工具目录 + input schema | 现有 | 已有 |
| `runvm://flags` | 运行配置（max_sessions / idle_timeout 等） | `Limits` | 新增（注册与规约归本卡，数据 + 动态修改归子卡 5） |
| `runvm://gpu` | 后端能力/资产状态（android/ios/h5） | `status()` 的 android/ios/h5 段 | 新增，轻量只读 |

系统保留路径的判定与顺序集中在 `internal/namespace` 包的 `Reserved` 表，新增/删除一个保留路径只需改这一处，`resources/list` 的 `namespaces` 分组与控制台左侧树会自动跟随。

## 3. files 文件前缀

`files` 是文件类型的统一前缀，映射到真实系统路径，分两个子命名空间：

| URI | 语义 | 落点 | 可写 |
| --- | --- | --- | --- |
| `runvm://files/user/<path>` | 用户上传/编辑的内容 | `RUNVM_RESOURCES_DIR`（现有 writable store） | 是 |
| `runvm://files/artifact/<source>/<path>` | 业务产出（截图/PDF/导出，按来源子路径） | `<data_dir>/artifacts/` | 否（只读） |

其中 `<source>` 是产出来源（`screenshot` / `pdf`），`<path>` 是来源目录下的相对路径。

## 4. 契约兼容（旧 `files/<path>` 等价于 `files/user/<path>`）

`runvm://files/<path>` 是历史契约：`runvm_upload` / `runvm_write` 仍返回这个短形式，README 也如此描述。为不破坏契约：

- `runvm_upload` / `runvm_write` 的返回值保持不变（仍为 `runvm://files/<path>`）。
- `resources/read` 在匹配前把 files 家族 URI 规范化：`files/<path>` → `files/user/<path>`（`mcp.readResource` 的 `canonicalReadURI`）。
- `resources/list` 只列规范化后的 `files/user/<path>`，避免同一文件出现两个条目。

因此旧客户端照旧可用：写入/读取 `files/<path>` 与 `files/user/<path>` 落到同一个文件。

## 5. 业务产出落盘（截图 / PDF）

截图与 PDF 此前只在内存里（`Session.LastScreenshot` / `LastPDF`），进程重启即丢。本期落地到磁盘：

- `h5_screenshot` 成功后，除写可选 `path` 外，追加落盘到 `files/artifact/screenshot/<session>/<unixnano>.png`。
- `h5_pdf` 成功后，追加落盘到 `files/artifact/pdf/<session>/<unixnano>.pdf`。
- 落盘是最佳努力（`Set.landArtifact`）：失败不影响工具返回值——功能性入口 `runvm://screenshot/<session>`、`runvm://pdf/<session>` 仍从内存读「最新」产出。

落盘目录是 `<data_dir>/artifacts/`（`RUNVM_DATA_DIR` 下）。当 persistence 不可用时（无数据目录），`Set.Artifacts` 为 nil，落盘跳过，功能性入口照常工作。

## 6. 控制台资源浏览

`/api/resources` 返回：

- `resources`：扁平目录，每项带 `namespace` 分组键（`status` / `files:user` / `files:artifact` / `screenshot` / `pdf` …）与 `writable` 标记；`files/user` 的 `name` 为 store 相对路径，`files/artifact` 的 `name` 为 artifact 相对路径。
- `namespaces`：系统保留路径的只读节点清单（URI + 描述），供左侧树渲染。

左侧树按「系统保留路径（只读）+ files 文件树」分组：系统路径点击后右侧展示 JSON/元数据（只读），files 树中 `user` 可写、`artifact` 只读。

## 7. 安全边界

- 系统保留路径全部只读：`resources/read` 只读，控制台对 `files:user` 之外的条目不渲染编辑入口。
- `profiles` 只暴露元数据（名称、目录、字节数、最近修改、活跃会话数），**不读取** cookie / localStorage 内容；目录大小统计跳过 symlink（不跟随、不外泄）。
- `files/artifact` 是服务端写、客户端只读：控制台与 MCP 客户端都没有写入口。
- 路径校验沿用 `resources.Store` 的 `cleanRel` / symlink 校验，artifact store 与 user store 复用同一套安全属性。
