---
title: worktree 生命周期（Paseo 三件之二）
layout: page
---

# worktree 生命周期（Paseo 三件之二）

DO-911 把 Paseo 的 worktree 生命周期里最有复用价值的三条规则落到 runvm：**base ref 解析**、**`.worktreeinclude` 复制**、**端口分配 + 探活**。不搬它的 3428 行 `worktree.ts`，只搬规则，包是 `internal/worktree`，约 400 行 Go，无新增依赖。

这三件是 pi 后端的前置：`pi_open {"cwd": <worktree>}` 需要一个可复现的 worktree（base ref 正确、忽略文件在、服务端口不冲突）。本包是纯库，不进 MCP 工具面；将来谁要「按卡开 worktree」再把它接到工具层。

## 1. base ref 解析

规则照抄 `worktree-base-ref.ts`：**不带限定的分支名先解析 `origin/<name>` 再 `refs/heads/<name>`**，带 `refs/` 前缀的当已限定、验证存在即原样返回。

动机是避坑：本地分支领先未推送时，若先落到 `refs/heads/<name>`，那些没推送的提交会漏进新 worktree。优先 `origin/<name>` 让 worktree 落在「已共享」的状态上。

- `ResolveBaseRef(repoDir, name)` 总是返回**全限定 ref**（`refs/remotes/origin/<name>` 或 `refs/heads/<name>`），调用方可以直接喂给 `git worktree add`，避免 git 再把 `origin/main` 这种短名二次消歧。
- `Create(ctx, repoDir, dst, branch)` 用 `git worktree add --detach dst <resolved-ref>` 落一个 detached worktree；base ref 是远端跟踪 ref，不能当分支检出，要「branch-off」由调用方在 detached 状态上起新分支。

判定：本地领先、未推送的分支 → worktree 落在 `origin/<name>` 而非本地分支（`TestResolveBaseRefPrefersOriginOverLocal`、`TestCreateLandsOnOriginNotLocal`）。

## 2. `.worktreeinclude` 复制

`git worktree add` 只带已提交文件，忽略的 `.env`、`config/*.local.json` 不会过去。Paseo 用源检出根部的 `.worktreeinclude`（gitignore 语法）指定哪些「git 已忽略 + 未跟踪」文件要带过去。

`CopyInclude(src, dst)` 的语义：

1. 读 `<src>/.worktreeinclude`，缺文件 = 不复制、不算错。
2. 候选集用 `git ls-files --others --ignored --exclude-standard` 拿——「git 已忽略 + 未跟踪」这一判定**交给 git**，不自己实现 `.gitignore`（git 的 ignore 规则还有 `.git/info/exclude`、全局 exclude，自己实现必然漏）。
3. 候选还要再匹配 `.worktreeinclude`，才复制；**目标已存在则跳过**；符号链接、嵌套 git 仓库**报错并回收 dst**（`os.RemoveAll`，不留半成品 worktree）。
4. `.worktreeinclude` 的 glob 用自写的极小子集匹配器（`*`/`?`/`**`/`[...]`/`!` 取反/尾 `/` 目录锚定），因为它是个**白名单**：`!` 在这里是「从复制集里剔除」，语义和 gitignore 的「排除」相反，交给 git 反而错。

判定：样例含 `.env` + 嵌套 git 仓库 → 只复制忽略文件、嵌套仓库被拒且 dst 被回收（`TestCopyIncludeCopiesOnlyIgnoredMatchedFiles`、`TestCopyIncludeRejectsNestedRepoAndReclaims`）。

## 3. 端口分配 + 探活

多 worktree 并行起本地服务，手配端口是真痛点。Paseo 由 daemon 托管 service 脚本、从 OS 要空闲端口、每 3 秒 TCP 探活。

- `AllocatePort(lo, hi)`：`range` 非零时在 `[lo, hi]` 内逐个试绑 `127.0.0.1:<p>`，零值则 `:0` 让 OS 选。监听器**随即关闭**再返回端口，调用方再绑——有一个可忽略的 TOCTOU 窗口（OS 实践上会把刚释放的端口再给回，且 `WaitHealthy` 会把真冲突暴露出来而不是掩盖）。
- `PortSet`：按名登记服务、按插入顺序渲染环境变量。首个服务是主服务，额外拿 `PASEO_PORT` / `PASEO_URL`；每个服务都拿 `PASEO_SERVICE_<NAME>_PORT`（`<NAME>` = 大写、非字母数字转 `_`）。同 workspace 的服务经 `PortSet.Port(name)` 互相拿到对方端口，前端不写死。
- `WaitHealthy(ctx, addr, interval)`：每 `interval`（默认 3 秒）TCP dial 一次，第一次立即探；只要 connect 成功就判健康并关连接（bare accept 足够），`ctx` 到点返回。

判定：两个并行 worktree 各起服务，端口不冲突且探活判健康（`TestPortSetTwoServicesDistinctAndHealthy`、`TestAllocatePortConcurrentUnique`）。

## 设计取舍

- **git 负责「事实」**：ref 存在性、忽略/未跟踪集合都用 `git` 命令，因为 git 是唯一权威。匹配器、探活这类「决策」留在进程内，单测不需要网络或 git daemon。
- **白名单语义独立实现**：`.worktreeinclude` 不是 ignore 文件，`!` 的方向相反，所以匹配器自写而不是复用某个 gitignore 库。
- **探活不替服务做健康模型**：TCP connect 是「端口有监听」的判定，不探业务就绪；真健康检查（HTTP 200、就绪文件）留给将来接工具层时按 service 类型加。

## 验收对照

| DO-911 验收 | 判定实现 |
|---|---|
| 本地领先未推送的分支，worktree 落在 `origin/<name>` | `TestResolveBaseRefPrefersOriginOverLocal` + `TestCreateLandsOnOriginNotLocal` |
| `.worktreeinclude` 只复制忽略文件、嵌套仓库被拒 | `TestCopyIncludeCopiesOnlyIgnoredMatchedFiles` + `TestCopyIncludeRejectsNestedRepoAndReclaims` |
| 两 worktree 各起服务，端口不冲突且探活健康 | `TestPortSetTwoServicesDistinctAndHealthy` + `TestAllocatePortConcurrentUnique` |

自测：`go test -race ./internal/worktree/`、`go vet ./internal/worktree/`、`gofmt -l`、`make build-plain` 全绿。
