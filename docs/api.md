# AgentHub HTTP API 参考

面向调用方与集成方的接口手册：认证方式、A2A 数据平面、全部控制面端点、流式约定与错误契约。

> 本文依据 `internal/handlers/handlers.go` 的路由注册表、`internal/authz/authz.go` 的权限码、
> `internal/httputil/json.go` 的错误码以及各 handler 的请求结构整理。
> 控制台 `/docs` 屏与 `docs/docs.md`、`docs/docs_cn.md` 由 `web/src/lib/docs-content.js`
> 生成；两边内容同源，**新增或删除路由时必须同时更新**（`TestEveryRouteIsDocumented` 会
> 对路由表与生成文档做双向差集）。

**目录**

- [1. 接口面与基础约定](#1-接口面与基础约定)
- [2. 认证与授权](#2-认证与授权)
- [3. A2A 数据平面](#3-a2a-数据平面)
- [4. 控制面端点](#4-控制面端点)
- [5. 流式接口（SSE）约定](#5-流式接口sse约定)
- [6. 执行沙盒](#6-执行沙盒)
- [7. 错误契约](#7-错误契约)
- [8. 维护约定](#8-维护约定)

## 1. 接口面与基础约定

### 1.1 监听地址

控制台、A2A 端点与全部控制面路径共用同一个监听器：

```text
http://localhost:3500          AGENTHUB_HTTP_PORT（默认 3500）
localhost:5434                 POSTGRES_PORT（仅 compose 开发数据库）
```

反向代理终止 TLS 时，用 `X-Forwarded-Proto: https` 告诉服务端原始协议，服务端据此生成
Agent Card 的 `url`、判断是否下发 HSTS，并决定 `Secure` Cookie 是否可写。

### 1.2 三个接口面

| 接口面 | 路径 | 用途 |
| --- | --- | --- |
| A2A 数据平面 | `/.well-known/agent.json`、`/a2a/agent-card`、`POST /a2a`、`GET /a2a/stream` | 智能体发现与任务编排，JSON-RPC 2.0 |
| 控制面 | `/api/*` | 控制台使用的注册、治理、协作、运维接口 |
| 运维 | `GET /healthz` | 存活状态、版本与依赖状态 |
| 控制台静态页 | `/` 及其余路径 | `backend/static`，未命中的路径回退 `index.html` |

### 1.3 报文约定

- **JSON 字段一律 camelCase**（少数历史记录字段除外，见各端点响应示例）。
- **请求体上限**：通用 `Decode` 为 1 MiB；登录/注册 4 KiB；策略、handback 与节点注册 64 KiB，
  表格中已注明。
- **未知字段会被拒绝**：解码器使用 `DisallowUnknownFields`，多传一个字段即 `400 bad_request`。
  这能防止拼写错误被静默忽略，但客户端升级字段时要先确认服务端已支持。
- **时间**：RFC 3339 字符串，UTC，例如 `2026-01-30T08:00:00Z`。
- **枚举**：`kind`（`model` / `agent` / `mcp` / `skill` / `cli` / `custom`）、
  `status`（`draft` / `pending` / `approved` / `rejected` / `deprecated`）、
  `health`（`healthy` / `degraded` / `unhealthy` / `unknown`）、
  `visibility`（`restricted` / `public`）。
- **空响应**：`204 No Content` 表示成功且没有报文；创建类返回 `201`；调度注入与“立即执行”
  返回 `202 Accepted`。

### 1.4 请求 ID 与审计

开启审计（默认开启）时，每个响应带 `X-Request-Id`：调用方传入则沿用，否则由服务端生成。
该值同时写入审计账本，排查时用它把一次调用与 `GET /api/audit` 中的记录对上。

审计不记录密码、令牌、Cookie 与请求/响应体；路径中的敏感片段会被脱敏。

### 1.5 分页与筛选

`GET /api/resources` 使用服务端分页：

| 参数 | 含义 |
| --- | --- |
| `limit` | 页大小，`0`（默认）表示全部，上限 200 |
| `offset` | 跳过条数，超出总数返回空页而不是错误 |

响应中的 `total` 是**过滤后全集**的大小，`counts` / `health` 描述的是目录概览而非当前页：
按 `kind` 筛选时它们仍统计其它类型，否则标签页会显示成 0。

其它列表端点多数只接受 `limit` 或专用游标（见各自表格），不做统一分页。

### 1.6 状态码与空响应

| 状态码 | 何时出现 |
| --- | --- |
| `200` | 读取成功、更新成功、JSON-RPC 正常应答（包括任务失败） |
| `201` | 创建成功 |
| `202` | 已接受但未完成：触发调度、立即跑一轮、下发能力包 |
| `204` | 删除/注销成功，无响应体 |
| `400` | 报文不合法、未知字段、枚举非法、缺少必填项 |
| `401` | 未登录、会话过期、凭据错误、API 密钥过期/吊销、webhook 签名失败 |
| `403` | 已登录但无权限、账号停用、策略禁止、来源校验失败、限流之外的拒绝 |
| `404` | 不存在、或存在但调用者看不到（两者刻意不可区分） |
| `405` | 路径存在但方法不对 |
| `409` | 状态冲突：重复、工单已关闭、租约已失效、检查点被保护 |
| `413` | 请求体或上传文件超过上限 |
| `415` | 媒体类型不支持 |
| `422` | 语音转写失败 |
| `429` | 限流、账号锁定、沙盒配额耗尽 |
| `500` | 服务端内部错误，含备份引擎失败 |
| `502` | 上游失败：OAuth 提供方、远端 agent、文件后端、通道投递 |
| `503` | 功能未装配或依赖不可用：数据库宕机、恢复进行中、节点离线 |
| `504` | 沙盒执行超时 |

## 2. 认证与授权

### 2.1 会话

`POST /api/auth/login` 成功后下发 `agenthub_session` Cookie：

| 属性 | 值 |
| --- | --- |
| `HttpOnly` | 是 |
| `SameSite` | `Lax` |
| `Secure` | `AGENTHUB_COOKIE_SECURE`，默认在 `AGENTHUB_ENV=prod` 时为真 |
| 有效期 | `AGENTHUB_SESSION_TTL`，默认 12 小时 |

服务端只存令牌的 SHA-256，原文不落库。脚本也可以用 `X-AgentHub-Session: <token>` 头代替
Cookie，两者解析到同一行会话。

`/api/auth/config`、`/api/auth/register`、`/api/auth/login` 与 OAuth 起止路由是唯一允许匿名
访问的控制面端点；其余都要求会话或 API 密钥。

初始账号：空实例上的第一个注册账号成为所有者（owner），之后自助注册的账号从只读
`viewer` 角色起步。`POST /api/users` 创建的账号完全按请求中的角色落库。

### 2.2 API 密钥

长效 bearer 凭证，以所属用户身份认证，但只拥有创建时选定的 scopes（权限码子集）：

```http
Authorization: Bearer ahk_…
```

或等价的 `X-AgentHub-Key: ahk_…`。密钥以 `ahk_` 开头，创建响应中的 `token` **只返回一次**，
库中只存哈希。密钥的权限绝不会超过其所属用户：请求的 scope 若用户本身没有，会被拒绝
（`400 api_key_invalid_scope`）。吊销（`DELETE /api/api-keys/{id}`）立即生效，记录保留供审计。

### 2.3 OAuth

`GET /api/auth/oauth/{provider}` 发起授权码 + PKCE 往返，回调由
`GET /api/auth/oauth/{provider}/callback` 完成并回到控制台。已配置的提供方才会出现：
`google`、`github`、`wechat`、`oidc`，分别由 `AGENTHUB_OAUTH_<PROVIDER>_*` 配置。
`AGENTHUB_OAUTH_ENABLED=false` 时全部关闭。首次 OAuth 登录自动创建的账号从 `viewer` 起步；
提供方没有返回邮箱时报 `502 oauth_no_email`。

### 2.4 权限码

一条路由由一项权限守卫；owner 隐含全部权限，完全绕过权限矩阵。

| 权限码 | 含义 | 主要端点 |
| --- | --- | --- |
| `resources:read` | 查看资源 | `/api/resources*`、导出、工作区、连接器读取、计算机、知识、沙盒读取 |
| `resources:write` | 变更资源 | 资源增删改、探测、能力下发、连接器策略与动作、计算机、沙盒执行 |
| `tasks:read` | 查看任务 | `/api/tasks*`、线程读取、通道读取、调度读取、路由器读取、审批读取 |
| `tasks:write` | 取消与恢复任务 | 任务取消/恢复/清理、线程写入、通道写入、调度写入、路由器写入、节点协议 |
| `users:manage` | 管理用户 | `/api/users*` |
| `roles:manage` | 管理用户组与角色 | `/api/roles*`、`/api/groups*`、`/api/permissions` |
| `grants:manage` | 管理资源授权 | `/api/grants*` |
| `sessions:manage` | 吊销会话 | `DELETE /api/users/{id}/sessions` |
| `backups:manage` | 管理数据库检查点 | `/api/backups*` |
| `registries:manage` | 管理命名空间 | `/api/registries*` |
| `registry:curate` | 批准、拒绝与弃用记录 | 资源状态流转、审批队列 |
| `sources:manage` | 管理上游注册中心与同步 | `/api/registry-sources*` |
| `apikeys:manage` | 管理他人的 API 密钥 | `/api/api-keys` 的“查看全部”分支 |
| `audit:read` | 查看审计日志 | `/api/audit*` |

权限码是稳定字符串；界面按权限码本地化，服务端不返回说明文字。

### 2.5 资源级可见性

授权分两层：先看权限码，再看资源授权。

- 记录默认**关闭**：没有任何授权的记录只有 owner 可见。注册不等于发布。
- 显式发布（`visibility=public`）的记录对所有持有 `resources:read` 的调用者可见，匿名调用者
  也能在 Agent Card / MCP 导出里看到它。
- 资源授权（`/api/grants`）把记录开放给某个用户或用户组，级别为 `read` 或 `write`；
  同一主体有多条授权时取最高级别。
- 读不到与不存在返回同一个 `404`，删除也遵循此规则——调用者无法用状态码探测他人的 id。

### 2.6 CSRF 与来源校验

非 `GET`/`HEAD`/`OPTIONS` 请求若带 `Origin`，其 host 必须与请求 `Host` 一致，否则返回
`403 {"code":"csrf_origin_mismatch"}`。没有 `Origin` 的请求（脚本、CLI、环回客户端）放行；
来自回环地址的请求整体豁免。Bearer 密钥请求天然不受影响。

### 2.7 限流

按客户端 IP 的固定窗口限流，只作用于 `/api/*` 与 `/a2a`：

| 范围 | 额度 |
| --- | --- |
| `/api/auth/*` | 10 次/分钟/IP |
| 其它 `/api/*` 与 `/a2a` | 200 次/分钟/IP |

回环地址（`127.0.0.1`、`::1`、`localhost`）豁免，避免桌面客户端的所有请求挤进同一个桶。
超限返回 `429 {"code":"rate_limited"}` 且带 `Retry-After: 60`。客户端 IP 默认取直连对端地址，
**忽略** `X-Forwarded-For`；只有直连对端命中 `AGENTHUB_TRUSTED_PROXIES`（逗号分隔的 IP 或 CIDR）
时才从右向左遍历该头、跳过可信代理后取第一个非可信跳。反代应覆盖该头，直连暴露时伪造的头不会
改变限流桶，也不会命中环回豁免。

### 2.8 响应安全头

所有响应带 `X-Content-Type-Options: nosniff`、`Referrer-Policy`、
`Cross-Origin-Opener-Policy`、`Cross-Origin-Resource-Policy`，以及 **Report-Only** 的 CSP
（不影响运行，只上报违规）。仅当 `AGENTHUB_ENV=prod` 或请求本身是 HTTPS 时才加
`Strict-Transport-Security`，明文开发环境不会被要求拒绝 HTTP。

### 2.9 快速上手

```bash
# 1. 登录，保存会话 Cookie
curl -s -c /tmp/ah.jar -X POST http://localhost:3500/api/auth/login \
  -H 'content-type: application/json' \
  -d '{"email":"admin@example.com","password":"change-me"}'

# 2. 查看身份与权限
curl -s -b /tmp/ah.jar http://localhost:3500/api/auth/me

# 3. 分页读取 agent 资源
curl -s -b /tmp/ah.jar \
  'http://localhost:3500/api/resources?kind=agent&limit=25&offset=0'

# 4. 使用 API 密钥（无需 Cookie）
curl -s -H 'Authorization: Bearer ahk_…' http://localhost:3500/api/resources
```

发起一次 A2A 任务：

```bash
curl -s http://localhost:3500/a2a \
  -H 'content-type: application/json' \
  -d '{
    "jsonrpc": "2.0",
    "id": 1,
    "method": "message/send",
    "params": {
      "message": {
        "kind": "message",
        "role": "user",
        "messageId": "m-1",
        "parts": [{ "type": "text", "text": "hello" }]
      },
      "metadata": { "resourceId": "agent-0123456789abcdef" }
    }
  }'
```

## 3. A2A 数据平面

### 3.1 Agent Card

`GET /.well-known/agent.json` 与 `GET /a2a/agent-card` 返回同一张卡。发现保持公开，但只宣告
调用者有权读取的记录：受限资源不会因为一次匿名请求而暴露。

```json
{
  "name": "agenthub",
  "description": "A2A interconnection platform for model, agent, mcp, skill and cli resources.",
  "url": "http://localhost:3500",
  "version": "dev",
  "protocolVersion": "1.0.0",
  "capabilities": {
    "streaming": true,
    "pushNotifications": true,
    "stateTransitionHistory": true
  },
  "defaultInputModes": ["text"],
  "defaultOutputModes": ["text", "data"],
  "skills": [],
  "authentication": { "schemes": ["bearer"] },
  "provider": { "organization": "ariacompute" },
  "documentationUrl": "http://localhost:3500/healthz"
}
```

`skills` 由已发布记录聚合而来；`url` 取自请求的 scheme 与 Host（代理后记得传
`X-Forwarded-Proto`）。`version` 在未打版本戳的构建里是 `dev`，发布构建由 `make stamp` 注入。

### 3.2 JSON-RPC 端点

`POST /a2a` 承载全部方法，请求体上限 1 MiB：

```json
{ "jsonrpc": "2.0", "id": 1, "method": "message/send", "params": { } }
```

成功应答 `{ "jsonrpc": "2.0", "id": 1, "result": … }`；协议级失败应答
`{ "jsonrpc": "2.0", "id": 1, "error": { "code": -32602, "message": "invalid_params" } }`。
`error.message` 是**机器码**而不是自然语言，客户端据此分支与本地化。

**任务失败仍然是 HTTP 200**：读 `result.status.state`，不要看状态行。只有信封本身不合法
（解析失败、版本不对、方法不存在）才返回 400/404。

### 3.3 方法

| 方法 | 作用 | 参数 | 结果 |
| --- | --- | --- | --- |
| `message/send` | 跑一轮并等到终态；同一 `contextId` 继续同一段对话 | `{ message, configuration?, metadata? }` | `Task` |
| `message/stream` | 同一轮，过程中以 SSE 帧流出 | `{ message, configuration?, metadata? }` | SSE 帧序列 |
| `tasks/get` | 读取任务及历史 | `{ id, taskId?, historyLength?, metadata? }` | `Task` |
| `tasks/cancel` | 取消仍在运行的任务 | `{ id, taskId?, historyLength?, metadata? }` | `Task` |
| `tasks/resume` | 回答停在 `input-required` 的任务 | `{ id, taskId?, message, metadata? }` | `Task` |
| `tasks/pushNotification/set` | 登记任务回调 | `{ taskId, id?, pushNotificationConfig? }` | `PushNotificationConfig` |
| `tasks/pushNotification/get` | 读取已登记的回调 | `{ id, taskId? }` | `PushNotificationConfig` |

`id` 与 `taskId` 互为别名，两个都传时 `id` 优先（推通知方法里 `taskId` 优先）。
`AGENTHUB_A2A_LEGACY_METHODS=true`（默认）时额外接受 v0.1 别名：
`tasks/send` → `message/send`，`tasks/sendSubscribe` → `message/stream`。

`configuration` 可调 `acceptedOutputModes`、`historyLength`、`blocking` 与内联的
`pushNotification`。`metadata` 中的 `resourceId`（也接受 `resource_id` / `resource`）选择本次
调用路由到的资源；省略时由消息内容解析。

`metadata` 里另有两个 MCP 专用字段，只对 `message/send` 与 `message/stream` 生效：
`mcpTool` 点名一条 MCP 记录里的某个工具，`mcpArgs` 给出它的参数对象（逐字转发，不补键）。
工具名必须在记录的 `kind_config.mcp.tool_allowlist` 内，否则调用在 `tools/call` 发出**之前**
就以 `-32007 sandbox_policy_denied` 拒绝，服务端一次都不会被问；`mcpTool` 为空或不是字符串时
回落到旧形状——第一个允许的工具加 `{"query": <消息文本>}`。

谁能点名由**可见性**决定，而不是这份 `metadata`：对一条 `published` 的 MCP 记录，匿名 A2A
对端也能点名其白名单里的任意工具，**写工具同样包括在内**（发布即允许调用）。`restricted`
记录仍要求调用者获得授权，否则 `-32006 resource_not_found`。

### 3.4 参数与形状

**Message**

```json
{
  "kind": "message",
  "role": "user",
  "messageId": "m-1",
  "contextId": "thread-9c1f4d2a6b8e0357",
  "parts": [
    { "type": "text", "text": "hello" },
    { "type": "data", "data": { "lang": "zh" } }
  ],
  "metadata": { "resourceId": "agent-0123456789abcdef" }
}
```

`parts[].type` 取 `text` / `file` / `data`；`file` 携带内联字节或 URI，`data` 携带结构化对象。

**Task**

```json
{
  "kind": "task",
  "id": "task-ff5eba3cefe2be87",
  "contextId": "thread-9c1f4d2a6b8e0357",
  "status": {
    "state": "completed",
    "timestamp": "2026-01-30T08:00:00Z",
    "message": { "role": "agent", "parts": [{ "type": "text", "text": "…" }] }
  },
  "artifacts": [
    { "artifactId": "agent.a2a-0", "name": "agent.a2a", "parts": [{ "type": "data", "data": { } }] }
  ],
  "history": [{ "role": "user", "parts": [{ "type": "text", "text": "…" }] }],
  "resourceId": "agent-0123456789abcdef"
}
```

状态机：`submitted → working → input-required → completed | failed | canceled`。
`input-required` 会无限期等待，用 `tasks/resume` 加同一个任务 id 续接。

### 3.5 流式事件

`message/stream` 返回 `text/event-stream`。每个帧的 `data` 都是一个带 JSON-RPC 信封的
A2A 事件；`event` 名为：

| 事件名 | 载荷 |
| --- | --- |
| `task_status_update` | 状态推进，含 `final` 标记 |
| `task_artifact_update` | 一段产物，`lastChunk` 表示该产物结束 |
| `message` | agent 的中间消息 |
| `task_span_update` | 追踪片段（`/a2a/stream` 回放时发送） |
| `error` | 运行中或运行前的拒绝，载荷是 JSON-RPC 错误对象 |

流在终态状态帧（`completed` / `failed` / `canceled`）或 `input-required` 处结束，
**没有 `[DONE]` 哨兵帧**。空闲时服务端每 15 秒发一个 `: keep-alive` 注释帧。

`GET /a2a/stream?task=<id>&since=<seq>` 是控制台辅助端点（需要 `tasks:read`），回放既有事件
后继续跟随；它发送的是不带 JSON-RPC 信封的纯事件帧。

### 3.6 推送通知

`tasks/pushNotification/set` 为任务登记回调；服务端在状态变化时 POST 到该地址。
`GET` 返回已登记配置。`AGENTHUB_PUSH_ENABLED=false` 时该能力关闭，
`AGENTHUB_PUSH_SECRET` 用于给回调签名。

### 3.7 鉴权与可见性

- 发现（Agent Card）公开。
- `message/send` / `message/stream` 允许匿名调用，但只能触达**已发布**的记录；受限记录需要
  授权，否则以 `-32006 resource_not_found` 拒绝（不泄露存在性）。
- `metadata.mcpTool` / `mcpArgs` 不参与可见性判定：能调哪些工具由记录的 `tool_allowlist` 把守，
  谁能不能调由可见性判定。两条合起来意味着一条已发布的 MCP 记录对匿名对端开放其白名单内的
  全部工具——包括写工具。
- 审计行的 `taskId` 只写 hub 解析出的任务号，调用方在 `message.taskId` 里声明的值不采信：那是
  运控库关联会话事件的键，不能由未经校验的报文指定。
- 匿名调用没有 owner，委派时只读取**实例语料**（`owner_id = ''`），并把它前置到发往目标
  agent 的 prompt；见 §4.16「知识语料与注入」。
- `tasks/get`、`tasks/cancel`、`tasks/resume` 与推通知方法要求调用者身份，匿名时返回
  `-32009 unauthenticated`。
- 任务对其他人的 id 一律报“不存在”，A2A 契约里没有“禁止访问”这一状态。

### 3.8 JSON-RPC 错误码

| code | message | 含义 |
| --- | --- | --- |
| `-32700` | `parse_error` | 报文不是合法 JSON（HTTP 400） |
| `-32600` | `invalid_request` | 信封不合法，例如 `jsonrpc` 不是 `"2.0"`（HTTP 400） |
| `-32601` | `method_not_found` | 未知方法（HTTP 404） |
| `-32602` | `invalid_params` | 参数缺失、类型错误或含未知字段 |
| `-32603` | `internal_error` | 服务端内部错误 |
| `-32001` | `task_not_found` | 任务不存在或不可见 |
| `-32002` | `task_not_cancelable` | 任务已进入终态 |
| `-32003` | `push_notification_not_supported` | 实例关闭了推送 |
| `-32004` | `unsupported_operation` | 该资源类型不支持此操作 |
| `-32005` | `invalid_state_transition` | 当前状态不允许该转换 |
| `-32006` | `resource_not_found` | 目标资源不存在或不可见 |
| `-32007` | `resource_unreachable` | 资源完全没有应答 |
| `-32008` | `task_not_resumable` | 任务不在 `input-required` |
| `-32009` | `unauthenticated` | 该操作需要会话或密钥 |

## 4. 控制面端点

控制台自身使用的控制面。标为 `public` 的路由无需会话；标为 `session` 的路由只需登录、
不校验权限码；其余路由需要会话 Cookie（或 API 密钥）加“权限”列标明的权限。

删除的回答与读取一致：读不到的 id 一律 `404`——已经没了和是别人的是同一个答案，控制台把
它当作“已经删掉了”，因此删除可以安全重试。

### 4.1 服务地址

控制台、A2A 端点与全部控制面路径共用同一个监听器。下面是默认地址，旁边的环境变量可覆盖
该端口；compose 还会把开发用数据库发布到自己的宿主端口。

```text
http://localhost:3500          AGENTHUB_HTTP_PORT (default)
localhost:5434                 POSTGRES_PORT (compose development database only)
```

### 4.2 协议

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/.well-known/agent.json` | `public` | A2A Agent Card，发现的起点。 | — | `AgentCard { name, description, url, version, protocolVersion, capabilities, skills[] }` |
| `GET` | `/a2a/agent-card` | `public` | 同一张卡，另一个路径。 | — | `AgentCard` |
| `POST` | `/a2a` | `public` | 承载全部 A2A 方法的同一个 JSON-RPC 2.0 端点。 | `{ jsonrpc: "2.0", id, method: "message/send", params }` | `{ jsonrpc: "2.0", id, result } \| { jsonrpc: "2.0", id, error: { code, message } }` |
| `GET` | `/a2a/stream` | `tasks:read` — 查看任务 | 单个任务的 server-sent events。 | `?task=<id>&since=<seq>` | `text/event-stream, keep-alive every 15s` |

### 4.3 认证

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/auth/config` | `public` | 登录页可以提供哪些方式。 | — | `{ providers: [{ name }], password, registrationOpen, configured }` |
| `POST` | `/api/auth/register` | `public` | 注册开放时创建账号。 | `{ email, password, name }` | `{ user } — 201` |
| `POST` | `/api/auth/login` | `public` | 用邮箱和密码换取会话 cookie。 | `{ email, password }` | `{ user } and a session cookie` |
| `POST` | `/api/auth/logout` | `session` | 注销当前会话。 | — | `204, no body` |
| `GET` | `/api/auth/me` | `session` | 你是谁，以及你被允许做什么。 | — | `{ user: { id, email, name, isOwner, roles, groups }, permissions: [] }` |
| `GET` | `/api/auth/sessions` | `session` | 列出全部会话 | — | `{ sessions: [{ id, createdAt, expiresAt, lastSeenAt, current }] }` |
| `DELETE` | `/api/auth/sessions/{id}` | `session` | 删除其中一条会话 | — | `204, no body` |
| `GET` | `/api/auth/oauth/{provider}` | `public` | 开始一次 OAuth 往返。 | — | `302 to the provider, PKCE + state` |
| `GET` | `/api/auth/oauth/{provider}/callback` | `public` | 完成往返并回到控制台。 | — | `302 to the console with a session cookie` |

### 4.4 资源

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/resources` | `resources:read` — 查看资源 | 列出全部资源 | `?kind=&q=&namespace=&status=&discoverable=&limit=&offset=` | `{ resources: [Entry], counts: { kind }, health: { state }, total, limit, offset }` |
| `POST` | `/api/resources` | `resources:write` — 变更资源 | 在资源中新建一条 | `{ kind, name, display_name?, endpoint?, transport?, namespace?, kind_config? }` | `Entry — 201` |
| `POST` | `/api/resources/batch` | `resources:read` — 查看资源 | 按 id 一次读取多条记录；读不到的 id 以 missing 返回。 | `{ ids: [string] } — up to 100, duplicates dropped, order preserved` | `{ resources: [Entry], missing: [id] }` |
| `GET` | `/api/resources/{id}` | `resources:read` — 查看资源 | 按 id 读取其中一条资源 | — | `Entry` |
| `GET` | `/api/resources/{id}/manual` | `resources:read` — 查看资源 | 返回技能记录所指向的 SKILL.md 原文，并附拉取方覆盖本地副本前用于比对的 SHA-256。 | — | `{ resource_id, name, version, title, content, bytes, sha256 }`；无手册 404，超过 256 KiB 413，端点不可达 502 |
| `PUT` | `/api/resources/{id}` | `resources:write` — 变更资源 | 整体替换其中一条资源 | `Entry — the path id wins over the body` | `Entry` |
| `DELETE` | `/api/resources/{id}` | `resources:write` — 变更资源 | 删除其中一条资源 | — | `204, no body` |
| `POST` | `/api/resources/{id}/health` | `resources:write` — 变更资源 | 手工写入一个健康值。 | `{ health }` | `{ health }` |
| `POST` | `/api/resources/{id}/probe` | `resources:write` — 变更资源 | 立即实测该资源并保存测到的结果。 | — | `{ id, health, probed, reason? }` |
| `GET` | `/api/resources/{id}/mcp/tools` | `resources:read` — 查看资源 | 列出 MCP 服务实际公布的工具，并使用记录指定的凭据访问。 | — | `{ id, tools: [{ name, description, inputSchema }] }` |
| `POST` | `/api/resources/{id}/status` | `registry:curate` — 批准、拒绝与弃用记录 | 让一条记录沿审批状态机前进一步。 | `{ status, reason? }` | `Entry` |
| `GET` | `/api/resources/{id}/distribution` | `resources:read` — 查看资源 | 读取某个智能体资源可获得的能力包：绑定的 MCP 服务与技能手册，由服务端解析。 | — | `{ agent_id, agent_name, mcp: [{ id, name, namespace, transport, url?, command?, args?, tool_allowlist, auth_schemes, env_keys, health }], skills: [{ id, name, version, triggers, steps, tools, docs }], missing: [id], unresolved: [ref], truncated? }` |
| `POST` | `/api/resources/{id}/distribution` | `resources:write` — 变更资源 | 把该能力包作为任务下发给智能体；返回的任务即下发记录。 | `{}` | `Task { resourceId, history[0].metadata = { resourceId, distribution: true }, history[0].parts = [{ type: "text" }, { type: "data", data: { type: "agenthub.distribution", distribution: Distribution } }] }` |

模型资源的凭证支持两种互斥方式：`kind_config.model.api_key_env` 只保存环境变量名，值由服务端调用时读取；或者在写请求中提交只写字段 `kind_config.model.api_key`（设置/替换）或 `clear_api_key: true`（清除），服务端用 `AGENTHUB_ENCRYPTION_KEY` 加密后存入 `resources.model_api_key_ciphertext`，不进入 `kind_config`。`kind_config.model.api_key_mode` 可显式声明鉴权模式：`env`（使用环境变量；更新时清除已保存的直接密钥）或 `direct`（必须提交 `api_key`，或更新时保留已保存的直接密钥）；`direct` 缺密钥、与 `api_key_env` 并存、用于 mock 模式或携带 `clear_api_key` 都返回 `400 invalid_kind_config`，未知取值同样拒绝。省略 `api_key_mode` 保留旧客户端语义：提交 `api_key` 视为 `direct`。只有 `kind=model` 的记录允许写入凭据；非 model 记录携带 `model.api_key` 也会返回 `invalid_kind_config`。`api_key` 与 `api_key_env` 不可同时填写；保存非空 `api_key_env` 会清除已保存的直接密钥。更新时省略 `api_key` 表示保留原密钥。所有读取响应只返回派生的 `kind_config.model.api_key_configured`，永不回显密钥。未配置加密密钥时提交直接密钥返回 `503 credential_encryption_unavailable`。备份包含密文，恢复实例须使用相同的 `AGENTHUB_ENCRYPTION_KEY`。

**信任边界（技能手册）**：`file://` 端点只校验前缀，项目没有「技能根目录」配置——记录可以指向
宿主上的任意目录，服务端把其中名为 `SKILL.md` 的文件逐字返回，文件名是唯一约束。建记录要
`resources:write`（operator 角色即有），拉正文要 `resources:read` 且记录可见。也就是说，**凡能写资源的人都能让服务读宿主上任意 SKILL.md**，再由任一有读权限且可见的调用方取走。这不是任意文件
读取（其他文件名不会被返回），但它确实是一条新增的读取面：部署者须自行判断这条信任边界——只把
可信主体授予 `resources:write`，并用运行账号的文件系统权限收窄服务可读目录。若要收口，应引入显式的
技能根目录配置（记录端点必须落在其下），而不是依赖隐含约定。

绑定写在智能体自身：`kind_config.agent.mcp` 与 `.skills` 存的是资源 id，因此一次 `PUT` 仍然
描述整条记录。同一份能力包有三条交付路径——本 `GET` 供运行时在启动时拉取，`message/send` 与
`message/stream` 的 `agenthub.distribution` 键随调用附带，同路径的 `POST` 则把它作为任务下发。
包内只含调用者有权看到的记录：引用存在但无权查看的进 `missing`，没有对应记录的进
`unresolved`。环境变量的值永不离开服务端——`mcp` 绑定只携带键名——过长的技能文档会被裁剪并
标记 `truncated`。

`GET .../mcp/tools` 返回服务端真正公布的工具，供运行时按真实 `inputSchema` 注册，而不是替
通用工具猜参数；凭据来自记录的 `credential_env`，值只在调用时从进程环境读取。它只支持
Streamable HTTP：stdio 记录需要一次独立租约，因此与 legacy SSE 一样以 `invalid_transport`
拒绝；非 MCP 记录以 `invalid_kind` 拒绝。连不上或答不出 `tools/list` 时返回
`resource_unreachable`，绝不退化成空列表——「无法列出」与「没有工具」必须是两件事。

出站请求的 `Accept` 同时声明 `application/json` 与 `text/event-stream`，这是 MCP Streamable
HTTP 规范对客户端的要求（两种类型都要列、都要能读）。因此服务端可以回一个纯 JSON-RPC 报文，
也可以把同一个报文作为 SSE 的 `data:` 帧发出，两种应答使用同一套解析：取到第一个带 `id` 与
`result`/`error` 的 JSON-RPC **响应**帧即结束读取，其前的通知帧与注释心跳跳过，也不等流关闭
（规范允许服务端在应答后继续持有该流）。服务端两者都不给时按 `resource_unreachable` 处理，
不会被当成「没有工具」。

### 4.5 命名空间

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/registries` | `registries:manage` — 管理命名空间 | 列出全部命名空间 | — | `{ registries: [{ id, name, description?, auto_approve }] }` |
| `POST` | `/api/registries` | `registries:manage` — 管理命名空间 | 在命名空间中新建一条 | `{ id, name, description?, auto_approve }` | `Namespace — 201` |
| `PUT` | `/api/registries/{id}` | `registries:manage` — 管理命名空间 | 整体替换其中一条命名空间 | `Namespace` | `Namespace` |
| `DELETE` | `/api/registries/{id}` | `registries:manage` — 管理命名空间 | 删除其中一条命名空间 | — | `204, no body` |
| `GET` | `/api/registries/approvals` | `registry:curate` — 批准、拒绝与弃用记录 | 等待审批人处理的记录。 | — | `{ records: [Entry], total }` |

### 4.6 上游注册中心

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/registry-sources` | `sources:manage` — 管理上游注册中心与同步 | 列出全部上游注册中心 | `?namespace=` | `{ sources: [{ id, namespace, kind, name, url, enabled, last_sync_at? }] }` |
| `POST` | `/api/registry-sources` | `sources:manage` — 管理上游注册中心与同步 | 在上游注册中心中新建一条 | `{ namespace, kind, name, url, auth_scheme?, enabled? }` | `RegistrySource — 201` |
| `PUT` | `/api/registry-sources/{id}` | `sources:manage` — 管理上游注册中心与同步 | 整体替换其中一条上游注册中心 | `RegistrySource` | `RegistrySource` |
| `DELETE` | `/api/registry-sources/{id}` | `sources:manage` — 管理上游注册中心与同步 | 删除其中一条上游注册中心 | — | `204, no body` |
| `POST` | `/api/registry-sources/{id}/sync` | `sources:manage` — 管理上游注册中心与同步 | 立即拉取一个上游注册中心。 | — | `{ status, imported, updated, skipped, total, error?, at }` |

### 4.7 任务

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/tasks` | `tasks:read` — 查看任务 | 列出全部任务 | — | `{ tasks: [Task] }` |
| `GET` | `/api/tasks/{id}` | `tasks:read` — 查看任务 | 按 id 读取其中一条任务 | — | `Task` |
| `GET` | `/api/tasks/{id}/spans` | `tasks:read` — 查看任务 | 单个任务的追踪片段。 | — | `{ spans: [{ id, taskId, label, startAt, endAt?, durationMs, status }] }` |
| `GET` | `/api/tasks/{id}/events` | `tasks:read` — 查看任务 | 回访一个任务的事件流。 | `?since=<seq>` | `text/event-stream of task_status_update \| task_artifact_update \| message \| task_span_update` |
| `POST` | `/api/tasks/{id}/cancel` | `tasks:write` — 取消与恢复任务 | 取消仍在运行的任务。 | — | `Task` |
| `POST` | `/api/tasks/{id}/resume` | `tasks:write` — 取消与恢复任务 | 回答正在等待输入的任务。 | `{ id, message, metadata? }` | `Task` |
| `DELETE` | `/api/tasks` | `tasks:write` — 取消与恢复任务 | 删除已结束的任务记录，仍在进行的运行会保留。 | — | `{ deleted, kept }` |

### 4.8 导出

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/export/mcp` | `resources:read` — 查看资源 | 把全部已批准记录导出为 MCP 服务描述。 | — | `{ servers: [{ name, endpoint, transport, capabilities, health }] }` |
| `GET` | `/api/export/agent-card` | `resources:read` — 查看资源 | 已批准记录聚合出的 Agent Card。 | — | `AgentCard` |

### 4.9 用户

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/users` | `users:manage` — 管理用户 | 列出全部用户 | `?q=` | `{ users: [{ id, email, name, status, isOwner, roles, groups }] }` |
| `POST` | `/api/users` | `users:manage` — 管理用户 | 在用户中新建一条 | `{ email, password, name, status?, roles[], groups[] }` | `{ user } — 201` |
| `GET` | `/api/users/{id}` | `users:manage` — 管理用户 | 按 id 读取其中一条用户 | — | `{ user }` |
| `PUT` | `/api/users/{id}` | `users:manage` — 管理用户 | 整体替换其中一条用户 | `{ email?, name?, password?, status?, roles[]?, groups[]? }` | `{ user }` |
| `DELETE` | `/api/users/{id}` | `users:manage` — 管理用户 | 删除其中一条用户 | — | `204, no body` |
| `DELETE` | `/api/users/{id}/sessions` | `sessions:manage` — 吊销会话 | 吊销某个用户的全部会话。 | — | `204, no body` |

删除用户是软删除：用户行会被保留，以便以它命名的审计记录、任务与授权得以留存，同时吊销其
全部活跃会话，使已删除的身份无法继续工作。账户的 `status` 变为 `deleted`——这与可逆的
`disabled`（停用）不同。启用与停用通过 `PUT /api/users/{id}` 在 `active` 与 `disabled` 之间
切换；被软删除的账户也可用同样的方式重新启用。

### 4.10 角色、用户组与授权

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/permissions` | `roles:manage` — 管理用户组与角色 | 列出全部权限 | — | `{ permissions: [{ code, description }] }` |
| `GET` | `/api/roles` | `roles:manage` — 管理用户组与角色 | 列出全部角色 | — | `{ roles: [{ id, name, description, builtin, permissions[] }] }` |
| `POST` | `/api/roles` | `roles:manage` — 管理用户组与角色 | 在角色中新建一条 | `{ name, description?, permissions[] }` | `{ role } — 201` |
| `PUT` | `/api/roles/{id}` | `roles:manage` — 管理用户组与角色 | 整体替换其中一条角色 | `Role` | `{ role }` |
| `DELETE` | `/api/roles/{id}` | `roles:manage` — 管理用户组与角色 | 删除其中一条角色 | — | `204, no body` |
| `GET` | `/api/groups` | `roles:manage` — 管理用户组与角色 | 列出全部用户组 | — | `{ groups: [{ id, name, description, roles[] }] }` |
| `POST` | `/api/groups` | `roles:manage` — 管理用户组与角色 | 在用户组中新建一条 | `{ name, description?, roles[] }` | `{ group } — 201` |
| `PUT` | `/api/groups/{id}` | `roles:manage` — 管理用户组与角色 | 整体替换其中一条用户组 | `{ name?, description?, roles[]? }` | `{ group }` |
| `DELETE` | `/api/groups/{id}` | `roles:manage` — 管理用户组与角色 | 删除其中一条用户组 | — | `204, no body` |
| `GET` | `/api/grants` | `grants:manage` — 管理资源授权 | 列出全部授权 | `?resource=` | `{ grants: [{ id, resourceId, principalKind, principalId, level }] }` |
| `POST` | `/api/grants` | `grants:manage` — 管理资源授权 | 在授权中新建一条 | `{ resourceId, principalKind: "user"\|"group", principalId, level: "read"\|"write" }` | `{ grant } — 201` |
| `DELETE` | `/api/grants/{id}` | `grants:manage` — 管理资源授权 | 删除其中一条授权 | — | `204, no body` |

内置角色（`role-viewer` / `role-operator` / `role-admin`）不可删除，但可以改权限。
用户组携带角色，成员自动继承；组同时可作为资源授权的授予对象。传 `roles: []` 表示清空，
省略该字段表示保持不变。

### 4.11 备份

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/backups` | `backups:manage` — 管理数据库检查点 | 备份是否开启，以及全部检查点。 | — | `{ enabled, reason?, engine?, nextRun?, activeTasks, checkpoints: [], keepLast, maxAgeDays }` |
| `POST` | `/api/backups` | `backups:manage` — 管理数据库检查点 | 立即打一个检查点。 | `{ label? }` | `{ checkpoint } — 201` |
| `GET` | `/api/backups/schedule` | `backups:manage` — 管理数据库检查点 | 读取检查点计划。 | — | `{ schedule: { mode, enabled, intervalSec, dailyTime, timezone, cronExpr, keepLast, maxAgeDays, nextRun? } }` |
| `PUT` | `/api/backups/schedule` | `backups:manage` — 管理数据库检查点 | 保存检查点计划。 | `{ mode, enabled, intervalSec, dailyTime, timezone, cronExpr, keepLast, maxAgeDays }` | `{ schedule }` |
| `GET` | `/api/backups/{id}` | `backups:manage` — 管理数据库检查点 | 按 id 读取其中一条检查点 | — | `{ id, kind, engine, status, sizeBytes, rowCount, checksum, createdAt }` |
| `DELETE` | `/api/backups/{id}` | `backups:manage` — 管理数据库检查点 | 删除其中一条检查点 | — | `204, no body` |
| `GET` | `/api/backups/{id}/download` | `backups:manage` — 管理数据库检查点 | 下载一个检查点归档。 | — | `application/gzip` |
| `POST` | `/api/backups/{id}/restore` | `backups:manage` — 管理数据库检查点 | 恢复一个检查点；confirm 需回显其 id。 | `{ confirm } — must echo the checkpoint id` | `{ checkpoint }` |

检查点只携带应用表：检查点目录与只追加审计账本既不导出也不被清空，因此一次回退既保留归档
自身的记录，也保留它周围的审计轨迹。内置引擎以一条 TRUNCATE 清空 schema，所以带
BEFORE TRUNCATE 触发器的表会被 `backup_table_guarded` 拒绝——存在这类表时请改用 pg_dump 引擎。

### 4.12 API 密钥

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/api-keys` | `session` | 列出 API 密钥。持有 apikeys:manage 者可查看全部，其他人只能查看自己的。 | — | `{ apiKeys: [{ id, name, prefix, scopes, createdAt, lastUsedAt, expiresAt, revoked }] }` |
| `POST` | `/api/api-keys` | `session` | 创建密钥。令牌仅返回一次且不会存储；权限范围不得超过你可授予的权限。 | `{ name, scopes[], userId?, expiresInDays? }` | `{ apiKey, token } — 201, token shown once` |
| `GET` | `/api/api-keys/{id}` | `session` | 获取你自己的某个密钥，或（持有 apikeys:manage 时）任意密钥。 | — | `{ apiKey }` |
| `PUT` | `/api/api-keys/{id}` | `session` | 重命名、设置过期时间，或替换你可管理的密钥的权限范围。 | `{ name?, scopes[], expiresAt? }` | `{ apiKey }` |
| `DELETE` | `/api/api-keys/{id}` | `session` | 吊销密钥。它将立即停止认证，但会保留记录以供审计。 | — | `204, no body` |

### 4.13 运维

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/healthz` | `public` | 存活状态、版本，以及这个构建由什么构成。 | — | `{ status, version, commit, buildNote, protocolVersion, resources, health, tasks, methods[], auth, database } — 503 when the database is down` |

`auth` 取 `session` / `anonymous` / `disabled`；`database` 取 `up` / `down` / `unknown`。
数据库探测失败时整体返回 503，但 `status` 字段仍为 `ok`（进程活着，依赖不健康）。

### 4.14 协作

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/workspace` | `resources:read` — 查看资源 | 已审批（可发现）agent 与近期任务活动的聚合视图。 | — | `{ agents: [Entry], activity: [{ id, resourceId, state, updatedAt }] }` |
| `GET` | `/api/threads` | `tasks:read` — 查看任务 | 列出调用者拥有的线程。 | — | `{ threads: [Thread] }` |
| `POST` | `/api/threads` | `tasks:write` — 取消与恢复任务 | 创建调用者拥有的线程。 | `{ title?, participants?: [resourceId] }` | `Thread — 201` |
| `GET` | `/api/threads/{id}` | `tasks:read` — 查看任务 | 读取线程及其消息历史。 | — | `{ thread, messages: [Message] }` |
| `DELETE` | `/api/threads/{id}` | `tasks:write` — 取消与恢复任务 | 删除调用者拥有的线程；消息历史随外键级联一并删除。 | — | `204 \| 404 not_found` |
| `POST` | `/api/threads/{id}/messages` | `tasks:write` — 取消与恢复任务 | 追加一条消息；每个 @mention 经 A2A 委派给对应 agent（Hub.Send），以任务 id 关联。 | `{ body, mentions?: [resourceId] }` | `{ message, delegated: [taskId], failed: [resourceId] } — 201` |
| `DELETE` | `/api/threads/{id}/messages` | `tasks:write` — 取消与恢复任务 | 清空某个自有线程的全部消息；线程、参与者与任务保留。 | — | `204 \| 404 not_found` |
| `GET` | `/api/threads/{id}/events` | `tasks:read` — 查看任务 | SSE：先回访历史，再跟随被委派任务并落库 agent 回复。 | — | `text/event-stream of { thread.message, thread.agent }` |
| `GET` | `/api/channels` | `tasks:read` — 查看任务 | 列出全部通道 | — | `Channel[]` |
| `POST` | `/api/channels` | `tasks:write` — 取消与恢复任务 | 在通道中新建一条 | `{ kind, name, enabled, config, signingKeyEnv, threadId }` | `Channel — 201` |
| `GET` | `/api/channels/{id}` | `tasks:read` — 查看任务 | 按 id 读取其中一条通道 | — | `Channel` |
| `PUT` | `/api/channels/{id}` | `tasks:write` — 取消与恢复任务 | 更新通道的名称、启用状态、配置、签名密钥或绑定线程。 | `{ name?, enabled, config?, signingKeyEnv?, threadId? }` | `Channel` |
| `DELETE` | `/api/channels/{id}` | `tasks:write` — 取消与恢复任务 | 删除其中一条通道 | — | `204 \| 404 channel_not_found` |
| `GET` | `/api/channels/{id}/deliveries` | `tasks:read` — 查看任务 | 列出全部投递 | — | `ChannelMessage[]` |
| `POST` | `/api/channels/{id}/webhook` | `public` | 入站 webhook：校验签名，按外部引用去重，再将消息转发到绑定线程。 | `raw provider payload (verified by signature)` | `ChannelMessage \| 200 (deduplicated)` |
| `POST` | `/api/channels/{id}/deliver` | `tasks:write` — 取消与恢复任务 | 出站投递：经 SSRF 安全客户端把消息发往通道的 config.target_url，并回显 Provider 原始响应（状态码 + 截断后的响应体）。 | `{ "message": "string" }` | `DeliverResult { status, raw }` |
| `POST` | `/api/channels/{id}/deliveries/{did}/retry` | `tasks:write` — 取消与恢复任务 | 重试一条从未送达的出向回执：原地翻成 delivered，不新增行。 | — | `DeliverResult { status, raw } \| 404 delivery_not_found \| 409 delivery_not_retryable \| 502 delivery_failed (the receipt stays retryable)` |
| `GET` | `/api/connectors` | `resources:read` — 查看资源 | 列出全部连接器 | — | `ConnectorView[] { id, name, endpoint, transport, policy, health }` |
| `PUT` | `/api/connectors/{id}/policy` | `resources:write` — 变更资源 | 设置约束外部调用的策略：off、ask_first 或 allowed。 | `{ policy: "off" \| "ask_first" \| "allowed" }` | `ConnectorView` |
| `GET` | `/api/connectors/{id}/actions` | `resources:read` — 查看资源 | 列出全部动作 | — | `{ id, policy, actions: [{ name, description }] }` |
| `POST` | `/api/connectors/{id}/actions` | `resources:write` — 变更资源 | 运行连接器动作；off 拒绝，allowed 立即执行，ask_first 挂起一个待人工批准的 input-required 任务。 | `{ action, args? }` | `Task \| 202 (ask_first parks an input-required task)` |
| `GET` | `/api/connectors/approvals` | `tasks:read` — 查看任务 | 列出被 ask_first 策略挂起的连接器动作，等待人工批准或拒绝。 | — | `ConnectorApprovalView[] { taskId, resourceId, connector, action, args, requestedBy, createdAt }` |
| `POST` | `/api/connectors/approvals/{id}/approve` | `tasks:write` — 取消与恢复任务 | 批准挂起的动作：任务恢复，连接器按挂起时的参数执行一次。 | `{ args? }` | `Task \| 404 connector_approval_not_found \| 409 connector_approval_closed` |
| `POST` | `/api/connectors/approvals/{id}/reject` | `tasks:write` — 取消与恢复任务 | 拒绝挂起的动作：任务取消，不执行任何动作。 | — | `Task \| 404 connector_approval_not_found \| 409 connector_approval_closed` |
| `POST` | `/api/threads/{id}/audio` | `tasks:write` — 取消与恢复任务 | 上传语音片段；转写为文字后作为语音消息委派，并将 agent 回复附为 TTS 音频。 | `multipart/form-data; first file part is the audio clip` | `{ transcript, taskId? }` |

线程与消息对象使用 Go 字段名（`ID`、`Title`、`OwnerID`、`Participants`、`CreatedAt`、
`UpdatedAt`；消息另有 `AuthorType`、`AuthorID`、`Body`、`TaskID`、`ResourceID`、`Origin`），
与控制面其余 camelCase 字段不同，客户端需按此读取。

**通道类型与签名**：`kind` 取 `slack` / `teams` / `telegram` / `sms`。签名密钥**不入库**，
`signingKeyEnv` 只存环境变量名，验签时现读：

| 类型 | 校验方式 |
| --- | --- |
| `slack` | `X-Slack-Signature: v0=hex(HMAC-SHA256("v0:" + X-Slack-Request-Timestamp + ":" + body))`，时间戳偏差超过 5 分钟拒绝 |
| `teams` | `Authorization: HMAC <hex>`，对原始 body 做 HMAC-SHA256 |
| `telegram` | `X-Telegram-Bot-Api-Secret-Token` 与密钥常量时间比较 |
| `sms` | 仅出站；入站以 `channel_signature_missing` 拒绝 |

签名缺失/错误/时间戳过期分别返回 `channel_signature_missing`、`channel_signature_invalid`、
`channel_timestamp_expired`（均为 401）。`externalRef` 是幂等键，重复投递返回 200 而不新增行。

**连接器策略**：`off` 拒绝一切外部调用；`allowed` 直接执行；`ask_first` 把动作挂起为
`input-required` 任务并进入审批队列。批准时任务恢复、按挂起参数执行一次；拒绝时任务取消。
审批队列由挂起的任务派生，不存在没有任务支撑的审批行。

### 4.15 共享文件

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/files` | `tasks:read` — 查看任务 | 列出全部文件 | — | `{ files: File[], maxBytes, backend }` |
| `POST` | `/api/files` | `tasks:write` — 取消与恢复任务 | 以调用者身份上传单个文件（multipart，取第一个文件分片）；写入前先校验大小上限与 sha256 摘要。 | `multipart/form-data; first file part is the body` | `File \| 413 file_too_large \| 415 file_unsupported \| 503 files_disabled` |
| `GET` | `/api/files/{id}` | `tasks:read` — 查看任务 | 按 id 读取其中一条文件 | — | `File { id, name, mime, size, sha256, backend, createdAt } \| 404 file_not_found` |
| `GET` | `/api/files/{id}/content` | `tasks:read` — 查看任务 | 以附件形式下载已存的字节；支持 Range 请求，大文件可断点续传。 | — | `bytes (Content-Disposition: attachment, Range supported) \| 404 file_not_found \| 502 file_store_error` |
| `DELETE` | `/api/files/{id}` | `tasks:write` — 取消与恢复任务 | 删除其中一条文件 | — | `204 \| 404 file_not_found` |

存储后端由实例配置：默认本地磁盘，也可切到 S3 兼容后端。`AGENTHUB_FILES_STORE=off` 时上传与
列举都返回 `503 files_disabled`，这是受支持的配置，不是故障。下载路由返回字节而非 JSON，
不做 Accept 协商，也不套 `{"code":...}` 信封——出错时仍返回 JSON 错误体。

### 4.16 能力（计算机、调度、知识）

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/computers` | `resources:read` — 查看资源 | 列出全部计算机 | — | `Computer[] { id, ownerId, agentId, kind(browser\|shell\|screen), sessionRef, status, lastAction, createdAt }` |
| `POST` | `/api/computers` | `resources:write` — 变更资源 | 在计算机中新建一条 | `{ agentId, kind?(browser\|shell\|screen), sessionRef?, status?, lastAction? } — unknown kind falls back to browser` | `Computer — 201` |
| `GET` | `/api/computers/{id}` | `resources:read` — 查看资源 | 按 id 读取其中一条计算机 | — | `Computer \| 404 computer_not_found` |
| `DELETE` | `/api/computers/{id}` | `resources:write` — 变更资源 | 删除其中一条计算机 | — | `204 — terminates the sandbox lease first, then drops the card \| 404 computer_not_found` |
| `GET` | `/api/schedules` | `tasks:read` — 查看任务 | 列出全部调度 | — | `Schedule[] { id, goal, trigger(manual\|cron\|event), cronExpr, enabled, nextRun, lastRunAt, lastStatus }` |
| `POST` | `/api/schedules` | `tasks:write` — 取消与恢复任务 | 在调度中新建一条 | `{ goal(required), trigger?(manual\|cron\|event), cronExpr?, enabled? } — empty goal is 400 schedule_invalid` | `Schedule — 201` |
| `GET` | `/api/schedules/{id}` | `tasks:read` — 查看任务 | 按 id 读取其中一条调度 | — | `Schedule \| 404 schedule_not_found` |
| `PUT` | `/api/schedules/{id}` | `tasks:write` — 取消与恢复任务 | 整体替换其中一条调度 | `{ goal?, trigger?, cronExpr?, enabled? }` | `Schedule \| 404 schedule_not_found` |
| `DELETE` | `/api/schedules/{id}` | `tasks:write` — 取消与恢复任务 | 删除其中一条调度 | — | `204 \| 404 schedule_not_found` |
| `GET` | `/api/knowledge` | `resources:read` — 查看资源 | 列出全部知识库（分页） | `?agentId=&limit=&offset=` — `limit` 0（默认）为全量、单页上限 200 | `{ chunks: [Knowledge { id, agentId, ownerId?, chunkText, sourceRef, createdAt }], total, limit, offset } \| 400 bad_request \| 503 feature_unavailable` |
| `POST` | `/api/knowledge` | `resources:write` — 变更资源 | 在知识库中新建一条 | `{ agentId(≤64), chunkText(≤16 KiB), sourceRef(≤256) } — 1 MiB body cap; empty or oversized fields are 400 knowledge_invalid` | `Knowledge + injectionTruncated + corpusChunks + injectionPosition — 201 \| 503 feature_unavailable` |
| `DELETE` | `/api/knowledge/{id}` | `resources:write` — 变更资源 | 删除其中一条知识库 | — | `204 \| 404 knowledge_not_found \| 503 feature_unavailable` |

计算机关联的沙盒租约在删除卡片前先终止——卡片是控制台的展示，租约才是真正在跑的环境。
`feature_unavailable`（503）表示该能力未装配，与 `sandbox_unsupported`（409，已装配但宿主机
跑不了）是两种不同的答案。

#### 知识语料与注入（F14.4）

`knowledge_ref` 指向某个 agent 的语料。片段按 `agent_id + owner_id` 归属：`owner_id` 取调用者
身份（`identity.Owner`），不从请求体取；平台 owner 写入的是**实例语料**（`owner_id = ''`），
它属于实例而不是某个账户的私有桶。

委派时，目标 agent 绑定的语料会前置到本次运行的 prompt，前缀为 `Reference context:`，且不写入
`thread_messages`。覆盖五条委派面：

- 线程文本（`POST /api/threads/{id}/messages` 的 @mention 与直接委派）；
- 语音转写（`POST /api/threads/{id}/audio`）；
- 通道 webhook（按**线程属主**读取语料，而不是没有会话的外部发送者）；
- 入站 A2A `message/send` 与 `message/stream`（只改写单个文本 part；文件 part 与多 part 消息原样保留）；
- Router 执行器（在 brief 之后注入，避免语料把工单指令挤出 brief 上限）。

注入预算：每条片段 ≤ 2 KiB、单个 prompt 合计 ≤ 8 KiB，按 rune 边界裁剪；发生裁剪时在块末追加
`… (truncated)`。8 KiB 只计片段正文与片段之间的分隔符，不含 `Reference context:` 前缀与
`… (truncated)` 标记（两者合计约 35 字节），所以实际注入块可达约 8.2 KiB。

语料按 `created_at DESC, id DESC` 倒序消费（**新片段优先**）：`created_at` 是事务时间戳，同一事务内
写入的多条会并列，由 `id` 兜底，所以读回顺序是确定的（注入器与 `injectionPosition` 用的是同一个
排序）。单条超过 2 KiB 的片段被裁剪后，剩余预算继续用于更早的片段——一条超限片段不会让其它片段
整体消失；只有当正文与分隔符合计超过 8 KiB 时，最早写入的片段才被丢弃，最后一条可能只保留开头
部分。

写入面接受 ≤ 16 KiB 的 `chunkText`，但超过 2 KiB 的部分不会进入 prompt——要把整段资料注入，请按
≤ 2 KiB 分片写入。`POST` 的 201 响应给出 `injectionTruncated`（本条单条就超过 2 KiB，不覆盖合计
8 KiB 的整包裁剪）、`corpusChunks`（该语料对该写入者可见的片段数）与 `injectionPosition`（本条在
倒序消费中的位置，1 = 最新）。这两个数由计数与序号查询直接得出，写入路径不读回片段正文。
`injectionPosition` 是**写入那一刻的快照**而不是保证：之后再写一条，本条的位置会后移；它也不表示
本条一定进入 prompt——是否进入仍取决于各条大小。取值为 0 的情况分两种：语料读取失败时
`corpusChunks` 与 `injectionPosition` 都是 0；语料能读、但这次读回里没有本条（例如写入后立刻被
删除）时 `corpusChunks` 保留真实计数、`injectionPosition` 为 0——计数是真的，位置已经不存在。
语料缺失、persona 为空或读取失败时静默跳过，不阻断发送。

**列出语料是分页的**：`GET /api/knowledge?agentId=&limit=&offset=`。`limit` 为 0（默认）时返回
该过滤集的全部行（分页之前的答案）；一页最多 200 行，`limit` 非数字、为负或超过 200、`offset`
为负时返回 `400 bad_request`。响应是 `{ chunks, total, limit, offset }`：`total` 描述整个过滤集
而不是本页（调用方据此渲染「1–N / 总数」并知道何时停止翻页），`offset` 越过末尾返回空页
（`chunks: []`）而不是错误，`limit`/`offset` 按解析后的值回显。顺序与注入一致
（`created_at DESC, id DESC`），所以同一时间戳写入的多条也不会在页边界重复或漏掉。
每条的 `createdAt` 是**秒级**的 RFC3339 字符串，同一秒内写入的多条在响应里时间戳相同；
它们之间的先后只能看 `id`（排序的第二键），不能拿 `createdAt` 自行重排或当作游标。
**响应形状已变更**：该端点过去返回裸数组 `Knowledge[]`，现在返回上面的对象，调用方改读 `chunks`；
不传 `limit` 时仍然拿到全部行，只是多了一层键。

**归属与匿名调用**：注入按运行的身份读语料——登录调用者、通道 webhook 的线程属主、Router
工单的 owner。匿名 A2A 调用没有 owner，只读取**实例语料**（`owner_id = ''`）；因此平台 owner
通过 `POST /api/knowledge` 写入的实例语料，会随每一次匿名调用的 prompt 一起发往目标 agent 的
上游端点。实例语料应视为“可能随匿名委派离开平台”的资料，不要写入只应留在平台内的内容。

### 4.17 执行沙盒

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/sandboxes` | `resources:read` — 查看资源 | 列出全部租约 | — | `{ leases: Lease[], default: Profile, live: boolean } — every lease the caller has held, newest first, terminated ones included; Lease { id, ownerId, resourceId, scope, provider, runtime?, nodeId?, state, ref?, profile, createdAt, renewedAt, expiresAt, execs, lastExitCode, lastCommand? }` |
| `GET` | `/api/sandboxes/{id}` | `resources:read` — 查看资源 | 按 id 读取其中一条租约 | — | `{ lease: Lease, execs: ExecRecord[] } — the last 50 executions; someone else's lease reads as 404 sandbox_not_found` |
| `GET` | `/api/sandboxes/stats` | `resources:read` — 查看资源 | 水位：活跃租约、待执行作业、在线节点、最近执行、上次清扫。 | — | `{ activeLeases, pendingJobs, onlineNodes, recentExecs, lastSweepAt, sweeps, reclaimed, lastError? }` |
| `GET` | `/api/sandboxes/events` | `resources:read` — 查看资源 | SSE：从 `since` 回放，随后实时跟随租约与作业事件。 | `?since=<seq>` | `text/event-stream, event name sandbox_event` |
| `POST` | `/api/sandboxes/{id}/exec` | `resources:write` — 变更资源 | 在租约内执行一条命令，不经过 shell：argv 直接 exec，输出截断，回执进审计。 | `{ command(required), args?, stdin?, dir?, env?, timeoutMs? } — 1 MiB body cap; argv is exec-ed directly, never through a shell` | `ExecResult { exitCode, stdout?, stderr?, truncated, durationMs, provider, ref?, receipt? } \| 400 sandbox_policy_denied \| 409 sandbox_lease_lost \| 504 sandbox_timeout` |
| `POST` | `/api/sandboxes/{id}/renew` | `resources:write` — 变更资源 | 把租约续到实例 TTL 上限；已过期或已终止的租约无法复活。 | — | `Lease \| 409 sandbox_lease_lost (expired, terminated, or past the instance TTL)` |
| `DELETE` | `/api/sandboxes/{id}` | `resources:write` — 变更资源 | 删除其中一条租约 | — | `204, no body \| 404 sandbox_not_found` |
| `GET` | `/api/sandbox-providers` | `resources:read` — 查看资源 | 列出全部沙盒提供方 | — | `{ providers: ProviderInfo[], groups: [{ layer, providers }], layers: Layer[], default: string }` |
| `POST` | `/api/sandbox-providers/refresh` | `resources:write` — 变更资源 | 重新探测所有运行时，新装的容器引擎无需重启即可出现。 | — | `same shape as GET /api/sandbox-providers` |
| `GET` | `/api/sandbox-nodes` | `resources:read` — 查看资源 | 列出全部执行节点 | — | `{ nodes: Node[], waiters, pollHint } — Node { id, ownerId, name, apiKeyId?, capabilities?, status, lastSeenAt, createdAt }` |
| `POST` | `/api/sandbox-nodes` | `resources:write` — 变更资源 | 按 id 注册节点；同一 id 再次注册是更新而非新增。 | `{ id(required, 1-64 of [A-Za-z0-9._-]), name?, capabilities? } — 64 KiB body cap` | `Node \| 400 bad_request \| 404 sandbox_not_found (that id belongs to someone else)` |
| `DELETE` | `/api/sandbox-nodes/{id}` | `resources:write` — 变更资源 | 删除其中一条执行节点 | — | `204, no body \| 404 sandbox_not_found` |
| `POST` | `/api/sandbox-nodes/{id}/heartbeat` | `tasks:write` — 取消与恢复任务 | 节点心跳；响应带回下一次取任务的长轮询提示。 | — | `{ node: Node, pollHint } \| 404 sandbox_not_found` |
| `GET` | `/api/sandbox-nodes/{id}/jobs` | `tasks:write` — 取消与恢复任务 | 长轮询取下一个作业：等待窗口内队列为空则返回 204。 | `?wait=<seconds> — default 25, capped at 60` | `Job \| 204 when the queue stays empty for the whole wait` |
| `POST` | `/api/sandbox-nodes/{id}/jobs/{job}` | `tasks:write` — 取消与恢复任务 | 把已完成的作业回传服务端；error 非空即记为失败。 | `{ exitCode, stdout?, stderr?, truncated?, durationMs?, receipt?, error? } — 1 MiB body cap` | `{ ok: true } \| 404 sandbox_not_found` |

执行节点的注册与吊销是运维动作（`resources:write`），节点协议本身（心跳、长轮询、结果回传）
用节点自己的 API 密钥认证并要求 `tasks:write`。没有单独的节点凭据需要签发或轮换。

`exec` 是“直接执行”，不是路由任务：手动探测不进入调度器统计。命令按精确名白名单匹配、
argv 直接 exec（绝不拼 shell），输出截断，超时会终止整个进程组。

### 4.18 调度器

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `POST` | `/api/schedules/{id}/run` | `tasks:write` — 取消与恢复任务 | 不等 cron 到点，立即触发一次调度 | — | `Trigger — 202, needs AGENTHUB_ROUTER_ENABLED=true` |
| `GET` | `/api/router/stats` | `tasks:read` — 查看任务 | 水位：待判定队列、手中工单、本批数量、已跑节拍。 | — | `Stats { pending, queued, runningTickets, waiting, batchSize, passes, lastPassAt, subscribers, streams, live }` |
| `GET` | `/api/router/triggers` | `tasks:read` — 查看任务 | 列出全部触发 | `?source=&disposition=&thread=&ticket=&limit=` | `{ triggers: Trigger[] }` |
| `POST` | `/api/router/triggers` | `tasks:write` — 取消与恢复任务 | 在触发中新建一条 | `{ source?(manual\|cron\|thread\|channel), sourceId?, threadId?, kind?, body?, explicit?, meta? }` | `Trigger — 202; 同一 \`source\` + \`sourceId\` 的再次投递回答 200 { duplicate: true }`（`sourceId` 就是幂等键，不随时间窗口变化） |
| `GET` | `/api/router/triggers/{id}` | `tasks:read` — 查看任务 | 按 id 读取其中一条触发 | — | `Trigger \| 404 router_trigger_not_found` |
| `GET` | `/api/router/tickets` | `tasks:read` — 查看任务 | 列出全部工单 | `?state=&open=true&limit=` | `{ tickets: Ticket[] }` |
| `GET` | `/api/router/tickets/{id}` | `tasks:read` — 查看任务 | 按 id 读取其中一条工单 | — | `TicketDetail { ticket, subscriptions, assignments, decisions, trigger } \| 404 router_ticket_not_found` |
| `POST` | `/api/router/tickets/{id}/cancel` | `tasks:write` — 取消与恢复任务 | 结束该工单并停止它启动的任务。 | — | `TicketDetail \| 404 / 409 router_ticket_closed` |
| `POST` | `/api/router/tickets/{id}/handback` | `tasks:write` — 取消与恢复任务 | 执行者把一条触发交回队列，等另一个执行者接手。 | `{ triggerId(required), reason? } — one hand-back per trigger` | `{ requeued: true } \| 409 router_handback_exhausted` |
| `DELETE` | `/api/router/threads/{id}/subscription` | `tasks:write` — 取消与恢复任务 | 取消该会话上的全部订阅。 | — | `204, no body \| 404 router_thread_not_found` |
| `GET` | `/api/router/policies` | `tasks:read` — 查看任务 | 列出全部路由规则 | — | `{ policies: Policy[] } — mode(off\|candidate\|request_only), allow, keywords, quietStart, quietEnd, resource` |
| `PUT` | `/api/router/policies/{source}` | `tasks:write` — 取消与恢复任务 | 整体替换其中一条路由规则 | `{ mode(off\|candidate\|request_only), allow?, keywords?, quietStart?, quietEnd?, resource? }` | `Policy \| 400 router_policy_invalid` |
| `POST` | `/api/router/passes` | `tasks:write` — 取消与恢复任务 | 不等下一个节拍，立即推进一轮调度。 | — | `{ kicked: true } — 202` |
| `GET` | `/api/router/events` | `tasks:read` — 查看任务 | SSE：先从 `since` 回放，再实时跟随调度器。 | `?since=<seq>&subject=` | `text/event-stream, event name router_event` |

调度器未装配时，这一组端点返回 `503 feature_unavailable`，而不是 404：端点存在，是实例没有
把调度器接进来。手动触发与 cron 触发走同一条 `Trigger → Ticket → Task` 通路，因此两者产生的
trace 可比较。

`Trigger` 的 `body` 是不可信数据，绝不会被当作指令解释；`actorId` / `actorKind` 来自认证主体
或已验签的 webhook，不来自请求体。重复投递按 `dedupKey` 去重，返回 200 与 `{ "duplicate": true }`。

### 4.19 审计

| 方法 | 路径 | 权限 | 作用 | 请求 | 响应 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/api/audit` | `audit:read` — 查看审计日志 | 列出全部审计事件 | `?from=&to=&actor=&action=&resource=&task=&source=&outcome=&q=&before=&limit=` | `{ events: AuditEvent[], stats: { total, failed, denied, written }, next }` |
| `GET` | `/api/audit/verify` | `audit:read` — 查看审计日志 | 重算该时间窗的哈希链，并指出第一处断链的行。 | `?from=&to=` | `{ ok, checked, brokenAt } — brokenAt is the first row whose hash does not link` |
| `GET` | `/api/audit/{id}` | `audit:read` — 查看审计日志 | 按 id 读取其中一条审计事件 | — | `AuditEvent { eventId, eventTime, requestId, eventSource, eventName, readOnly, actorKind, actorId, actorLabel, sourceIPAddress, httpMethod, path, resourceId, resourceKind, taskId, status, errorCode, latencyMs, userAgent, prevHash, hash }` |

审计账本是只追加的哈希链：每行携带 `prevHash` 与 `hash`，`verify` 会重算并指出第一处断链。
账本不参与备份导出与恢复，也不被 `TRUNCATE`，因此回退数据库不会抹掉审计轨迹。
A2A 调用写入的 `taskId` 是 AgentHub 任务编号，运控服务用它把 Agent 会话事件关联到同一行
（同样进入链摘要；升级前的历史行该字段为空，摘要与旧版逐字节一致，`verify` 照常通过）。
`AGENTHUB_AUDIT_ENABLED=false` 时整条链路关闭（包括 `X-Request-Id`），`AGENTHUB_AUDIT_RETENTION`
控制保留期（默认 180 天 = 4320h）。

## 5. 流式接口（SSE）约定

所有 SSE 端点共用同一套底层实现：

```http
HTTP/1.1 200 OK
Content-Type: text/event-stream
Cache-Control: no-cache
Connection: keep-alive

event: task_status_update
data: {"jsonrpc":"2.0","id":1,"result":{...}}

: keep-alive
```

- 每帧由 `event:` 与单行 `data:` 组成，`data` 是一整个 JSON 文档。
- 空闲时每 15 秒发一个 `: keep-alive` 注释；客户端应忽略注释帧。
- 断线重连用 `?since=<seq>` 回放，回放与实时帧携带同一套序号，因此不会出现空洞或重复。
- **没有 `[DONE]` 哨兵**：终态由状态帧本身表达，连接随之关闭。

| 端点 | 事件名 | 语义 |
| --- | --- | --- |
| `POST /a2a`（`message/stream`） | `task_status_update` / `task_artifact_update` / `message` / `error` | 一次运行的全过程；`data` 是 JSON-RPC 信封 |
| `GET /a2a/stream` | 上述事件 + `task_span_update` | 回放并跟随单个任务，`data` 不带 JSON-RPC 信封 |
| `GET /api/tasks/{id}/events` | `task_status_update` / `task_artifact_update` / `message` | 旧任务的事件回放 |
| `GET /api/threads/{id}/events` | `thread.message` / `thread.agent` | 先回放线程历史，再跟随被委派任务 |
| `GET /api/sandboxes/events` | `sandbox_event` | 租约与作业事件 |
| `GET /api/router/events` | `router_event` | 调度器已提交的领域事件 |

## 6. 执行沙盒

每个触达外部世界的代理动作都在租用的执行环境里运行。控制面从不在宿主进程里执行任何东西；
大脑负责决策，双手可以是容器、用户态内核、microVM、进程沙盒，或你接入的执行节点。

### 6.1 隔离层

| 隔离层 | 边界 |
| --- | --- |
| `container` | Docker 或无 root 的 podman：每个租约一个命名空间隔离的容器，只读根、tmpfs 暂存，未声明则无网络。默认项。 |
| `usermode-kernel` | runsc（gVisor）插入一层用户态内核，逃逸落在 Go 里而不是宿主内核里。 |
| `microvm` | Kata 或 Firecracker：每个租约一块真正的边界，代价是创建时要启动一次。 |
| `process` | bubblewrap、nsjail、isolate：不依赖容器运行时的命名空间与 seccomp。更轻，强度只等于宿主内核。 |
| `platform` | 托管运行时（E2B、Daytona、CubeSandbox、OpenHands）经声明式模板接入，不编译任何厂商 SDK。 |
| `remote` | 你接入的执行节点——自己机器上的 agentbuddy。服务端投递任务，节点在自己的根目录与白名单内执行。 |
| `none` | off 拒绝一切执行。什么都不跑，控制台如实显示而不会降级。 |

### 6.2 资源执行策略

会执行东西的资源（`agent` / `mcp` / `cli`）可以用 `kind_config.sandbox` 收窄实例默认值。
每个字段都可选：留空即继承运维的设定，所以资源能调低上限，却不会因为省略而抬高。
校验发生在保存记录时，而不是任务第一次撞上它时。

```json
{
  "kind": "cli",
  "name": "ruff",
  "kind_config": {
    "sandbox": {
      "provider": "docker",
      "runtime": "runsc",
      "image": "python:3.12-slim",
      "work_dir": "/srv/agenthub/work/ruff",
      "network": "none",
      "cpu": 1.5,
      "memory_mb": 512,
      "pids_limit": 128,
      "timeout_ms": 30000,
      "max_output_bytes": 262144,
      "env_allowlist": ["PATH", "HOME"],
      "args_policy": "prefix",
      "args_allowlist": ["--check", "--select"]
    }
  }
}
```

| 字段 | 含义 |
| --- | --- |
| `provider` | 覆盖实例默认的沙盒提供方 |
| `runtime` | 容器运行时：`runsc`（gVisor）或 `kata` |
| `image` | 容器镜像，留空用实例默认镜像 |
| `work_dir` | 宿主路径，必须落在 `AGENTHUB_SANDBOX_WORKDIR_ROOTS` 内 |
| `readonly_root` | 三态：省略继承只读根，只有显式 `false` 才是申请可写 |
| `network` | `none` / `egress_allowlist` / `bridge` / `platform` |
| `egress_allowlist` | 资源希望访问的主机；当前仅记录，执行上仍按 `none` |
| `cpu` / `memory_mb` / `pids_limit` | 创建租约时被夹到 `AGENTHUB_SANDBOX_MAX_*` |
| `timeout_ms` | 单次执行预算，超时以 `sandbox_timeout` 收场 |
| `max_output_bytes` | stdout/stderr 截断上限 |
| `env_allowlist` | 允许直传的环境变量**键名** |
| `args_policy` | `none` / `prefix` / `passthrough`，约束调用方给 CLI 资源追加的参数 |
| `args_allowlist` | `args_policy=prefix` 时允许的参数前缀 |
| `reuse_scope` / `idle_ttl_seconds` | 租约复用范围与空闲回收时长 |

`network` 是唯一不承诺“能通”的字段：只有 `bridge` 与 `platform` 发放连通性，
`egress_allowlist` 只是记下资源希望访问的主机，在出网代理落地之前一律按 `none` 执行。
显式申请可写根需要实例打开 `AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT`。

### 6.3 网络模式

| 模式 | 边界 |
| --- | --- |
| `none` | 完全没有网络接口。未设置或无法识别的取值也归到这里，因为拼错不能变成放行。 |
| `egress_allowlist` | 一份主机清单，保留它是为了让存量记录仍能解析。实际按 none 执行。 |
| `bridge` | NAT 出去的接口，只能出不能进。容器拿到自己的 bridge；bubblewrap 直接共享宿主网络命名空间。 |
| `platform` | 宿主运行时所谓的默认网络。容器取守护进程的 bridge；bubblewrap 直接共享宿主网络。 |

### 6.4 控制接口可用性的实例开关

| 变量 | 默认 | 影响 |
| --- | --- | --- |
| `AGENTHUB_SANDBOX_ENABLED` | `true` | `false` 时沙盒服务不装配，相关端点返回 `503 feature_unavailable` |
| `AGENTHUB_ROUTER_ENABLED` | `false` | `false` 时调度器端点返回 `503 feature_unavailable` |
| `AGENTHUB_FILES_STORE` | `off` | `off` 时文件端点返回 `503 files_disabled` |
| `AGENTHUB_AUDIT_ENABLED` | `true` | `false` 时关闭审计与 `X-Request-Id` |
| `AGENTHUB_PUSH_ENABLED` | `true` | `false` 时推通知方法不可用 |
| `AGENTHUB_A2A_LEGACY_METHODS` | `true` | `false` 时拒绝 v0.1 方法别名 |
| `AGENTHUB_SESSION_TTL` | `12h` | 会话有效期 |
| `AGENTHUB_COOKIE_SECURE` | prod 为 `true` | 会话 Cookie 是否带 `Secure` |

## 7. 错误契约

### 7.1 信封

服务端自造的错误体只有一个形状：

```json
{ "code": "sandbox_lease_lost" }
```

`code` 是稳定标识，界面的自然语言由客户端按 `code` 本地化；**服务端不返回说明文字**，
因此不要解析或展示服务端散文。例外：Go 路由层对“路径存在但方法不匹配”可能直接返回纯文本
405，这种情况没有 JSON 体；SSE 运行中的拒绝则以 `error` 事件承载 JSON-RPC 错误对象。

### 7.2 状态码与错误码

| 状态码 | 含义 | 错误码 |
| --- | --- | --- |
| `400` | Bad Request | `bad_request, weak_password, invalid_email, invalid_grant, unknown_permission, password_required, backup_schedule_invalid, restore_confirm_required, schedule_invalid, router_policy_invalid, channel_payload_invalid, connector_action_denied, audio_unsupported, sandbox_unknown_provider, api_key_name_required, api_key_invalid_scope, knowledge_invalid, empty_message, invalid_kind, invalid_health, invalid_transport, invalid_entry, invalid_kind_config, invalid_status_transition, invalid_namespace, invalid_registry_source, invalid_visibility, resource_already_exists, no_resource_available, invalid_flow` |
| `401` | Unauthorized | `unauthorized, unauthenticated, session_expired, invalid_credentials, channel_signature_missing, channel_signature_invalid, channel_timestamp_expired, api_key_expired, api_key_revoked` |
| `403` | Forbidden | `forbidden, user_disabled, builtin_role, skill_distill_disabled, channel_disabled, connector_policy_off, sandbox_disabled, sandbox_policy_denied, a2a_insufficient_scope, csrf_origin_mismatch` |
| `404` | Not Found | `not_found, resource_not_found, task_not_found, backup_not_found, computer_not_found, schedule_not_found, router_ticket_not_found, router_trigger_not_found, router_thread_not_found, channel_not_found, delivery_not_found, connector_not_found, sandbox_not_found, file_not_found, connector_approval_not_found, api_key_not_found, knowledge_not_found` |
| `405` | Method Not Allowed | `method_not_allowed` |
| `409` | Conflict | `email_taken, role_already_exists, group_already_exists, registry_sync_in_flight, backups_disabled, backup_in_progress, backup_checksum_mismatch, backup_schema_mismatch, backup_invalid_archive, backup_table_guarded, router_ticket_closed, router_handback_exhausted, router_resource_unset, delivery_not_retryable, sandbox_unsupported, sandbox_lease_lost, sandbox_capability_unavailable, connector_approval_closed` |
| `413` | Payload Too Large | `payload_too_large, audio_too_large, file_too_large` |
| `415` | Unsupported Media Type | `audio_unsupported, file_unsupported` |
| `422` | Unprocessable Entity | `audio_transcribe_failed` |
| `429` | Too Many Requests | `account_locked, sandbox_limit_reached, rate_limited` |
| `500` | Internal Server Error | `internal_error, backup_engine_failed, backup_failed, backup_interrupted, restore_failed` |
| `502` | Bad Gateway | `oauth_not_configured, oauth_state_mismatch, oauth_failed, oauth_no_email, delivery_failed, file_store_error, a2a_remote_error` |
| `503` | Service Unavailable | `backup_engine_unavailable, restore_busy, restore_in_progress, feature_unavailable, speech_disabled, sandbox_node_offline, files_disabled, credential_encryption_unavailable` |
| `504` | Gateway Timeout | `sandbox_timeout` |

`rate_limited` 由限流中间件直接写出，带 `Retry-After: 60`；`csrf_origin_mismatch` 由 CSRF
中间件直接写出，均为 `{"code":"..."}` 形状。

上游同步失败时，`POST /api/registry-sources/{id}/sync` 不会用 HTTP 错误代替结果：响应里的
`status` / `error` 字段携带 `upstream_unreachable`、`upstream_malformed`、
`upstream_credentials_missing`，调用方仍能拿到已导入的条数。

### 7.3 适配器错误码

任务执行失败时，`Task.status.message` 或事件中的 `errorCode` 可能是下列适配器码：

| 错误码 | 含义 |
| --- | --- |
| `resource_unreachable` | 资源完全没有应答。 |
| `adapter_timeout` | 调用没有在预算时间内返回。 |
| `model_provider_malformed` | 有应答，但结构无法使用。 |
| `model_provider_unauthorized` | 有应答，但拒绝了凭据。 |
| `model_provider_credential_unavailable` | 已保存的模型 API 密钥无法读取或解密；未发起上游请求。 |
| `a2a_remote_error` | 远端 agent 有应答，但拒绝了该调用。 |
| `a2a_insufficient_scope` | agent 的密钥缺少本次调用所需的权限范围。 |
| `cli_command_not_allowed` | 该命令不在允许清单内。 |
| `unknown_kind` | 这一类型没有注册适配器。 |

## 8. 维护约定

1. **新增/删除路由**：同时改 `internal/handlers/handlers.go`、
   `web/src/lib/docs-content.js`，运行 `make docs-md` 重生成 `docs/docs.md` 与
   `docs/docs_cn.md`，并在本文对应分组补一行。`TestEveryRouteIsDocumented` 会对路由表与生成
   文档做双向差集，漏写即红。
2. **新增错误码**：`internal/httputil/json.go` 加常量与状态码映射，同步
   `web/src/lib/errors.js` 的 `CODE_KEYS` 与 `web/src/lib/copy/errors-copy.js` 的 13 语，
   再补本文 7.2 表。
3. **新增权限码**：`internal/authz/authz.go` 的 `AllPermissions`、管理界面文案与迁移；
   权限码是公开词汇表，改名属于破坏性变更。
4. **A2A 契约冻结**：帧形状只在 `internal/a2a` 定义，任何层不得改写；SSE 没有哨兵帧，
   终止由终态状态事件表达。
5. **服务端保持语言无关**：HTTP 与 JSON-RPC 响应只含字段、枚举与机器码，多语言全部由客户端
   的 copy 层承担。

