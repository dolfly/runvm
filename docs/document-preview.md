---
title: runvm 文档预览与轻量编辑设计说明
layout: page
---

# runvm 文档预览与轻量编辑设计说明

> 本文件是 DO-715「runvm 控制台调整」子卡 DO-726 的系统设计文档：说明 word/excel/ppt/pdf 四类文档在线预览、docx/xlsx 轻量编辑（方案 C）的技术选型、格式边界、大小限制与安全设计。

## 1. 目标与范围

在文件管理器的预览列中支持四类办公文档：

- **预览**：docx/xlsx/pptx 转 HTML 渲染，pdf 内嵌浏览器 viewer。四类全部可预览。
- **编辑（方案 C）**：仅 docx（文本/段落轻量编辑）与 xlsx（单元格编辑）可编辑并写回；pptx/pdf 只读（无编辑入口，有下载）。

## 2. 技术选型

### 2.1 为什么不用外部转换库

候选方案对比：

| 方案 | 代价 | 结论 |
| --- | --- | --- |
| OnlyOffice / Collabora（完整 Office 编辑） | 部署重（独立服务、存储编排、版本绑定），是方案 A 而非 C | 不采用 |
| gooxml / unioffice 等 OOXML 库 | 重依赖；unioffice 已商业化、许可证边界不清；项目「标准库优先」 | 不采用 |
| **标准库 `archive/zip` + `encoding/xml` 自解析** | 需自己写解析与写回，但格式是公开的 OOXML ZIP+XML | **采用** |

docx/xlsx/pptx 都是 **ZIP 容器 + XML 部件**（OOXML）。预览与「轻量编辑」只需读取/改写个别 XML 部件（`word/document.xml`、`xl/worksheets/sheetN.xml`、`ppt/slides/slideN.xml`），无需理解整套格式，标准库即可完成，且无新增依赖。pdf 不是 ZIP，但**不需要服务端解析**：浏览器自带 PDF viewer，前端把原始字节以 blob URL 塞进 `<iframe>` 即可（符合「pdf 内嵌 viewer」）。

### 2.2 模块划分

新增 `internal/document` 包（纯函数，不碰文件系统，字节进字节出）：

- `document.go`：kind 判定、大小/部件/单元格上限、ZIP 部件读写与重打包。
- `docx.go`：docx 预览 + 段落提取 + 段落写回。
- `xlsx.go`：xlsx 预览 + 网格提取 + 网格写回。
- `pptx.go`：pptx 预览（只读）。

控制台新增三个 HTTP 端点（复用 `resources.Store.Read/Write`，沿用其 `cleanRel` 路径校验）：

- `GET /api/document/preview?name=` → `{ kind, html }`（docx/xlsx/pptx）。
- `GET /api/document/read?name=` → `{ kind, paragraphs[] }` 或 `{ kind, grid[][] }`（仅 docx/xlsx）。
- `PUT /api/document/save` → `{ name, paragraphs[] | grid[][] }`，kind 由文件名推导、不信任客户端。

## 3. 格式边界（写回保真度）

「轻量编辑」的边界必须在文档里讲清楚——它**保留文本内容与段落/单元格结构，但不承诺逐字节保真**：

| 维度 | docx | xlsx | pptx / pdf |
| --- | --- | --- | --- |
| 可编辑 | 是 | 是 | 否（只读，可下载） |
| 编辑粒度 | 每个 `w:p` 一段文本（一行一段） | 第一个工作表的单元格 | — |
| 保留 | `w:pPr`（段落属性）、表格/超链接/页眉等**非 run 块**逐字保留 | 未改单元格的原始类型（数字/布尔/错误）与公式 | — |
| 丢失/简化 | run 级格式（加粗/斜体/颜色/字体）合并为单 run；段内换行 `w:br` 折叠为空格 | 公式单元格改值后公式转静态值；列宽/合并单元格/图表等高级特性不重建 | — |

### 3.1 docx 编辑模型

- **提取**：按文档顺序遍历 `word/document.xml`，每个 `w:p`（任意深度，含表格内）产出**一行**文本；`w:tab` → `\t`，`w:br` → 空格（「一段 = 一行」的编辑模型下换行无法无歧义表达）。
- **写回**：token 流重写——每个 `w:p` 的 run 子树折叠为**单个 run**（按 `\t` 拆 `w:t`/`w:tab`），`w:pPr` 与所有非 run 块原样复制。段落数变化即报错。
- **顺序一致性**：提取与写回走同一条「文档顺序遍历」，第 N 个 `w:p` 对应第 N 段文本，不因嵌套错位。

### 3.2 xlsx 编辑模型

- 只编辑**第一个工作表**（`xl/worksheets/sheet1.xml`，缺失时取编号最小者）。
- 解析 `sharedStrings.xml` + `sheetData`：`t="s"` 查共享字符串、`inlineStr` 取内联文本、`n/b/str/e` 取缓存值。
- **写回**：重建 `sheetData`，重读原文件比对——**未改动单元格保留原类型与公式**（`<f>` 保留，含缓存值为空的公式单元格），改动/新增单元格按值重推导（数字仍为数字，其余写 `inlineStr`）。`sharedStrings.xml` 保持不动（内联字符串不依赖它，其它工作表不受影响）。
- **展示**：公式单元格缓存值为空时（openpyxl/pandas 不写缓存），预览以 `=公式` 展示；编辑网格中该单元格值为空串（保证原样保存可往返）。

## 4. 大小限制与安全

| 威胁 | 防线 |
| --- | --- |
| 解压炸弹（10 MiB docx 可解出数百 MiB XML） | 压缩包 ≤ `MaxDocSize`（10 MiB），单个 XML 部件解压后 ≤ `MaxPartSize`（32 MiB），读取用 `LimitReader` 封顶 |
| 大文档拖垮服务（验收：≥10 MiB 不拖垮） | 超限直接 `413`，不进入解析；单元格 ≤ 5 万、段落 ≤ 2 万、幻灯片 ≤ 200 |
| 路径穿越 | 本包**不碰文件系统**；控制台走 `Store.Read/Write`，路径由 store 的 `cleanRel`/`inside` 校验（与 upload/archive 同一处） |
| 写回破坏其它部件 | `replaceZipPart` 只替换目标 XML 部件，其余部件（styles/rels/media/其它工作表）逐字节复制 |
| XSS（预览 HTML） | 所有文档文本经 `html.EscapeString` / `xml.EscapeText` 转义后才进入 HTML，`innerHTML` 注入的内容不含任何原始文本 |

## 5. 前端

`web/src/pages/files.ts` 的预览列新增四类 kind（`doc`/`sheet`/`slides`/`pdf`）：

- pdf：`api.read` 取 blob → `<iframe class="pdf-frame">` 内嵌浏览器 viewer，可下载。
- docx/xlsx/pptx：`api.documentPreview` 取服务端 HTML → `.doc-preview` 容器渲染（pptx 为逐页 `<section class="slide">`，xlsx 为 `<table class="doc-table">`）。
- 编辑入口只对可写（`user/`）的 docx/xlsx 出现：docx 为「一段一行」textarea，xlsx 为单元格 `<input>` 网格；保存走 `api.documentSave`。

## 6. 单元测试

- `internal/document/document_test.go`：kind 判定、docx 预览/段落提取/写回往返（含表格段落保留、`w:pPr` 保留、`\t` 往返）、段落数不匹配报错、xlsx 网格/预览/写回往返（数字/布尔/公式保留、字符串改内联）、pptx 多页预览、pdf 拒绝服务端转换、超大文档拒绝。
- `internal/console/console_test.go`：`/api/document/preview|read|save` 三端点端到端（预览→读→改→存→再读一致）、pptx/pdf/未知扩展名的只读/拒绝语义。
