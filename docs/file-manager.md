---
title: runvm 文件管理器增强设计说明
layout: page
---

# runvm 文件管理器增强设计说明

> 本文件是 DO-715「runvm 控制台调整」子卡 DO-718 的系统设计文档：说明文件管理器新增能力（新建文件夹、搜索、列表/图标视图、压缩包预览与解压）与一个 JSON 折叠 bug 修复的方案与取舍。

## 1. 目标与范围

在 DO-716 收口的四类命名空间（`user/`、`resources/`、`agent/`、`system/`）之上，把「文件」页从「只读浏览 + 上传/编辑」增强为类桌面文件管理器：

- 可创建**多级文件夹**（`a/b/c`），空目录也要在树/列表可见。
- 文件管理器内**搜索**，按名称过滤。
- **列表 / 图标**两种视图，视图状态存 URL query。
- **压缩包**（zip / tar.gz / gz）：列条目、读单条目、解压到当前目录，全程防路径穿越。
- 修复 JSON 三级折叠后点不开的 bug。

## 2. 目录建模：`List` 返回目录（而非写占位文件）

问题：`Store.List()` 原来只列 regular file，`Mkdir` 建出的空目录（或只有更深子目录的目录）在文件管理器里不可见。

可选方案：

| 方案 | 代价 |
| --- | --- |
| A. `List` 返回目录条目 | 需要给 `Meta` 加 `dir` 字段，并在 MCP 资源列表器里过滤目录 |
| B. 建目录时写占位文件（如 `.keep`） | 污染用户目录、需处理占位文件的上传/下载语义 |

选 **A**：目录是文件系统的一等公民，不该靠占位文件伪造。实现：

- `resources.Meta` 增加 `Dir bool`（`json:"dir,omitempty"`），目录条目无 size/sha256/mime。
- `Store.List()` 的 `WalkDir` 不再跳过目录，而是产出 `Dir=true` 的条目。
- `internal/tools/tools.go` 的两个资源列表器（user 文件、artifact）跳过 `m.Dir` 条目——**目录是文件浏览器的概念，不是可 `resources/read` 的 MCP 资源**。
- 控制台 `handleResourcesList` 从 `Store.List()` 单独收集目录，作为 browse-only 条目追加到 `/api/resources` 输出（`uri`、`name`、`dir:true`、`writable:true`），前端据此在树/列表渲染空目录。

## 3. Mkdir

`Store.Mkdir(name)` 与 `Upload`/`Write` 共用 `cleanRel` + `inside` 校验：拒绝绝对路径、`..`、符号链接；已存在同路径目录是幂等成功，同路径文件则报错。前端「新建文件夹」按钮弹输入框，支持 `a/b/c` 多级，落到 `user/`（可写）当前目录。

## 4. 压缩包（archive）

新增 `internal/resources/archive.go`，全部作为 `Store` 方法，复用 `cleanRel`/`inside`/`prepareWrite` 的既有安全约束。

- **格式判定按魔数，不按扩展名**：`PK\x03\x04`（及空/跨卷 `PK\x05\x06`、`PK\x07\x08`）→ zip；`0x1f 0x8b` → gzip。gzip 再用扩展名 `.tar.gz`/`.tgz` 区分 tar.gz 与裸 gz。
- **三条 API**：`ArchiveList`（列条目）、`ArchiveRead`（读单条目，解压后内容）、`ArchiveExtract`（解压到当前目录，返回文件数）。
- **防 zip-slip**：每个成员路径经 `archiveRel` 校验——归一化 `\`→`/`、拒绝 NUL、拒绝绝对路径与 `..`。tar 里的 symlink/hardlink/fifo/设备成员一律跳过（它们可能逃逸 root，且 upload/write 从不创建）。
- **防自覆盖**：裸 gz 的输出名按大小写不敏感去 `.gz` 后缀；若解压目标与源压缩包同名则拒绝（如 gzip 字节却命名 `.zip`/`.GZ` 的情况）。
- **解压原子性**：`extractFile` 走 `Upload` 同款「临时文件 + rename」路径，失败或超限不留半截文件。注意解压整体**非事务**：混合压缩包（好成员 + 恶意成员）在恶意成员处中止时，此前已解压的文件会保留（语义为 best-effort，遇恶意成员即停）。
- **防解压炸弹**：单条目读取与解压按 `Store.maxSize` 封顶，超限报 `ErrTooLarge`。

控制台暴露 `GET /api/archive/list`、`GET /api/archive/read`、`POST /api/archive/extract`（均为 user store）。前端选中压缩包时视图区切两列：左列条目概要（名/大小/类型），右列选中条目内容；`user/` 内提供「解压到当前目录」按钮。

## 5. 前端

- **视图切换**：`view` 存 URL query（`?view=list|icons`），切换走 `go()` 重渲染，刷新/深链可保持；图标视图为自适网格。
- **搜索**：工具条内搜索框按名称（大小写不敏感子串）过滤当前目录的直接子项，瞬时过滤、不进 URL。
- **JSON bug 根因与修复**：`ui.ts` 的 `jsonTree` 原来对折叠节点点击后 `nodeBlock(key, value, depth, 0)` 重渲染，而 `defaultDepth=0` 使「深度 >= 0」恒成立，节点被再次折叠——即「折叠了点不开」。修复为**每个容器是纯 toggle**：`defaultDepth` 只决定初始开/关，点击统一切换 `open` 并显隐子节点与「… N 项」摘要，任意层级可折叠、可再展开。
