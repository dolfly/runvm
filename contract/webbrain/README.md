# webbrain 契约门：坏样本 + 黄金快照 + profile 等价门

本目录是 runvm「webbrain 契约」的真源（DO-494 建立，DO-745 补全三件事）。契约是「一道两个运行时能算出同一答案的题」：同一条声明式 fixture，由 JS 引擎（`assets/h5/webbrain/actionability.js`，Node 里跑）和 Go 孪生实现（本目录 `actionability.go`，`go test` 里跑）各自求值，两边必须产出同一份黄金快照。

- `fixtures.json` — 正例 + 负例（含 `skip_reason`），两侧共同的输入。
- `corrupted/` — 故意损坏的样本，每个都必须让契约门 FAIL（DO-745 验收第 1 条）。
- `golden/golden.json` — 黄金结果快照，两侧共同的答案（DO-745 验收第 2 条）。
- `profiles/` — 各实现的 conformance profile（DO-745 验收第 3 条的输入）。
- `actionability.go` / `actionability_test.go` / `fixtures.go` — Go 孪生实现及其验证。

## 一、坏样本（corrupted/）

每个坏样本是「结构上该被拒」的输入，喂给契约门必须 FAIL；如果 PASS，说明门是漏的。三类：

| 样本 | 破坏点 | 门的拒绝方式 |
| --- | --- | --- |
| `ref-nonexistent-element.json` | fixture 的 `ref` 指向 `elements` 里不存在的元素 | 结构拒绝：ref 解析失败 |
| `action-element-type-mismatch.json` | 动作与元素类型不匹配（`check` 打 `div`） | 结构拒绝：action/type 校验失败 |
| `occluded-click-target.json` | 被遮挡的点击目标却声明「可点」 | 引擎不匹配：引擎答 `occluded`，expect 却要 `actionable` |

坏样本用 `ref` + `elements` 形态（每个元素带 `tag` + 状态字段），比 `fixtures.json` 的单 `dom` 形态多一层引用，专门打门的结构校验。校验规则（Node 与 Go 各实现一份，必须一致）：

- `ref` 必须在 `elements` 中解析到元素，否则拒绝。
- `check` 只允许 `checkbox` / `radio`；`type` 只允许 `input` / `textarea`；`click` / `scroll` 不限。
- 解析后走同一套 `actionability(state)` 规则，引擎结果与 `expect` 不一致即 FAIL。

验证：`node scripts/contract_corrupted.js`（Node 侧）与 `go test ./contract/webbrain/ -run TestCorruptedRejected`（Go 侧）。

## 二、黄金快照（golden/）

`golden/golden.json` 把一次正确执行的结果固化成可 diff 的快照：

- `results` — 每个 fixture 的引擎判定（`{kind, actionable, code}` 或 `{kind, match}`）。
- `skipped` — 显式 `skip_reason` 记录。**skip 不等于 pass**：跳过的 fixture 只进 `skipped`（带理由），绝不进 `results`，也绝不计入 `passed`。
- `summary` — `total/passed/skipped/failed` 计数。

CI 与本地跑 `node scripts/contract_actionability.js` 时，会拿本次执行结果与 `golden.json` 逐条 diff；不一致即红，并给出逐条差异。

### 显式更新流程（怎么改 / 谁审 / 变更记录写哪）

1. **怎么改**：确认差异是「有意」的（改了规则表、改了 fixture、引擎行为有意变化），运行
   `node scripts/contract_actionability.js --update-golden "<原因>"`。
   原因必须非空；没有 `--update-golden` 就只报 diff、拒绝重录（不能静默重录）。空原因也会被拒。
2. **变更记录写哪**：`--update-golden` 会把本次变更自动追加到 `golden/CHANGELOG.md`
   （时间戳 + 原因 + summary），并在 PR 描述里写清「为什么黄金快照变了」。
3. **谁审**：黄金快照变更必须随 PR 一起走评审（rd_test 的 TO 独立验证 + 人审），评审要看
   `CHANGELOG.md` 里的原因是否与代码/规则改动一致。没有原因的黄金快照变更视为未完成。
4. 更新后同时刷新两侧 profile：`node scripts/contract_actionability.js --emit-profile` 与
   `RUNVM_CONTRACT_EMIT_PROFILE=1 go test ./contract/webbrain/ -run TestEmitGoProfile`，
   否则等价门会报 profile 过期（partial）。

## 三、profile 等价门（profiles/）

「两个实现能不能互相声称等价」是可执行判定，不是文档约定。

一个 profile 是一份机器可读的 conformance 记录：

```json
{
  "profile": "node",
  "implementation": "…",
  "fixtures_sha256": "…",
  "corrupted_sha256": "…",
  "golden_sha256": "…",
  "run_at": "…",
  "duration_ms": 0
}
```

判定（`node scripts/contract_equivalence.js`）：

- 两个 profile 的 `fixtures_sha256`、`corrupted_sha256`、`golden_sha256` **三者全部一致**，
  且各自都还新鲜（与仓库当前文件一致）→ `equivalent`。
- 否则 → `partial`，并列出是哪个 profile 过期、哪个字段不一致。

runvm 的两个 profile：

- `profiles/node.json` — Node 侧（`contract_actionability.js --emit-profile`）。
- `profiles/go.json` — Go 孪生（`RUNVM_CONTRACT_EMIT_PROFILE=1 go test ./contract/webbrain/ -run TestEmitGoProfile`）。

`--self-check` 会故意篡改一个 profile 的 golden 摘要，证明判定能说「partial」。
