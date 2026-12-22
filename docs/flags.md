---
title: runvm://system/flags 动态运行时参数
layout: page
---

# runvm://system/flags 动态运行时参数

> 本文件是 DO-715「runvm 控制台调整」子卡 DO-719 的系统设计文档：定义 `runvm://system/flags` 的参数清单、可改 / 需重启 / 禁改三类边界，以及动态修改的写路径（控制台 + API）与安全约束。

## 1. 目标与背景

runvm 的运行时行为由环境变量在启动时一次性读入（`RUNVM_MAX_SESSIONS`、`RUNVM_IDLE_TIMEOUT`、policy 开关等），运行中无法调整。DO-719 把其中**可在运行时安全修改**的参数暴露出来，改后立即生效；其余参数只列出当前值并明确标注边界，不提供写入口。

`runvm://flags` 按四类命名空间规约归入 `runvm://system/flags`（旧 `runvm://flags` 保留为别名，见 `docs/resource-namespace.md`）。

## 2. 参数模型

每个 flag 是一个 JSON 对象，字段如下：

| 字段 | 含义 |
| --- | --- |
| `name` | 参数名（带点分组的稳定标识，如 `limits.max_sessions`） |
| `value` | 当前值（JSON 原生类型：int / string / bool） |
| `type` | 类型：`int` / `duration` / `bytes` / `string` / `bool` |
| `mutability` | 可改性：`runtime`（运行时可改）/ `restart`（需重启）/ `locked`（禁止修改） |
| `persistent` | 是否持久：`true`（env/配置，重启后仍在）/ `false`（仅内存，运行时改动重启即回到启动值） |
| `description` | 参数用途说明 |
| `startup` | 仅 `runtime` 参数有：启动值，供「复位」恢复 |

清单实现在 `internal/tools/flags.go`，`Limits` 的读写加锁（`flagsMu`），改值与读取之间不会撕裂；`resources/read` 与 `/api/flags` 读的是同一份实时数据。

## 3. 参数清单

### 3.1 运行时可改（`runtime`）

| name | type | 默认 | 生效方式 |
| --- | --- | --- | --- |
| `limits.max_sessions` | int | `8`（`RUNVM_MAX_SESSIONS`；0 = 不限） | 每次 `h5_open`/`android_open`/`ios_open` 的配额检查即时读新值 |
| `limits.idle_timeout` | duration | `30m`（`RUNVM_IDLE_TIMEOUT`；0 = 关闭回收） | reaper 每个 tick 重读，回收截止时间即时更新 |

这两个参数在内存中生效、不持久化：进程重启后回到启动值（`startup`）。改后能立即从 `runvm://status` 的 `limits` 段与实际行为反映。

### 3.2 需重启（`restart`）

只在启动时读入，运行中改动不生效，因此**不提供写入口**：

| name | type | 来源 |
| --- | --- | --- |
| `resources.max_size` | bytes | `RUNVM_RESOURCES_MAX_SIZE`（默认 64 MiB） |
| `resources.dir` | string | `RUNVM_RESOURCES_DIR`（默认 `runvm-resources`） |
| `data.dir` | string | `RUNVM_DATA_DIR`（session ledger + profiles 根） |
| `policy.env` | string | `RUNVM_POLICY_ENV`（默认 `default`） |

### 3.3 禁止修改（`locked`）

安全门与账密，**任何写路径都被拒绝**：

| name | type | 说明 |
| --- | --- | --- |
| `policy.default` | string | 危险动作默认决策 `allow`/`ask`/`deny` |
| `policy.allow_shell` | bool | shell 轴开关 |
| `policy.allow_upload` | bool | upload 轴开关 |
| `policy.allow_credentials` | bool | credentials 轴开关 |
| `console.username` | string | 控制台登录用户名 |
| `console.password` | string | 仅显示 `(set)`/`(unset)`，**从不暴露明文** |
| `mcp.token` | string | 仅显示 `(set)`/`(unset)`，**从不暴露明文** |

policy 四项只能通过 `RUNVM_POLICY_*` / policy 文件（热加载）修改，账密只能由运维在启动时设置——flags 面不改写它们，也不提供绕过审批策略的通道。

## 4. 写路径

- **控制台**：`/flags` 页（方向 A，DESIGN.md token）。表格列出全部参数与三档可改性；仅 `runtime` 参数有「编辑」入口，对话框提供「确认」与「复位」（复位回 `startup` 值）。`restart`/`locked` 参数无写入口。
- **API**：`PUT /api/flags`，body `{"name": "<flag>", "value": <JSON 值>}`，需控制台登录（session cookie）。成功返回 `{"ok": true, "flag": {...}}`。

## 5. 安全边界

1. **白名单收口**：`Set.UpdateFlag` 只接受 `runtime` 档参数；`restart`、`locked`、未知名一律拒绝（400）。
2. **值校验**：`max_sessions` 必须为 `>= 0` 的整数；`idle_timeout` 必须是合法 Go duration 且非负。非法值不改动任何状态。
3. **不越权**：写路径只在控制台登录会话之后；MCP 客户端没有改 flag 的工具，调试页只读白名单也不含任何写入口。
4. **不绕过审批**：policy 安全门（`policy.*`）在 flags 面只读，唯一变更途径仍是 policy 文件 / env 与既有审批流程。
5. **不泄露机密**：账密类 flag 只回报「是否已设置」，值永不序列化进 JSON。
