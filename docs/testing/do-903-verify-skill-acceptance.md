# DO-903 验收测试文档：create-verification-skill 内化 + verify-runvm demo

TO 独立验收（与开发方证据交叉验证，非复述）。测试代码：`tests/acceptance/do-903-verify-skill.sh`（本仓库，可重跑）。

## 结论

**通过。** PR #75（`DO-903-GO-verify-skill` → `main`）满足全部 5 条验收标准；TO 独立重跑 prove 全绿（27 PASS / 0 FAIL / 0 SKIP），已按 merge commit 合入 `main`（合并提交 `3987710`，双父），合并后 docker 构建产出 `ghcr.io/dolfly/runvm:sha-3987710`。

## 验收标准 ↔ 测试用例对照

| # | 验收标准（需求分析落稿） | 用例 | 结果 |
|---|---|---|---|
| 1 | 内化技能 = 可 import 的技能包：SKILL.md（name/description frontmatter）+ 四 H2 功能地图模板 + MIT 署名 | A1.1–A1.6 | 全 PASS |
| 2 | demo = runvm 功能地图，每格四 H2 齐全（含 Gotchas），无占位符残留 | A2.1–A2.2 | 全 PASS（5 个功能文件 × 恰 4 个 H2；全库 grep 无 TODO/FIXME/占位） |
| 3 | prove = launch/doctor/drive/evidence/cleanup 走通，cleanup 后 evidence 仍在，证据落卡 | A3.1–A3.15 | 全 PASS（含 h5 全链路 + 写读 sha256 互证 + cleanup 后 6 类证据存活）；merged main 上 tools/list=31（见「发现的问题」1） |
| 4 | 未覆盖入口 ≥1，附「为何此前没写」依据 | A4.1–A4.3 + 源码复核 | PASS（`runvm selftest` 在 build-plain 上退出码 1、终止于 iOS 探针、h5 两色截图路径不可达——实测与源码双重确认） |
| 5 | 许可：无 verification-skill-example 复制内容，MIT 署名保留 | A1.4 + 人工审读 | PASS（内容全部 runvm 自有；`skills/create-verification-skill/LICENSE` 为 MIT，Copyright 2026 Lauren Tan） |

## 测试设计（独立于开发方的交叉验证点）

1. **不采信开发证据，全部重跑**：TO 脚本从 `make build-plain` 开始独立执行 launch → doctor → drive → evidence → cleanup，产物落独立目录（默认 `mktemp -d`），与 GO 的 `/tmp/runvm-prove` 互不相同。
2. **协议层自行解析**：`tools/call` 响应的载荷是 `result.content[0].text` 里的 JSON 字符串、`resources/read` 走 `result.contents[0].text`、`h5_screenshot` 的图像在 `content[]` 的 `type=image` 项——TO 按 wire format 自行解析断言，不抄开发方解析路径。
3. **sha256 独立计算**：写读回环的 sha256 由 TO 侧对原文独立计算后比对，不用响应里的任何字段互证。
4. **未覆盖入口做实测而非只看文档**：`bin/runvm selftest` 在 build-plain 二进制上实跑，断言退出码恰为 1、输出含 `✗ ios`、且**不含** h5 成功标志（`distinct colours`），证明 h5 截图路径不可达；并复核源码确认根因——`selftestios.go` 注释承诺 `2=skipped (no CPU engine)`，但全部失败路径只 `return 1`，`selftest.go` 仅在 `0/2` 时继续，意图与实现不一致（`cmd/runvm/selftestios.go:14-17` vs `cmd/runvm/selftest.go:42-47`）。
5. **cleanup 双向断言**：既断言 evidence 存活（cleanup 不吃证据），也断言不遗留进程（TO 开发脚本期间曾两次因中途失败留下孤儿 `runvm http`，最终脚本加 EXIT trap 兜底；技能文档「失败迭代后也要 cleanup」的警告属实必要）。

## 重跑方法

```bash
tests/acceptance/do-903-verify-skill.sh [artifacts-dir]
# 退出码 0 = 全过；h5 用例在本机无可用 webview 时按技能自身前置规则 SKIP 而非 FAIL
```

依赖：go、curl、python3、sha256sum；h5 用例另需 WebKitGTK + Xvfb（同 `runvm doctor` 的 webview 探测）。

## 实测证据（2027-01-01，本机 linux/amd64，go1.27.3）

- 静态：`skills/create-verification-skill/SKILL.md` 与 `skills/verify-runvm/SKILL.md` frontmatter 齐全；模板 `example-feature.md` 与 5 个功能文件（h5-web / http-console / native-libs / resources / session-status）均恰 4 个固定 H2；`skills/` 全目录无占位符残留。
- 动态（最终全绿轮 run8，基于 merged main）：`tools/list`=31（24 + 7 个 `pi_*`，DO-904/#73 在 GO 分支后合入；技能文档写死 24，见问题 1），含 `webbrain`、`h5_pdf`；`runvm_write`→`resources/read` 回环内容一致且 sha256 匹配；h5：`h5_open`(data: URL)→`h5_eval`→`h5_wait_for`(matched)→`h5_console`→`h5_screenshot`(19380 B PNG，1280×800)→`h5_close` 全通；`runvm_close_all` + harness stop 后 6 类证据文件全部存活、无孤儿进程。
- selftest：build-plain 下退出码 1，输出止于 `✗ ios`，无 h5 成功行。
- 仓库卫生（PR 分支）：`go vet ./...`、`gofmt -l`、`go test ./...` 干净（本 PR 不含 Go 改动，属回归确认）；`sh -n` harness 通过。
- CI：PR #75 七项 checks 全 success（build / contract / e2e / console-e2e / web / platforms macos+windows），mergeable=MERGEABLE。
- 过程观察：prove 证据产自功能分支，merged main 可能与分支不同（本卡即差 7 个 `pi_*` 工具）——TO 在 merged baseline 上重跑验收才暴露了问题 1，这条差异本身印证了「交付后还要在合并基线上复证」的必要性。
- 合并与产物：merge commit `3987710`（双父：`4184f73` + `df2bf2f`）已进 `origin/main`；docker.yml 在 main push 上 success（run `53147410450`），ghcr 产物 tag `sha-3987710` 已确认存在。

## 发现的问题（均不阻断本卡）

| 级别 | 问题 | 说明 |
|---|---|---|
| 一般 | ~~verify-runvm 文档写死「24 个工具」，merged main 实为 31~~（已修复） | GO 在功能分支 prove 时确为 24；DO-904 #73 合入后 main 变 31。GO 已在 PR #78 把 4 处硬计数统一改为「≥24 且含必需工具（webbrain/h5_pdf）」的不失效断言，TO 复测通过（见下「复测（第二轮）」）。 |
| 一般 | `selftestIOS` 无 `return 2` 路径，「skip」语义缺失 | 即验收 4 的未覆盖入口本体：`cmd/runvm/selftestios.go` 注释承诺 2=skip，实现全 1；build-plain 机器上 selftest 恒提前失败，h5 截图自检永远不执行。属**产品代码**既有缺陷，非本 PR 引入、不在本卡范围，建议另开卡修（让 `ios_open` 的「no CPU backend」失败映射为 2）。 |
| 建议 | `runvm doctor` webview 探测冷启动 flake | 实测模式：冷 WebKitGTK 首探超 20s 判 ✗（本机首探与脚本内 harness 服务器在场时的冷探均超时）；热路径 0.4–7s 稳过（GO 证据 7.0s、本机热探 0.42s）。verify-runvm 的 h5 前置规则（✗ 则跳过）已正确兜住，但 doctor 的 20s 超时对冷启动偏紧，且冷热判读没有重试，建议后续加一次 retry 或拉长冷探超时。 |
| 建议 | 首次 doctor webview 探测超时后残留 Xvfb/WebKit 进程 | 实测第一次超时后 `Xvfb`、`WebKitNetworkProcess`、`WebKitWebProcess` 仍存活（被后续运行复用，未无限增长）。建议级观察，供 native/h5 会话清理演进参考。 |
| 建议 | GO 证据截图 640×400 vs TO 1280×800 | 仅 `h5_open` 尺寸参数不同，非不一致；功能地图未写死尺寸，无需处理。 |

## 复测（第二轮，KO 退回 → GO PR #78 修复后）

- 修复内容核对：PR #78 纯文档（2 文件 ±4 行），恰改 KO 点名的 4 处（`SKILL.md:11,56`、`features/http-console.md:27,32`），断言统一为「≥24 且含必需工具（`webbrain`/`h5_pdf`）」——与 TO 验收脚本的口径一致；无产品代码改动。
- CI：PR #78 七项 checks 全 success，mergeable=MERGEABLE。
- 独立重跑：验收脚本对 PR #78 head（worktree 隔离）全绿 27/27（含 h5 全链路、31 工具实测、cleanup 证据存活），`grep` 确认 `skills/` 无残留硬计数「24」。
- 合并与产物：merge commit `bc9c3bc` → `main`（双父 `3987710` + `61e9d55`），docker run 见卡片评论，产物 `ghcr.io/dolfly/runvm:sha-bc9c3bc` 已确认存在。

## 复测（第三轮，PO 退回 → GO PR #80 修复后）

- 修复内容核对：PR #80 纯文档（`features/resources.md` 一文件 ±4 行），恰改 PO 点名的两处（write 返回 `runvm://files/<路径>` 而非 `runvm://user/`；`resources/read` 响应无 `sha256`、需本地重算）+ 两行同口径表述（Sub-features `read-back`、Drive「证明」行）。
- PO 两点主张 TO 独立复核确认：`runvm_write` 返回 `runvm://files/verify/spot.txt`；`resources/read` 返回字段仅 `['mimeType','text','uri']` 无 `sha256`（与 TO 第一轮自身证据一致——A3.6 本就按本地重算断言，所以未踩该文档错误）。
- CI：PR #80 七项 checks 全 success，mergeable=MERGEABLE。
- 独立重跑：验收脚本对 PR #80 head（worktree 隔离）全绿 27/27（含 h5 全链路）。
- 合并与产物：merge commit `0113a1a` → `main`（双父 `09c1388` + `820f94e`），docker run `53157203907` success，产物 `ghcr.io/dolfly/runvm:sha-0113a1a` 已确认存在。
- 注意：技能库已入库的 `verify-runvm`（id `cdd2a782`）所持 `resources.md` 是 bc9c3bc 旧文案，合入后需 KO 同步（upsert 或重新导入）——PO 收口条件。

## 回归风险

低。本交付只新增 `skills/` 下文档与脚本（594 行纯新增、0 删除），不触产品代码；CI 既有门禁（build/contract/e2e/web/platforms）全绿。TO 测试脚本同为纯新增，默认不进 CI（本地/PO 重跑用），不改变任何构建产物。
