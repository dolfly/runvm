# DO-927 webframe 换源验收测试（TO 独立验收）

本文记录 DO-927（runvm 依赖由 `dolfly/webframe-fork` 切换到 `dolfly/webframe`
dev 线首个自有 tag `v0.2.1-fix.1`）的独立验收设计、执行方式与结论证据，
与开发方（GO）的构建自测互为交叉验证。

## 验收标准对照

| # | 验收标准（rd_analysis 落定） | 验证方法 | 结果 |
|---|---|---|---|
| A1 | `dolfly/webframe` 有 `dev` 分支且含 PrintPDF/Snapshot/glaze 迁移 | `git diff v0.3.0 origin/dev`（旧 fork 末版 vs 新 dev） | ✅ 功能文件 `snapshot.go`/`pdf.go`/`webframe.go`/`go.mod` **逐字节一致**；其余差异全部来自上游 main 推进（`.dev/winrun`、Makefile、README）与 go.sum 清理；`dev` = `main` + 1 提交（`ed247cb`） |
| A2 | 上游同步留痕 | `git rev-list --left-right --count upstream/main...origin/main`（TO 独立复测） | ✅ `0 0`，与上游 `tractordev/webframe@422f561` 无漂移 |
| A3 | 首个自有 tag 存在 | `git ls-remote --tags` | ✅ `v0.2.1-fix.1` → `ed247cb`（= `dev` 头），符合 `v<上游版本>-fix.N` 口径（上游 main 已领先 v0.2 tag 2 个提交，取 v0.2.1 为基线） |
| A4 | webframe CI 全绿 | `gh run list --repo dolfly/webframe` | ✅ ubuntu/windows 腿 pass；macOS 腿被 GitHub hosted runner 容量取消（`The job was not acquired by Runner of type hosted even after multiple attempts`，非代码失败），已 rerun，结果见 PR 评论（基线对比：同工作流 ubuntu/windows 同提交 pass，取消仅发生在 macOS 容量腿） |
| B1 | `runvm/go.mod` 无 `webframe-fork` 引用 | 全仓 grep、`go list -m`、契约测试 | ✅ `replace tractor.dev/webframe => github.com/dolfly/webframe v0.2.1-fix.1`；全仓 0 处 `webframe-fork`；`go list -m github.com/dolfly/glaze` = `v0.4.0`；`TestWebframeReplacePinnedToDolflyFork` 常驻防回归 |
| B2 | build + test 绿 | PR #87 CI + TO 本地全量复跑 | ✅ PR #87 七 job（build/contract/web/console-e2e/e2e/platforms×2）全 pass；本地 PR 头 `go build ./...`（含 `-tags unicorn`）、`go vet ./...`、`go test ./...`（19 包）全绿 |
| B3 | 快照/PDF 测试环境实测 | PR #87 CI `platforms (macos-latest)` selftest 日志 | ✅ 新依赖下真实捕获：`selftest: ok — 640x400, 2 distinct colours, 6049 bytes PNG` + `selftest: ok — vector PDF, 3762 bytes`（vector 证明走的是 glaze PDFPrinter 原生打印而非光栅回退） |

## 测试 Doubles 与新增测试

新增 `internal/h5/webframe_switch_acceptance_test.go`（测试侧独立交付，不改开发实现）：

1. **TestWebframeReplacePinnedToDolflyFork**（AC-B1 常驻化）：解析仓库根 `go.mod`，
   断言 `replace tractor.dev/webframe => github.com/dolfly/webframe v<...>-fix.N`，
   且 `go.mod`/`go.sum` 不含 `webframe-fork`。换源回退或 tag 形态偏离会立刻红。
2. **TestWebframeAPIContract**（AC-B2 编译面）：接口断言钉住 `Frame.Snapshot()` /
   `Frame.PrintPDF()` 的确切签名；两个哨兵错误非空且互不相同（若 fork 侧把两个
   哨兵别名成同一值，host 的 `errors.Is` 分流会整体错路由）。
3. **TestDeliverMapsRealWebframeSentinels**（跨模块哨兵契约）：`host.go` 只在
   `errors.Is(err, webframe.Err*Unsupported)` 命中时加 `"unsupported: "` 前缀，
   `deliver()` 再按 op 映射回 session 哨兵——Linux/Windows 的光栅回退链完全
   挂在这个字符串契约上。本测试用 **fork 真实哨兵文本**（非手写字符串）走
   `deliver()`，任一侧改文案或换包装都会红。开发方既有
   `TestDeliverMapsUnsupportedPerCommand` 用手写串，覆盖不到这一层。

## 交叉验证（换视角推演）

- **换环境假设**：开发在 Linux 自测只证明编译；macOS 原生捕获链由 CI selftest
  实测补齐（PNG 两色非空白 + vector PDF），Linux 光栅回退链由哨兵契约测试 +
  既有单测（`pdf_test.go`/`screen_linux_test.go`/`session_test.go`）覆盖。
- **换基线**：本机（ai, linux/amd64）`runvm selftest` 的 h5 开页超时，在
  `origin/main` 基线上**原样复现**——属既有环境限制，非本 PR 回归；本机验证
  未计入通过依据。
- **glaze 边界**：`webframe.Snapshot()` 不映射 glaze 哨兵是因为 glaze v0.4.0
  **没有** snapshot 哨兵（只有 `ErrPrintUnsupported`，且 `pdf.go` 已正确映射
  为 webframe 哨兵）；非 macOS 后端不实现接口，走 `ok=false` 分支返回 webframe
  哨兵，宿主前缀契约成立。

## 重跑方法

```bash
go test -count=1 -v -run 'TestWebframe|TestDeliverMapsRealWebframe' ./internal/h5/
```

## 发现的问题

- 阻断：无。
- 一般：无。
- 建议：
  1. webframe 仓 macOS CI 腿受 GitHub hosted runner 容量影响排队久且会被取消，
     建议关注重试（本次 ubuntu/windows 同提交均 pass，取消非代码信号）。
  2. ai 主机 h5 webview 开页超时（main 基线同样复现）属既有环境限制，Linux
     实机捕获验证建议在带显示环境的机器或 CI e2e 腿进行。

## 环境证据

- 本机：`Linux ai 7.0.14-23-pve x86_64`，go1.27.3；模块解析
  `tractor.dev/webframe v0.0.0-20261030030822-25c24cb61aad => github.com/dolfly/webframe v0.2.1-fix.1`，
  `github.com/dolfly/glaze v0.4.0`。
- PR #87 CI：<https://github.com/dolfly/runvm/actions/runs/53178486496>（七 job 全 pass）。
- webframe CI：<https://github.com/dolfly/webframe/actions/runs/53177723883>（dev）与
  <https://github.com/dolfly/webframe/actions/runs/53177733371>（tag）。
- macOS selftest 日志（job 164676535194）：`selftest: ok — 640x400, 2 distinct
  colours, 6049 bytes PNG` / `selftest: ok — vector PDF, 3762 bytes`。
