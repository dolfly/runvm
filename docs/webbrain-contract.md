---
title: webbrain 可操作性与 ref 契约
layout: page
---

# webbrain 可操作性与 ref 契约

`webbrain` 工具在派发一个面向 `ref_id` 的控制动作（`click`/`type`/`scroll`/`check`）之前，
先跑一次**可操作性判定**；判定不通过就返回带**错误码**的失败对象，而不是硬点。这份判定规则 +
`ref` 失效窗口 + 契约 fixture 门，统称「webbrain 契约」。它是 DO-363 ref 契约的升级：
DO-363 只承诺「导航/重新注入后失效」，本卡在此基础上加了一条**ref frame epoch**——每次
snapshot 递增一个 epoch，旧 epoch 的 ref 一律拒。

规则引擎是 runvm 自己的 MIT 代码（`assets/h5/webbrain/actionability.js`），写在「纯状态对象」
之上（不是活 DOM），所以同一份函数在两处运行：页面里由 `check_actionability` 动作适配真实
Element；CI 里由 `scripts/contract_actionability.js` 直接喂 `contract/webbrain/fixtures.json` 里的
状态对象——不需要浏览器、不需要 DOM 库、不需要 npm 依赖。

## 规则表

每条规则都有判定条件、后果、错误码，以及一条对应的 fixture（fixture 是规则表与实现两侧的共同真源）。

| # | 规则 | 判定条件 | 后果 | 错误码 | fixture |
|---|---|---|---|---|---|
| R1 | 遮挡 | 元素中心点被别的元素盖住（弹层/浮层/固定底栏/软键盘占位区） | 不点，报错；先关掉遮挡物再重读重试 | `occluded` | `occluded-by-overlay`、`occluded-by-fixed-bottom-bar` |
| R2 | 视口外 | 元素矩形与视口不相交 | 先 `scrollIntoView` 再复测；滚不动才失败 | `out_of_viewport` | `out-of-viewport-scroll-first`、`out-of-viewport-unscrollable` |
| R3 | 不可渲染 | 已脱离文档（所有动作）；尺寸为 0 / `display:none` / `visibility:hidden` / `visibility:collapse` / `opacity:0`（仅 `click`，隐藏原生输入框/隐藏勾选框仍是合法的 `type`/`check` 目标） | 不点，报错 | `not_actionable` | `display-none`、`visibility-hidden`、`zero-size`、`opacity-zero`、`type-hidden-input-ok` |
| R4 | 文本归一化 | 文本匹配前做全半角折叠（NFKC + U+FF01–FF5E）+ 空白折叠（含全角空格 U+3000），再比较 | 归一化后匹配才命中；这是前置处理不是错误 | —（匹配失败报 `not_found`） | `click-by-text-normalized-match`、`click-by-text-mismatch`、`text-normalize-*` |
| R5 | ref frame epoch | ref 铸造时的 epoch ≠ 当前 snapshot 的 epoch | 一律拒，重读树拿新 ref | `stale_epoch` | `stale-epoch` |

规则判定顺序即表序（R5 → R3 → R4 → R1 → R2），第一条命中的失败规则生效。R1/R2/R3 的渲染检查
（尺寸/display/visibility/opacity）只作用于 `click`（唯一的指针动作）；脱离文档的判定对一切动作生效——
`type` 允许对屏外或隐藏原生输入框输入，`check` 允许程序化勾选隐藏勾选框，`scroll` 本身就是把屏外元素
拉进来的手段。R5（epoch）对一切面向 `ref_id` 的动作生效。

## ref frame epoch

- 页面维护一个单调递增整数 `window.__wbAxEpoch`，每次 `get_accessibility_tree`（即 `tree`/`snapshot`
  里的那次树读取）递增一次。
- 该次读取铸造出来的 ref 都盖上当时的 epoch；`__wb_ax_ref` 在快照之外铸的 ref 归当前帧。
- 控制动作派发前，`check_actionability` 先比 epoch：ref 的 epoch ≠ 当前 epoch → `stale_epoch`，
  即便元素仍连着文档也拒。
- 导航/重新注入仍走 DO-363 的 scope 重置（`__wbAxRefScope` 换新 + `__wbElementMap` 清空），epoch 计数
  随重新注入归零。

这比 DO-363 更严：DO-363 只说「最近一次读取的快照下有效」，实现上 ref 靠 WeakRef 在多次读取间
保持稳定；epoch 把「只在最近一次读取下有效」变成真的执行约束。

## 契约 fixture 与门

fixture 是声明式 JSON（`contract/webbrain/fixtures.json`），每条形如「输入 DOM 状态 + 动作 → 期望判定」：

- `kind: "actionability"`：`action` + `dom`（元素的计算状态：rect/display/visibility/opacity/是否在视口/
  是否被遮挡/epoch）→ `expect: {actionable, code}`。
- `kind: "text_match"`：`haystack` + `needle` + `match_mode` → `expect: {match}`。

CI 的契约测试 job 跑 `node scripts/contract_actionability.js`：fixture 全过才算过。跳过必须显式写
`skip_reason`（空字符串即硬错误，不允许无声跳过）。runner 末尾还做一次自检——把一条「可点」fixture
的输入改成被遮挡，断言门确实会拦住——证明门不是空转。

## 刻意不做

DO-488 抄件里那套「每日对真实 Maestro 跑差分」**不移植**：runvm 没有第二套 driver 可比，没有可比的
「另一侧」实现，硬做差分门就是假装有真源。fixture 就是唯一的真源，`skip_reason` 就是 runvm 版的
`asymmetry` 声明。这个「不可移植」不是 TODO 里的「以后再补」，本卡做完就是终点。
