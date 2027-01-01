# DO-911 worktree 三件独立验收测试（TO）

本文件记录 DO-911「worktree base ref 解析 + 端口分配/探活 + `.worktreeinclude`」（开发 PR #86，分支 `DO-911-GO-paseo-worktree`，头 `e651911`）的独立验收测试设计、执行方式与结论证据，与开发方自测（`internal/worktree/*_test.go` 18 用例）互为交叉验证。TO 独立用例在 `internal/worktree/acceptance_do911_test.go`（黑盒 `package worktree_test`，12 用例，只走公开 API，不复用开发方测试 helpers）。

## 1. 验收标准与测试用例对照

| 验收标准 | TO 独立测试 | 与开发方测法的差异（交叉验证视角） |
|---|---|---|
| ① 本地领先未推送的分支，worktree 落在 `origin/<name>` | `TestAcceptanceBaseRefUnpushedCommitsStayOut`（真实 bare remote + clone，领先 **2** 个提交，断言 worktree HEAD=origin 且未推送文件不存在）；`TestAcceptanceBaseRefLocalBehindStillOrigin`（本地**落后** origin 仍落 origin）；`TestAcceptanceBaseRefSlashBranchAndQualifiedPassthrough`（带斜杠分支名 `feat/x` + 全限定 ref 透传） | 开发方用 `update-ref` 手写 `refs/remotes/origin/main` 模拟；TO 用真 clone/push，`origin/<name>` 由 git 自己维护，消歧行为更接近真实工作区 |
| ② `.worktreeinclude` 只复制「git 已忽略+未跟踪」文件，符号链接/嵌套仓库报错并回收 | `TestAcceptanceIncludeWhitelistSemantics`（验收原文点名的 `config/*.local.json` 斜杠 glob、`.git/info/exclude` 忽略来源、`git add -f` 强制跟踪的「忽略但已跟踪」负例、0755 权限位保留）；`TestAcceptanceIncludeSymlinkRejectedAndReclaimed`（补**回收**断言）；`TestAcceptanceIncludeUnmatchedNestedRepoSkipped`（不匹配白名单的嵌套仓库静默跳过）；`TestAcceptanceIncludeEmptyFileCopiesNothing` | 开发方用目录模式 `config/`，TO 改用斜杠 glob 覆盖模式匹配器另一路径；符号链接用例开发方只断言报错，验收原文要求「报错**并回收** worktree」，TO 补 `dst` 不存在的断言 |
| ③ 两并行 worktree 各起服务，端口不冲突且探活判健康 | `TestAcceptanceTwoWorktreesEndToEnd`（三件集成：两 worktree 均落 origin、`.env` 经 include 进两 worktree、两真实子进程服务从注入的 `PASEO_PORT` 读端口、svc1 经 `PASEO_SERVICE_SVC2_PORT` 互查对端连通）；`TestAcceptanceAllocatePortRangeSuccess`（range 成功路径：占用首端口→跳过+落区间+立即可绑）；`TestAcceptanceAllocatedPortImmediatelyBindable`（20 次分配→绑定 100%）；`TestAcceptancePortSetCrossServiceDiscovery`（`api.v2-worker` 混合非法字符净化）；`TestAcceptanceWaitHealthyDefaultCadence`（默认 3 秒节奏实证） | 开发方验证了端口唯一性与 env 渲染；TO 补 range 成功分配（开发方只测全占用报错与非法区间）、分配→绑定可用性、默认节奏**时钟实证**（见 §3） |

## 2. 测试 Doubles 设计

- **真实 git remote**：`git init --bare` + 两个真 clone，`origin/<name>` 的领先/落后都经 push/fetch 形成，不手写 ref。
- **服务子进程**：测试二进制经 `GO_WANT_DO911_HELPER` 重入自身，服务端口**只从注入的 `PASEO_PORT` 环境变量读**（不经测试变量传参），互查只经 `PASEO_SERVICE_SVC2_PORT`——环境变量注入语义在真实进程边界上验证。
- **探活节奏测量**：服务延迟 3.2s 起听，`WaitHealthy(interval=0)` 走默认节奏，实测 6.002s 判健康（t=0/3/6 三轮探测的第三轮），证明默认间隔是 ~3s 而非更快；已在监听的服务 <1s 返回，证明首探立即。

## 3. 重跑方法

```bash
go test -race -count=1 -run TestAcceptance -v ./internal/worktree/   # TO 独立用例（含 ~6s 节奏实测）
go test -race -count=1 ./internal/worktree/                         # 全部（开发 18 + TO 12）
go test ./... && go vet ./... && gofmt -l . && make build-plain
```

## 4. 发现的问题

| 级别 | 问题 | 状态 |
|---|---|---|
| 建议 | `PortSet.Env()` 只给首个（主）服务渲染 `PASEO_PORT`/`PASEO_URL`：多服务单 PortSet 时非主服务拿不到自己的 `PASEO_PORT`。验收判定场景是「每 worktree 一个服务、各持 PortSet」，不受影响；docs/worktree.md 已明示该取舍 | 记录备查，接工具层时若需单 worktree 多服务，按服务各渲染一份 env 即可 |
| 建议 | 匹配器把非独立路径段的 `a**b` 译为 `a.*b`（可跨 `/`），gitignore 语义下应等同 `a*b`（不跨 `/`）。白名单场景仅影响病模式，不阻断 | 记录备查 |
| 建议 | `AllocatePort` 只探 `127.0.0.1`：极端场景（他进程绑定具体外网 IP:port）下判空闲但服务绑 `0.0.0.0` 会失败，`WaitHealthy` 会把冲突暴露而非掩盖 | 符合 docs 声明的取舍，记录备查 |

## 5. 环境证据

- Go 1.27.3 linux/amd64；`make build-plain` 通过；`go vet ./...` 无输出；`gofmt -l .` 无输出。
- 开发方 18 用例 `go test -race -count=1` 全绿（TO 独立重跑）；`go test ./...` 全仓 20 包全绿。
- TO 12 用例 `go test -race -count=1` 全绿（19.2s，含 6.0s 节奏实测）；开发+TO 合并 30 用例 `-race` 绿；`-count=2` 无 flake。
- 端到端实证：两 worktree HEAD 均为 `origin/main`；`.env` 复制进两 worktree；两子进程服务端口不等、双双 `WaitHealthy` 绿、可并发连接；svc1 经 `PASEO_SERVICE_SVC2_PORT` 连通 svc2 并回执 `peer ok`。
- PR #86 CI 7/7 全 pass（build / console-e2e / contract / e2e / platforms macos+windows / web），`mergeable: MERGEABLE`。

## 6. 结论

**通过**。三条验收标准经独立黑盒测试与端到端集成场景验证通过；开发方自测独立重跑全绿；发现的问题均为建议级、不阻断合并。
