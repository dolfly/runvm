# Live View：一次性 token URL + WebRTC 薄壳

> 状态：设计说明（随 DO-807 交付）。本文讲"为什么这么切"与关键取舍；文件清单与自测见 README 与 PR 描述。

## 1. 目标与范围

给 runvm 加一条薄壳：一条命令/一个接口产出形如 `http://<host>:<port>/v/<token>` 的链接，浏览器直开即可看到某台机器上正在运行的 h5 会话（WebView）实时画面，两端零安装。

范围收口（DO-807 需求分析结论）：**画面来源是 h5 会话的 WebView**，不是泛化的整机桌面采集。h5 会话本身已经覆盖两种运行形态：

- 有 `DISPLAY`：`visible` 窗口；
- 无 `DISPLAY`：`web-host` 私有 Xvfb（headless 输出）。

本薄壳**复用这两种形态**，不新造采集层、不自建 TURN/中继、不开公网端口（通路复用既有 Tailscale/WireGuard 出口）。

## 2. 架构总览

```
runvm http (console)
├── /v/<token>            viewer 页面（token 一次性消费 + 落 cookie）
├── /v/<token>/signal     offer/answer 信令（非 trickle，POST 交换 SDP）
├── /api/live/create      控制台登录态：为 h5 会话建一条流，返回 /v/<token>
├── /api/live/revoke      控制台登录态：撤销一条流
└── internal/stream       流引擎（纯 Go，CGO_ENABLED=0）
    ├── token   一次性 token + TTL + 撤销 + 审计
    ├── audit   审计日志（谁/何时/看哪台/结果）
    ├── negotiate  codec 协商：探测→缓存→回落
    ├── source  帧源（复用 h5 栅格化）
    ├── encoder 编码器接口 + VP8(libvpx) 实现
    ├── webrtc  Pion：SDP/signaling + SRTP + 负载
    └── hub     流注册表 + 生命周期
```

关键分工：**信令、SRTP、DTLS、ICE 全部交给 Pion**，本薄壳不自研加密层。DO-799 实锤过的 SRTP 认证标签坑（HMAC 上下文每包必须用真 key 重新 init）在 Pion 内部由 srtp 包处理，本实现不触碰，因此不存在复现该坑的代码路径。

## 3. 三条取法如何落地

源自 DO-799 对 TailRemote 的调研，**只取设计思路，不取任何代码/常量表/文案**（clean-room）：

| TailRemote 取法 | runvm 落地 |
|---|---|
| token URL，通路不自建 | `/v/<token>` + Pion WebRTC，ICE 走既有 tailnet 出口 |
| headless 按需建用完删 | 复用 h5 会话自带 Xvfb（见 §5），流结束只停读帧，Xvfb 生命周期仍归会话 |
| 前端单屏极简 | viewer 页单 `<video>` + 一行状态，控制台一个「Live」按钮 |

## 4. 编码器选型（本卡最关键决策）

**约束冲突**：验收要 `1280×720 ≥15fps` 软编 H264/VP8；仓库硬约束是 `CGO_ENABLED=0`（Makefile / Dockerfile / CI 全量），而成熟的 H264/VP8 **软件编码器**没有纯 Go 实现。

**决策**：

1. **VP8 作为落地编码器**，经 `ebitengine/purego` 在运行时 `dlopen` 系统 `libvpx.so`（BSD-3）。这与仓库既有模式一致——golem（libunicorn）、webframe（WebKitGTK）都是 purego 运行时加载原生库、构建期零 C 工具链。`CGO_ENABLED=0` 不变。
2. **H264 优先、VP8 回落**保留在协商层：`Negotiator` 的偏好序是 H264 baseline/`42001f` → VP8。当前只注册 VP8 编码器，所以协商结果总是 VP8；一旦注册 H264 编码器，同一套探测→缓存→回落逻辑自动切换，无需改信令。
3. **H264 编码器留作后续**，原因写清：libx264 是 GPL（污染 MIT 仓，禁用）；OpenH264 是 BSD-2 但导出的是 C++ `ISVCEncoder` 虚表 ABI，purego 调虚表脆弱、易腐坏；libvpx 是纯 C ABI + BSD-3，是 license-clean 且 ABI 稳定的唯一选择。
4. **验收口径**：验收 3 原文"软编 H264 达标即可"，语义是"软编即可、不必上硬编"，VP8 软编满足 fps 指标；H264 优先是协商层的能力边界，不阻塞本卡。

**风险与缓解**：libvpx 的 `vpx_codec_*` ABI（`vpx_image_t`、`vpx_codec_enc_cfg_t`、`vpx_codec_cx_pkt_t` 布局）必须逐字段对齐；错一处是静默坏帧。缓解：编码器启动做一次冒烟自检（初始化→编码一帧→读回），失败则把 VP8 从可编码集合里剔除，协商落到"无可编码 codec"，流报错并写审计，绝不静默输出坏流。三个最易错的点已实测验证：`VPX_IMG_FMT_I420 = 0x102`（不是 1）、`vpx_codec_enc_cfg_t` 的 `g_lag_in_frames` 在偏移 44（前面是 `g_timebase` 结构体，不是两个连续 uint）、`vpx_codec_cx_pkt_t` 的 `buf`/`sz` 在偏移 8/16（前面是 `kind` 枚举 + 对齐 padding）。TO 的 e2e + PO 的性能实测是这条 ABI 的最终验证。

**ABI 版本探测**：`vpx_codec_enc_init_ver` 的版本号是编译期常量、没有导出符号，且同一 soname（如 `libvpx.so.7`）在不同发行版间可能不同。实现不硬编码一个值，而是按候选表（30→8）逐个探测 `init_ver`，错配返回 `VPX_CODEC_ABI_MISMATCH` 就试下一个，命中即用。这消除了"换台机器 ABI 对不上"这一类环境坑。

**生命周期安全（DO-807 F1 修复）**：libvpx 句柄是**进程级单例、永不 `Dlclose`**——流的 `Close` 与 `sendLoop` 会并发进入编码器，若在途 `vpx_codec_encode` 执行期间卸载 .so，整个进程会 SIGSEGV（TO 复现的 viewer 断开即崩）；卸载交给进程退出。单个 codec 上下文仍按流创建/销毁，但 `vpxEncoder` 用一把互斥锁串行化 `Encode` 与 `Close`，`Close` 后置 `closed` 标记：`Close` 之后的 `Encode` 返回 `errEncoderClosed`（sendLoop 静默退出），`Close` 与在途 `Encode` 因锁不重叠。

## 5. 帧源与 headless 成对回收

- 复用 h5 已有栅格化：macOS 走 `Frame.Snapshot()`（`h5.snapshot`），Linux 走 `xwd` 抓会话自有 X 根窗口（`h5.captureFrame`）。新增 `h5.Session.CaptureFrame()`：与 `Screenshot()` 同一条采集路径，但**跳过** `Screenshot()` 里的 rAF 双拍 + 120ms 沉降——那两步是为"一次性截图必不黑屏"准备的，连续流不需要——并且**不做 PNG 往返**（`captureFrame` 直接返回解码后的 `*image.RGBA`，源端走 `I420FromRGBA` 直转），省掉 `png.Encode` + `png.Decode` 两段纯浪费，这是把 fps 从 ~12 拉回 ≥15 的关键（DO-807 F3）。
- `CaptureFrame()` 不要求 `visible`，只要求会话**拥有**自己的 display（`own=true`）。
- **headless 黑屏修复（DO-807 F2）**：`web-host` 在 `own=true`（私有 Xvfb）时改用**真实映射窗口**（`Window: visible || own`）。glaze 的 Hidden offscreen 视图渲染在 X 根窗口之外，`xwd -root` 抓回来是全黑；真实窗口才会画到 X 根、被抓到。仅当 `own=false`（继承他人 DISPLAY）才保持 offscreen，避免把窗口摆到别人桌面上。
- **headless 输出成对回收**是 h5 会话层已成立的保证：Xvfb 是 `web-host` 子进程的子进程，`Pdeathsig=SIGTERM` 绑在宿主主线程 + 父进程 reaper `wait4(-1)` 兜底。宿主正常退出、`SIGKILL`、异常退出三条路径都不会留孤儿 X server。流结束只停读帧，不动会话的 Xvfb（会话仍活着、还要用）。

## 6. token 与审计

- token：`crypto/rand` 256-bit 十六进制。**一次性**：首次 `GET /v/<token>` 消费成功即绑定一个 viewer cookie；同一浏览器刷新仍可继续（视为同一 viewer，非新使用），换一个浏览器/换一台设备（不同 cookie）再用同一 token 立即拒绝（403）并写审计。
- TTL：**只约束"首次使用前"的时长**（`liveTokenTTL`，默认 5 分钟）。一旦消费绑定 viewer，token TTL 就不再参与——已绑定 viewer 的刷新在 viewer cookie 生效期内始终放行（DO-807 F4：viewer cookie 有独立 TTL，token TTL 过期不拒绝已绑定 viewer）。
- 撤销：`/api/live/revoke`（控制台登录态）即时失效；**幂等**——重复撤销同一 token 返回 `false` 且不重复写审计（DO-807 F6）；流关闭/会话结束也撤销。
- 过期未消费 token 的流资源回收：hub 后台 reap 循环（周期 `min(TokenTTL/2, 1m)`）把 TTL 过期且从未被消费的 token 对应流关掉并清理（DO-807 F5），不再等到进程退出。
- 审计：内存 ring（进程内）+ 一条可选 JSONL 文件（`RUNVM_LIVE_AUDIT_FILE` 指向的路径；未设则仅内存）。每条记录：`who`（viewer cookie 指纹 / 控制台操作者）、`when`、`target`（h5 会话 id）、`action`（issued/consumed/rejected/revoked/closed/error）、`detail`（拒绝原因）。
- 二次使用/过期/撤销的**拒绝记录必须可查**：`result=rejected` 带原因。

## 7. codec 协商：探测→缓存→回落

`Negotiator.Choose(offered []Codec, encodable []Codec)`：

1. 偏好序固定：H264(42001f) > VP8。
2. 取 `offered ∩ encodable`，按偏好序取第一个；没有交集 → 无 codec，流不可建。
3. 结果按对端指纹缓存（TTL），同对端复用；新对端重新探测。缓存在协商失败时失效（回落路径），避免把坏结果钉死。

纯函数、无 I/O，表驱动单测覆盖：H264 优先、VP8 回落、无交集、缓存命中/失效。

## 8. 信令与传输安全

- viewer 页：`addTransceiver('video', {direction:'recvonly'})` → `createOffer` → 等 ICE gather 完成（非 trickle）→ `POST /v/<token>/signal {sdp}` → 收 answer → `ontrack` 渲染 `<video>`。
- 服务端：Pion 非 trickle（`GatheringCompletePromise` 等 gather 完成再返回），`SetRemoteDescription(offer)` → `CreateAnswer` → gather 完成 → 返回 answer SDP → 起帧循环。
- 鉴权边界：`/v/*` **不走控制台 cookie**，走 token + viewer cookie；`/api/live/*` 走控制台 cookie（与 `/api/*` 一致）。`/v/<token>` 的 viewer HTML 是 `//go:embed` 的内联页，不进 Vite SPA（零登录、零客户端）。

## 9. 验收标准映射

| 验收 | 落地 | 验证角色 |
|---|---|---|
| ≤3s 出第一帧 | viewer 页同步建链，首帧即 keyframe | TO/PO |
| `ss -lntp` 只 loopback/tailnet | 本薄壳不新增任何 `net.Listen`，复用 `runvm http` 既有监听 | TO/KO |
| ≥15fps / <200ms | VP8 软编 + 帧率限速背压 | PO |
| token 过期/撤销/二次使用拒绝且可审计 | §6 | TO |
| headless 输出无残留 | §5 会话层保证 | TO |
| 单测 token + 协商降级；headless e2e 脚本 + 真浏览器验收 | §7 单测 + `scripts/e2e-live.sh` + TO 手工 | TO |

## 10. 不改动的东西

- 不动 multica 生产 / NAS / CT131 现有服务（实测在本机或 CT131 隔离目录）。
- 不新增公网监听、不做 TURN/中继。
- 不改 `CGO_ENABLED=0`、不改 MCP 传输。h5 层只做两处必要改动：`web-host` 在私有 Xvfb 上映射真实窗口（F2）、加一个不做 PNG 往返的 `CaptureFrame` 快速入口（F3）；采集层其余不变。
