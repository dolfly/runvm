---
title: 审批与能力门
layout: page
---

# 审批与能力门

runvm 在 `tools/call` 入口加了两道门，给**危险动作**上审批、给**能力轴**上开关。这张卡与 MCP 入站门正交：入站门管「谁能连进来」，这两道门管「连进来之后能干什么」。

## 两道门

1. **能力门（三轴开关）**：每个工具声明自己需要的三轴能力——`shell`（跑代码 / 起进程 / 驱动会话）、`upload`（写文件）、`credentials`（操作持久登录态）。执行前**重读当前开关**（热加载，不缓存），任一需要的轴被关掉即 `deny`。
2. **审批门（危险动作）**：按**动作语义 × 目标 × 上下文**判定风险，产出下面五档之一。默认偏保守（`ask`，不默认 `allow`）。

## 五档判定表

策略判定的结果是这五档，不是风险档位：

| 档 | 结果 | 含义 | 谁产出 |
|---|---|---|---|
| 1 | `allow` | 放行 | 规则命中 allow |
| 2 | `ask` | 需批准（默认档，保守） | 无规则命中、无 grant |
| 3 | `deny` | 拒绝 | 规则命中 deny，或需要的三轴开关被关 |
| 4 | `stale` | 执行前复检失败：目标/参数与审批时不一致，动作未发生 | 复检 |
| 5 | `grant` | 授权键命中放行（agent×环境×站点×动作类别） | 授权键 |

**执行前复检（`stale`）**：审批是单次绑定的——`ask` 时快照 agent / 环境 / 工具 / 站点 / 参数指纹，带 `approval_id` 重发时**重新读取并比对**；目标或参数变了就判 `stale` 且动作不发生，掐掉 TOCTOU。

## 四类动作名单

对应 Pinky `policy.go` 的 `Kind` 枚举里 runvm 相关的 4 个（正文「删除」并入「提交」，Pinky 原文 "deletions and other commits"）：

| 动作 | 含义 | runvm 工具映射 |
|---|---|---|
| `commit`（提交，含删除） | 写入 / 覆盖 / 删除状态 | `runvm_write`、`runvm_upload`、`runvm_close_all`、`android_close`、`ios_close`、`h5_close`、`pi_close` |
| `payment`（支付） | 转移价值 | 暂无 runvm 工具对应；类别保留，引擎支持 `amount` 上下文 |
| `change_setting`（改设置） | 改变运行时行为 / 配置 | `android_hook`、`android_java_stub` |
| `install_app`（装东西） | 加载 / 安装代码 | `android_open`、`ios_open` |

纯执行类工具（`android_call` / `ios_call` / `h5_eval` / `h5_wait_for` / `webbrain` / `h5_open` / `pi_open` / `pi_prompt` / `pi_bash`）不属于这四类，由**能力门**的 `shell` 轴把关；只读工具（`runvm_status`、`*_symbols`、`h5_console`、`pi_state`、`pi_events`、`pi_wait` 等）既无动作类别也无轴，直接放行。

**站点语义**：`site` 的含义随工具而定，写规则 / grant 时别混：

| 工具 | `site` 取值 |
|---|---|
| `h5_open` | `target` 解析出的**域名 host**（小写；非 URL 目标用原字符串，`about:blank` 无站点） |
| `runvm_write` / `runvm_upload` | **目标文件路径**（`target` / `path`），不是域名 |
| `android_open` / `ios_open` | 加载的**库文件路径**（`so` / `dylib`） |
| 其余会话类工具 | 无站点（参数里只有 session id，站点需从会话推导，引擎不跨会话查） |

## ask 通道

`ask` 以结构化结果返回，不动 console：

```jsonc
// tools/call 返回
{"approval_pending": true, "approval_id": "…", "reason": "approval required"}
```

调用方把批准透传给用户，用户带 `approval_id` 重发**同一个调用**（参数不变）：

```jsonc
{"name": "runvm_close_all", "arguments": {}, "_policy": {"approval_id": "…"}}
```

重发成功即 `allow`（单次、绑定）；参数或目标变了即 `stale`；同一个 id 重放即 `deny`。

## Grant 授权键

一次「总是允许」只对**这个 agent × 这个环境 × 这个站点 × 这个动作类别**生效，且**永不解除规则级 `ask` / `deny`**：grant 只在「无规则命中、默认是 `ask`」时把它升级成 `grant`，显式的 `ask` / `deny` 规则永远优先。

agent 维度当前是**连接级最小标识**（stdio = 进程实例、HTTP = token 派生 id），预留了接口，等 MCP 入站门落地后替换。

## 配置文件

三轴开关与 Grant **同源**，都放在一个配置文件里热加载（`RUNVM_POLICY_FILE`，JSON 或 YAML），env 只留默认值兜底：

```yaml
default: ask            # 无规则命中时的默认档：allow | ask | deny
allow_shell: true       # 能力门三轴开关
allow_upload: true
allow_credentials: false

rules:                  # 先命中先得，按序求值
  - action: commit
    site: "*.trusted.example"
    decision: allow
  - action: payment
    context: {amount_gt: 100}
    decision: deny
    reason: "单笔金额超限需人工复核"
  - action: change_setting
    site: "*.evil.example"
    decision: deny

grants:                 # 授权键，四元全匹配
  - agent: "stdio:ab12…"
    env: "dev"
    site: "example.com"
    action: commit
```

规则字段：`action`（必填，四类之一）、`site`（站点 glob，如 `*.example.com`；空 = 任意站点）、`context`（可选约束：`amount_gt` / `amount_gte` / `new_tab` / `download`）、`decision`（`allow` / `ask` / `deny`）、`reason`（可选，`deny` / `ask` 时返回给调用方的解释文案；留空用默认文案）。`stale` 与 `grant` 是运行时结果，不能写进规则。

环境变量兜底：`RUNVM_POLICY_DEFAULT`（默认 `ask`）、`RUNVM_POLICY_ALLOW_SHELL`（默认 on）、`RUNVM_POLICY_ALLOW_UPLOAD`（默认 on）、`RUNVM_POLICY_ALLOW_CREDENTIALS`（默认 off）、`RUNVM_POLICY_ENV`（环境标识，默认 `default`）。

文件热加载：每次判定前做一次节流的 mtime 检查，改了立即生效，无需重启；改成坏文件时**保留最后一份好配置**并把错误记进 `runvm_status.policy.load_error`，不会静默丢保护。

## runvm_status

`runvm_status` 新增 `policy` 段，用于部署后回归确认保守默认已实机生效：

```jsonc
"policy": {
  "enabled": true,
  "file": "/etc/runvm/policy.yaml",
  "default": "ask",
  "agent": "stdio:3d76fc1a13666502",
  "env": "dev",
  "axes": {"shell": true, "upload": true, "credentials": false},
  "rules_count": 3,
  "grants_count": 1
}
```

`agent` / `env` 就是写 grant 时该填的连接标识与环境（stdio 每次启动随机、HTTP 由 token 派生），部署后先 `runvm_status` 抄下来再写 grant。

## 升级影响与迁移

门**默认开启**（未设 `RUNVM_POLICY_FILE` 时用 env 默认值兜底，`default=ask`），所以升级后所有危险动作（四类动作名单里的工具调用）会从「直接执行」变成「返回 `approval_pending` 等批准」。既有自动化若不做处理会立即断裂。迁移方式二选一：

1. **自动化测试环境（CI / 本机 e2e）**：注入宽松测试策略——`RUNVM_POLICY_DEFAULT=allow`（以及用到持久 profile 时 `RUNVM_POLICY_ALLOW_CREDENTIALS=true`）。这只放宽测试子进程，生产默认 ask 不变。仓库自带 e2e 脚本已内置此注入。
2. **生产长期放行**：对需要「总是允许」的特定 agent×环境×站点×动作写 grant（先 `runvm_status` 抄下 `agent`/`env`）；需要更细粒度时写规则（allow/ask/deny + site/context/reason）。

被拦的现有调用、逐条对应：

| 现有调用 | 类别 | 默认（升级后） | 迁移 |
|---|---|---|---|
| `android_open` / `ios_open` | `install_app` | ask | grant / 规则 / 处理 ask |
| `runvm_write` / `runvm_upload` | `commit` | ask | 同上 |
| `runvm_close_all` / `android_close` / `ios_close` / `h5_close` | `commit` | ask | 同上 |
| `android_hook` / `android_java_stub` | `change_setting` | ask | 同上 |
| `h5_open`（`ephemeral:false` 持久页） | — | credentials 轴默认 off → deny | `RUNVM_POLICY_ALLOW_CREDENTIALS=true` 或规则 |

## 决策与执行分离

批准的代码路径与执行动作的代码路径分开：门插在 `mcp.Server.callTool` 入口，执行侧的每个工具 handler 都**没有任何「批准」接口**——handler 拿到的只有 `(ctx, args)`，无法批准自己。批准只能来自外部通道（`approval_id` 重发，或配置文件里的 grant）。
