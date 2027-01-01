---
name: create-verification-skill
description: >-
  为一个应用生成项目内验证技能（skills/verify-<app>/）：访谈仓库得出「可驱动入口 + 什么结果算证明」，
  产出 Launch/Doctor/Drive/Evidence/Cleanup/Helpers 六段技能体 + 四 H2 功能地图，并先自己 prove 一遍再交付。
  用于「给这个仓库做一个验证技能」「这个项目没有脚本化的方式证明 UI/CLI/服务行为」
  「make a control skill for this repo」「生成 verify-* 技能」「功能地图」等场景。
---

# 创建验证技能（Create a verification skill）

> 本技能改编自 pstack 的 `create-verification-skill`（MIT，Copyright 2026 Lauren Tan，见本目录 `LICENSE`）。
> 方法论与四 H2 结构保留；harness 配方与落库路径换成我们自己的技术栈与仓库约定。

每个严肃项目都需要一种**脚本化的方式驱动真实应用、证明行为**：启动它、像用户一样走一遍某个功能、留下证据。本技能把这件事落成一个项目内技能 `skills/verify-<app>/`，交付对象是**下一个冷启动、没见过这个应用的 agent**，不是给人看的手册。

## 1. 访谈仓库，而不是访谈用户

从代码库回答下面五问，只有实在观察不到的才问用户：

- **Surface（表面）**：用户真正碰的是什么？Web UI / CLI·TUI / 桌面应用 / API / 移动应用 / 库？一个仓库可以有好几个，选主要的那个，其余记下。
- **Run（启动）**：应用在本地怎么起？优先仓库自带的开发命令（package scripts、Makefile、README quickstart）。记端口、env、种子数据、鉴权。
- **Drive（驱动）**：agent 怎么程序化地跟它交互？先用现有 harness（Playwright/Cypress、expect 脚本、PTY 助手、可 curl 的端点、调试端口）。没有才选通用配方——按我们的栈：
  - Web/Electron：**runvm MCP**（`h5_open` + `webbrain` + `h5_*`）开真页面、读可访问性树、点击/输入/截图；
  - CLI/TUI：**PTY harness**（tmux 或 `script`），每次 drive 开独立 PTY 会话；
  - 服务/API：**纯 HTTP**（`curl`），stdio JSON-RPC 可用 `echo … | <bin>` 单发；
  - 读代码：**codegraph**（`codegraph_explore`）。
- **Observe（证据）**：能抓到什么？截图、终端转录、响应体、日志、退出码、DB 状态、文件落盘。
- **Isolate（隔离）**：两个实例能不能并排跑（端口、数据目录、profile）？不能就在技能里写死「拒绝双驱共享实例」，宁可失败也别污染用户会话。

checkout 按原样构建/启动不起来，先修好（或精确报出）再生成——对着一个坏基线写的技能教的是错的步骤。无关的缺失资产挡住启动（API 从不服务的静态目录、样例配置），技能可以造它，但必须标明是验证脚手架、cleanup 里删掉。

## 2. 生成技能

写 `skills/verify-<app>/SKILL.md`，YAML frontmatter 必须有 `name: verify-<app>` 和一段 `description`（点名应用、surface、什么时候用它）——没有 frontmatter 技能永远不注册。技能体六段，每一段都落地在访谈真查到的事实上，**不留占位符**：

- **Launch**：启动应用做验证的精确命令，以及怎么判断「就绪」（一条日志、一个提示符）。Launch 必须从空数据目录到达可用态，含迁移与种子数据；「就绪」= 可用，不是「进程在应答」——DB 健康检查可以先通过而 init 脚本还在跑。带上 teardown。短命 CLI/TUI 没有常驻服务可留：launch 指 build 二进制一次，之后每次 drive 开自己的隔离 PTY/tmux。
- **Doctor**：一条只读检查，回答「这个实例值不值得 drive」——进程在、版本/构建对、端口归我们、鉴权有效。agent 觉得哪里不对劲就先跑它。
- **Drive**：harness 配方，用本仓库真实的 selector/命令，不是示例。优先稳定句柄（ARIA label、data 属性、提示符字符串、路由路径），不用坐标和 Tab 序。
- **Evidence**：一次证明抓什么、放哪。证明标准：走真实用户路径，不调内部 setter 或测试专用端点；抓「动作 + 结果状态」，不是只抓最后一屏；验证副作用（写了文件、插了行、发了消息）与可见结果并重；mock 只用在生产边界本来就把外部系统隔离的地方。走 dry-run/test 模式时，靠观察（文件、网络、git ref）确认它到底跳过了什么，别信名字——有的 dry-run 仍会碰网络或开浏览器。
- **Cleanup**：怎么拆掉本轮起的实例。**永远不要按进程名杀**——只杀自己起的。cleanup 删实例和临时状态，**不删证据**：证明产物在 teardown 后仍存活，落在技能点名的位置。
- **Helpers**：技能附带的脚本必须可执行、且技能正文给出调用方式。要读者逆向的助手不是助手。

## 3. 播种功能地图

建 `skills/verify-<app>/features/README.md` 索引 + 每个可识别的用户功能一个文件（先做最重要的 3–5 个，来自路由/命令/菜单/文档）。形状见 [`references/feature-map-example/`](references/feature-map-example/)：README 索引 + 一功能一文件。每个文件从用户视角回答：这功能是什么、怎么到达、怎么用 harness 驱动、什么可观察的终态证明它成立。**四个固定 H2**：`Sub-features`、`How to get to it (user POV)`、`Driving it with <harness>`、`Gotchas`。种子数据缺某个旅程需要的前置条件，旅程要报失败、原因写进该功能的 `Gotchas`——**绝不为了让它通过而弱化旅程**。地图是仓库维护中的验证源；一份证明只 drive 一个方便入口，而地图还列着别的，那这份证明就是不完整的。

## 4. 交付前先 prove 一遍生成的技能

把它的指令端到端跑一次：launch → doctor → drive **一个**映射过的功能（一个就够，地图存在是为了让后续 run 覆盖其余）→ 抓证据 → cleanup。cleanup 后确认证据仍存在于点名位置——把证据吃掉的 cleanup 在这一步判失败。失败的每次迭代后也要跑 cleanup，别让坏尝试留下进程和端口。**从没被执行过的生成技能是草稿，不是交付物**。若用替身验证了真实目标（用容器代替新 VM、本地栈代替远端），把替身多做而目标不会做的每一步列出来——这些步骤在真实目标上跑过之前都是未验证的。

## 5. 指向维护循环

告诉用户应用一变地图就跟着修，这是持续验证的生命线。pstack 里有配套的 `maintain-verification-skill`（本仓库尚未内化，可作为后续卡）；本技能只负责第一次生成，维护循环的职责是：给变了的功能补 drive、给新功能播种文件、按变更改 `Gotchas`。只有用户问了才建议频率。
