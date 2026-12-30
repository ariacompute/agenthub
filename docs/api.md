# AgentHub HTTP API 参考

面向调用方与集成方的接口手册：认证方式、A2A 数据平面、全部控制面端点、流式约定与错误契约。

> 本文依据 `internal/handlers/handlers.go` 的路由注册表、`internal/authz/authz.go` 的权限码、
> `internal/httputil/json.go` 的错误码以及各 handler 的请求结构整理。
> 控制台 `/docs` 屏与 `docs/docs.md`、`docs/docs_cn.md` 由 `web/src/lib/docs-content.js`
> 生成；两边内容同源，**新增或删除路由时必须同时更新**（`TestEveryRouteIsDocumented` 会
> 对路由表与生成文档做双向差集）。本文第 1 节端点总表是手写的，另有
> `TestApiSummaryMatchesRoutes` 对它与路由注册表做双向差集并核对权限列，漏写或写错权限即红；
> §5.4.1 `q` 参数字段清单由 `TestApiResourceQueryFieldsMatchCode` 与 `registry.matches()` 双向核对。

**目录**

- [1. 端点总表](#1-端点总表)
- [2. 接口面与基础约定](#2-接口面与基础约定)
- [3. 认证与授权](#3-认证与授权)
- [4. A2A 数据平面](#4-a2a-数据平面)
- [5. 控制面端点](#5-控制面端点)
- [6. 流式接口（SSE）约定](#6-流式接口sse约定)
- [7. 执行沙盒](#7-执行沙盒)
- [8. 错误契约](#8-错误契约)
- [9. 维护约定](#9-维护约定)

## 1. 端点总表

下表是同一监听端口上全部「方法 + 路径」组合的一览，顺序与第 5 节分组明细一致；`权限` 列取
`public`（匿名）、`session`（只需登录）或第 3.4 节的权限码。逐项的请求体、响应体与边界见
第 4、5 节对应分组，错误码见第 8 节。

| 方法 | 路径 | 权限 | 用途 |
| --- | --- | --- | --- |
| `GET` | `/.well-known/agent.json` | `public` | A2A Agent Card，发现的起点 |
| `GET` | `/a2a/agent-card` | `public` | 同一张 Agent Card，另一个路径 |
| `POST` | `/a2a` | `public` | 承载全部 A2A 方法的 JSON-RPC 2.0 端点 |
| `GET` | `/a2a/stream` | `tasks:read` | 单个任务事件的 SSE 回放与跟随 |
| `GET` | `/api/auth/config` | `public` | 登录页可以提供哪些方式 |
| `POST` | `/api/auth/register` | `public` | 注册开放时创建账号 |
| `POST` | `/api/auth/login` | `public` | 用邮箱和密码换取会话 Cookie |
| `POST` | `/api/auth/logout` | `session` | 注销当前会话 |
| `GET` | `/api/auth/me` | `session` | 当前身份与权限 |
| `GET` | `/api/auth/sessions` | `session` | 列出全部会话 |
| `DELETE` | `/api/auth/sessions/{id}` | `session` | 删除其中一条会话 |
| `GET` | `/api/auth/oauth/{provider}` | `public` | 发起一次 OAuth 往返 |
| `GET` | `/api/auth/oauth/{provider}/callback` | `public` | 完成往返并回到控制台 |
| `GET` | `/api/resources` | `resources:read` | 列出全部资源 |
| `POST` | `/api/resources` | `resources:write` | 在资源中新建一条 |
| `POST` | `/api/resources/batch` | `resources:read` | 按 id 一次读取多条记录 |
| `GET` | `/api/resources/{id}` | `resources:read` | 按 id 读取其中一条资源 |
| `GET` | `/api/resources/{id}/manual` | `resources:read` | 读取技能记录的 `SKILL.md` 原文 |
| `PUT` | `/api/resources/{id}` | `resources:write` | 整体替换其中一条资源 |
| `DELETE` | `/api/resources/{id}` | `resources:write` | 删除其中一条资源 |
| `POST` | `/api/resources/{id}/health` | `resources:write` | 手工写入一个健康值 |
| `POST` | `/api/resources/{id}/probe` | `resources:write` | 立即实测该资源并保存结果 |
| `GET` | `/api/resources/{id}/mcp/tools` | `resources:read` | 列出 MCP 服务实际公布的工具 |
| `POST` | `/api/resources/{id}/status` | `registry:curate` | 让一条记录沿审批状态机前进一步 |
| `GET` | `/api/resources/{id}/distribution` | `resources:read` | 读取某个 agent 可获得的能力包 |
| `POST` | `/api/resources/{id}/distribution` | `resources:write` | 把能力包作为任务下发给 agent |
| `GET` | `/api/registries` | `registries:manage` | 列出全部命名空间 |
| `POST` | `/api/registries` | `registries:manage` | 在命名空间中新建一条 |
| `PUT` | `/api/registries/{id}` | `registries:manage` | 整体替换其中一条命名空间 |
| `DELETE` | `/api/registries/{id}` | `registries:manage` | 删除其中一条命名空间 |
| `GET` | `/api/registries/approvals` | `registry:curate` | 等待审批人处理的记录 |
| `GET` | `/api/registry-sources` | `sources:manage` | 列出全部上游注册中心 |
| `POST` | `/api/registry-sources` | `sources:manage` | 在上游注册中心中新建一条 |
| `PUT` | `/api/registry-sources/{id}` | `sources:manage` | 整体替换其中一条上游注册中心 |
| `DELETE` | `/api/registry-sources/{id}` | `sources:manage` | 删除其中一条上游注册中心 |
| `POST` | `/api/registry-sources/{id}/sync` | `sources:manage` | 立即拉取一个上游注册中心 |
| `POST` | `/api/registry-sources/{id}/prune` | `sources:manage` | 清理该源已导入、但上游载荷中不再存在的记录 |
| `GET` | `/api/tasks` | `tasks:read` | 列出全部任务 |
| `GET` | `/api/tasks/{id}` | `tasks:read` | 按 id 读取其中一条任务 |
| `GET` | `/api/tasks/{id}/spans` | `tasks:read` | 单个任务的追踪片段 |
| `GET` | `/api/tasks/{id}/events` | `tasks:read` | 回访单个任务的事件流（SSE） |
| `POST` | `/api/tasks/{id}/cancel` | `tasks:write` | 取消仍在运行的任务 |
| `POST` | `/api/tasks/{id}/resume` | `tasks:write` | 回答等待输入的任务 |
| `DELETE` | `/api/tasks` | `tasks:write` | 删除已结束的任务记录 |
| `GET` | `/api/export/mcp` | `resources:read` | 把已批准记录导出为 MCP 服务描述 |
| `GET` | `/api/export/agent-card` | `resources:read` | 已批准记录聚合出的 Agent Card |
| `GET` | `/api/users` | `users:manage` | 列出全部用户 |
| `POST` | `/api/users` | `users:manage` | 在用户中新建一条 |
| `GET` | `/api/users/{id}` | `users:manage` | 按 id 读取其中一条用户 |
| `PUT` | `/api/users/{id}` | `users:manage` | 整体替换其中一条用户 |
| `DELETE` | `/api/users/{id}` | `users:manage` | 删除其中一条用户 |
| `DELETE` | `/api/users/{id}/sessions` | `sessions:manage` | 吊销某个用户的全部会话 |
| `GET` | `/api/permissions` | `roles:manage` | 列出全部权限 |
| `GET` | `/api/roles` | `roles:manage` | 列出全部角色 |
| `POST` | `/api/roles` | `roles:manage` | 在角色中新建一条 |
| `PUT` | `/api/roles/{id}` | `roles:manage` | 整体替换其中一条角色 |
| `DELETE` | `/api/roles/{id}` | `roles:manage` | 删除其中一条角色 |
| `GET` | `/api/groups` | `roles:manage` | 列出全部用户组 |
| `POST` | `/api/groups` | `roles:manage` | 在用户组中新建一条 |
| `PUT` | `/api/groups/{id}` | `roles:manage` | 整体替换其中一条用户组 |
| `DELETE` | `/api/groups/{id}` | `roles:manage` | 删除其中一条用户组 |
| `GET` | `/api/grants` | `grants:manage` | 列出全部授权 |
| `POST` | `/api/grants` | `grants:manage` | 在授权中新建一条 |
| `DELETE` | `/api/grants/{id}` | `grants:manage` | 删除其中一条授权 |
| `GET` | `/api/backups` | `backups:manage` | 备份是否开启，以及全部检查点 |
| `POST` | `/api/backups` | `backups:manage` | 立即打一个检查点 |
| `GET` | `/api/backups/schedule` | `backups:manage` | 读取检查点计划 |
| `PUT` | `/api/backups/schedule` | `backups:manage` | 保存检查点计划 |
| `GET` | `/api/backups/{id}` | `backups:manage` | 按 id 读取其中一条检查点 |
| `DELETE` | `/api/backups/{id}` | `backups:manage` | 删除其中一条检查点 |
| `GET` | `/api/backups/{id}/download` | `backups:manage` | 下载一个检查点归档 |
| `POST` | `/api/backups/{id}/restore` | `backups:manage` | 恢复一个检查点 |
| `GET` | `/api/api-keys` | `session` | 列出 API 密钥 |
| `POST` | `/api/api-keys` | `session` | 创建密钥，令牌只返回一次 |
| `GET` | `/api/api-keys/{id}` | `session` | 读取某个密钥 |
| `PUT` | `/api/api-keys/{id}` | `session` | 重命名、设置过期或替换权限范围 |
| `DELETE` | `/api/api-keys/{id}` | `session` | 吊销密钥 |
| `GET` | `/healthz` | `public` | 存活状态、构建戳、运行时版本与依赖状态 |
| `GET` | `/api/workspace` | `resources:read` | 已审批 agent 与近期任务活动的聚合视图 |
| `GET` | `/api/threads` | `tasks:read` | 列出调用者拥有的线程 |
| `POST` | `/api/threads` | `tasks:write` | 创建调用者拥有的线程 |
| `GET` | `/api/threads/{id}` | `tasks:read` | 读取线程及其消息历史 |
| `DELETE` | `/api/threads/{id}` | `tasks:write` | 删除线程及消息历史 |
| `POST` | `/api/threads/{id}/messages` | `tasks:write` | 追加消息，@mention 经 A2A 委派 |
| `DELETE` | `/api/threads/{id}/messages` | `tasks:write` | 清空某个线程的全部消息 |
| `GET` | `/api/threads/{id}/events` | `tasks:read` | 回放线程历史并跟随委派任务（SSE） |
| `GET` | `/api/channels` | `tasks:read` | 列出全部通道 |
| `POST` | `/api/channels` | `tasks:write` | 在通道中新建一条 |
| `GET` | `/api/channels/{id}` | `tasks:read` | 按 id 读取其中一条通道 |
| `PUT` | `/api/channels/{id}` | `tasks:write` | 更新通道 |
| `DELETE` | `/api/channels/{id}` | `tasks:write` | 删除其中一条通道 |
| `GET` | `/api/channels/{id}/deliveries` | `tasks:read` | 列出全部投递 |
| `POST` | `/api/channels/{id}/webhook` | `public` | 入站 webhook：验签、去重、转发到线程 |
| `POST` | `/api/channels/{id}/deliver` | `tasks:write` | 出站投递并回显 Provider 原始响应 |
| `POST` | `/api/channels/{id}/deliveries/{did}/retry` | `tasks:write` | 重试一条未送达的出向回执 |
| `GET` | `/api/connectors` | `resources:read` | 列出全部连接器 |
| `PUT` | `/api/connectors/{id}/policy` | `resources:write` | 设置外部调用策略 |
| `GET` | `/api/connectors/{id}/actions` | `resources:read` | 列出全部动作 |
| `POST` | `/api/connectors/{id}/actions` | `resources:write` | 运行连接器动作 |
| `GET` | `/api/connectors/approvals` | `tasks:read` | 列出待人工批准的连接器动作 |
| `POST` | `/api/connectors/approvals/{id}/approve` | `tasks:write` | 批准挂起的动作 |
| `POST` | `/api/connectors/approvals/{id}/reject` | `tasks:write` | 拒绝挂起的动作 |
| `POST` | `/api/threads/{id}/audio` | `tasks:write` | 上传语音片段并委派转写结果 |
| `GET` | `/api/files` | `tasks:read` | 列出全部文件 |
| `POST` | `/api/files` | `tasks:write` | 上传单个文件 |
| `GET` | `/api/files/{id}` | `tasks:read` | 按 id 读取其中一条文件元数据 |
| `GET` | `/api/files/{id}/content` | `tasks:read` | 下载已存字节，支持 Range |
| `DELETE` | `/api/files/{id}` | `tasks:write` | 删除其中一条文件 |
| `GET` | `/api/computers` | `resources:read` | 列出全部计算机 |
| `POST` | `/api/computers` | `resources:write` | 在计算机中新建一条 |
| `GET` | `/api/computers/{id}` | `resources:read` | 按 id 读取其中一条计算机 |
| `DELETE` | `/api/computers/{id}` | `resources:write` | 删除其中一条计算机 |
| `GET` | `/api/schedules` | `tasks:read` | 列出全部调度 |
| `POST` | `/api/schedules` | `tasks:write` | 在调度中新建一条 |
| `GET` | `/api/schedules/{id}` | `tasks:read` | 按 id 读取其中一条调度 |
| `PUT` | `/api/schedules/{id}` | `tasks:write` | 整体替换其中一条调度 |
| `DELETE` | `/api/schedules/{id}` | `tasks:write` | 删除其中一条调度 |
| `GET` | `/api/knowledge` | `resources:read` | 列出全部知识库（分页） |
| `POST` | `/api/knowledge` | `resources:write` | 在知识库中新建一条 |
| `DELETE` | `/api/knowledge/{id}` | `resources:write` | 删除其中一条知识库 |
| `GET` | `/api/sandboxes` | `resources:read` | 列出全部租约 |
| `GET` | `/api/sandboxes/{id}` | `resources:read` | 按 id 读取租约及最近执行记录 |
| `GET` | `/api/sandboxes/stats` | `resources:read` | 沙盒水位统计 |
| `GET` | `/api/sandboxes/events` | `resources:read` | 租约与作业事件（SSE） |
| `POST` | `/api/sandboxes/{id}/exec` | `resources:write` | 在租约内直接 exec 一条命令 |
| `POST` | `/api/sandboxes/{id}/renew` | `resources:write` | 续租到实例 TTL 上限 |
| `DELETE` | `/api/sandboxes/{id}` | `resources:write` | 删除其中一条租约 |
| `GET` | `/api/sandbox-providers` | `resources:read` | 列出全部沙盒提供方 |
| `POST` | `/api/sandbox-providers/refresh` | `resources:write` | 重新探测所有运行时 |
| `GET` | `/api/sandbox-nodes` | `resources:read` | 列出全部执行节点 |
| `POST` | `/api/sandbox-nodes` | `resources:write` | 按 id 注册执行节点 |
| `DELETE` | `/api/sandbox-nodes/{id}` | `resources:write` | 删除其中一条执行节点 |
| `POST` | `/api/sandbox-nodes/{id}/heartbeat` | `tasks:write` | 节点心跳并取长轮询提示 |
| `GET` | `/api/sandbox-nodes/{id}/jobs` | `tasks:write` | 长轮询取下一个作业 |
| `POST` | `/api/sandbox-nodes/{id}/jobs/{job}` | `tasks:write` | 回传已完成的作业 |
| `POST` | `/api/schedules/{id}/run` | `tasks:write` | 不等 cron，立即触发一次调度 |
| `GET` | `/api/router/stats` | `tasks:read` | 调度器水位 |
| `GET` | `/api/router/triggers` | `tasks:read` | 列出全部触发 |
| `POST` | `/api/router/triggers` | `tasks:write` | 在触发中新建一条 |
| `GET` | `/api/router/triggers/{id}` | `tasks:read` | 按 id 读取其中一条触发 |
| `GET` | `/api/router/tickets` | `tasks:read` | 列出全部工单 |
| `GET` | `/api/router/tickets/{id}` | `tasks:read` | 按 id 读取工单详情 |
| `POST` | `/api/router/tickets/{id}/cancel` | `tasks:write` | 结束工单并停止它启动的任务 |
| `POST` | `/api/router/tickets/{id}/handback` | `tasks:write` | 把触发交回队列 |
| `DELETE` | `/api/router/threads/{id}/subscription` | `tasks:write` | 取消该会话上的全部订阅 |
| `GET` | `/api/router/policies` | `tasks:read` | 列出全部路由规则 |
| `PUT` | `/api/router/policies/{source}` | `tasks:write` | 整体替换其中一条路由规则 |
| `POST` | `/api/router/passes` | `tasks:write` | 不等节拍，立即推进一轮调度 |
| `GET` | `/api/router/events` | `tasks:read` | 调度器领域事件（SSE） |
| `GET` | `/api/audit` | `audit:read` | 列出全部审计事件 |
| `GET` | `/api/audit/verify` | `audit:read` | 重算哈希链并指出第一处断链 |
| `GET` | `/api/audit/{id}` | `audit:read` | 按 id 读取其中一条审计事件 |

控制台静态页 `GET /`（及其余未命中路径回退 `index.html`）由 `mux.Handle("/", …)` 提供，不在
上表之内。`session` 与 `public` 是登录状态而非权限码：owner 隐含全部权限码。上表须与
`internal/handlers/handlers.go` 的路由注册表及第 4、5 节分组明细保持同步；新增或删除路由时
一并更新，避免与 `TestEveryRouteIsDocumented` 的检查口径偏离。

## 2. 接口面与基础约定

控制台、A2A 端点与全部控制面路径共用**同一个**监听器，没有独立的端口或子域名。
本节给出基址、报文、请求 ID、分页与状态码的公共约定；逐端点的请求字段、响应形状与失败口径
见第 4、5 节，错误码词表见第 8 节。

### 2.1 监听地址

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `AGENTHUB_HTTP_PORT` | `3500` | HTTP 监听端口；基址 `http://localhost:3500` |
| `POSTGRES_PORT` | `5434` | compose 开发数据库映射到宿主机的端口，仅供本地开发 |
| `X-Forwarded-Proto` | 无 | 请求头；反代终止 TLS 时置为 `https`，告诉服务端原始协议 |

反向代理终止 TLS 时，服务端据 `X-Forwarded-Proto: https` 生成 Agent Card 的 `url`、判断是否
下发 HSTS，并决定 `Secure` Cookie 是否可写（见 §3.1、§7.4）。

### 2.2 三个接口面

| 接口面 | 路径 | 用途 |
| --- | --- | --- |
| A2A 数据平面 | `GET /.well-known/agent.json`、`GET /a2a/agent-card`、`POST /a2a`、`GET /a2a/stream` | 智能体发现与任务编排，JSON-RPC 2.0；逐端点见 §5.2、协议语义见 §4 |
| 控制面 | `/api/*` | 控制台使用的注册、治理、协作、运维接口；逐端点见 §5.3–§5.19 |
| 运维 | `GET /healthz` | 存活状态、构建戳、运行时版本与依赖状态；逐端点见 §5.13 |
| 控制台静态页 | `GET /`、`GET /<任意路径>` | `backend/static`，未命中的路径回退 `index.html`；匿名可读，不在端点总表内 |

### 2.3 报文约定

| 约定 | 行为 |
| --- | --- |
| 字段名 | 一律 camelCase；少数历史记录字段除外，见各端点响应示例 |
| 请求体上限 | 通用 `Decode` 为 1 MiB；登录/注册 4 KiB；策略、handback 与节点注册 64 KiB；超过为 `400 bad_request` |
| 未知字段 | 解码器使用 `DisallowUnknownFields`，多传一个字段即 `400 bad_request`；客户端升级字段前先确认服务端已支持 |
| 时间 | RFC 3339 字符串，UTC，例如 `2026-01-30T08:00:00Z` |
| `kind` 枚举 | `model` / `agent` / `mcp` / `skill` / `cli` / `custom` |
| `status` 枚举 | `draft` / `pending` / `approved` / `rejected` / `deprecated` |
| `health` 枚举 | `healthy` / `degraded` / `unhealthy` / `unknown` |
| `visibility` 枚举 | `restricted` / `public` |
| 空响应 | `204 No Content` 表示成功且没有报文；创建类返回 `201`；调度注入与“立即执行”返回 `202 Accepted` |

### 2.4 请求 ID 与审计

| 约定 | 行为 |
| --- | --- |
| `X-Request-Id` | 调用方传入则沿用，否则由服务端生成；每个响应都带 |
| 审计关联 | `X-Request-Id` 同时写入审计账本，用它把一次调用与 `GET /api/audit`（§5.19）中的记录对上 |
| 审计默认 | 开启；由 `AGENTHUB_AUDIT_ENABLED` 控制（见 §7.4） |
| 不记录 | 密码、令牌、Cookie 与请求/响应体；路径中的敏感片段会被脱敏 |

### 2.5 分页与筛选

`GET /api/resources`（§5.4）使用服务端分页：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `limit` | 否 | `0`（全部） | 上限 200 |
| `offset` | 否 | `0` | 跳过条数，超出总数返回空页而不是错误 |

响应中的 `total` 是**过滤后全集**的大小，`counts` / `health` 描述的是目录概览而非当前页：
按 `kind` 筛选时它们仍统计其它类型，否则标签页会显示成 0。
其它列表端点多数只接受 `limit` 或专用游标（见各自小节），不做统一分页。

### 2.6 状态码与空响应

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

状态码对应的机器码清单见 §8.2；本节只说明「何时出现」，不在两处重复错误码。

## 3. 认证与授权

控制面的每条路由要么 `public`（匿名可读）、要么 `session`（只需登录），要么在会话或 API 密钥
之上再校验 §3.4 的权限码；owner 隐含全部权限。凭据的创建与吊销见 §5.3、§5.12、§5.9。

### 3.1 会话

`POST /api/auth/login`（§5.3）成功后下发 `agenthub_session` Cookie：

| 字段 | 取值 | 缺省 |
| --- | --- | --- |
| `HttpOnly` | 是 | 固定 |
| `SameSite` | `Lax` | 固定 |
| `Secure` | `AGENTHUB_COOKIE_SECURE` | `AGENTHUB_ENV=prod` 时为真 |
| 有效期 | `AGENTHUB_SESSION_TTL` | 12 小时 |

| 约定 | 行为 |
| --- | --- |
| 令牌存储 | 服务端只存令牌的 SHA-256，原文不落库 |
| 脚本调用 | `X-AgentHub-Session: <token>` 头等价于 Cookie，解析到同一行会话 |
| 匿名白名单 | `/api/auth/config`、`/api/auth/register`、`/api/auth/login` 与 OAuth 起止路由（§3.3）；其余都要求会话或 API 密钥 |
| 初始账号 | 空实例第一个注册账号成为 owner；之后自助注册从只读 `viewer` 起步；`POST /api/users`（§5.9）按请求角色落库 |
| 开关 | `AGENTHUB_SESSION_TTL`、`AGENTHUB_COOKIE_SECURE` 见 §7.4 |

### 3.2 API 密钥

长效 bearer 凭证，以所属用户身份认证，但只拥有创建时选定的 scopes（权限码子集）：

```http
Authorization: Bearer ahk_…
```

| 约定 | 行为 |
| --- | --- |
| 前缀 | 密钥以 `ahk_` 开头 |
| 等价头 | `X-AgentHub-Key: ahk_…` 与 `Authorization: Bearer ahk_…` 等价 |
| 令牌可见性 | 创建响应中的 `token` **只返回一次**，库中只存哈希 |
| scope 上限 | 密钥权限绝不超过所属用户；请求的 scope 用户本身没有则 `400 api_key_invalid_scope` |
| 吊销 | `DELETE /api/api-keys/{id}`（§5.12）立即生效，记录保留供审计 |

### 3.3 OAuth

`GET /api/auth/oauth/{provider}` 发起授权码 + PKCE 往返，回调由
`GET /api/auth/oauth/{provider}/callback` 完成并回到控制台（两条均见 §5.3）。

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `AGENTHUB_OAUTH_ENABLED` | 开启 | `false` 时全部提供方关闭 |
| `AGENTHUB_OAUTH_<PROVIDER>_*` | 空 | 逐提供方配置；出现的 provider：`google`、`github`、`wechat`、`oidc` |

| 约定 | 行为 |
| --- | --- |
| 首次登录 | 自动创建的账号从 `viewer` 起步 |
| 邮箱缺失 | 提供方没有返回邮箱时报 `502 oauth_no_email` |

### 3.4 权限码

一条路由由一项权限守卫；owner 隐含全部权限，完全绕过权限矩阵。下表是端点总表「权限」列与
§5 章首的权限词表来源（**锚点**：新增权限码须同步本节、`internal/authz/authz.go` 与界面文案）。

| 作用域 | 路由 |
| --- | --- |
| `resources:read` — 查看资源 | `/api/resources*`、导出、工作区、连接器读取、计算机、知识、沙盒读取 |
| `resources:write` — 变更资源 | 资源增删改、探测、能力下发、连接器策略与动作、计算机、沙盒执行 |
| `tasks:read` — 查看任务 | `/api/tasks*`、线程读取、通道读取、调度读取、路由器读取、审批读取 |
| `tasks:write` — 取消与恢复任务 | 任务取消/恢复/清理、线程写入、通道写入、调度写入、路由器写入、节点协议 |
| `users:manage` — 管理用户 | `/api/users*` |
| `roles:manage` — 管理用户组与角色 | `/api/roles*`、`/api/groups*`、`/api/permissions` |
| `grants:manage` — 管理资源授权 | `/api/grants*` |
| `sessions:manage` — 吊销会话 | `DELETE /api/users/{id}/sessions` |
| `backups:manage` — 管理数据库检查点 | `/api/backups*` |
| `registries:manage` — 管理命名空间 | `/api/registries*` |
| `registry:curate` — 批准、拒绝与弃用记录 | 资源状态流转、审批队列 |
| `sources:manage` — 管理上游注册中心与同步 | `/api/registry-sources*` |
| `apikeys:manage` — 管理他人的 API 密钥 | `/api/api-keys` 的“查看全部”分支 |
| `audit:read` — 查看审计日志 | `/api/audit*` |

权限码是稳定字符串；界面按权限码本地化，服务端不返回说明文字。

### 3.5 资源级可见性

授权分两层：先看权限码，再看资源授权。

| 约定 | 行为 |
| --- | --- |
| 默认关闭 | 没有任何授权的记录只有 owner 可见；注册不等于发布 |
| 显式发布 | `visibility=public` 的记录对所有持有 `resources:read` 的调用者可见，匿名调用者也能在 Agent Card / MCP 导出里看到 |
| 资源授权 | `/api/grants`（§5.10）把记录开放给某个用户或用户组，级别为 `read` / `write`；同一主体多条授权取最高级别 |
| 不可区分 | 读不到与不存在返回同一个 `404`，删除同理——调用者无法用状态码探测他人的 id |

### 3.6 CSRF 与来源校验

| 约定 | 行为 |
| --- | --- |
| 非幂等方法 | `POST`/`PUT`/`DELETE` 等带 `Origin` 时，其 host 必须与请求 `Host` 一致，否则 `403 csrf_origin_mismatch` |
| 无 `Origin` | 脚本、CLI、环回客户端放行；来自回环地址的请求整体豁免 |
| Bearer 密钥 | 天然不受 CSRF 影响 |

错误码定义见 §8.2。

### 3.7 限流

按客户端 IP 的固定窗口限流，只作用于 `/api/*` 与 `/a2a`：

| 范围 | 额度 |
| --- | --- |
| `/api/auth/*` | 10 次/分钟/IP |
| 其它 `/api/*` 与 `/a2a` | 200 次/分钟/IP |

| 约定 | 行为 |
| --- | --- |
| 回环豁免 | `127.0.0.1`、`::1`、`localhost` 豁免，避免桌面客户端挤进同一个桶 |
| 超限 | `429 rate_limited` 且带 `Retry-After: 60`（错误码见 §8.2） |
| 客户端 IP | 默认取直连对端地址，**忽略** `X-Forwarded-For`；只有直连对端命中 `AGENTHUB_TRUSTED_PROXIES`（逗号分隔的 IP 或 CIDR）时才从右向左遍历该头、跳过可信代理后取第一个非可信跳 |
| 反代 | 应覆盖该头；直连暴露时伪造的头既不改变限流桶，也不会命中环回豁免 |

### 3.8 响应安全头

| 约定 | 行为 |
| --- | --- |
| 所有响应 | 带 `X-Content-Type-Options: nosniff`、`Referrer-Policy`、`Cross-Origin-Opener-Policy`、`Cross-Origin-Resource-Policy` |
| CSP | **Report-Only**，不影响运行，只上报违规 |
| HSTS | 仅当 `AGENTHUB_ENV=prod` 或请求本身是 HTTPS 时才加 `Strict-Transport-Security`；明文开发环境不会被要求拒绝 HTTP |

### 3.9 快速上手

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

## 4. A2A 数据平面

A2A 数据平面有 4 条 HTTP 端点，全部挂在同一个监听器上：**路由契约（方法、路径、权限、
状态码）以 §5.2 为权威定义**，本节是协议语义视图——展开信封、方法、参数形状、状态机与错误码。
流式语义另见 §6（该章为 6 个 SSE 端点给出逐端点说明，并标注 §5 为权威）。

| 约定 | 行为 |
| --- | --- |
| 传输 | JSON-RPC 2.0 over HTTP POST（`/a2a`）；流式用 `text/event-stream`（`message/stream`、`/a2a/stream`） |
| 请求体上限 | 1 MiB，超限 `400` |
| 信封 | `{ jsonrpc, id, method, params }`；`error.message` 是**机器码**而不是自然语言，客户端据此分支与本地化 |
| 任务失败 | **仍是 HTTP 200**，读 `result.status.state`，不看状态行；只有信封本身不合法（解析失败、版本不对、方法不存在）才返回 `400` / `404` |

### 4.1 `GET /.well-known/agent.json`

公开，无需会话（路由契约见 §5.2.1）。无请求体，不检查 `Content-Type`。

成功 `200` 返回一张 Agent Card；字段表见 §4.5。发现保持公开，但只宣告调用者有权读取的记录：
受限资源不会因为一次匿名请求而暴露。失败口径同 §5.2.1。

### 4.2 `GET /a2a/agent-card`

公开，无需会话（路由契约见 §5.2.2）。无请求体，不检查 `Content-Type`。

成功 `200` 返回与 §4.1 **同一张** Agent Card（另一条发现路径）；字段表见 §4.5。失败口径同 §5.2.2。

### 4.3 `POST /a2a`

公开，无需会话（路由契约见 §5.2.3）。承载全部 A2A 方法，请求体上限 1 MiB。请求体字段：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `jsonrpc` | string | 是 | 固定 `"2.0"` |
| `id` | any | 是 | 请求标识，原样回显在应答里 |
| `method` | string | 是 | §4.6 的方法名，支持 §4.6 的 v0.1 别名 |
| `params` | object | 是 | 按方法解码，形状见 §4.6、§4.7 |

```json
{ "jsonrpc": "2.0", "id": 1, "method": "message/send", "params": { } }
```

成功 `200`：`{ "jsonrpc": "2.0", "id": 1, "result": … }`；协议级失败 `200`（信封错误为
`400`/`404`）：`{ "jsonrpc": "2.0", "id": 1, "error": { "code": -32602, "message": "invalid_params" } }`。

失败口径（方法级与运行级错误都在 `error` 对象里，见 §4.9）：`-32602 invalid_params`、
`-32006 resource_not_found`、`-32009 unauthenticated`、运行失败映射为 `-32007` 等。

- `message/send` / `message/stream` 允许匿名调用，但只能触达**已发布**的记录；受限记录需要授权，
  否则 `-32006 resource_not_found`（不泄露存在性）。
- `tasks/get`、`tasks/cancel`、`tasks/resume` 与推通知方法要求调用者身份，匿名返回
  `-32009 unauthenticated`。
- 审计行的 `taskId` 只写 hub 解析出的任务号，调用方在 `message.taskId` 里声明的值不采信。
- 匿名调用没有 owner，委派时只读取**实例语料**（`owner_id = ''`），并前置到发往目标 agent 的
  prompt；见 §5.16「知识语料与注入」。
- 任务对其他人的 id 一律报“不存在”，A2A 契约里没有“禁止访问”这一状态。

### 4.4 `GET /a2a/stream`

需要 `tasks:read`（路由契约见 §5.2.4）。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `task` | 是 | — | 任务 id |
| `since` | 否 | `0` | 事件序号，只回放该序号之后的事件 |

成功 `200`：`Content-Type: text/event-stream`。回放既有事件后继续跟随；发送的是**不带
JSON-RPC 信封**的纯事件帧（`event:` + `data:`），事件名与载荷见 §4.8。失败口径同 §5.2.4。

### 4.5 Agent Card 字段

两条发现端点（§4.1、§4.2）返回同一张卡；字段：`skills` 由已发布记录聚合而来，`url` 取自请求的
scheme 与 Host（代理后传 `X-Forwarded-Proto`），`version` 在未打版本戳的构建里是 `dev`（发布
构建由 `make stamp` 注入）。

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

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 是 | 固定 `agenthub` |
| `description` | string | 是 | 平台描述 |
| `url` | string | 是 | 取自请求 scheme + Host；反代需传 `X-Forwarded-Proto` |
| `version` | string | 是 | 构建期注入；未打戳为 `dev` |
| `protocolVersion` | string | 是 | 固定 `1.0.0` |
| `capabilities` | object | 是 | `streaming` / `pushNotifications` / `stateTransitionHistory` 均为 `true` |
| `defaultInputModes` | string[] | 是 | `["text"]` |
| `defaultOutputModes` | string[] | 是 | `["text", "data"]` |
| `skills` | array | 是 | 已发布记录聚合；受限记录不出现 |
| `authentication` | object | 是 | `schemes: ["bearer"]` |
| `provider` | object | 否 | `{ organization }` |
| `documentationUrl` | string | 否 | 文档地址 |

### 4.6 方法

`POST /a2a` 支持的方法：

| 方法 | 作用 | 参数 | 结果 |
| --- | --- | --- | --- |
| `message/send` | 跑一轮并等到终态；同一 `contextId` 继续同一段对话 | `{ message, configuration?, metadata? }` | `Task` |
| `message/stream` | 同一轮，过程中以 SSE 帧流出 | `{ message, configuration?, metadata? }` | SSE 帧序列 |
| `tasks/get` | 读取任务及历史 | `{ id, taskId?, historyLength?, metadata? }` | `Task` |
| `tasks/cancel` | 取消仍在运行的任务 | `{ id, taskId?, historyLength?, metadata? }` | `Task` |
| `tasks/resume` | 回答停在 `input-required` 的任务 | `{ id, taskId?, message, metadata? }` | `Task` |
| `tasks/pushNotification/set` | 登记任务回调 | `{ taskId, id?, pushNotificationConfig? }` | `PushNotificationConfig` |
| `tasks/pushNotification/get` | 读取已登记的回调 | `{ id, taskId? }` | `PushNotificationConfig` |

| 约定 | 行为 |
| --- | --- |
| 任务 id 别名 | `id` 与 `taskId` 互为别名，两个都传时 `id` 优先（推通知方法里 `taskId` 优先） |
| v0.1 别名 | `AGENTHUB_A2A_LEGACY_METHODS=true`（默认）时额外接受 `tasks/send` → `message/send`、`tasks/sendSubscribe` → `message/stream` |
| `configuration` | 可调 `acceptedOutputModes`、`historyLength`、`blocking` 与内联 `pushNotification` |
| 资源选择 | `metadata.resourceId`（也接受 `resource_id` / `resource`）选择路由到的资源；省略时由消息内容解析 |
| `mcpTool` / `mcpArgs` | 只对 `message/send` 与 `message/stream` 生效：`mcpTool` 点名 MCP 记录里的工具，`mcpArgs` 逐字转发参数对象；工具名不在记录的 `kind_config.mcp.tool_allowlist` 内则在 `tools/call` 发出**之前**以 `-32007` 拒绝、`message` 为 `sandbox_policy_denied`，服务端一次都不会被问；`mcpTool` 为空或非字符串时回落到旧形状——第一个允许的工具加 `{"query": <消息文本>}` |

谁能点名由**可见性**决定，而不是这份 `metadata`：对一条 `published` 的 MCP 记录，匿名 A2A
对端也能点名其白名单里的任意工具，**写工具同样包括在内**（发布即允许调用）。`restricted`
记录仍要求调用者获得授权，否则 `-32006 resource_not_found`。

### 4.7 参数与形状

**Message**

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | string | 是 | 固定 `message` |
| `role` | string | 是 | `user` / `agent` |
| `messageId` | string | 是 | 消息 id |
| `contextId` | string | 否 | 对话上下文 id |
| `parts` | array | 是 | `parts[].type` 取 `text` / `file` / `data`；`file` 携带内联字节或 URI，`data` 携带结构化对象 |
| `metadata` | object | 否 | 见 §4.6 的 `resourceId` / `mcpTool` / `mcpArgs` |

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

**Task**

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | string | 是 | 固定 `task` |
| `id` | string | 是 | 任务 id |
| `contextId` | string | 否 | 对话上下文 id |
| `status` | object | 是 | `state` / `timestamp` / 可选 `message` |
| `artifacts` | array | 否 | 产物列表 |
| `history` | array | 否 | 消息历史 |
| `resourceId` | string | 否 | 路由到的资源 id |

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

| 状态 | 含义 | 终态 | 下一状态 |
| --- | --- | --- | --- |
| `submitted` | 已提交 | 否 | `working` |
| `working` | 执行中 | 否 | `input-required` / `completed` / `failed` / `canceled` |
| `input-required` | 等待输入，无限期 | 否 | 经 `tasks/resume` 加同一任务 id 续接 |
| `completed` | 完成 | 是 | — |
| `failed` | 失败 | 是 | — |
| `canceled` | 已取消 | 是 | — |

### 4.8 流式事件

`message/stream` 与 `GET /a2a/stream` 的事件名与载荷如下（SSE 通用约定与逐端点说明见 §6）：

| event | 载荷 | 出现在 |
| --- | --- | --- |
| `task_status_update` | 状态推进，含 `final` 标记 | `message/stream`、`/a2a/stream` |
| `task_artifact_update` | 一段产物，`lastChunk` 表示该产物结束 | 同上 |
| `message` | agent 的中间消息 | 同上 |
| `task_span_update` | 追踪片段 | `/a2a/stream` 回放 |
| `error` | 运行中或运行前的拒绝，载荷是 JSON-RPC 错误对象 | `message/stream` |

流在终态状态帧（`completed` / `failed` / `canceled`）或 `input-required` 处结束。

### 4.9 推送通知

`tasks/pushNotification/set`（§4.6）为任务登记回调；服务端在状态变化时 POST 到该地址，
`tasks/pushNotification/get` 返回已登记配置。

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `AGENTHUB_PUSH_ENABLED` | 开启 | `false` 时推送能力关闭，返回 `-32003 push_notification_not_supported` |
| `AGENTHUB_PUSH_SECRET` | 空 | 给回调签名 |

### 4.10 鉴权与可见性

| 主体 | 操作 | 允许条件 | 拒绝表现 |
| --- | --- | --- | --- |
| 匿名 | 发现 Agent Card | 始终允许 | 只宣告可见记录 |
| 匿名 | `message/send` / `message/stream` | 目标记录已发布 | 受限记录 `-32006 resource_not_found` |
| 匿名 | `tasks/get` / `cancel` / `resume`、推通知方法 | 不允许 | `-32009 unauthenticated` |
| 任意 | 读取他人的任务 id | 不允许 | 报“不存在”；A2A 契约没有“禁止访问”状态 |
| 匿名 | `metadata.mcpTool` / `mcpArgs` | 已发布 MCP 记录的白名单内 | `-32007` + `message: sandbox_policy_denied` |

- `metadata.mcpTool` / `mcpArgs` 不参与可见性判定：能调哪些工具由记录的 `tool_allowlist` 把守，
  谁能不能调由可见性判定；已发布 MCP 记录对匿名对端开放其白名单内的全部工具，包括写工具。
- 审计行的 `taskId` 只写 hub 解析出的任务号，调用方在 `message.taskId` 里声明的值不采信。
- 匿名调用没有 owner，委派时只读取**实例语料**（`owner_id = ''`），见 §5.16「知识语料与注入」。

### 4.11 JSON-RPC 错误码

`error` 对象同时带数字 `code` 与机器码 `message`（另有 `data.code` 保留本地机器码）。客户端应
同时看两者：数字码用于分支，机器码用于本地化。

| code | message | 含义 | HTTP 状态 |
| --- | --- | --- | --- |
| `-32700` | `parse_error` | 报文不是合法 JSON | `400` |
| `-32600` | `invalid_request` | 信封不合法，例如 `jsonrpc` 不是 `"2.0"` | `400` |
| `-32601` | `method_not_found` | 未知方法 | `404` |
| `-32602` | `invalid_params` | 参数缺失、类型错误或含未知字段 | `200` |
| `-32603` | `internal_error` | 服务端内部错误 | `200` |
| `-32001` | `task_not_found` | 任务不存在或不可见 | `200` |
| `-32002` | `task_not_cancelable` | 任务已进入终态 | `200` |
| `-32003` | `push_notification_not_supported` | 实例关闭了推送 | `200` |
| `-32004` | `unsupported_operation` | 该资源类型不支持此操作 | `200` |
| `-32005` | `invalid_state_transition` | 当前状态不允许该转换 | `200` |
| `-32006` | `resource_not_found` | 目标资源不存在或不可见 | `200` |
| `-32007` | `resource_unreachable` | 没有精确 A2A 等价的本地错误（含 `sandbox_policy_denied`）回落到此码；`message` / `data.code` 保留本地机器码 | `200` |
| `-32008` | `task_not_resumable` | 任务不在 `input-required` | `200` |
| `-32009` | `unauthenticated` | 该操作需要会话或密钥 | `200` |

控制面字符串码（如 `sandbox_policy_denied`、`rate_limited`）的定义与 HTTP 状态见 §8.2；两套错误
体系并存：本节是 JSON-RPC 数字码，§8 是控制面字符串码。

### 4.12 文件附件（A2A `file` part）

`message/send`、`message/stream` 与 `tasks/resume` 的 `parts` 支持 `type: "file"`，可携带
内联 base64 字节（`file.bytes`）或共享文件 URI（`file.uri`）；两者同时给出时以内联字节为准。
未给出任何有效字节或 URI、或 base64 非法、或解码后为空的 part 一律 `file_unsupported`，且**不会**调用下游连接器。

**共享文件 URI 形式**（先经 `POST /api/files` 上传，见 §5.15.2；只接受本地共享文件引用，
`https://`、`data:`、`file:`、环回地址与路径穿越全部 `file_unsupported`）：

| 写法 | 示例 |
| --- | --- |
| 内容路径 | `/api/files/file_0123456789ab/content` |
| 元数据路径 | `/api/files/file_0123456789ab` |
| 裸文件 id | `file_0123456789ab` |

文件归属取自会话；访问他人文件按 `file_not_found` 处理（不泄露文件是否存在）。文件名会剥离
路径成分，缺省 MIME 按内容嗅探。

| 上限 / 裁剪 | 值 | 行为 |
| --- | --- | --- |
| `/a2a` 请求体（含内联与信封） | `1 MiB` | 超限返回 `413` + `file_too_large`（JSON-RPC `data.code` 同为 `file_too_large`，不是 `parse_error`） |
| 单个内联文件解码后上限 | `700 KiB` | 超限返回 `200` + JSON-RPC `-32602`（`message` / `data.code=file_too_large`）；不调用下游连接器，控制台在发送前报 `file_too_large` 且不发请求；base64 膨胀 4/3，更大的文件请先上传走 URI |
| 上传文件大小上限 | 默认 `32 MiB`（`AGENTHUB_FILES_MAX_BYTES`） | 超限 `413 file_too_large` |
| 文本 / 二进制单份裁剪 | `256 KiB` | 超出追加 `[truncated: 262144 of N bytes shown]`，文本连接器把二进制编码成 base64 |
| 附件总预算 | `1 MiB` | 按 `remaining` 精确卡点，文本、二进制、图片 data URL 与头行**共用**同一预算；放不下时追加 `[Further attachments omitted]` 并停止 |

模型侧（OpenAI 兼容 `modelContent`）以 `[Attachment: name (mime, N bytes)]` 文本头描述每份附件；
`image/*` 以 `image_url` 的 `data:<mime>;base64,...` 发送，但同样计入并受 1 MiB 总预算约束，
整包超限的图片会被省略，绝不绕过预算外发。纯文本连接器以 `[Attachment: …]` 头 + 文本或
`base64:` 正文渲染，规则同上。历史 `tasks/get` 保留原始 `file` part。

错误码（A2A `error.data.code`，REST 控制面对应状态）：

| `code` | A2A | REST | 条件 |
| --- | --- | --- | --- |
| `file_unsupported` | `-32602 invalid_params` | `415` | 非法 base64、空字节、缺 `bytes`/`uri`、非共享文件 URI |
| `file_not_found` | `-32602 invalid_params` | `404` | 共享文件不存在或属于他人 |
| `file_too_large` | `413`（`data.code=file_too_large`） | `413` | `/a2a` 请求体超过 1 MiB（含内联与信封），或上传文件超过上限 |
| `file_too_large` | `200` + `-32602 invalid_params`（`message` / `data.code=file_too_large`） | — | 单个内联文件解码后超过 700 KiB，而请求体 ≤ 1 MiB |
| `files_disabled` | `-32602 invalid_params` | `503` | `AGENTHUB_FILES_STORE=off`，无法解析共享文件 URI |

控制台在单次发送、聊天发送与两处恢复输入区都提供 `AttachmentPicker`：内联文件同时受 700 KiB
解码后单文件上限与 1 MiB 请求体上限约束（超限前端报 `file_too_large` 且不发请求，选文件时提示
上传），更大的文件先上传后用 URI 引用。流式模式的 JSON-RPC `error` 帧同样会作为可见错误行呈现，
不再静默回落「Nothing has run yet.」。

## 5. 控制面端点

控制台自身使用的控制面。标为 `public` 的路由无需会话；标为 `session` 的路由只需登录、
不校验权限码；其余路由需要会话 Cookie（或 API 密钥）加“权限”列标明的权限。

删除的回答与读取一致：读不到的 id 一律 `404`——已经没了和是别人的是同一个答案，控制台把
它当作“已经删掉了”，因此删除可以安全重试。

### 5.1 服务地址

控制台、A2A 端点与全部控制面路径共用同一个监听器，基址与端口见 §2.1。

### 5.2 协议

### 5.2.1 `GET /.well-known/agent.json`

需要 `public`（匿名可访问；owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回一张 Agent Card：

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

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 发现的起点；出生路由用 `identify` 包装，因此匿名也能取卡，但只宣告调用者有权读取的已发布记录，受限资源不会因为一次匿名请求而暴露。
- `skills` 由已发布记录聚合而来；`url` 取自请求的 scheme 与 Host（反代需传 `X-Forwarded-Proto`）；`version` 未打版本戳时为 `dev`；`documentationUrl` 指向 `/healthz`。
- 与 §5.2.2 返回**同一张**卡，两者共享 `AgentCardOf` 渲染与同一套可见性过滤。

### 5.2.2 `GET /a2a/agent-card`

需要 `public`（匿名可访问；owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回与 §5.2.1 同一张 Agent Card：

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

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 同一张卡的另一条发现路径，字段与 §5.2.1 完全相同；两个路径由同一个 `handleAgentCard` 处理。
- 客户端可任选其一作为发现入口；切换路径不改变返回内容。

### 5.2.3 `POST /a2a`

需要 `public`（匿名可访问；owner 隐含全部权限）。请求体上限 `1 MiB`，超限为 `400`。

请求体（JSON-RPC 2.0 信封，`DisallowUnknownFields`）：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `jsonrpc` | `string` | 是 | 固定 `"2.0"` |
| `id` | `any` | 是 | 请求标识，原样回显在应答里 |
| `method` | `string` | 是 | §4.6 的方法名，支持 v0.1 别名 |
| `params` | `object` | 否 | tag 带 `omitempty`；按方法解码，实际缺参数会报 `invalid_params` |

请求 JSON 示例（`message/send`，信封形状与 e2e `rpcBody` / `messageParams` 一致）：

```json
{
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
}
```

成功 `200`，正常应答（信封 `result` 为 `Task`）：

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "result": {
    "kind": "task",
    "id": "task-ff5eba3cefe2be87",
    "status": { "state": "completed", "timestamp": "2026-01-30T08:00:00Z" },
    "resourceId": "agent-0123456789abcdef"
  }
}
```

协议级失败的信封同样是 `200`（`error.message` 是机器码，不是自然语言）：

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "error": { "code": -32602, "message": "invalid_params" }
}
```

**任务失败仍是 HTTP `200`**：读 `result.status.state`（`completed` / `failed` / `canceled` / `input-required`），不看状态行；只有信封本身不合法才返回 `400` / `404`。

失败口径（JSON-RPC 数字码来自 `internal/a2a`，字符串机器码在 `message` / `data.code`）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `200` | `-32602` / `invalid_params` | 参数缺失、类型错误或含未知字段 |
| `200` | `-32006` / `resource_not_found` | 目标资源不存在或不可见（`message/send` / `message/stream`） |
| `200` | `-32009` / `unauthenticated` | 方法需要会话但调用者匿名 |
| `200` | `-32001` / `task_not_found` | 任务不存在或不可见 |
| `200` | `-32007` / `resource_unreachable` | 运行失败的通用回落，`message` / `data.code` 保留本地机器码 |
| `200` | `-32002` / `-32005` / `-32008` | 终态任务取消、非法状态流转、非 `input-required` 的任务恢复 |
| `400` | `-32700` / `parse_error` | 报文不是合法 JSON |
| `400` | `-32600` / `invalid_request` | 信封不合法，例如 `jsonrpc` 不是 `"2.0"` |
| `404` | `-32601` / `method_not_found` | 未知方法 |

- 承载全部 A2A 方法的单一 JSON-RPC 入口；审计行的动作是 A2A 方法名而非路径，`taskId` 只写 hub 解析出的任务号，不采信调用方在 `message.taskId` 里声明的值。
- `message/send` / `message/stream` 允许匿名，但只能触达**已发布**记录；`tasks/get` / `cancel` / `resume` 与推通知方法要求身份，匿名返回 `-32009`。
- `metadata.resourceId`（也接受 `resource_id` / `resource`）选择路由资源，省略时由消息内容解析；`AGENTHUB_A2A_LEGACY_METHODS=true`（默认）时额外接受 `tasks/send` → `message/send`、`tasks/sendSubscribe` → `message/stream`。
- 任务对其他人的 id 一律报“不存在”——A2A 契约里没有“禁止访问”这一状态；匿名调用没有 owner，委派时只读取实例语料，见 §5.16。

### 5.2.4 `GET /a2a/stream`

需要 `tasks:read`（owner 隐含全部权限）。

参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `task` | 是 | — | 任务 id |
| `since` | 否 | `0` | 事件序号，只回放该序号之后的事件 |

成功 `200`，`Content-Type: text/event-stream`，每 `15s` 一个 keep-alive 注释帧。发送的是不带 JSON-RPC 信封的纯事件帧（`event:` + `data:`）：

```text
event: task_status_update
data: { "kind": "task_status_update", "taskId": "task-ff5eba3cefe2be87", "status": { "state": "working" }, "final": false }

event: task_artifact_update
data: { "kind": "task_artifact_update", "taskId": "task-ff5eba3cefe2be87", "artifact": { "artifactId": "agent.a2a-0" }, "lastChunk": true }
```

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 控制台辅助端点：回放既有事件后继续跟随实时事件，事件名与载荷见 §4.8（`task_status_update` / `task_artifact_update` / `message` / `task_span_update`）。
- 与 `POST /a2a` 的 `message/stream` 不同，这里走独立的 `tasks:read` 权限守卫、输出纯事件帧而非 JSON-RPC 信封；流在终态状态帧或 `input-required` 处结束。
- SSE 运行中的拒绝以 `error` 事件承载 JSON-RPC 错误对象，而不是 JSON 错误体，见 §8.1。

### 5.3 认证

### 5.3.1 `GET /api/auth/config`

需要 `public`（匿名可访问；owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "providers": [{ "name": "github" }],
  "password": true,
  "registrationOpen": true,
  "configured": true
}
```

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 登录页在用户输入之前渲染的内容：有哪些 provider、是否开放邮箱注册；没有凭据的 provider 直接缺席，控制台不会给出点了就 `502` 的按钮。
- `configured` 反映实例是否装配了认证服务；限流之外该路由始终匿名可达。

### 5.3.2 `POST /api/auth/register`

需要 `public`（匿名可访问；owner 隐含全部权限）。请求体解码上限 `1 << 12` 字节。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `email` | `string` | 是 | tag 无 `omitempty`，注册邮箱 |
| `password` | `string` | 是 | tag 无 `omitempty`，受强度校验 |
| `name` | `string` | 是 | tag 无 `omitempty`，显示名 |

请求 JSON 示例（e2e 形状）：

```json
{ "email": "ops@example.test", "password": "another-password-123", "name": "e2e duplicate" }
```

成功 `201`：

```json
{
  "user": {
    "id": "usr-0123456789abcdef",
    "email": "ops@example.test",
    "name": "e2e duplicate",
    "status": "active",
    "isOwner": false,
    "hasPassword": true,
    "roles": ["viewer"],
    "groups": [],
    "createdAt": "2026-01-30T08:00:00Z"
  }
}
```

失败口径（认证层特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `weak_password` | 密码未达强度要求 |
| `400` | `invalid_email` | 邮箱格式非法 |
| `400` | `password_required` | 缺少密码 |
| `409` | `email_taken` | 邮箱已被占用 |
| `403` | `user_disabled` | 账号被停用 |
| `404` | `not_found` | 实例未装配认证服务 |

- 注册开放时创建账号；空实例第一个注册账号成为 owner，之后的自助注册从只读 `viewer` 起步，管理员再放宽；管理员用 `POST /api/users` 创建的账号按请求角色落库。
- 响应永不返回密码哈希，只有派生的 `hasPassword`；默认角色授予失败只记日志、不失败请求，避免邮箱被占而调用方无法重试。
- 与 §5.3.3 共享邮箱/密码校验，但 register 额外有邮箱唯一性与默认角色逻辑。

### 5.3.3 `POST /api/auth/login`

需要 `public`（匿名可访问；owner 隐含全部权限）。请求体解码上限 `1 << 12` 字节。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `email` | `string` | 是 | tag 无 `omitempty`，邮箱 |
| `password` | `string` | 是 | tag 无 `omitempty`，密码 |

请求 JSON 示例：

```json
{ "email": "ops@example.test", "password": "correct-horse-battery" }
```

成功 `200`：返回 `{ user }`（形状同 §5.3.2），并下发 `agenthub_session` Cookie（`HttpOnly`、`SameSite=Lax`、有效期 `AGENTHUB_SESSION_TTL`，`Secure` 由 `AGENTHUB_COOKIE_SECURE` 决定）：

```json
{
  "user": {
    "id": "usr-0123456789abcdef",
    "email": "ops@example.test",
    "name": "Ops",
    "status": "active",
    "isOwner": true,
    "hasPassword": true,
    "roles": [],
    "groups": [],
    "createdAt": "2026-01-30T08:00:00Z"
  }
}
```

失败口径（认证层特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `401` | `invalid_credentials` | 邮箱或密码错误 |
| `401` | `session_expired` | 会话已过期 |
| `403` | `user_disabled` | 账号被停用 |
| `429` | `account_locked` | 连续失败触发锁定 |
| `404` | `not_found` | 实例未装配认证服务 |

- 用邮箱和密码换取会话 cookie；脚本也可用 `X-AgentHub-Session: <token>` 头等价传递。
- 日志一行只记结果不记凭据，地址足以排查锁定；错误的密码与不存在的账号返回同一个 `invalid_credentials`，不泄露账号存在性。
- 服务端只存令牌的 SHA-256，原文不落库；Cookie 属性见 §3.1。

### 5.3.4 `POST /api/auth/logout`

需要 `session`（只需登录，不校验权限码）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 注销当前会话并清除 Cookie；匿名调用返回 `401`，因此真实注销会丢掉整轮测试依赖的会话， destructive 路径只在 opt-in 用例里跑。
- 只作用于当前令牌；吊销他人或全部会话属于 `sessions:manage`，见 §5.9。

### 5.3.5 `GET /api/auth/me`

需要 `session`（只需登录，不校验权限码）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "user": {
    "id": "usr-0123456789abcdef",
    "email": "ops@example.test",
    "name": "Ops",
    "isOwner": false,
    "roles": ["viewer"],
    "groups": ["eng"]
  },
  "permissions": ["resources:read", "tasks:read"]
}
```

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- “我是谁、能做什么”：身份、解析出的权限码，以及背后的角色/用户组归属；控制台既用它渲染账号菜单，也用它决定提供哪些界面。
- `permissions` 是稳定的权限码字符串列表；owner 返回 `AllPermissions` 全集并隐含全部权限，绕过权限矩阵。
- 与 §5.2 的匿名发现不同，这里必须有 principal；拿不到时返回 `401 unauthenticated`。

### 5.3.6 `GET /api/auth/sessions`

需要 `session`（只需登录，不校验权限码）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "sessions": [
    {
      "id": "ses-0123456789abcdef",
      "createdAt": "2026-01-29T08:00:00Z",
      "expiresAt": "2026-01-30T08:00:00Z",
      "lastSeenAt": "2026-01-29T12:34:56Z",
      "userAgent": "Mozilla/5.0",
      "ip": "203.0.113.7",
      "current": true
    }
  ]
}
```

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 列出当前用户自己的全部会话，`current` 标记发出本次请求的浏览器；`userAgent` / `ip` / `revokedAt` 带 `omitempty`，缺省时不出现。
- IP 只经过可信代理解析，仅用于会话旁展示，从不参与授权。
- 与 §5.3.7 的“登出这台设备”配套；列表按用户过滤，看不到他人的会话。

### 5.3.7 `DELETE /api/auth/sessions/{id}`

需要 `session`（只需登录，不校验权限码）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 让用户登出自己的某台设备；只能吊销自己名下的会话 id，吊销他人会话走 `sessions:manage` 的 `DELETE /api/users/{id}/sessions`（§5.9）。
- 读不到或不是自己的 id 一律 `404 not_found`，与“已经删掉了”同义，可安全重试；e2e 用不存在的 id 验证这条干净 `404`。

### 5.3.8 `GET /api/auth/oauth/{provider}`

需要 `public`（匿名可访问；owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `302`，跳转到 provider 的授权页（PKCE + state），`Location` 指向 provider：

```http
HTTP/1.1 302 Found
Location: https://provider.example.test/authorize?client_id=...&code_challenge=...&state=...
Set-Cookie: agenthub_oauth_state=...; Max-Age=600; HttpOnly; SameSite=Lax
Set-Cookie: agenthub_oauth_verifier=...; Max-Age=600; HttpOnly; SameSite=Lax
```

失败口径（认证层特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `502` | `oauth_not_configured` | 该 provider 未配置或总开关关闭 |
| `502` | `oauth_state_mismatch` | state/verifier 无法建立 |

- 发起授权码 + PKCE 往返；出现过的 provider 为 `google` / `github` / `wechat` / `oidc`，逐提供方由 `AGENTHUB_OAUTH_<PROVIDER>_*` 配置，`AGENTHUB_OAUTH_ENABLED=false` 全部关闭。
- state 与 PKCE verifier 放在短时 `HttpOnly` Cookie（600 秒），回调据此证明是同一浏览器；回调地址由 `AGENTHUB_PUBLIC_BASE_URL` 覆盖，反代后注册用户真正可达的 origin。
- 与 §5.3.9 配对：此处只负责跳出，落地与建会话在回调端完成。

### 5.3.9 `GET /api/auth/oauth/{provider}/callback`

需要 `public`（匿名可访问；owner 隐含全部权限）。无请求体。

成功 `302`，回到控制台并带会话 cookie：

```http
HTTP/1.1 302 Found
Location: /
Set-Cookie: agenthub_session=...; Max-Age=43200; HttpOnly; SameSite=Lax
```

失败口径：不返回 JSON 错误体，而是以 `code` 重定向到 `/login?error=<code>`：

| 重定向 | `code` | 条件 |
| --- | --- | --- |
| `302` | `oauth_state_mismatch` | state 缺失/不匹配，或 verifier Cookie 缺失 |
| `302` | `oauth_failed` | provider 返回 `error`（用户取消/拒绝）或兑换失败 |
| `302` | `oauth_no_email` | provider 未返回邮箱 |
| `302` | `oauth_not_configured` | provider 未配置 |
| `302` | `user_disabled` | 命中的账号已被停用 |

- 完成往返并开会话；state Cookie 不匹配在写任何会话之前就挡回，provider 自身的错误文本只留日志，不进入可被转发的重定向。
- 首次登录自动建的账号从只读 `viewer` 起步；老账号保留管理员后来分配的角色。
- 回调成功后清除 state/verifier Cookie；与 §5.3.8 的 state/verifier 严格配对，防 CSRF。

### 5.4 资源

### 5.4.1 `GET /api/resources`

需要 `resources:read`（owner 隐含全部权限）。无请求体。

参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `kind` | 否 | 空（全部） | 非法值 `400 invalid_kind` |
| `q` | 否 | 空 | 对 `id` / `name` / `display_name` / `description` / `endpoint` / `tags` 做小写包含匹配 |
| `namespace` | 否 | 空 | 空为默认命名空间，不做约束 |
| `status` | 否 | 空（全部状态） | 非法值 `400 invalid_status_transition` |
| `discoverable` | 否 | `false` | `strconv.ParseBool`，非法值 `400 bad_request`；为真时只留已发布记录 |
| `limit` | 否 | `0`（全部） | 上限 `200`；负数/非数字 `400 bad_request` |
| `offset` | 否 | `0` | 负数/非数字 `400 bad_request`；超出总数返回空页而非错误 |

成功 `200`：

```json
{
  "resources": [
    {
      "id": "model-0123456789abcdef",
      "kind": "model",
      "name": "e2e model",
      "version": "1.0.0",
      "health": "unknown",
      "status": "approved",
      "visibility": "public",
      "namespace": "default",
      "kind_config": { "model": { "provider_mode": "mock", "api_key_configured": false } },
      "createdAt": "2026-01-30T08:00:00Z",
      "updatedAt": "2026-01-30T08:00:00Z"
    }
  ],
  "counts": { "model": 1, "agent": 0, "mcp": 0, "skill": 0, "cli": 0, "custom": 0 },
  "health": { "healthy": 0, "degraded": 0, "unhealthy": 0, "unknown": 1 },
  "total": 1,
  "limit": 25,
  "offset": 0
}
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_kind` | `kind` 不是已知类型 |
| `400` | `invalid_status_transition` | `status` 不是已知状态 |
| `400` | `bad_request` | `discoverable` / `limit` / `offset` 取值非法 |

- 管理视图默认列出**全部状态**（含 `draft` / `pending`），因为审批人要能看到待处理记录；只要已发布记录的请求方应带 `discoverable=true`。
- `total` 是过滤后、可见性过滤后全集的大小；`counts` / `health` 描述的是目录概览而非当前页——按 `kind` 筛选时仍统计其它类型，否则标签页会显示成 0。
- `offset` 越过末尾是空页不是错误；`limit=0` 表示全部，保留分页出现之前的老客户端行为。
- 只返回调用者有权看到的记录；不可见记录不出现在 `resources` 里，也不计入 `total`。

### 5.4.2 `POST /api/resources`

需要 `resources:write`（owner 隐含全部权限）。请求体解码上限 `1 << 16` 字节。

请求体为一条 `Entry`；下表按 Go struct 的 json tag 标注（`omitempty` 为可选）：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | `string` | 是 | tag 无 `omitempty`，但服务端在缺省时生成 |
| `kind` | `Kind`（`string`） | 是 | `model` / `agent` / `mcp` / `skill` / `cli` / `custom` |
| `name` | `string` | 是 | tag 无 `omitempty`，去空白后不可为空 |
| `health` | `Health`（`string`） | 是 | tag 无 `omitempty`，空值由服务端填 `unknown` |
| `description` | `string` | 否 | 描述 |
| `endpoint` | `string` | 否 | 端点 |
| `version` | `string` | 否 | 与 `namespace` / `name` 组成去重键 |
| `repository` | `string` | 否 | 仓库地址 |
| `tags` | `[]string` | 否 | 标签 |
| `capabilities` | `[]string` | 否 | 能力 |
| `transport` | `Transport`（`string`） | 否 | `stdio` / `streamable-http` / `sse-legacy` |
| `auth_schemes` | `[]string` | 否 | 鉴权方式 |
| `env` | `map[string]string` | 否 | 环境变量 |
| `metadata` | `map[string]string` | 否 | 元数据 |
| `namespace` | `string` | 否 | 空为 `default` |
| `status` | `Status`（`string`） | 否 | `draft` / `pending` / `approved` / `rejected` / `deprecated`；空按命名空间默认 |
| `visibility` | `Visibility`（`string`） | 否 | 空按受限处理，注册不等于发布 |
| `display_name` | `string` | 否 | 展示名，唯一来源 |
| `source_id` | `string` | 否 | 上游来源 |
| `kind_config` | `*KindConfig`（`object`） | 否 | 各类型专属描述：`model` / `agent` / `mcp` / `skill` / `cli` / `custom` / `sandbox` / `connector_policy` |
| `persona` | `*Persona`（`object`） | 否 | 纯展示层，不改变行为 |
| `createdAt` | `time.Time`（`string`） | 是 | tag 无 `omitempty`，服务端生成 |
| `updatedAt` | `time.Time`（`string`） | 是 | tag 无 `omitempty`，服务端生成 |

请求 JSON 示例（e2e `resourcePayload` 形状）：

```json
{
  "id": "model-0123456789abcdef",
  "kind": "model",
  "name": "e2e model",
  "version": "1.0.0",
  "health": "healthy",
  "status": "approved",
  "visibility": "public",
  "namespace": "default",
  "kind_config": { "model": { "provider_mode": "mock" } }
}
```

成功 `201`，返回落库后的 `Entry`（形状见 §5.4.1 的 `resources[]` 元素；model 的 `api_key` / `clear_api_key` 等只写字段永不回显，只返回派生的 `api_key_configured`）。

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_entry` | 空条目或空 `name` |
| `400` | `invalid_kind` / `invalid_health` / `invalid_transport` | 类型/健康/传输枚举非法 |
| `400` | `invalid_kind_config` | 类型专属描述不合法（含所有凭据字段冲突，见下方要点） |
| `400` | `invalid_visibility` | `visibility` 非法 |
| `400` | `invalid_status_transition` | `status` 非法或流转不合法 |
| `400` | `sandbox_unknown_provider` | 指向未知执行 provider |
| `403` | `sandbox_policy_denied` | 执行策略拒绝了配置 |
| `409` | `resource_already_exists` | `(namespace, name, version)` 去重键冲突 |
| `503` | `credential_encryption_unavailable` | 直接密钥缺少 `AGENTHUB_ENCRYPTION_KEY` |

- 在资源中新建一条；`kind`、`name` 必填，`kind_config` 必须与 `kind` 匹配——缺字段（model 的 endpoint、mcp 的 stdio command / http url、cli 的 command 等）会在落库前以 `invalid_kind_config` 拒绝。
- 创建者会自动获得该记录的 `write` 授权，否则自己的 `PUT` / 探测 / 审批 / 删除都会得到 `404`；owner 与无 authz 存储时跳过这步。
- 读到的与不存在的是同一个 `404`——权限码回答“能否调用此端点”，资源授权回答“能否碰这条记录”，两层都要过。
- 模型资源的凭证支持两种互斥方式：`kind_config.model.api_key_env` 只保存环境变量名，值由服务端调用时读取；或者在写请求中提交只写字段 `kind_config.model.api_key`（设置/替换）或 `clear_api_key: true`（清除），服务端用 `AGENTHUB_ENCRYPTION_KEY` 加密后存入 `resources.model_api_key_ciphertext`，不进入 `kind_config`。`kind_config.model.api_key_mode` 可显式声明鉴权模式：`env`（使用环境变量；更新时清除已保存的直接密钥）或 `direct`（必须提交 `api_key`，或更新时保留已保存的直接密钥）；`direct` 缺密钥、与 `api_key_env` 并存、用于 mock 模式或携带 `clear_api_key` 都返回 `400 invalid_kind_config`，未知取值同样拒绝。省略 `api_key_mode` 保留旧客户端语义：提交 `api_key` 视为 `direct`。只有 `kind=model` 的记录允许写入凭据；非 model 记录携带 `model.api_key` 也会返回 `invalid_kind_config`。`api_key` 与 `api_key_env` 不可同时填写；保存非空 `api_key_env` 会清除已保存的直接密钥。更新时省略 `api_key` 表示保留原密钥。所有读取响应只返回派生的 `kind_config.model.api_key_configured`，永不回显密钥。未配置加密密钥时提交直接密钥返回 `503 credential_encryption_unavailable`。备份包含密文，恢复实例须使用相同的 `AGENTHUB_ENCRYPTION_KEY`。

### 5.4.3 `POST /api/resources/batch`

需要 `resources:read`（owner 隐含全部权限）。请求体解码上限 `1 << 16` 字节。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `ids` | `[]string` | 是 | tag 无 `omitempty`；`1`–`100` 条，去重保序，空白项拒绝 |

请求 JSON 示例（重复 id 验证去重，未知 id 验证 missing）：

```json
{ "ids": ["model-0123456789abcdef", "e2e-does-not-exist", "model-0123456789abcdef"] }
```

成功 `200`：

```json
{
  "resources": [
    {
      "id": "model-0123456789abcdef",
      "kind": "model",
      "name": "e2e model",
      "health": "unknown",
      "createdAt": "2026-01-30T08:00:00Z",
      "updatedAt": "2026-01-30T08:00:00Z"
    }
  ],
  "missing": ["e2e-does-not-exist"]
}
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `bad_request` | `ids` 为空、超过 `100` 条或含空白 id |

- 按 id 一次读取多条记录，解决翻页后引用到的记录要逐条 `GET` 的突发请求；`N` 个 id 是一次查询而不是 `N` 次。
- 重复 id 去掉、保留首次出现顺序，响应可与请求顺序对齐；不存在的 id 与不可见的 id 都进 `missing`，与“读他人记录得到 `404` 而非 `403`”同口径，不泄露存在性。
- 与 §5.4.4 的单条读取共享可见性过滤；批量失败不会因某一条被删而整体失败。

### 5.4.4 `GET /api/resources/{id}`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回一条完整 `Entry`：

```json
{
  "id": "model-0123456789abcdef",
  "kind": "model",
  "name": "e2e model",
  "version": "1.0.0",
  "health": "healthy",
  "status": "approved",
  "visibility": "public",
  "namespace": "default",
  "kind_config": { "model": { "provider_mode": "mock", "api_key_configured": false } },
  "createdAt": "2026-01-30T08:00:00Z",
  "updatedAt": "2026-01-30T08:00:00Z"
}
```

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 按 id 读取其中一条；不存在或调用者看不到都是 `404 not_found`，刻意不可区分，避免用状态码探测他人的 id。
- `kind_config.model.api_key_configured` 是唯一与密钥相关的回显，直接密钥与环境变量名之外的秘密永不出现在响应里。
- 与 §5.4.6 的 `PUT` / §5.4.7 的 `DELETE` 共用同一套可见性判断，但写入端点额外要求 `write` 级资源授权。

### 5.4.5 `GET /api/resources/{id}/manual`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回技能记录指向的 `SKILL.md` 原文与拉取方覆盖本地副本前比对的 SHA-256：

```json
{
  "resource_id": "skill-0123456789abcdef",
  "name": "demo-skill",
  "version": "1.0.0",
  "title": "E2E Manual",
  "content": "# E2E Manual\n",
  "bytes": 13,
  "sha256": "3a1f0e2b...c7d9"
}
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_kind` | 记录不是 `skill` |
| `404` | `not_found` | 记录不存在/不可见，或记录背后没有手册 |
| `413` | `payload_too_large` | 手册超过 `256 KiB` |
| `502` | `resource_unreachable` | 端点连不上 |

- 技能记录的 `kind_config` 只带元数据，正文在端点（容器内目录或 http URL）；agent runtime 读不到容器磁盘，从这里拉取后写入自己的技能目录。`bytes` 与 `sha256` 描述实际返回的字节，供拉取方比对。
- **信任边界（技能手册）**：`GET /api/resources/{id}/manual` 把技能记录指向的 `SKILL.md` 正文逐字返回，文件名是唯一约束；拉正文要 `resources:read` 且记录可见。默认未配置技能根目录时，`file://` 端点只校验前缀，记录可指向宿主上的任意目录，即**凡能写资源的人都能让服务读宿主上任意 SKILL.md**——部署者须只把 `resources:write` 授予可信主体并用运行账号的文件系统权限收窄可读目录。配置 `AGENTHUB_SKILL_ROOT`（已有的绝对目录）后收口：所有 `file://` 端点必须解析到该根目录之内（含符号链接与 `..` 穿越检查），越界返回 `400 invalid_entry`；此时普通登录用户也可提交根目录内的 `file://` 技能记录（状态强制为 `pending`，需策展人批准），而无需获得全局 `resources:write`。这不是任意文件读取（其他文件名不会被返回），但可读范围由根目录和写资源的人共同决定。
- 与 §5.4.10 一样是“按记录读外部内容”的端点，但这里返回文件正文而非工具列表，且上限固定 `256 KiB`。

### 5.4.6 `PUT /api/resources/{id}`

需要 `resources:write`（owner 隐含全部权限）。请求体解码上限 `1 << 16` 字节。

请求体为一条完整 `Entry`（字段与必填同 §5.4.2 的表）：请求体的 `id` 被路径 `id` 覆盖（path id wins over the body）。

请求 JSON 示例（e2e 的形状，body 里的 `id` 与路径不同以验证覆盖）：

```json
{
  "id": "ignored-by-the-path",
  "kind": "model",
  "name": "e2e renamed model",
  "version": "2.0.0",
  "health": "healthy",
  "status": "approved",
  "visibility": "public",
  "namespace": "default",
  "kind_config": { "model": { "provider_mode": "mock" } }
}
```

成功 `200`，返回整体替换后落库的 `Entry`（形状同 §5.4.4）。

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_entry` | 空条目或空 `name` |
| `400` | `invalid_kind` / `invalid_health` / `invalid_transport` | 类型/健康/传输枚举非法 |
| `400` | `invalid_kind_config` | 类型专属描述不合法（含所有凭据字段冲突，见下方要点） |
| `400` | `invalid_visibility` | `visibility` 非法 |
| `400` | `invalid_status_transition` | `status` 非法或流转不合法 |
| `403` | `sandbox_policy_denied` | 执行策略拒绝了配置 |
| `409` | `resource_already_exists` | `(namespace, name, version)` 去重键冲突 |
| `503` | `credential_encryption_unavailable` | 直接密钥缺少 `AGENTHUB_ENCRYPTION_KEY` |

- 整体替换其中一条，不是补丁：省略的字段按新值落库；路径 `id` 始终胜出，body 里的 `id` 不改目标记录。
- 状态机约束：保存不能把 `rejected` 悄悄走回 `approved`，这类流转必须由 §5.4.11 的审批端点决定；重复当前状态总是允许。
- 模型凭据字段语义与 §5.4.2 完全相同：省略 `api_key` 保留原密钥，提交新值替换，`clear_api_key: true` 或切到 `api_key_env` 清除；任何冲突返回 `400 invalid_kind_config`，响应只回显 `api_key_configured`。

### 5.4.7 `DELETE /api/resources/{id}`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 删除其中一条资源；读不到的 id 一律 `404`——“已经没了”和“是别人的”是同一个答案，因此删除可以安全重试。
- 同时清掉关联的模型密钥行；仍在进行的任务不受此端点影响（它只删记录，不取消运行）。

### 5.4.8 `POST /api/resources/{id}/health`

需要 `resources:write`（owner 隐含全部权限）。请求体解码上限 `1 << 10` 字节。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `health` | `string` | 是 | tag 无 `omitempty`；`healthy` / `degraded` / `unhealthy` / `unknown` |

请求 JSON 示例：

```json
{ "health": "degraded" }
```

成功 `200`：

```json
{ "health": "degraded" }
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_health` | `health` 不是已知取值 |

- 手工写入一个健康值，记录的是操作员判断；与 §5.4.9 的实测探测相区别，后者会真正访问资源再写结果。
- 只读到记录且具备 `write` 级资源授权才能改；不可见或不存在返回 `404`。

### 5.4.9 `POST /api/resources/{id}/probe`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`（传入的空 `{}` 被忽略）。

成功 `200`，实测结果：

```json
{ "id": "model-0123456789abcdef", "health": "healthy", "probed": true }
```

探测失败也是 `200`，并带上机器码原因：

```json
{ "id": "agent-0123456789abcdef", "health": "unhealthy", "probed": true, "reason": "resource_unreachable" }
```

失败口径：见 §8.1 / §8.2（本节无特有错误码）。

- 立即实测该资源并保存测到的结果：有 Agent Card 的 agent 会被拉取，卡片取不到即判不可达，无论记录自称多健康。
- 探测答不出本身就是一次测量——记录落到 `unhealthy` 并把本地机器码放进可选的 `reason` 字段，而不是保留旧值或报错；这样“探过但失败”与“从没探过”可区分。
- 与 §5.4.8 共享 `health` 字段，但这里是测量结果而非人工判断；两者都要求 `write` 级资源授权。

### 5.4.10 `GET /api/resources/{id}/mcp/tools`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回服务端真正公布的工具（供运行时按真实 `inputSchema` 注册）：

```json
{
  "id": "mcp-0123456789abcdef",
  "tools": [
    {
      "name": "list_resources",
      "description": "list_resources",
      "inputSchema": { "type": "object" }
    }
  ]
}
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_kind` | 记录不是 `mcp` |
| `400` | `invalid_transport` | stdio 或 legacy SSE 传输 |
| `404` | `not_found` | 记录不存在或不可见 |
| `500` | `resource_unreachable` | 连不上或答不出 `tools/list` |

- `GET .../mcp/tools` 返回服务端真正公布的工具，供运行时按真实 `inputSchema` 注册，而不是替通用工具猜参数；凭据来自记录的 `credential_env`，值只在调用时从进程环境读取。它只支持 Streamable HTTP：stdio 记录需要一次独立租约，因此与 legacy SSE 一样以 `invalid_transport` 拒绝；非 MCP 记录以 `invalid_kind` 拒绝。连不上或答不出 `tools/list` 时返回 `resource_unreachable`，绝不退化成空列表——「无法列出」与「没有工具」必须是两件事。
- 出站请求的 `Accept` 同时声明 `application/json` 与 `text/event-stream`，这是 MCP Streamable HTTP 规范对客户端的要求（两种类型都要列、都要能读）。因此服务端可以回一个纯 JSON-RPC 报文，也可以把同一个报文作为 SSE 的 `data:` 帧发出，两种应答使用同一套解析：取到第一个带 `id` 与 `result`/`error` 的 JSON-RPC **响应**帧即结束读取，其前的通知帧与注释心跳跳过，也不等流关闭（规范允许服务端在应答后继续持有该流）。服务端两者都不给时按 `resource_unreachable` 处理，不会被当成「没有工具」。
- 可见性决定谁能看到这条 MCP 记录；工具白名单 `tool_allowlist` 决定能调用哪些工具，两者互不替代。

### 5.4.11 `POST /api/resources/{id}/status`

需要 `registry:curate`（owner 隐含全部权限）。请求体解码上限 `1 << 12` 字节。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `status` | `string` | 是 | tag 无 `omitempty`；`draft` / `pending` / `approved` / `rejected` / `deprecated` |
| `reason` | `string` | 否 | tag 带 `omitempty`，审批人给出的事由 |

请求 JSON 示例（e2e 的状态机流转）：

```json
{ "status": "pending" }
```

成功 `200`，返回状态推进后的 `Entry`：

```json
{
  "id": "skill-0123456789abcdef",
  "kind": "skill",
  "name": "e2e-draft-skill",
  "status": "pending",
  "visibility": "public",
  "namespace": "default",
  "createdAt": "2026-01-30T08:00:00Z",
  "updatedAt": "2026-01-30T08:00:00Z"
}
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_status_transition` | `status` 非法或不是当前状态的合法流转 |
| `404` | `not_found` | 记录不存在或不可见 |

- 让一条记录沿审批状态机前进一步（如 `draft` → `pending` → `approved`）；非法流转（如 `approved` → `draft`）明确拒绝，而不是静默无操作，审批人必须知道自己那一下没生效。
- 用 `registry:curate` 而非 `resources:write`：提交/批准/拒绝/弃用是“让所有人能找到什么”的决定，与改资源本身分开授权。
- `reason` 是关于记录的操作员文本，记录日志时不带记录正文；与 §5.5 的审批队列（`/api/registries/approvals`）共享同一状态机。

### 5.4.12 `GET /api/resources/{id}/distribution`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回 `kind=agent` 资源可获得的能力包，由服务端解析：

```json
{
  "agent_id": "agent-0123456789abcdef",
  "agent_name": "demo-agent",
  "mcp": [
    {
      "id": "mcp-0123456789abcdef",
      "name": "demo-mcp",
      "namespace": "default",
      "transport": "streamable-http",
      "url": "https://example.test/mcp",
      "tool_allowlist": [],
      "auth_schemes": [],
      "env_keys": ["OPENAI_API_KEY"],
      "health": "healthy"
    }
  ],
  "skills": [
    {
      "id": "skill-0123456789abcdef",
      "name": "demo-skill",
      "version": "1.0.0",
      "triggers": [],
      "steps": [],
      "tools": [],
      "docs": "..."
    }
  ],
  "missing": [],
  "unresolved": [],
  "truncated": false
}
```

失败口径（本端点特有码）：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_kind` | 记录不是 `agent` |
| `404` | `not_found` | 记录不存在或不可见 |

- 能力包是运行时在启动时拉取的那一半；包内只含调用者有权看到的记录：引用存在但无权查看的进 `missing`，没有对应记录的进 `unresolved`——前者能确认 id 指向一条“存在但不给你”的记录，后者是绑定里的笔误，两者刻意分开。
- 绑定写在智能体自身：`kind_config.agent.mcp` 与 `.skills` 存的是资源 id，因此一次 `PUT` 仍然描述整条记录。同一份能力包有三条交付路径——本 `GET` 供运行时在启动时拉取，`message/send` 与 `message/stream` 的 `agenthub.distribution` 键随调用附带，同路径的 `POST` 则把它作为任务下发。
- 环境变量的值永不离开服务端——`mcp` 绑定只携带键名——过长的技能文档会被裁剪并标记 `truncated`。
- 只有 `kind=agent` 能给出能力包；对其它类型的记录返回 `400 invalid_kind`，而不是空包——“这条记录不是 agent”不能看起来像“这个 agent 没有能力”。

### 5.4.13 `POST /api/resources/{id}/distribution`

需要 `resources:write`（owner 隐含全部权限）。请求体为空对象，服务端不读取字段。

请求 JSON 示例：

```json
{}
```

成功 `200`，返回下发记录本身（一个普通 `Task`，可用任务端点检查与重试）：

```json
{
  "kind": "task",
  "id": "task-9c1f4d2a6b8e0357",
  "status": { "state": "submitted", "timestamp": "2026-01-30T08:00:00Z" },
  "resourceId": "agent-0123456789abcdef",
  "history": [
    {
      "role": "user",
      "parts": [
        { "type": "text", "text": "agenthub capability distribution: agent=demo-agent mcp=1 skills=1" },
        {
          "type": "data",
          "data": {
            "type": "agenthub.distribution",
            "distribution": {
              "agent_id": "agent-0123456789abcdef",
              "agent_name": "demo-agent",
              "mcp": [],
              "skills": []
            }
          }
        }
      ],
      "metadata": { "resourceId": "agent-0123456789abcdef", "distribution": true }
    }
  ]
}
```

失败口径：见 §8.1 / §8.2（本节无特有错误码：非 agent 记录 `400 invalid_kind`、不可见 `404`、hub 未装配 `503 feature_unavailable`）。

- 把 §5.4.12 的同一份能力包作为任务下发给智能体；返回的任务即下发记录——data part 直接携带 `Distribution` 本身，读取方用 `type: agenthub.distribution` 区分“操作员下发能力”与普通对话，`metadata.distribution: true` 标记选择的目标 agent。
- 任务落在 trace 里，可重试、可检查；空包是允许且必要的——它是操作员告诉 agent“能力已被收回”的方式，agent 必须能得知这一状态。
- 读取（§5.4.12）只需 `resources:read`，下发要多一步 `resources:write`：把活派给别人的 agent 是写操作；两者共享同一套可见性过滤，包内不会夹带调用者无权看到的记录。

### 5.5 命名空间

### 5.5.1 `GET /api/registries`

需要 `registries:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "registries": [
    {
      "id": "default",
      "name": "Default",
      "description": "The namespace every record without an explicit one belongs to.",
      "auto_approve": true,
      "createdAt": "2026-12-20T10:00:00Z",
      "updatedAt": "2026-12-20T10:00:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部命名空间。
- `default` 始终存在，列表按 `id` 排序。

### 5.5.2 `POST /api/registries`

需要 `registries:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 小写 slug，匹配 `^[a-z0-9][a-z0-9-]{0,62}$` |
| `name` | string | 是 | 显示名；留空时取 `id` |
| `description` | string | 否 | 说明 |
| `auto_approve` | bool | 是 | 新记录是否直接批准，为 `false` 时进入待审 |

```json
{ "id": "e2e-ns-1", "name": "E2E curated", "description": "created by e2e", "auto_approve": false }
```

成功 `201`：

```json
{
  "id": "e2e-ns-1",
  "name": "E2E curated",
  "description": "created by e2e",
  "auto_approve": false,
  "createdAt": "2026-12-20T10:00:00Z",
  "updatedAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_namespace` | `id` 不是合法 slug |

- 在命名空间中新建一条；同 `id` 再次提交按 upsert 覆盖。
- `createdAt` / `updatedAt` 由服务端写入，请求体无需携带。

### 5.5.3 `PUT /api/registries/{id}`

需要 `registries:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 请求体中的值被路径 `{id}` 覆盖 |
| `name` | string | 是 | 显示名；留空时取 `id` |
| `description` | string | 否 | 说明 |
| `auto_approve` | bool | 是 | 新记录是否直接批准 |

```json
{ "id": "e2e-ns-1", "name": "E2E curated renamed", "description": "renamed", "auto_approve": true }
```

成功 `200`：

```json
{
  "id": "e2e-ns-1",
  "name": "E2E curated renamed",
  "description": "renamed",
  "auto_approve": true,
  "createdAt": "2026-12-20T10:00:00Z",
  "updatedAt": "2026-12-20T10:05:00Z"
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 路径 `{id}` 不存在 |

- 整体替换其中一条命名空间；`createdAt` 保留原值，`updatedAt` 刷新。

### 5.5.4 `DELETE /api/registries/{id}`

需要 `registries:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_namespace` | `id` 不是合法 slug，或 `id` 为 `default` |
| `404` | `resource_not_found` | `id` 不存在 |

- 删除其中一条命名空间；`default` 是所有无命名空间记录的兜底，不可删除。

### 5.5.5 `GET /api/registries/approvals`

需要 `registry:curate`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "records": [
    {
      "id": "mcp-3f2a91",
      "kind": "mcp",
      "name": "example-server",
      "description": "pending review",
      "endpoint": "https://example.test/mcp",
      "transport": "streamable-http",
      "health": "unknown",
      "namespace": "e2e-ns-1",
      "status": "pending",
      "visibility": "private"
    }
  ],
  "total": 1
}
```

失败口径：见 §8.1 / §8.2。

- 等待审批人处理的记录，只含 `pending` 状态且对调用者可见的条目。
- `total` 是过滤后的记录数，与 `records` 长度一致。

### 5.6 上游注册中心

### 5.6.1 `GET /api/registry-sources`

需要 `sources:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `namespace` | 否 | 全部 | 命名空间 slug；非法值不报错，只是无匹配 |

成功 `200`：

```json
{
  "sources": [
    {
      "id": "e2e-src-1",
      "namespace": "default",
      "kind": "mcp",
      "name": "E2E fixture source",
      "url": "https://registry.test/servers",
      "fixture": true,
      "enabled": true,
      "createdAt": "2026-12-20T10:00:00Z",
      "updatedAt": "2026-12-20T10:00:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部上游注册中心。
- 未装配同步服务时返回 `404` `not_found`；这是受支持的部署形态，不是故障。

### 5.6.2 `POST /api/registry-sources`

需要 `sources:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 留空时由服务端生成 `src` 前缀 id |
| `namespace` | string | 是 | 记录落入的命名空间；空值按 `default` 处理 |
| `kind` | string | 是 | `mcp` 或 `skill` |
| `name` | string | 是 | 不能为空 |
| `url` | string | 是 | `http` / `https` URL |
| `auth_scheme` | string | 否 | `none`（默认）或 `bearer` |
| `auth_token_env` | string | 否 | `bearer` 时必填；只存环境变量名，不存令牌 |
| `fixture` | bool | 是 | 使用离线确定性客户端，不访问网络 |
| `enabled` | bool | 是 | 是否允许同步 |

```json
{
  "id": "e2e-src-1",
  "kind": "mcp",
  "name": "E2E fixture source",
  "url": "https://registry.test/servers",
  "namespace": "default",
  "fixture": true,
  "enabled": true
}
```

成功 `201`：

```json
{
  "id": "e2e-src-1",
  "namespace": "default",
  "kind": "mcp",
  "name": "E2E fixture source",
  "url": "https://registry.test/servers",
  "auth_scheme": "none",
  "fixture": true,
  "enabled": true,
  "createdAt": "2026-12-20T10:00:00Z",
  "updatedAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_registry_source` | `name` / `kind` / `url` / `auth_scheme` / `auth_token_env` 不合法 |
| `400` | `invalid_namespace` | `namespace` 不是合法 slug |

- 在上游注册中心中新建一条。
- 出站凭据只以环境变量名引用，令牌本身不进入数据库、API 或日志。

### 5.6.3 `PUT /api/registry-sources/{id}`

需要 `sources:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 被路径 `{id}` 覆盖 |
| `namespace` | string | 是 | 记录落入的命名空间；空值按 `default` 处理 |
| `kind` | string | 是 | `mcp` 或 `skill` |
| `name` | string | 是 | 不能为空 |
| `url` | string | 是 | `http` / `https` URL |
| `auth_scheme` | string | 否 | `none`（默认）或 `bearer` |
| `auth_token_env` | string | 否 | `bearer` 时必填；只存环境变量名 |
| `fixture` | bool | 是 | 使用离线确定性客户端 |
| `enabled` | bool | 是 | 是否允许同步 |

```json
{
  "id": "e2e-src-1",
  "kind": "mcp",
  "name": "E2E fixture source renamed",
  "url": "https://registry.test/servers",
  "namespace": "default",
  "fixture": true,
  "enabled": true
}
```

成功 `200`：

```json
{
  "id": "e2e-src-1",
  "namespace": "default",
  "kind": "mcp",
  "name": "E2E fixture source renamed",
  "url": "https://registry.test/servers",
  "auth_scheme": "none",
  "fixture": true,
  "enabled": true,
  "createdAt": "2026-12-20T10:00:00Z",
  "updatedAt": "2026-12-20T10:05:00Z"
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_registry_source` | 字段校验失败，同 `POST` |
| `400` | `invalid_namespace` | `namespace` 不是合法 slug |

- 整体替换其中一条上游注册中心；`{id}` 不存在时按 upsert 新建。
- `last_sync_at` / `last_sync_status` / `last_sync_count` / `last_sync_error` 是同步写回字段，不在请求体中维护。

### 5.6.4 `DELETE /api/registry-sources/{id}`

需要 `sources:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `resource_not_found` | `id` 不存在 |

- 删除其中一条上游注册中心；已导入的记录不会被回滚。

### 5.6.5 `POST /api/registry-sources/{id}/sync`

需要 `sources:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "status": "ok",
  "imported": 2,
  "updated": 0,
  "skipped": 0,
  "total": 2,
  "at": "2026-12-20T10:06:00Z"
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `resource_not_found` | `id` 不存在 |
| `409` | `registry_sync_in_flight` | 该源正在同步中 |
| `502` | `upstream_unreachable` | 上游连不上 |
| `502` | `upstream_malformed` | 上游应答结构不可用 |
| `502` | `upstream_credentials_missing` | 上游所需的凭据环境变量未配置 |
| `502` | `source_disabled` | 源被禁用 |

- 立即拉取一个上游注册中心，并把结果合并进目录。
- 合并键是 `(namespace, name, version)`：已存在的记录原地刷新并保留审批状态，新记录按命名空间默认状态进入。
- 上游失败以 `502` 加机器码返回，不会退化成空的成功结果。

### 5.6.6 `POST /api/registry-sources/{id}/prune`

需要 `sources:manage`（owner 隐含全部权限）。可选 JSON 请求体（空体等价于 `{}`）：

| 字段 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `dry_run` | bool | `false` | 只预览候选删除（`deleted: 0`，`candidates` 列出将被删除的记录 id），不修改目录 |
| `confirm_all` | bool | `false` | 显式确认「整源替换」；未设置且上游与现有记录零重合时拒绝删除 |

重新读取该源的上游载荷，按 `source_id` 找出所有归属记录（**不限于源当前命名空间**，因此命名空间迁移后留在旧命名空间的归属记录也会被清理），删除「`(namespace, name, version)` 不在当前上游载荷中」的记录；其它来源与手工登记的记录不受影响。成功 `200`：

```json
{
  "deleted": 2,
  "deleted_ids": ["res-1", "res-2"],
  "candidates": ["res-1", "res-2"],
  "dry_run": false,
  "at": "2026-12-23T10:06:00Z"
}
```

当上游载荷与现有归属记录在 `(name, version)` 上完全没有交集时（整源替换），为防一份有效但完全不同的目录静默删光全部记录，未传 `confirm_all: true` 返回 `409`：

```json
{
  "status": "failed",
  "deleted": 0,
  "error": "prune_confirm_required",
  "confirm_required": true,
  "candidates": ["res-1", "res-2", "res-3"],
  "at": "2026-12-23T10:06:00Z"
}
```

`dry_run: true` 对整源替换同样返回 `confirm_required: true` 与候选列表，但不会报错也不会删除。控制台先预览再要求确认。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `bad_request` | 上游载荷为空、超过 `MaxSyncRecords` 截断上限、含空白名称、请求体不是合法 JSON，或整源替换未确认；为防误删，拒绝执行 |
| `404` | `resource_not_found` | `id` 不存在，或未配置源服务 |
| `409` | `registry_sync_in_flight` | 该源正在同步或清理中 |
| `409` | `prune_confirm_required` | 响应带 `confirm_required: true` 与 `candidates`，需显式 `confirm_all: true` |
| `502` | `upstream_unreachable` | 上游连不上 |
| `502` | `upstream_malformed` | 上游应答结构不可用 |
| `502` | `upstream_credentials_missing` | 上游所需的凭据环境变量未配置 |
| `502` | `source_disabled` | 源被禁用 |

- `prune` 是显式操作，不随 `sync` 自动执行；上游失败时绝不删除任何记录。
- 删除记录会级联清理其 `resource_grants`，但不会改写 agent 的 `kind_config.agent.skills`（其中指向旧记录的 id 需由调用方重新绑定）。
- 不改变源上的 `last_sync_count`（它仍表示最近一次 `sync` 的 `imported + updated`）。

### 5.7 任务

### 5.7.1 `GET /api/tasks`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "tasks": [
    {
      "id": "task-7a1c42",
      "contextId": "ctx-1",
      "status": { "state": "completed", "timestamp": "2026-12-20T10:00:00Z" },
      "artifacts": [],
      "metadata": {}
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部任务。
- 返回的是 `a2a.Task` 原样投影，字段以 `a2a` 包的类型为准。

### 5.7.2 `GET /api/tasks/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "task-7a1c42",
  "contextId": "ctx-1",
  "status": { "state": "completed", "timestamp": "2026-12-20T10:00:00Z" },
  "artifacts": [],
  "metadata": {}
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 任务不存在 |

- 按 id 读取其中一条任务。

### 5.7.3 `GET /api/tasks/{id}/spans`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "spans": [
    {
      "id": "span-4b8e10",
      "taskId": "task-7a1c42",
      "resourceId": "mcp-3f2a91",
      "kind": "mcp",
      "label": "call resource",
      "startAt": "2026-12-20T10:00:00Z",
      "endAt": "2026-12-20T10:00:01Z",
      "durationMs": 1000,
      "status": "ok"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 任务不存在 |

- 单个任务的追踪片段，按 `startAt` 回放为时间线。
- `status` 取 `ok` / `error` / `input-required` / `skipped`。

### 5.7.4 `GET /api/tasks/{id}/events`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `since` | 否 | `0` | 非负 `seq`；解析失败按 `0` 从头回放 |
| `task` | 否 | — | 任务 id 别名，优先于 `id` 与路径 `{id}` |
| `id` | 否 | — | `task` 缺省时的别名，优先于路径 `{id}` |

成功 `200`，`Content-Type: text/event-stream`，逐帧如下：

```text
event: task_status_update
data: {"kind":"status_update","taskId":"task-7a1c42","contextId":"ctx-1","status":{"state":"completed"},"final":true}

event: task_artifact_update
data: {"kind":"artifact_update","taskId":"task-7a1c42","contextId":"ctx-1","artifact":{"artifactId":"a-1","name":"result"}}

event: message
data: {"kind":"message","role":"agent","parts":[{"type":"text","text":"done"}]}

event: task_span_update
data: {"id":"span-4b8e10","taskId":"task-7a1c42","label":"call resource","startAt":"2026-12-20T10:00:00Z","durationMs":1000,"status":"ok"}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 任务不存在 |

- 回访一个任务的事件流：先回放持久化的帧，再跟随实时 broker，直到终态帧结束。
- 无 `since` 且无持久化帧时，用 span、artifact 与当前状态重建现场。
- 流中途的拒绝以 `error` 事件承载 JSON-RPC 错误对象，不走 `{"code":"..."}` 信封（见 §8.1）。

### 5.7.5 `POST /api/tasks/{id}/cancel`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "task-7a1c42",
  "contextId": "ctx-1",
  "status": { "state": "canceled", "timestamp": "2026-12-20T10:01:00Z" },
  "artifacts": [],
  "metadata": {}
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `task_not_found` | 任务不存在 |
| `400` | `task_not_cancelable` | 任务已结束或当前状态不允许取消 |

- 取消仍在运行的任务。

### 5.7.6 `POST /api/tasks/{id}/resume`

需要 `tasks:write`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 被路径 `{id}` 覆盖 |
| `taskId` | string | 否 | `id` 的别名 |
| `message` | object | 是 | A2A `Message`，含 `role` 与 `parts` |
| `metadata` | object | 否 | 附加元数据 |

```json
{
  "message": { "role": "user", "parts": [{ "type": "text", "text": "approved" }] }
}
```

成功 `200`：

```json
{
  "id": "task-7a1c42",
  "contextId": "ctx-1",
  "status": { "state": "completed", "timestamp": "2026-12-20T10:02:00Z" },
  "artifacts": [],
  "metadata": {}
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `task_not_found` | 任务不存在 |
| `400` | `task_not_resumable` | 任务未停在 `input-required` |

- 回答正在等待输入的任务；`message` 的形状来自 `a2a.TaskResumeParams`。

### 5.7.7 `DELETE /api/tasks`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{ "deleted": 3, "kept": 1 }
```

失败口径：见 §8.1 / §8.2。

- 删除已结束的任务记录，仍在进行的运行会保留并计入 `kept`。
- `deleted` / `kept` 是本次清理的计数，不是全库统计。

### 5.8 导出

### 5.8.1 `GET /api/export/mcp`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "servers": [
    {
      "name": "example-server",
      "version": "1.0.0",
      "description": "example MCP server",
      "endpoint": "https://example.test/mcp",
      "transport": "streamable-http",
      "capabilities": ["tools"],
      "resourceKind": "mcp",
      "health": "healthy",
      "namespace": "default"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 把全部已批准记录导出为 MCP 服务描述；导出基于调用者可见的集合。
- 草稿、待审、拒绝与弃用的记录不会进入导出。

### 5.8.2 `GET /api/export/agent-card`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "name": "agenthub",
  "description": "A2A interconnection platform for model, agent, mcp, skill and cli resources.",
  "url": "https://hub.example.test",
  "version": "dev",
  "protocolVersion": "1.0.0",
  "capabilities": {
    "streaming": true,
    "pushNotifications": true,
    "stateTransitionHistory": true
  },
  "defaultInputModes": ["text"],
  "defaultOutputModes": ["text", "data"],
  "skills": [
    {
      "id": "mcp-3f2a91",
      "name": "example-server",
      "description": "mcp resource",
      "tags": ["mcp"],
      "inputModes": ["text"],
      "outputModes": ["text", "data"],
      "resourceKind": "mcp"
    }
  ],
  "authentication": { "schemes": ["bearer"] },
  "provider": { "organization": "ariacompute" },
  "documentationUrl": "https://hub.example.test/healthz",
  "metadata": { "resourceCounts": { "mcp": 1 }, "resourceTotal": 1 }
}
```

失败口径：见 §8.1 / §8.2。

- 已批准记录聚合出的 Agent Card；每条可见的已批准资源成为一项 `skills`。
- `metadata.resourceCounts` / `metadata.resourceTotal` 只统计调用者可见的记录，避免暴露不可见资源的存在。

### 5.9 用户

### 5.9.1 `GET /api/users`

需要 `users:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `q` | 否 | 空 | 用户检索串；空值返回全部 |

成功 `200`：

```json
{
  "users": [
    {
      "id": "user-1a2b3c",
      "email": "e2e-user@example.test",
      "name": "E2E User",
      "status": "active",
      "isOwner": false,
      "hasPassword": true,
      "roles": [],
      "groups": [],
      "createdAt": "2026-12-20T10:00:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部用户。
- `hasPassword` 表示是否设置了密码；密码哈希永不出现在响应中。

### 5.9.2 `POST /api/users`

需要 `users:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `email` | string | 是 | 规范化后须为合法邮箱 |
| `password` | string | 是 | 须通过密码强度检查 |
| `name` | string | 是 | 显示名 |
| `status` | string | 是 | `active`（空值同义）或 `disabled`；后者账号存在但不能登录 |
| `roles` | string[] | 是 | 角色 id；空数组表示不分配 |
| `groups` | string[] | 是 | 用户组 id；空数组表示不分配 |

```json
{
  "email": "e2e-user-1@example.test",
  "password": "e2e-password-123",
  "name": "E2E User",
  "status": "active",
  "roles": [],
  "groups": []
}
```

成功 `201`：

```json
{
  "user": {
    "id": "user-1a2b3c",
    "email": "e2e-user-1@example.test",
    "name": "E2E User",
    "status": "active",
    "isOwner": false,
    "hasPassword": true,
    "roles": [],
    "groups": [],
    "createdAt": "2026-12-20T10:00:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `email_taken` | 邮箱已被占用 |
| `400` | `weak_password` | 密码强度不足 |
| `400` | `invalid_email` | 邮箱格式非法 |
| `400` | `bad_request` | `status` 不是 `active` / `disabled` / 空 |

- 在用户中新建一条；`disabled` 账号在成员关系写入前完成状态设置，失败不会留下半成品。

### 5.9.3 `GET /api/users/{id}`

需要 `users:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "user": {
    "id": "user-1a2b3c",
    "email": "e2e-user-1@example.test",
    "name": "E2E User",
    "status": "active",
    "isOwner": false,
    "hasPassword": true,
    "roles": [],
    "groups": [],
    "createdAt": "2026-12-20T10:00:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 用户不存在 |

- 按 id 读取其中一条用户。

### 5.9.4 `PUT /api/users/{id}`

需要 `users:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `email` | string | 是 | 留空表示不改；非空须为合法邮箱 |
| `name` | string | 是 | 留空表示不改 |
| `password` | string | 是 | 留空表示不改；非空须通过强度检查 |
| `status` | string | 是 | `active` / `disabled`；空值表示不改 |
| `roles` | string[] | 是 | 省略表示保持不变，`[]` 表示清空 |
| `groups` | string[] | 是 | 省略表示保持不变，`[]` 表示清空 |

```json
{ "name": "E2E User Renamed", "status": "active" }
```

成功 `200`：

```json
{
  "user": {
    "id": "user-1a2b3c",
    "email": "e2e-user-1@example.test",
    "name": "E2E User Renamed",
    "status": "active",
    "isOwner": false,
    "hasPassword": true,
    "roles": [],
    "groups": [],
    "createdAt": "2026-12-20T10:00:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 用户不存在 |
| `400` | `invalid_email` | `email` 格式非法 |
| `400` | `weak_password` | `password` 强度不足 |
| `400` | `bad_request` | `status` 非法，或停用最后一个仍持有凭据的 owner |

- 整体替换其中一条用户；空字段按“不改动”处理。
- 最后一个 owner 必须保持启用且保留凭据，否则实例会失去可撤销操作的人。

### 5.9.5 `DELETE /api/users/{id}`

需要 `users:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 用户不存在 |
| `400` | `bad_request` | 删除自己，或目标为 owner |

- 删除其中一条用户；同时吊销其全部活跃会话。
- 该调用者不能删除自己的账号，控制台也会禁用该按钮。

### 5.9.6 `DELETE /api/users/{id}/sessions`

需要 `sessions:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

- 吊销某个用户的全部会话；用户不存在时同样返回 `204`，不泄露账号是否存在。

删除用户是软删除：用户行会被保留，以便以它命名的审计记录、任务与授权得以留存，同时吊销其
全部活跃会话，使已删除的身份无法继续工作。账户的 `status` 变为 `deleted`——这与可逆的
`disabled`（停用）不同。启用与停用通过 `PUT /api/users/{id}` 在 `active` 与 `disabled` 之间
切换；被软删除的账户也可用同样的方式重新启用。

### 5.10 角色、用户组与授权

### 5.10.1 `GET /api/permissions`

需要 `roles:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "permissions": [
    { "code": "resources:read", "description": "查看资源" },
    { "code": "tasks:write", "description": "取消与恢复任务" }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部权限；无持久化存储时返回完整权限词表但 `description` 为空。

### 5.10.2 `GET /api/roles`

需要 `roles:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "roles": [
    {
      "id": "role-viewer",
      "name": "Viewer",
      "description": "read-only access",
      "builtin": true,
      "permissions": ["resources:read", "tasks:read"]
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部角色，含内置角色。

### 5.10.3 `POST /api/roles`

需要 `roles:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 是 | 角色名，须唯一 |
| `description` | string | 是 | 说明 |
| `permissions` | string[] | 是 | 权限码数组，元素须在权限词表内 |

```json
{
  "name": "e2e-role-1",
  "description": "created by e2e",
  "permissions": ["resources:read"]
}
```

成功 `201`：

```json
{
  "role": {
    "id": "role-1a2b3c",
    "name": "e2e-role-1",
    "description": "created by e2e",
    "builtin": false,
    "permissions": ["resources:read"]
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `role_already_exists` | 角色名已存在 |
| `400` | `unknown_permission` | `permissions` 含词表外的权限码 |

- 在角色中新建一条；`id` 由服务端生成，`builtin` 为 `false`。

### 5.10.4 `PUT /api/roles/{id}`

需要 `roles:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 角色 id，与路径 `{id}` 一致 |
| `name` | string | 是 | 留空表示不改 |
| `description` | string | 是 | 留空表示不改 |
| `permissions` | string[] | 是 | 省略表示不改矩阵，`[]` 表示清空 |

```json
{ "id": "role-1a2b3c", "name": "E2E Role Renamed", "permissions": ["resources:read"] }
```

成功 `200`：

```json
{
  "role": {
    "id": "role-1a2b3c",
    "name": "E2E Role Renamed",
    "description": "created by e2e",
    "builtin": false,
    "permissions": ["resources:read"]
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 角色不存在 |
| `409` | `role_already_exists` | 改名后与其他角色重名 |
| `400` | `unknown_permission` | `permissions` 含词表外的权限码 |

- 整体替换其中一条角色；内置角色可以改权限，但不能删除。

### 5.10.5 `DELETE /api/roles/{id}`

需要 `roles:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 角色不存在 |
| `403` | `builtin_role` | 目标为内置角色 |

- 删除其中一条角色，同时清理其权限、用户与用户组关联。

### 5.10.6 `GET /api/groups`

需要 `roles:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "groups": [
    {
      "id": "group-1a2b3c",
      "name": "e2e-group-1",
      "description": "created by e2e",
      "roles": ["role-viewer"]
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部用户组及其携带的角色。

### 5.10.7 `POST /api/groups`

需要 `roles:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 是 | 用户组名，须唯一 |
| `description` | string | 是 | 说明 |
| `roles` | string[] | 是 | 角色 id 数组 |

```json
{ "name": "e2e-group-1", "description": "created by e2e", "roles": [] }
```

成功 `201`：

```json
{
  "group": {
    "id": "group-1a2b3c",
    "name": "e2e-group-1",
    "description": "created by e2e",
    "roles": []
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `group_already_exists` | 用户组名已存在 |

- 在用户组中新建一条；`id` 由服务端生成。

### 5.10.8 `PUT /api/groups/{id}`

需要 `roles:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 是 | 留空表示不改 |
| `description` | string | 是 | 留空表示不改 |
| `roles` | string[] | 是 | 省略表示保持不变，`[]` 表示清空 |

```json
{ "name": "E2E Group Renamed", "roles": [] }
```

成功 `200`：

```json
{
  "group": {
    "id": "group-1a2b3c",
    "name": "E2E Group Renamed",
    "description": "created by e2e",
    "roles": []
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 用户组不存在 |
| `409` | `group_already_exists` | 改名后与其他用户组重名 |

- 整体替换其中一条用户组。

### 5.10.9 `DELETE /api/groups/{id}`

需要 `roles:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 用户组不存在 |

- 删除其中一条用户组，同时清理成员关系，以及以该组为授予对象的资源授权。

### 5.10.10 `GET /api/grants`

需要 `grants:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `resource` | 否 | 空 | 资源 id；空值返回全部授权 |

成功 `200`：

```json
{
  "grants": [
    {
      "id": "grant-1a2b3c",
      "resourceId": "mcp-3f2a91",
      "principalKind": "user",
      "principalId": "user-1a2b3c",
      "level": "read"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 列出全部授权，可按 `resource` 过滤。

### 5.10.11 `POST /api/grants`

需要 `grants:manage`（owner 隐含全部权限）。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `resourceId` | string | 是 | 资源 id，须存在 |
| `principalKind` | string | 是 | `user` 或 `group` |
| `principalId` | string | 是 | 用户或用户组 id，须存在 |
| `level` | string | 是 | `read` 或 `write` |

```json
{
  "resourceId": "mcp-3f2a91",
  "principalKind": "user",
  "principalId": "user-1a2b3c",
  "level": "read"
}
```

成功 `201`：

```json
{
  "grant": {
    "id": "grant-1a2b3c",
    "resourceId": "mcp-3f2a91",
    "principalKind": "user",
    "principalId": "user-1a2b3c",
    "level": "read"
  }
}
```

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `invalid_grant` | `principalKind` 不是 `user` / `group`，或 `level` 不是 `read` / `write` |
| `404` | `not_found` | 资源、用户或用户组不存在 |

- 在授权中新建一条；授予已删除的主体会被拒绝，避免留下无人能撤销的限制。

### 5.10.12 `DELETE /api/grants/{id}`

需要 `grants:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。

特有错误：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | 授权不存在 |

- 删除其中一条授权。

内置角色（`role-viewer` / `role-operator` / `role-admin`）不可删除，但可以改权限。
用户组携带角色，成员自动继承；组同时可作为资源授权的授予对象。传 `roles: []` 表示清空，
省略该字段表示保持不变。

### 5.11 备份

### 5.11.1 `GET /api/backups`

需要 `backups:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "enabled": true,
  "dir": "/var/lib/agenthub/backups",
  "engine": "builtin",
  "nextRun": "2026-12-21T03:00:00Z",
  "activeTasks": 0,
  "checkpoints": [
    {
      "id": "bkp-0123456789ab",
      "kind": "manual",
      "engine": "builtin",
      "status": "ok",
      "label": "e2e",
      "sizeBytes": 4096,
      "rowCount": 128,
      "tableCount": 12,
      "durationMs": 42,
      "checksum": "9f86d081884c",
      "schema": "v1",
      "createdAt": "2026-12-20T10:00:00Z",
      "finishedAt": "2026-12-20T10:00:00Z"
    }
  ],
  "keepLast": 5,
  "maxAgeDays": 30,
  "scheduleMode": "interval"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backup_in_progress` | 读取检查点目录或计划时另一备份/恢复占用数据库。 |

- 未配置备份目录时不是故障：仍返回 `200`，`enabled` 为 `false`，`reason` 为 `backups_disabled`，`checkpoints` 为空数组。
- `checksum` 是供人眼比对的前 12 位摘要；完整值留在服务端，恢复时用于校验归档。

### 5.11.2 `POST /api/backups`

需要 `backups:manage`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `label` | `string` | 是 | 检查点标签；去除首尾空白后超过 `120` 字符截断。 |

```json
{ "label": "e2e" }
```

成功 `201`：

```json
{
  "checkpoint": {
    "id": "bkp-0123456789ab",
    "kind": "manual",
    "engine": "builtin",
    "status": "ok",
    "label": "e2e",
    "sizeBytes": 4096,
    "rowCount": 128,
    "tableCount": 12,
    "durationMs": 42,
    "checksum": "9f86d081884c",
    "schema": "v1",
    "createdAt": "2026-12-20T10:00:00Z",
    "finishedAt": "2026-12-20T10:00:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `409` | `backup_in_progress` | 另一备份或恢复正在占用数据库。 |
| `409` | `backup_table_guarded` | 带 `BEFORE TRUNCATE` 触发器的表被内置引擎拒绝。 |
| `409` | `backup_checksum_mismatch` | 写后校验失败。 |
| `409` | `backup_schema_mismatch` | 归档携带当前构建不认识的 schema。 |
| `409` | `backup_invalid_archive` | 归档内容不被识别为 agenthub 检查点。 |
| `503` | `backup_engine_unavailable` | 没有可用的 dump 引擎（`AGENTHUB_BACKUP_ENGINE` 配置不可用）。 |
| `500` | `backup_engine_failed` | 引擎在导出过程中失败。 |
| `500` | `backup_failed` | 其他未分类的检查点失败。 |

- 空请求体不是解码错误：该端点走可选解码，未传 `label` 时按空标签处理。
- 手动检查点与调度器走同一条代码路径，因此成功一次即证明计划本身可用。

### 5.11.3 `GET /api/backups/schedule`

需要 `backups:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "schedule": {
    "mode": "off",
    "enabled": false,
    "intervalSec": 3600,
    "dailyTime": "03:00",
    "timezone": "UTC",
    "cronExpr": "",
    "keepLast": 5,
    "maxAgeDays": 30
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `409` | `backup_in_progress` | 读取计划时另一备份/恢复占用数据库。 |

- `nextRun` 只在确有计划下一次执行时出现；计划关闭时省略，这不是错误。

### 5.11.4 `PUT /api/backups/schedule`

需要 `backups:manage`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `mode` | `string` | 是 | 计划模式：`off` / `interval` / `daily` / `cron`。 |
| `enabled` | `bool` | 是 | 是否启用计划。 |
| `intervalSec` | `int64` | 是 | `interval` 模式的间隔秒数；非正值回落到默认值。 |
| `dailyTime` | `string` | 是 | `daily` 模式的 `HH:MM`；空值回落到默认值。 |
| `timezone` | `string` | 是 | 时区；空值回落到默认值。 |
| `cronExpr` | `string` | 是 | `cron` 模式的表达式。 |
| `keepLast` | `int` | 是 | 至少保留的检查点数。 |
| `maxAgeDays` | `int` | 是 | 保留天数的上限。 |

```json
{
  "mode": "off",
  "enabled": false,
  "intervalSec": 3600,
  "dailyTime": "03:00",
  "timezone": "UTC",
  "cronExpr": "",
  "keepLast": 5,
  "maxAgeDays": 30
}
```

成功 `200`：

```json
{
  "schedule": {
    "mode": "off",
    "enabled": false,
    "intervalSec": 3600,
    "dailyTime": "03:00",
    "timezone": "UTC",
    "cronExpr": "",
    "keepLast": 5,
    "maxAgeDays": 30
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `400` | `backup_schedule_invalid` | 模式、时间、时区、间隔、保留数或 `cronExpr` 不合法；计划不会被保存。 |
| `409` | `backup_in_progress` | 保存计划时另一备份/恢复占用数据库。 |
| `500` | `backup_failed` | 其他未分类的计划保存失败。 |

- 表单只提交当前模式可见的字段；其余字段从默认值补齐，以免切换模式后留下空时间或未知时区。

### 5.11.5 `GET /api/backups/{id}`

需要 `backups:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "checkpoint": {
    "id": "bkp-0123456789ab",
    "kind": "manual",
    "engine": "builtin",
    "status": "ok",
    "label": "e2e",
    "sizeBytes": 4096,
    "rowCount": 128,
    "tableCount": 12,
    "durationMs": 42,
    "checksum": "9f86d081884c",
    "schema": "v1",
    "createdAt": "2026-12-20T10:00:00Z",
    "finishedAt": "2026-12-20T10:00:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `404` | `backup_not_found` | 检查点不存在、尚未完成或归档路径已越出备份目录。 |

### 5.11.6 `DELETE /api/backups/{id}`

需要 `backups:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `404` | `backup_not_found` | 检查点不存在或不属于当前备份目录。 |

### 5.11.7 `GET /api/backups/{id}/download`

需要 `backups:manage`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回归档字节，不返回 JSON 信封：

```http
HTTP/1.1 200 OK
Content-Type: application/gzip
Content-Disposition: attachment; filename="bkp-0123456789ab.tar.gz"
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `404` | `backup_not_found` | 检查点不存在或归档不在目录中。 |
| `409` | `backup_checksum_mismatch` | 交付前复校发现归档已改变。 |

- 下载路由会在交出文件前重新核对校验和，避免把磁盘上已损坏的归档交给操作者。

### 5.11.8 `POST /api/backups/{id}/restore`

需要 `backups:manage`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `confirm` | `string` | 是 | 必须回显路径中的检查点 `id`，或其短形式。 |

```json
{ "confirm": "bkp-0123456789ab" }
```

成功 `200`：

```json
{
  "checkpoint": {
    "id": "bkp-0123456789ab",
    "kind": "manual",
    "engine": "builtin",
    "status": "ok",
    "label": "e2e",
    "restoredAt": "2026-12-20T11:00:00Z",
    "restoredBy": "admin@example.com",
    "createdAt": "2026-12-20T10:00:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `409` | `backups_disabled` | 实例未配置备份目录。 |
| `400` | `restore_confirm_required` | `confirm` 为空、与路径 `id` 不一致。 |
| `404` | `backup_not_found` | 检查点不存在或状态不可恢复。 |
| `503` | `restore_busy` | 另一备份或恢复正在占用数据库。 |
| `409` | `backup_checksum_mismatch` | 归档内容与写入时校验和不一致。 |
| `409` | `backup_schema_mismatch` | 归档包含当前构建不认识的 migration。 |
| `409` | `backup_invalid_archive` | 归档内容不能被解析为有效检查点。 |
| `409` | `backup_table_guarded` | 归档中的表带 `BEFORE TRUNCATE` 触发器。 |
| `500` | `restore_failed` | 回滚检查点、停服、装载、迁移或重载任一步失败。 |

- 恢复前会先为将被替换的状态打一个预恢复检查点，并在整个过程中持有独占锁。
- 每次尝试都以操作者身份记入日志；空请求体不是解码错误，而是未确认恢复。

检查点只携带应用表：检查点目录与只追加审计账本既不导出也不被清空，因此一次回退既保留归档
自身的记录，也保留它周围的审计轨迹。内置引擎以一条 TRUNCATE 清空 schema，所以带
BEFORE TRUNCATE 触发器的表会被 `backup_table_guarded` 拒绝——存在这类表时请改用 pg_dump 引擎。

### 5.12 API 密钥

### 5.12.1 `GET /api/api-keys`

需要 `session`。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "apiKeys": [
    {
      "id": "key-0123456789ab",
      "userId": "user-01",
      "name": "deploy",
      "prefix": "ahk_live_abc",
      "scopes": ["resources:read"],
      "createdAt": "2026-12-20T10:00:00Z",
      "revoked": false,
      "createdBy": "user-01"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- 持有 `apikeys:manage` 的调用者列出全部密钥；其他调用者只列出自己的。owner 隐含全部权限。
- `lastUsedAt`、`expiresAt` 只在有值时出现；令牌哈希永远不会出现在响应里。

### 5.12.2 `POST /api/api-keys`

需要 `session`。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | `string` | 是 | 密钥名称；空名称返回 `400 api_key_name_required`。 |
| `scopes` | `[]string` | 是 | 权限范围；不得超出调用者可授予的权限。 |
| `userId` | `string` | 是 | 目标用户；省略或等于自身时创建自己的密钥，为他人创建需 `apikeys:manage`。 |
| `expiresInDays` | `*int` | 是 | 过期天数；大于 `0` 时按 UTC 计算过期时间。 |

```json
{
  "name": "e2e-key",
  "scopes": ["resources:read"],
  "expiresInDays": 1
}
```

成功 `201`：

```json
{
  "apiKey": {
    "id": "key-0123456789ab",
    "userId": "user-01",
    "name": "e2e-key",
    "prefix": "ahk_live_abc",
    "scopes": ["resources:read"],
    "createdAt": "2026-12-20T10:00:00Z",
    "expiresAt": "2026-12-21T10:00:00Z",
    "revoked": false,
    "createdBy": "user-01"
  },
  "token": "ahk_live_abc..."
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `api_key_name_required` | `name` 为空。 |
| `400` | `api_key_invalid_scope` | `scopes` 超出调用者可授予的权限。 |

- 原始 `token` 仅此一次返回；存储层只保留哈希与展示用 `prefix`。

### 5.12.3 `GET /api/api-keys/{id}`

需要 `session`。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "apiKey": {
    "id": "key-0123456789ab",
    "userId": "user-01",
    "name": "e2e-key",
    "prefix": "ahk_live_abc",
    "scopes": ["resources:read"],
    "createdAt": "2026-12-20T10:00:00Z",
    "revoked": false,
    "createdBy": "user-01"
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `api_key_not_found` | 密钥不存在。 |

- 只能读取自己的密钥，或持有 `apikeys:manage` 时读取任意密钥；owner 隐含全部权限。

### 5.12.4 `PUT /api/api-keys/{id}`

需要 `session`。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | `*string` | 是 | 新名称；非 `nil` 时替换。 |
| `expiresAt` | `time.Time` | 是 | 新过期时间；非 `nil` 时替换。 |
| `scopes` | `[]string` | 是 | 非 `nil` 时整体替换权限范围，并受调用者权限约束。 |

```json
{
  "name": "E2E Key Renamed",
  "scopes": ["resources:read"]
}
```

成功 `200`：

```json
{
  "apiKey": {
    "id": "key-0123456789ab",
    "userId": "user-01",
    "name": "E2E Key Renamed",
    "prefix": "ahk_live_abc",
    "scopes": ["resources:read"],
    "createdAt": "2026-12-20T10:00:00Z",
    "revoked": false,
    "createdBy": "user-01"
  }
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `api_key_not_found` | 密钥不存在。 |
| `400` | `api_key_invalid_scope` | `scopes` 超出调用者可授予的权限。 |

- 只能修改自己的密钥，或持有 `apikeys:manage` 时修改任意密钥；owner 隐含全部权限。

### 5.12.5 `DELETE /api/api-keys/{id}`

需要 `session`。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `api_key_not_found` | 密钥不存在。 |

- 吊销是软删除：密钥立即停止认证，但记录保留以供审计。

### 5.13 运维

### 5.13.1 `GET /healthz`

需要 `public`。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "status": "ok",
  "version": "dev",
  "commit": "unknown",
  "buildNote": "",
  "agentVersion": "1.20.0",
  "dshVersion": "0.2.2-rc.2",
  "updatedAt": "2026-12-21T12:00:00Z",
  "stale": false,
  "mixed": false,
  "runtimeVersions": {
    "updatedAt": "2026-12-21T12:00:00Z",
    "stale": false,
    "mixed": false,
    "targets": {
      "http://agent-cloud-a:8080": {
        "agentVersion": "1.20.0",
        "dshVersion": "0.2.2-rc.2",
        "updatedAt": "2026-12-21T12:00:00Z",
        "stale": false
      }
    }
  },
  "protocolVersion": "1.0.0",
  "env": "dev",
  "mode": "mock",
  "resources": { "agent": 3, "mcp": 1 },
  "health": { "healthy": 4 },
  "tasks": 2,
  "methods": ["message/send", "tasks/get", "tasks/cancel"],
  "legacyMethods": false,
  "pushEnabled": false,
  "auth": "session",
  "database": "up"
}
```

失败口径：见 §8.1 / §8.2。

- `auth` 取 `session` / `anonymous` / `disabled`；`database` 取 `up` / `down` / `unknown`。
- `version` / `commit` / `buildNote` 是 agenthub 构建戳；`agentVersion` / `dshVersion` 不是构建参数，
  而是后台从各 agent-cloud 的 `GET /v1/admin/runtime-version` 拉取并缓存的运行时版本。复用
  `AGENTHUB_DSH_RECLAIM_TARGETS`、`TOKEN_FILE` 与 `TIMEOUT_SEC`，但开关与 reclaim 解耦：
  `AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC`（默认 60 秒，0 关闭，负数拒绝）只控制轮询本身，
  reclaim 间隔为 0 时仍会轮询；启用时目标、令牌与超时同样必须通过校验。未配置或从未成功
  拉取时摘要字段为空串，控制台自动隐藏；失败保留上次成功值，不影响探针本身。
- 顶层 `updatedAt` / `stale` / `mixed` 是 `runtimeVersions` 同名字段的镜像，便于只读顶层字段的
  探针与脚本直接判断新鲜度与一致性。`runtimeVersions` 始终存在：`updatedAt` 是最近一次成功答案的时间（RFC3339，未成功过为空串）；
  `stale` 在超过两个轮询间隔未刷新时为 `true`（此时仍返回上次成功值；零时间戳即从未应答，
  不判 `stale`）；`mixed` 仅在至少两个**有版本且未陈旧**的目标版本不一致时为 `true`（全挂或
  只剩陈旧值时为 `false`）；`targets` 覆盖全部已配置目标，按规范化目标 URL 索引，每项含
  `agentVersion` / `dshVersion` / `updatedAt` / `stale`，从未应答的目标仍列出，四个字段为
  空串且 `stale: false`。顶层 `agentVersion` / `dshVersion` 是摘要值：从已成功目标中按 URL
  字典序取第一个（与 `TARGETS` 配置顺序无关），完整值看 `targets`。控制台把运行时版本单独
  成行渲染（可换行），`mixed` 时追加 `mixed`，`stale` 时追加 `stale` 并置灰加删除线。
- 数据库探测失败时整体返回 `503`，但 `status` 字段仍为 `ok`（进程活着，依赖不健康）。

### 5.14 协作

### 5.14.1 `GET /api/workspace`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "agents": [
    {
      "id": "agent-0123456789ab",
      "kind": "agent",
      "name": "planner",
      "health": "healthy",
      "visibility": "public",
      "createdAt": "2026-12-20T09:00:00Z",
      "updatedAt": "2026-12-20T10:00:00Z"
    }
  ],
  "activity": [
    {
      "id": "task-0123456789ab",
      "resourceId": "agent-0123456789ab",
      "state": "completed",
      "updatedAt": "2026-12-20T11:00:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

- `agents` 只包含调用者可见且可调用的已发布 agent；`activity` 最多取 `8` 条最近任务。

### 5.14.2 `GET /api/threads`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "threads": [
    {
      "ID": "thr-0123456789ab",
      "Title": "e2e thread",
      "OwnerID": "user-01",
      "Participants": ["agent-0123456789ab"],
      "CreatedAt": "2026-12-20T10:00:00Z",
      "UpdatedAt": "2026-12-20T10:05:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。

### 5.14.3 `POST /api/threads`

需要 `tasks:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `title` | `string` | 是 | 线程标题。 |
| `participants` | `[]string` | 是 | 参与的 agent 资源 `id` 列表。 |

```json
{ "title": "e2e thread" }
```

成功 `201`：

```json
{
  "ID": "thr-0123456789ab",
  "Title": "e2e thread",
  "OwnerID": "user-01",
  "Participants": [],
  "CreatedAt": "2026-12-20T10:00:00Z",
  "UpdatedAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。

- 线程归调用者所有；`participants` 中的资源 id 会另行写入参与者集合。

### 5.14.4 `GET /api/threads/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "thread": {
    "ID": "thr-0123456789ab",
    "Title": "e2e thread",
    "OwnerID": "user-01",
    "Participants": ["agent-0123456789ab"],
    "CreatedAt": "2026-12-20T10:00:00Z",
    "UpdatedAt": "2026-12-20T10:05:00Z"
  },
  "messages": [
    {
      "ID": "msg-01",
      "ThreadID": "thr-0123456789ab",
      "AuthorType": "user",
      "AuthorID": "user-01",
      "Body": "hello from the e2e suite",
      "Origin": "web",
      "CreatedAt": "2026-12-20T10:05:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。未知或非自有线程返回 `404 not_found`。

- 读取时会把断线期间落库的 agent 回复补齐到历史里。

### 5.14.5 `DELETE /api/threads/{id}`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。未知或非自有线程返回 `404 not_found`。

- 删除自有线程时，消息历史随外键级联一并删除；该端点在未装配线程存储时返回 `503 feature_unavailable`。

### 5.14.6 `POST /api/threads/{id}/messages`

需要 `tasks:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `body` | `string` | 是 | 消息正文；去除首尾空白后为空返回 `400 empty_message`。 |
| `mentions` | `[]string` | 是 | 被 @ 提及的 agent 资源 `id` 列表；正文里的 `@handle` 优先。 |

```json
{ "body": "hello from the e2e suite" }
```

成功 `201`：

```json
{
  "message": {
    "ID": "msg-01",
    "ThreadID": "thr-0123456789ab",
    "AuthorType": "user",
    "AuthorID": "user-01",
    "Body": "hello from the e2e suite",
    "Origin": "web",
    "CreatedAt": "2026-12-20T10:05:00Z"
  },
  "delegated": [],
  "failed": [],
  "routed": false,
  "reason": "",
  "reasons": {}
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `empty_message` | `body` 去除首尾空白后为空。 |

- 每个 @mention 经 A2A 委派给对应 agent（`Hub.Send`），以任务 `id` 关联；无法委派的资源放在 `failed` 中，消息本身仍以 `201` 返回。
- 若调度器接管了普通消息，`routed` 为 `true` 且 `delegated` 为空；线程事件流随后跟随该任务。

### 5.14.7 `DELETE /api/threads/{id}/messages`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。未知或非自有线程返回 `404 not_found`。

- 清空某个自有线程的全部消息；线程、参与者与已开始的任务保留。该端点在未装配线程存储时返回 `503 feature_unavailable`。

### 5.14.8 `GET /api/threads/{id}/events`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：`Content-Type: text/event-stream`。事件名为 `thread.message` 与 `thread.agent`。路由契约见本节，流式语义见 §6。

```text
event: thread.message
data: {"ID":"msg-01","ThreadID":"thr-0123456789ab","AuthorType":"user","Body":"hello"}

event: thread.agent
data: {"ID":"msg-02","ThreadID":"thr-0123456789ab","AuthorType":"agent","TaskID":"task-01","Body":"hi"}

: keep-alive
```

失败口径：见 §8.1 / §8.2。未知或非自有线程返回 `404 not_found`。

- 先回访线程历史，再跟随被委派任务并把 agent 回复落库；没有 `[DONE]` 哨兵。

### 5.14.9 `GET /api/channels`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
[
  {
    "id": "chan-01",
    "kind": "slack",
    "name": "ops",
    "enabled": true,
    "config": {},
    "signingKeyEnv": "SLACK_SIGNING_KEY",
    "threadId": "",
    "ownerId": "user-01"
  }
]
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |

### 5.14.10 `POST /api/channels`

需要 `tasks:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `string` | 是 | 通道类型：`slack` / `teams` / `telegram` / `sms`。 |
| `name` | `string` | 是 | 通道名称。 |
| `enabled` | `bool` | 是 | 是否启用。 |
| `config` | `map[string]any` | 是 | 通道配置，例如 `target_url`。 |
| `signingKeyEnv` | `string` | 是 | 保存密钥的环境变量名；只存名字不存值。 |
| `threadId` | `string` | 是 | 绑定的线程 `id`。 |

```json
{
  "kind": "slack",
  "name": "e2e-channel",
  "enabled": true,
  "config": {},
  "signingKeyEnv": "AGENTHUB_E2E_SIGNING_KEY",
  "threadId": ""
}
```

成功 `201`：

```json
{
  "id": "chan-01",
  "kind": "slack",
  "name": "e2e-channel",
  "enabled": true,
  "config": {},
  "signingKeyEnv": "AGENTHUB_E2E_SIGNING_KEY",
  "threadId": "",
  "ownerId": "user-01"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `400` | `channel_payload_invalid` | `kind` 未知，或 `signingKeyEnv` 不是合法环境变量名。 |

### 5.14.11 `GET /api/channels/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "chan-01",
  "kind": "slack",
  "name": "e2e-channel",
  "enabled": true,
  "config": {},
  "signingKeyEnv": "AGENTHUB_E2E_SIGNING_KEY",
  "threadId": "",
  "ownerId": "user-01"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在或不属于调用者。 |

### 5.14.12 `PUT /api/channels/{id}`

需要 `tasks:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `kind` | `string` | 是 | 解码字段；更新路径不修改 kind。 |
| `name` | `string` | 是 | 非空时替换名称。 |
| `enabled` | `bool` | 是 | 替换启用状态。 |
| `config` | `map[string]any` | 是 | 非 `nil` 时替换配置。 |
| `signingKeyEnv` | `string` | 是 | 非空且为合法环境变量名时替换。 |
| `threadId` | `string` | 是 | 非空时替换绑定线程。 |

```json
{ "name": "E2E channel renamed", "enabled": true, "config": {} }
```

成功 `200`：

```json
{
  "id": "chan-01",
  "kind": "slack",
  "name": "E2E channel renamed",
  "enabled": true,
  "config": {},
  "signingKeyEnv": "AGENTHUB_E2E_SIGNING_KEY",
  "threadId": "",
  "ownerId": "user-01"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在或不属于调用者。 |

- 该更新是字段级合并：空 `name` / `signingKeyEnv` / `threadId` 表示保持不变，`enabled` 每次都会写入。

### 5.14.13 `DELETE /api/channels/{id}`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在或不属于调用者。 |

### 5.14.14 `GET /api/channels/{id}/deliveries`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
[
  {
    "id": "dlv-01",
    "channelId": "chan-01",
    "externalRef": "out-01",
    "threadId": "",
    "taskId": "",
    "direction": "outbound",
    "payload": { "text": "e2e outbound delivery" },
    "status": "delivered",
    "error": "",
    "ownerId": "user-01",
    "createdAt": "2026-12-20T10:00:00Z"
  }
]
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在或不属于调用者。 |

- 投递记录按通道 owner 限定，不会把别人的消息正文或 provider 错误文本暴露出来。

### 5.14.15 `POST /api/channels/{id}/webhook`

需要 `public`。请求体是原始 provider payload，按 `kind` 解析；不按 JSON 解码器处理，但会对原始字节验签。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `external_ref` | `string` | 是 | 幂等键；缺失返回 `400 channel_payload_invalid`。 |
| `text` | `string` | 否 | 转发到绑定线程的文本；不同 provider 的字段映射由 `kind` 决定。 |

```json
{ "external_ref": "e2e-ref", "text": "hello" }
```

成功 `200`：

```json
{
  "id": "dlv-01",
  "channelId": "chan-01",
  "externalRef": "e2e-ref",
  "threadId": "",
  "taskId": "",
  "direction": "inbound",
  "payload": { "external_ref": "e2e-ref", "text": "hello" },
  "status": "received",
  "error": "",
  "ownerId": "user-01",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

重复投递成功 `200`，无响应体：`external_ref` 命中唯一约束时不新增行。

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在。 |
| `403` | `channel_disabled` | 通道行存在但 `enabled` 为 `false`。 |
| `401` | `channel_signature_missing` | 缺少签名头；`sms` 入站始终以此拒绝。 |
| `401` | `channel_signature_invalid` | 签名不匹配或格式错误。 |
| `401` | `channel_timestamp_expired` | `slack` 时间戳偏差超过 `5` 分钟。 |
| `400` | `channel_payload_invalid` | 解析后的 payload 没有外部引用。 |

- 验签密钥在调用时从 `signingKeyEnv` 指向的环境变量读取，不入库也不缓存。
- 绑定线程存在时会把 `text` 写入线程并委派给参与者。

### 5.14.16 `POST /api/channels/{id}/deliver`

需要 `tasks:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `message` | `string` | 是 | 出站文本；空字符串返回 `400 channel_payload_invalid`。 |

```json
{ "message": "e2e outbound delivery" }
```

成功 `200`：

```json
{ "status": 200, "raw": "ok" }
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在或不属于调用者。 |
| `403` | `channel_disabled` | 通道行存在但 `enabled` 为 `false`。 |
| `400` | `channel_payload_invalid` | `message` 为空。 |
| `502` | `delivery_failed` | SSRF 安全客户端发送失败；失败回执被保留以便重试。 |

- 发送目标来自 `config.target_url`；成功或失败都会记录一条投递回执，`raw` 截断到 `512` 字节。

### 5.14.17 `POST /api/channels/{id}/deliveries/{did}/retry`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{ "status": 200, "raw": "ok" }
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `channel_disabled` | 通道能力未装配或未启用。 |
| `404` | `channel_not_found` | 通道不存在或不属于调用者。 |
| `403` | `channel_disabled` | 通道行存在但 `enabled` 为 `false`。 |
| `404` | `delivery_not_found` | 回执不存在。 |
| `409` | `delivery_not_retryable` | 回执是入站、已送达或没有可重发的 `text`。 |
| `502` | `delivery_failed` | 重发失败；回执保持可重试并写入新的错误码。 |

- 重试原地翻成 `delivered`，不新增行；控制台每条消息只看到一行。

### 5.14.18 `GET /api/connectors`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
[
  {
    "id": "demo-mcp",
    "name": "Demo MCP",
    "endpoint": "http://localhost:3000",
    "transport": "streamable-http",
    "policy": "off",
    "health": "healthy"
  }
]
```

失败口径：见 §8.1 / §8.2。

### 5.14.19 `PUT /api/connectors/{id}/policy`

需要 `resources:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `policy` | `string` | 是 | 策略：`off` / `ask_first` / `allowed`；未知值归一为 `off`。 |

```json
{ "policy": "off" }
```

成功 `200`：

```json
{
  "id": "demo-mcp",
  "name": "Demo MCP",
  "endpoint": "http://localhost:3000",
  "transport": "streamable-http",
  "policy": "off",
  "health": "healthy"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `connector_not_found` | 资源不存在。 |
| `400` | `connector_action_denied` | 资源不是 `mcp` 连接器。 |

### 5.14.20 `GET /api/connectors/{id}/actions`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "demo-mcp",
  "policy": "ask_first",
  "actions": [
    { "name": "invoke", "description": "Invoke the connector with the given arguments." }
  ]
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `connector_not_found` | 资源不存在或不是 `mcp` 连接器。 |

### 5.14.21 `POST /api/connectors/{id}/actions`

需要 `resources:write`（owner 隐含全部权限）。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `action` | `string` | 是 | 动作名；空字符串返回 `400 channel_payload_invalid`。 |
| `args` | `map[string]any` | 是 | 动作参数。 |

```json
{ "action": "invoke", "args": {} }
```

成功 `200`（`allowed` 策略立即执行）或 `202`（`ask_first` 挂起等待批准）：

```json
{
  "kind": "task",
  "id": "task-0123456789ab",
  "status": { "state": "completed", "timestamp": "2026-12-20T10:00:00Z" },
  "resourceId": "demo-mcp"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `connector_not_found` | 资源不存在或不是 `mcp` 连接器。 |
| `400` | `channel_payload_invalid` | `action` 为空。 |
| `403` | `connector_policy_off` | 策略为 `off`，拒绝一切外部调用。 |

### 5.14.22 `GET /api/connectors/approvals`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
[
  {
    "taskId": "task-0123456789ab",
    "connectorId": "demo-mcp",
    "connectorName": "Demo MCP",
    "action": "invoke",
    "args": { "note": "e2e" },
    "requestedBy": "user-01",
    "asked": "Approve invoking Demo MCP?",
    "createdAt": "2026-12-20T10:00:00Z"
  }
]
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | Hub 未装配。 |

- 审批队列由处于 `input-required` 且带连接器中继标记的挂起任务派生，不存在没有任务支撑的审批行。

### 5.14.23 `POST /api/connectors/approvals/{id}/approve`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "kind": "task",
  "id": "task-0123456789ab",
  "status": { "state": "completed", "timestamp": "2026-12-20T10:05:00Z" },
  "resourceId": "demo-mcp"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | Hub 未装配。 |
| `404` | `connector_approval_not_found` | 任务不存在，或不是挂起的连接器审批。 |
| `409` | `connector_approval_closed` | 任务已被批准、拒绝或过期。 |

- 批准时任务恢复，连接器按挂起时记录的参数执行一次。

### 5.14.24 `POST /api/connectors/approvals/{id}/reject`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "kind": "task",
  "id": "task-0123456789ab",
  "status": { "state": "canceled", "timestamp": "2026-12-20T10:05:00Z" },
  "resourceId": "demo-mcp"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | Hub 未装配。 |
| `404` | `connector_approval_not_found` | 任务不存在，或不是挂起的连接器审批。 |
| `409` | `connector_approval_closed` | 任务已被批准、拒绝或过期。 |

- 拒绝时任务取消，不执行任何连接器动作。

### 5.14.25 `POST /api/threads/{id}/audio`

需要 `tasks:write`（owner 隐含全部权限）。请求体为 `multipart/form-data`，不是 JSON。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `file` | `multipart/form-data` 文件分片 | 是 | 取第一个文件分片；字段名本身不参与校验，空分片返回 `400 audio_unsupported`。 |

```text
--boundary
Content-Disposition: form-data; name="file"; filename="clip.wav"
Content-Type: audio/wav

RIFFfake-audio-bytes
--boundary--
```

成功 `200`：

```json
{ "transcript": "hello", "taskId": "task-0123456789ab" }
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `speech_disabled` | 线程存储未装配，语音能力不可用。 |
| `404` | `channel_not_found` | 线程不存在或不属于调用者。 |
| `415` | `audio_unsupported` | `Content-Type` 不是 `multipart/form-data`、缺少 boundary 或分片类型不支持。 |
| `400` | `audio_unsupported` | 请求体无法解析、没有文件分片或分片为空。 |
| `413` | `audio_too_large` | 音频分片或外层请求体超过 `AGENTHUB_AUDIO_MAX_BYTES`。 |
| `422` | `audio_transcribe_failed` | 服务端转写失败。 |

- 转写文本作为 `voice` 来源消息写入线程；若有参与者可调用，则委派并把 agent 回复附为 TTS 音频工件。
- 没有成功委派时省略 `taskId`，但 `transcript` 仍返回。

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

### 5.15 共享文件

### 5.15.1 `GET /api/files`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "files": [
    {
      "id": "file-0123456789ab",
      "ownerId": "user-01",
      "name": "e2e-file.txt",
      "mime": "text/plain",
      "size": 25,
      "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
      "backend": "local",
      "createdAt": "2026-12-20T10:00:00Z"
    }
  ],
  "maxBytes": 33554432,
  "backend": "local"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `files_disabled` | `AGENTHUB_FILES_STORE=off`，未配置文件后端。 |

- 响应同时给出文件大小上限和后端名，控制台据此在上传前提示用户。

### 5.15.2 `POST /api/files`

需要 `tasks:write`（owner 隐含全部权限）。请求体为 `multipart/form-data`，不是 JSON。

请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `file` | `multipart/form-data` 文件分片 | 是 | 取第一个文件分片；表单字段会被跳过。文件名与分片 `Content-Type` 分别用于 `File.name` 和 `File.mime`。 |

```text
--boundary
Content-Disposition: form-data; name="file"; filename="e2e-file.txt"
Content-Type: text/plain

agenthub e2e file payload
--boundary--
```

成功 `201`：

```json
{
  "id": "file-0123456789ab",
  "ownerId": "user-01",
  "name": "e2e-file.txt",
  "mime": "text/plain",
  "size": 25,
  "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
  "backend": "local",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `files_disabled` | `AGENTHUB_FILES_STORE=off`，未配置文件后端。 |
| `413` | `file_too_large` | 文件字节数超过 `maxBytes`。 |
| `415` | `file_unsupported` | 请求不是可解析的单文件 multipart 上传。 |

- 文件归属取自会话，不取请求体；写入后端前先按字节计数校验大小并计算 `sha256` 摘要。

### 5.15.3 `GET /api/files/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "file-0123456789ab",
  "ownerId": "user-01",
  "name": "e2e-file.txt",
  "mime": "text/plain",
  "size": 25,
  "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
  "backend": "local",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `files_disabled` | `AGENTHUB_FILES_STORE=off`，未配置文件后端。 |
| `404` | `file_not_found` | 文件不存在或不属于调用者。 |

### 5.15.4 `GET /api/files/{id}/content`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type` 或 `Accept`。

成功 `200`（或带 `Range` 时的 `206`），返回 stored bytes，不返回 JSON 信封：

```http
HTTP/1.1 200 OK
Content-Type: text/plain
Content-Length: 25
Content-Disposition: attachment; filename="e2e-file.txt"
X-Content-Type-Options: nosniff
```

```text
agenthub e2e file payload
```

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `files_disabled` | `AGENTHUB_FILES_STORE=off`，未配置文件后端。 |
| `404` | `file_not_found` | 文件不存在或不属于调用者。 |
| `502` | `file_store_error` | 行存在但后端无法读出字节。 |

- 下载路由支持 `Range` 请求，大文件可断点续传；出错时仍返回 JSON 错误体。

### 5.15.5 `DELETE /api/files/{id}`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。本端点特有：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `files_disabled` | `AGENTHUB_FILES_STORE=off`，未配置文件后端。 |
| `404` | `file_not_found` | 文件不存在或不属于调用者。 |

- 删除同时移除元数据行与后端字节对象。

存储后端由实例配置：默认本地磁盘，也可切到 S3 兼容后端。`AGENTHUB_FILES_STORE=off` 时上传与
列举都返回 `503 files_disabled`，这是受支持的配置，不是故障。下载路由返回字节而非 JSON，
不做 Accept 协商，也不套 `{"code":...}` 信封——出错时仍返回 JSON 错误体。

### 5.16 能力（计算机、调度、知识）

### 5.16.1 `GET /api/computers`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
[
  {
    "id": "cmp-0123456789abcdef",
    "ownerId": "u-123",
    "agentId": "agent-0123456789abcdef",
    "kind": "browser",
    "sessionRef": "",
    "status": "ready",
    "lastAction": "",
    "createdAt": "2026-12-20T10:00:00Z",
    "provider": "docker",
    "leaseId": "lease-0123456789abcdef",
    "expiresAt": "2026-12-20T10:30:00Z"
  }
]
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 计算机能力未装配。 |

- 列出调用者持有的全部计算机卡片，含已终止的租约。
- `kind` 取 `browser` / `shell` / `screen`；`provider` / `leaseId` / `nodeId` / `expiresAt` 为卡片背后租约的回显，未建租约时不出现。

### 5.16.2 `POST /api/computers`

需要 `resources:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `agentId` | string | 是 | 目标 agent 资源 id，同时作为租约的 `resourceId`。 |
| `kind` | string | 是 | `browser` / `shell` / `screen`；未知值回退 `browser`。 |
| `sessionRef` | string | 是 | 会话引用。 |
| `status` | string | 是 | 初始状态，空值置 `idle`。 |
| `lastAction` | string | 是 | 最近一次动作。 |
| `provider` | string | 是 | 覆盖实例默认提供方。 |
| `scope` | string | 是 | 覆盖租约复用键，空值用 `computer:{id}`。 |

```json
{ "agentId": "agent-0123456789abcdef", "kind": "browser", "status": "idle" }
```

成功 `201`：

```json
{
  "id": "cmp-0123456789abcdef",
  "ownerId": "u-123",
  "agentId": "agent-0123456789abcdef",
  "kind": "browser",
  "sessionRef": "",
  "provider": "docker",
  "leaseId": "lease-0123456789abcdef",
  "nodeId": "",
  "expiresAt": "2026-12-20T10:30:00Z",
  "status": "ready",
  "lastAction": "",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 计算机能力未装配。 |
| `504` | `sandbox_timeout` | 等待容器运行时交付租约超过 `8s`；卡片回滚。 |

- 卡片与租约在同一次请求里建立；租约申请失败时删卡片、不静默降级为 `mock`。
- 其它租约申请失败按领域错误码透传（如 `sandbox_unsupported`、`sandbox_limit_reached`）。

### 5.16.3 `GET /api/computers/{id}`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "cmp-0123456789abcdef",
  "ownerId": "u-123",
  "agentId": "agent-0123456789abcdef",
  "kind": "browser",
  "sessionRef": "",
  "status": "ready",
  "lastAction": "",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `computer_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 计算机能力未装配。 |

### 5.16.4 `DELETE /api/computers/{id}`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `computer_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 计算机能力未装配。 |

- 先终止卡片背后的租约，再删卡片；租约已被清扫回收不是错误。

### 5.16.5 `GET /api/schedules`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
[
  {
    "id": "sch-0123456789abcdef",
    "goal": "e2e periodic check",
    "trigger": "manual",
    "cronExpr": "",
    "enabled": false,
    "nextRun": "",
    "ownerId": "u-123",
    "lastRunAt": "",
    "lastStatus": "",
    "createdAt": "2026-12-20T10:00:00Z"
  }
]
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度能力未装配。 |

### 5.16.6 `POST /api/schedules`

需要 `tasks:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `goal` | string | 是 | 目标；空串被拒绝。 |
| `trigger` | string | 是 | `manual` / `cron` / `event`；未知值回退 `manual`。 |
| `cronExpr` | string | 是 | cron 表达式，`trigger` 为 `cron` 时用于派生 `nextRun`。 |
| `enabled` | bool | 是 | 是否启用。 |

```json
{ "goal": "e2e periodic check", "trigger": "manual", "cronExpr": "", "enabled": false }
```

成功 `201`：

```json
{
  "id": "sch-0123456789abcdef",
  "goal": "e2e periodic check",
  "trigger": "manual",
  "cronExpr": "",
  "enabled": false,
  "nextRun": "",
  "ownerId": "u-123",
  "lastRunAt": "",
  "lastStatus": "",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `schedule_invalid` | `goal` 为空。 |
| `503` | `feature_unavailable` | 调度能力未装配。 |

- 此处不注册任务：store 在保存时由 `cronExpr` 派生 `nextRun`，路由器扫描到期调度并开子工单，与 `POST /api/schedules/{id}/run` 同一条通路。

### 5.16.7 `GET /api/schedules/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "sch-0123456789abcdef",
  "goal": "e2e periodic check",
  "trigger": "manual",
  "cronExpr": "",
  "enabled": false,
  "nextRun": "",
  "ownerId": "u-123",
  "lastRunAt": "",
  "lastStatus": "",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `schedule_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 调度能力未装配。 |

### 5.16.8 `PUT /api/schedules/{id}`

需要 `tasks:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `goal` | string | 是 | 非空时替换目标。 |
| `trigger` | string | 是 | `manual` / `cron` / `event`；合法值才替换。 |
| `cronExpr` | string | 是 | 整体替换 cron 表达式。 |
| `enabled` | bool | 是 | 整体替换启用状态。 |

```json
{ "goal": "e2e periodic check renamed", "trigger": "manual", "cronExpr": "", "enabled": false }
```

成功 `200`：

```json
{
  "id": "sch-0123456789abcdef",
  "goal": "e2e periodic check renamed",
  "trigger": "manual",
  "cronExpr": "",
  "enabled": false,
  "nextRun": "",
  "ownerId": "u-123",
  "lastRunAt": "",
  "lastStatus": "",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `schedule_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 调度能力未装配。 |

- 这是整体替换：`cronExpr` 与 `enabled` 按请求值覆盖，`goal` 只在非空时覆盖，`trigger` 只在合法时覆盖。

### 5.16.9 `DELETE /api/schedules/{id}`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `schedule_not_found` | id 不存在，或属于他人（同一答案，不泄露存在性）。 |
| `503` | `feature_unavailable` | 调度能力未装配。 |

### 5.16.10 `GET /api/knowledge`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `agentId` | 否 | — | 按 agent id 过滤；空值不过滤。 |
| `limit` | 否 | `0` | `0` 为全量（分页之前的答案）；一页上限 `200`，非数字、为负或超过 `200` 返回 `400 bad_request`。 |
| `offset` | 否 | `0` | 为负返回 `400 bad_request`；越过末尾返回空页 `chunks: []`，不是错误。 |

成功 `200`：

```json
{
  "chunks": [
    {
      "id": "kb-0123456789abcdef",
      "agentId": "e2e-kb-0123456789abcdef",
      "chunkText": "the handbook says X",
      "sourceRef": "e2e#1",
      "createdAt": "2026-12-20T10:00:00Z"
    }
  ],
  "total": 1,
  "limit": 0,
  "offset": 0
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `bad_request` | `limit` / `offset` 无法解析或越界。 |
| `503` | `feature_unavailable` | 知识库未装配。 |

- 响应是对象而不是裸数组：调用方改读 `chunks`，`total` 描述整个过滤集而非本页。
- 顺序与注入一致（`created_at DESC, id DESC`），`offset` 越过末尾仍回显解析后的值。

### 5.16.11 `POST /api/knowledge`

需要 `resources:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `agentId` | string | 是 | agent id，trim 后长度 ≤ `64`。 |
| `chunkText` | string | 是 | 片段正文，trim 后非空且 ≤ `16 KiB`。 |
| `sourceRef` | string | 是 | 来源引用，trim 后长度 ≤ `256`。 |

```json
{ "agentId": "e2e-kb-0123456789abcdef", "chunkText": "the handbook says X", "sourceRef": "e2e#1" }
```

成功 `201`：

```json
{
  "id": "kb-0123456789abcdef",
  "agentId": "e2e-kb-0123456789abcdef",
  "chunkText": "the handbook says X",
  "sourceRef": "e2e#1",
  "createdAt": "2026-12-20T10:00:00Z",
  "injectionTruncated": false,
  "corpusChunks": 1,
  "injectionPosition": 1
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `knowledge_invalid` | `agentId` / `chunkText` 为空或超限，或 `sourceRef` 超过 `256`。 |
| `503` | `feature_unavailable` | 知识库未装配。 |

- `ownerId` 取 `identity.Owner`，不从请求体读取：平台 owner 写入的是实例语料（`owner_id = ''`）。
- `injectionTruncated` 只反映本条是否超过 `2 KiB`；`corpusChunks` 与 `injectionPosition` 由计数与序号查询得出，写入路径不读回正文。

### 5.16.12 `DELETE /api/knowledge/{id}`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `knowledge_not_found` | id 不存在，或不属于调用者的归属域。 |
| `503` | `feature_unavailable` | 知识库未装配。 |

计算机关联的沙盒租约在删除卡片前先终止——卡片是控制台的展示，租约才是真正在跑的环境。
`feature_unavailable`（`503`）表示该能力未装配，与 `sandbox_unsupported`（`409`，已装配但宿主机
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

### 5.17 执行沙盒

### 5.17.1 `GET /api/sandboxes`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "leases": [
    {
      "id": "lease-0123456789abcdef",
      "ownerId": "u-123",
      "resourceId": "agent-0123456789abcdef",
      "scope": "computer:cmp-0123456789abcdef",
      "provider": "docker",
      "state": "ready",
      "ref": "container-0123456789abcdef",
      "profile": { "cpu": 1, "memoryMB": 512, "pidsLimit": 256 },
      "createdAt": "2026-12-20T10:00:00Z",
      "renewedAt": "2026-12-20T10:00:00Z",
      "expiresAt": "2026-12-20T10:30:00Z",
      "execs": 0,
      "lastExitCode": 0
    }
  ],
  "default": { "cpu": 1, "memoryMB": 512, "pidsLimit": 256 },
  "live": true
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- 列出调用者持有过的全部租约，最新在前，已终止的也算；`default` 是实例默认画像，`live` 表示控制面在运行。

### 5.17.2 `GET /api/sandboxes/{id}`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "lease": {
    "id": "lease-0123456789abcdef",
    "ownerId": "u-123",
    "resourceId": "agent-0123456789abcdef",
    "scope": "computer:cmp-0123456789abcdef",
    "provider": "docker",
    "state": "ready",
    "profile": { "cpu": 1, "memoryMB": 512, "pidsLimit": 256 },
    "createdAt": "2026-12-20T10:00:00Z",
    "renewedAt": "2026-12-20T10:00:00Z",
    "expiresAt": "2026-12-20T10:30:00Z",
    "execs": 0,
    "lastExitCode": 0
  },
  "execs": [
    {
      "id": "exec-0123456789abcdef",
      "leaseId": "lease-0123456789abcdef",
      "ownerId": "u-123",
      "provider": "docker",
      "command": "echo",
      "exitCode": 0,
      "durationMs": 12,
      "truncated": false,
      "dryRun": true,
      "at": "2026-12-20T10:01:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- `execs` 为最近 `50` 条执行回执，只带摘要不带输出正文。

### 5.17.3 `GET /api/sandboxes/stats`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "activeLeases": 1,
  "pendingJobs": 0,
  "onlineNodes": 0,
  "recentExecs": 2,
  "lastSweepAt": "2026-12-20T10:05:00Z",
  "sweeps": 3,
  "reclaimed": 0
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- `lastError` 仅在最近一次清扫出错时出现。

### 5.17.4 `GET /api/sandboxes/events`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `since` | 否 | `0` | 事件序号；只回放该序号之后的事件，非法值按 `0` 处理。 |

成功 `200`：`Content-Type: text/event-stream`，事件名 `sandbox_event`。先从 `since` 回放，随后实时跟随；回放与实时帧共用同一 `seq`。流式语义见 §6。

```text
event: sandbox_event
data: {"seq":1,"kind":"lease.created","subject":"lease-0123456789abcdef","at":"2026-12-20T10:00:00Z"}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 沙盒控制面未装配；在流建立前以 JSON 错误体返回。 |

- 事件名还含 `lease.renewed` / `lease.expired` / `lease.destroyed` / `exec` / `node.online` / `node.offline`，都用 `sandbox_event` 承载。

### 5.17.5 `POST /api/sandboxes/{id}/exec`

需要 `resources:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `command` | string | 是 | 命令名；trim 后为空被拒绝，按精确名白名单匹配。 |
| `args` | string[] | 是 | argv，直接 exec，绝不拼 shell。 |
| `stdin` | string | 是 | 标准输入。 |
| `dir` | string | 是 | 工作目录。 |
| `env` | object | 是 | 环境变量键值表。 |
| `timeoutMs` | int | 是 | 执行超时（毫秒）。 |

```json
{ "command": "echo", "timeoutMs": 2000 }
```

成功 `200`：

```json
{
  "exitCode": 0,
  "stdout": "hello\n",
  "truncated": false,
  "durationMs": 12,
  "provider": "docker",
  "ref": "container-0123456789abcdef",
  "receipt": "exit"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `sandbox_policy_denied` | 命令为空或不合策略。 |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `409` | `sandbox_lease_lost` | 租约已过期或已终止。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |
| `504` | `sandbox_timeout` | 执行超时，终止整个进程组。 |

- 这是控制面“试一下”的直接执行，不经过路由任务，也不进调度器统计。
- `DryRun` 固定为 `true`，回执进审计表；超时会终止整个进程组。

### 5.17.6 `POST /api/sandboxes/{id}/renew`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "lease-0123456789abcdef",
  "ownerId": "u-123",
  "resourceId": "agent-0123456789abcdef",
  "scope": "computer:cmp-0123456789abcdef",
  "provider": "docker",
  "state": "ready",
  "profile": { "cpu": 1, "memoryMB": 512, "pidsLimit": 256 },
  "createdAt": "2026-12-20T10:00:00Z",
  "renewedAt": "2026-12-20T10:10:00Z",
  "expiresAt": "2026-12-20T10:40:00Z",
  "execs": 0,
  "lastExitCode": 0
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `409` | `sandbox_lease_lost` | 已过期、已终止，或超出实例 TTL 上限。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

### 5.17.7 `DELETE /api/sandboxes/{id}`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

### 5.17.8 `GET /api/sandbox-providers`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "providers": [
    {
      "name": "docker",
      "layer": "container",
      "isolation": "container",
      "network": ["none", "bridge"],
      "limits": ["cpu", "memory", "pids"],
      "source": "builtin",
      "available": true,
      "default": true
    }
  ],
  "groups": [
    {
      "layer": "container",
      "providers": [
        { "name": "docker", "layer": "container", "isolation": "container", "source": "builtin", "available": true, "default": true }
      ]
    }
  ],
  "layers": ["container", "usermode-kernel", "microvm", "process", "platform", "remote", "none"],
  "default": "docker"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- 跑不起来的提供方仍在册，`available` 为 `false` 并带 `reason`（如 `bwrap is not installed`），控制台据此展示“可变可用”而不是“不存在”。
- `groups` 按 `layers` 声明顺序分组，空层不输出。

### 5.17.9 `POST /api/sandbox-providers/refresh`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，形状与 `GET /api/sandbox-providers` 相同：

```json
{
  "providers": [
    { "name": "docker", "layer": "container", "isolation": "container", "source": "builtin", "available": true, "default": true }
  ],
  "groups": [
    { "layer": "container", "providers": [
      { "name": "docker", "layer": "container", "isolation": "container", "source": "builtin", "available": true, "default": true }
    ] }
  ],
  "layers": ["container", "usermode-kernel", "microvm", "process", "platform", "remote", "none"],
  "default": "docker"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- 清空探测缓存重新探测运行时，新装的容器引擎无需重启即可出现；`GET` 保持无副作用。

### 5.17.10 `GET /api/sandbox-nodes`

需要 `resources:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "nodes": [
    {
      "id": "e2e-node-0123456789abcdef",
      "ownerId": "u-123",
      "name": "E2E node",
      "capabilities": ["remote"],
      "status": "online",
      "lastSeenAt": "2026-12-20T10:05:00Z",
      "createdAt": "2026-12-20T10:00:00Z"
    }
  ],
  "waiters": 0,
  "pollHint": "25s"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- `status` 取 `online` / `offline`，由 `lastSeenAt` 推导而不落库；`pollHint` 是下一次长轮询提示。

### 5.17.11 `POST /api/sandbox-nodes`

需要 `resources:write`（owner 隐含全部权限）。请求体上限 64 KiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | string | 是 | 节点稳定身份，长度 `1`–`64`，字符集 `[A-Za-z0-9._-]`。 |
| `name` | string | 是 | 展示名；空值置为 `id`。 |
| `capabilities` | string[] | 是 | 提供方能力；空列表归一为 `remote`。 |

```json
{ "id": "e2e-node-0123456789abcdef", "name": "E2E node", "capabilities": ["remote"] }
```

成功 `200`（同一 `id` 再次注册是更新而非新增）：

```json
{
  "id": "e2e-node-0123456789abcdef",
  "ownerId": "u-123",
  "name": "E2E node",
  "capabilities": ["remote"],
  "status": "online",
  "lastSeenAt": "2026-12-20T10:00:00Z",
  "createdAt": "2026-12-20T10:00:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `bad_request` | `id` 为空、超过 `64` 或含非法字符。 |
| `404` | `sandbox_not_found` | 该 `id` 已被他人注册。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

### 5.17.12 `DELETE /api/sandbox-nodes/{id}`

需要 `resources:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- 引用该节点的租约不在此处销毁：下次调用失败后重建。

### 5.17.13 `POST /api/sandbox-nodes/{id}/heartbeat`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "node": {
    "id": "e2e-node-0123456789abcdef",
    "ownerId": "u-123",
    "name": "E2E node",
    "capabilities": ["remote"],
    "status": "online",
    "lastSeenAt": "2026-12-20T10:05:00Z",
    "createdAt": "2026-12-20T10:00:00Z"
  },
  "pollHint": "25s"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配。 |

- 心跳是节点唯一的活动信号；响应带回 `pollHint`，默认 `25s`，受 `AGENTHUB_SANDBOX_NODE_POLL_TIMEOUT` 控制、上限 `60s`。

### 5.17.14 `GET /api/sandbox-nodes/{id}/jobs`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `wait` | 否 | `25` 秒 | 长轮询窗口；`≤ 0` 立即返回，超过 `60` 秒按 `60` 秒计。 |

成功 `200` 返回一条 `Job`：

```json
{
  "id": "job-0123456789abcdef",
  "nodeId": "e2e-node-0123456789abcdef",
  "leaseId": "lease-0123456789abcdef",
  "provider": "docker",
  "op": "exec",
  "request": { "command": "echo" },
  "state": "queued",
  "createdAt": "2026-12-20T10:05:00Z"
}
```

等待窗口内队列一直为空则成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | id 不存在，或属于他人。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配，或节点队列未装配。 |

- 长轮询本身即心跳，节点不必额外发一次心跳。

### 5.17.15 `POST /api/sandbox-nodes/{id}/jobs/{job}`

需要 `tasks:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `exitCode` | int | 是 | 退出码。 |
| `stdout` | string | 是 | 标准输出。 |
| `stderr` | string | 是 | 标准错误。 |
| `truncated` | bool | 是 | 输出是否被截断。 |
| `durationMs` | int | 是 | 执行耗时（毫秒）。 |
| `receipt` | string | 是 | 执行回执说明。 |
| `error` | string | 是 | 非空即记为失败。 |

```json
{ "exitCode": 0, "stdout": "e2e", "durationMs": 1 }
```

成功 `200`：

```json
{ "ok": true }
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `sandbox_not_found` | 作业不存在，或已被别的节点认领。 |
| `503` | `feature_unavailable` | 沙盒控制面未装配，或节点队列未装配。 |

- 已完成的作业写入审计表供租约抽屉展示；审计行写失败不把一次成功执行改成失败。

执行节点的注册与吊销是运维动作（`resources:write`），节点协议本身（心跳、长轮询、结果回传）
用节点自己的 API 密钥认证并要求 `tasks:write`。没有单独的节点凭据需要签发或轮换。

`exec` 是“直接执行”，不是路由任务：手动探测不进入调度器统计。命令按精确名白名单匹配、
argv 直接 exec（绝不拼 shell），输出截断，超时会终止整个进程组。

### 5.18 调度器

### 5.18.1 `POST /api/schedules/{id}/run`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `202`，不等 cron 到点立即触发一次调度：

```json
{
  "id": "trg-0123456789abcdef",
  "source": "cron",
  "sourceId": "sch-0123456789abcdef",
  "actorKind": "system",
  "explicit": true,
  "disposition": "pending",
  "handbacks": 0,
  "dueAt": "2026-12-20T10:05:00Z",
  "at": "2026-12-20T10:05:00Z",
  "updatedAt": "2026-12-20T10:05:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 需要 `AGENTHUB_ROUTER_ENABLED=true`，调度器未装配。 |

- 手动触发与 cron 触发走同一条 `Trigger → Ticket → Task` 通路，两者产生的 trace 可比较。

### 5.18.2 `GET /api/router/stats`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "pending": 0,
  "queued": 0,
  "runningTickets": 0,
  "waiting": 0,
  "batchSize": 0,
  "passes": 12,
  "lastPassAt": "2026-12-20T10:05:00Z",
  "subscribers": 1,
  "streams": 0,
  "live": true
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度器未装配。 |

- `runningTickets` 是计数，`live` 是节拍开关；`lastError` 仅在最近一次节拍出错时出现。

### 5.18.3 `GET /api/router/triggers`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `source` | 否 | — | 精确匹配 `cron` / `thread` / `channel` / `manual`。 |
| `disposition` | 否 | — | 精确匹配处置状态。 |
| `thread` | 否 | — | 线程 id 精确匹配。 |
| `ticket` | 否 | — | 工单 id 精确匹配。 |
| `limit` | 否 | `50` | 上限 `200`。 |

成功 `200`：

```json
{
  "triggers": [
    {
      "id": "trg-0123456789abcdef",
      "source": "manual",
      "sourceId": "e2e-trigger-0123456789abcdef",
      "actorKind": "human",
      "body": "e2e router trigger",
      "explicit": true,
      "disposition": "routed",
      "ticketId": "tkt-0123456789abcdef",
      "handbacks": 0,
      "dueAt": "2026-12-20T10:05:00Z",
      "at": "2026-12-20T10:05:00Z",
      "updatedAt": "2026-12-20T10:05:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度器未装配。 |

### 5.18.4 `POST /api/router/triggers`

需要 `tasks:write`（owner 隐含全部权限）。请求体上限 1 MiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `source` | string | 是 | `cron` / `thread` / `channel` / `manual`；空值置 `manual`。 |
| `sourceId` | string | 否 | 幂等键的一部分，与 `source` 组成去重键。 |
| `threadId` | string | 否 | 关联线程 id。 |
| `kind` | string | 否 | 来源自身的分类。 |
| `body` | string | 否 | 不可信数据，绝不当作指令解释。 |
| `explicit` | bool | 否 | 服务端固定置 `true`。 |
| `meta` | object | 否 | 附加元数据。 |

```json
{ "source": "manual", "sourceId": "e2e-trigger-0123456789abcdef", "body": "e2e router trigger" }
```

成功 `202`：

```json
{
  "id": "trg-0123456789abcdef",
  "source": "manual",
  "sourceId": "e2e-trigger-0123456789abcdef",
  "actorKind": "human",
  "body": "e2e router trigger",
  "explicit": true,
  "disposition": "pending",
  "handbacks": 0,
  "dueAt": "2026-12-20T10:05:00Z",
  "at": "2026-12-20T10:05:00Z",
  "updatedAt": "2026-12-20T10:05:00Z"
}
```

同一 `source` + `sourceId` 的再次投递成功 `200`，不新增触发：

```json
{ "duplicate": true }
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `router_policy_invalid` | `source` 不在允许集合内。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

- `sourceId` 就是幂等键，不随时间窗口变化；`actorId` / `actorKind` 来自认证主体，不来自请求体。

### 5.18.5 `GET /api/router/triggers/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "trg-0123456789abcdef",
  "source": "manual",
  "sourceId": "e2e-trigger-0123456789abcdef",
  "actorKind": "human",
  "body": "e2e router trigger",
  "explicit": true,
  "disposition": "routed",
  "ticketId": "tkt-0123456789abcdef",
  "handbacks": 0,
  "dueAt": "2026-12-20T10:05:00Z",
  "at": "2026-12-20T10:05:00Z",
  "updatedAt": "2026-12-20T10:05:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `router_trigger_not_found` | id 不存在。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

### 5.18.6 `GET /api/router/tickets`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `state` | 否 | — | 按工单状态过滤；空值不过滤。 |
| `open` | 否 | `false` | 仅 `true` 时只列未结束工单。 |
| `limit` | 否 | `50` | 上限 `200`。 |

成功 `200`：

```json
{
  "tickets": [
    {
      "id": "tkt-0123456789abcdef",
      "title": "e2e ticket",
      "goal": "e2e router trigger",
      "state": "queued",
      "resource": "agent-0123456789abcdef",
      "originTriggerId": "trg-0123456789abcdef",
      "attempts": 0,
      "waitsForPerson": false,
      "createdAt": "2026-12-20T10:05:00Z",
      "updatedAt": "2026-12-20T10:05:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度器未装配。 |

### 5.18.7 `GET /api/router/tickets/{id}`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "id": "tkt-0123456789abcdef",
  "title": "e2e ticket",
  "goal": "e2e router trigger",
  "state": "queued",
  "resource": "agent-0123456789abcdef",
  "originTriggerId": "trg-0123456789abcdef",
  "attempts": 0,
  "waitsForPerson": false,
  "createdAt": "2026-12-20T10:05:00Z",
  "updatedAt": "2026-12-20T10:05:00Z",
  "subscriptions": [],
  "assignments": [],
  "decisions": [],
  "origin": {
    "id": "trg-0123456789abcdef",
    "source": "manual",
    "explicit": true,
    "disposition": "routed",
    "handbacks": 0,
    "dueAt": "2026-12-20T10:05:00Z",
    "at": "2026-12-20T10:05:00Z",
    "updatedAt": "2026-12-20T10:05:00Z"
  }
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `router_ticket_not_found` | id 不存在。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

- `TicketDetail` 内嵌 `Ticket`，字段平铺在响应体里，另带 `subscriptions` / `assignments` / `decisions` / `origin`。

### 5.18.8 `POST /api/router/tickets/{id}/cancel`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`，返回与 `GET /api/router/tickets/{id}` 相同的 `TicketDetail`：

```json
{
  "id": "tkt-0123456789abcdef",
  "state": "canceled",
  "goal": "e2e router trigger",
  "attempts": 0,
  "waitsForPerson": false,
  "createdAt": "2026-12-20T10:05:00Z",
  "updatedAt": "2026-12-20T10:06:00Z",
  "subscriptions": [],
  "assignments": [],
  "decisions": []
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `router_ticket_not_found` | id 不存在。 |
| `409` | `router_ticket_closed` | 工单已结束。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

- 结束该工单并停止它启动的任务；已结束的工单不可变。

### 5.18.9 `POST /api/router/tickets/{id}/handback`

需要 `tasks:write`（owner 隐含全部权限）。请求体上限 64 KiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `triggerId` | string | 是 | 要交回的触发 id；每条触发只允许交回一次。 |
| `reason` | string | 否 | 交回原因。 |

```json
{ "triggerId": "trg-0123456789abcdef", "reason": "not mine" }
```

成功 `200`：

```json
{ "requeued": true }
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `router_policy_invalid` | `triggerId` 为空。 |
| `404` | `router_ticket_not_found` | 工单 id 不存在。 |
| `409` | `router_handback_exhausted` | 同一触发交回超过一次。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

### 5.18.10 `DELETE /api/router/threads/{id}/subscription`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `204`，无响应体。

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `router_thread_not_found` | 线程 id 不存在。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

- 取消该会话上的全部订阅。

### 5.18.11 `GET /api/router/policies`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "policies": [
    {
      "source": "manual",
      "mode": "candidate",
      "quietStart": -1,
      "quietEnd": -1,
      "updatedAt": "2026-12-20T10:05:00Z"
    }
  ]
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度器未装配。 |

- `mode` 取 `off` / `candidate` / `request_only`；`quietStart` 与 `quietEnd` 为 `-1` 表示不启用静默窗口。

### 5.18.12 `PUT /api/router/policies/{source}`

需要 `tasks:write`（owner 隐含全部权限）。请求体上限 64 KiB，解码时 `DisallowUnknownFields`。请求体：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `mode` | string | 是 | `off` / `candidate` / `request_only`；空值置 `candidate`。 |
| `allow` | string[] | 否 | actor 允许清单；空表示所有人。 |
| `keywords` | string[] | 否 | 允许非显式请求进入的关键词。 |
| `quietStart` | int | 否 | 静默窗口起点（分钟），`-1` 关闭。 |
| `quietEnd` | int | 否 | 静默窗口终点（分钟），`-1` 关闭。 |
| `resource` | string | 否 | 该来源工单的默认执行者。 |

```json
{ "mode": "off" }
```

成功 `200`：

```json
{
  "source": "manual",
  "mode": "off",
  "quietStart": -1,
  "quietEnd": -1,
  "updatedAt": "2026-12-20T10:06:00Z"
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `router_policy_invalid` | `mode` / `source` 非法，或静默窗口越界、只给了一端。 |
| `503` | `feature_unavailable` | 调度器未装配。 |

- `source` 来自路径，请求体无法改投其它来源；这是整体替换。

### 5.18.13 `POST /api/router/passes`

需要 `tasks:write`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `202`，不等下一个节拍立即推进一轮调度：

```json
{ "kicked": true }
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度器未装配。 |

### 5.18.14 `GET /api/router/events`

需要 `tasks:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `since` | 否 | `0` | 事件序号；只回放该序号之后的事件，非法值按 `0` 处理。 |
| `subject` | 否 | — | 按主体过滤。 |

成功 `200`：`Content-Type: text/event-stream`，事件名 `router_event`。先从 `since` 回放，随后实时跟随；回放与实时帧共用同一 `seq`。流式语义见 §6。

```text
event: router_event
data: {"seq":1,"kind":"trigger.received","subject":"trg-0123456789abcdef","at":"2026-12-20T10:05:00Z"}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `503` | `feature_unavailable` | 调度器未装配；在流建立前以 JSON 错误体返回。 |

- 事件名还含 `eval.started` / `decision.recorded` / `ticket.created` / `assignment.started` / `pass.finished` 等，都用 `router_event` 承载。

调度器未装配时，这一组端点返回 `503` `feature_unavailable`，而不是 `404`：端点存在，是实例没有
把调度器接进来。手动触发与 cron 触发走同一条 `Trigger → Ticket → Task` 通路，因此两者产生的
trace 可比较。

`Trigger` 的 `body` 是不可信数据，绝不会被当作指令解释；`actorId` / `actorKind` 来自认证主体
或已验签的 webhook，不来自请求体。重复投递按 `dedupKey` 去重，返回 `200` 与 `{ "duplicate": true }`。

### 5.19 审计

### 5.19.1 `GET /api/audit`

需要 `audit:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `from` | 否 | — | RFC3339 起始时间；缺省为整条账本。 |
| `to` | 否 | — | RFC3339 结束时间。 |
| `actor` | 否 | — | actor id 精确匹配。 |
| `action` | 否 | — | 事件名（wire 上的 `eventName`）。 |
| `resource` | 否 | — | 资源 id 精确匹配。 |
| `task` | 否 | — | AgentHub 任务 id 精确匹配。 |
| `source` | 否 | — | 事件来源精确匹配。 |
| `outcome` | 否 | — | 结果，取 `ok` / `denied` / `failed`。 |
| `q` | 否 | — | 全文检索。 |
| `before` | 否 | — | 游标（`seq`），用于翻页。 |
| `limit` | 否 | — | 页大小。 |

成功 `200`：

```json
{
  "events": [
    {
      "seq": 42,
      "eventId": "evt-0123456789abcdef",
      "eventTime": "2026-12-20T10:05:00Z",
      "requestId": "req-0123456789abcdef",
      "eventSource": "http",
      "actorKind": "human",
      "actorId": "u-123",
      "sourceIPAddress": "127.0.0.1",
      "httpMethod": "GET",
      "path": "/api/audit",
      "eventName": "audit.read",
      "status": 200,
      "readOnly": true,
      "latencyMs": 3,
      "taskId": "task-0123456789abcdef",
      "prevHash": "sha256:...",
      "hash": "sha256:..."
    }
  ],
  "stats": { "total": 1, "failed": 0, "denied": 0, "written": 1 },
  "next": 42
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `bad_request` | `from` / `to` 不是 RFC3339，或 `before` / `limit` 不是整数。 |
| `503` | `feature_unavailable` | 审计未装配。 |

- 全部过滤条件可选且可组合；`stats` 与筛选后的行走同一过滤器，`next` 是本页最后一行的 `seq`。

### 5.19.2 `GET /api/audit/verify`

需要 `audit:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。查询参数：

| 参数 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- |
| `from` | 否 | — | RFC3339 起始时间；缺省为整条账本。 |
| `to` | 否 | — | RFC3339 结束时间。 |

成功 `200`：

```json
{ "ok": true, "checked": 42 }
```

断链时 `ok` 为 `false` 并给出第一处不链接的行：

```json
{ "ok": false, "checked": 42, "brokenAt": "evt-0123456789abcdef" }
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `400` | `bad_request` | `from` / `to` 不是 RFC3339。 |
| `503` | `feature_unavailable` | 审计未装配。 |

- 重算该时间窗的哈希链，`brokenAt` 是第一处 `hash` 不与上一行链接的行。

### 5.19.3 `GET /api/audit/{id}`

需要 `audit:read`（owner 隐含全部权限）。无请求体，不检查 `Content-Type`。

成功 `200`：

```json
{
  "eventId": "evt-0123456789abcdef",
  "eventTime": "2026-12-20T10:05:00Z",
  "requestId": "req-0123456789abcdef",
  "eventSource": "http",
  "eventName": "message/send",
  "readOnly": false,
  "actorKind": "human",
  "actorId": "u-123",
  "sourceIPAddress": "127.0.0.1",
  "httpMethod": "POST",
  "path": "/a2a",
  "resourceId": "agent-0123456789abcdef",
  "resourceKind": "agent",
  "taskId": "task-0123456789abcdef",
  "status": 200,
  "errorCode": "",
  "latencyMs": 18,
  "userAgent": "agenthub-e2e",
  "prevHash": "sha256:...",
  "hash": "sha256:..."
}
```

失败口径：见 §8.1 / §8.2。该端点特有的机器码：

| 状态 | `code` | 条件 |
| --- | --- | --- |
| `404` | `not_found` | id 不存在。 |
| `503` | `feature_unavailable` | 审计未装配。 |

审计账本是只追加的哈希链：每行携带 `prevHash` 与 `hash`，`verify` 会重算并指出第一处断链。
账本不参与备份导出与恢复，也不被 `TRUNCATE`，因此回退数据库不会抹掉审计轨迹。
A2A 调用写入的 `taskId` 是 AgentHub 任务编号，运控服务用它把 Agent 会话事件关联到同一行
（同样进入链摘要；升级前的历史行该字段为空，摘要与旧版逐字节一致，`verify` 照常通过）。
`AGENTHUB_AUDIT_ENABLED=false` 时整条链路关闭（包括 `X-Request-Id`），`AGENTHUB_AUDIT_RETENTION`
控制保留期（默认 180 天 = 4320h）。

## 6. 流式接口（SSE）约定

6 个 SSE 端点共用同一套底层实现。**路由契约（方法、路径、权限、HTTP 状态）以 §5 为权威定义**：
`POST /a2a` 见 §5.2.3、`GET /a2a/stream` 见 §5.2.4、`GET /api/tasks/{id}/events` 见 §5.7.4、
`GET /api/threads/{id}/events` 见 §5.14.8、`GET /api/sandboxes/events` 见 §5.17.4、
`GET /api/router/events` 见 §5.18.14。本节按端点给出流式语义；§4.8 是 A2A 专属事件表。

| 约定 | 行为 |
| --- | --- |
| `Content-Type` | `text/event-stream`；另带 `Cache-Control: no-cache`、`Connection: keep-alive` |
| 帧格式 | 每帧由 `event:` 与单行 `data:` 组成，`data` 是一整个 JSON 文档；注释帧以 `:` 开头 |
| 空转 | 空闲时每 15 秒发一个 `: keep-alive` 注释，客户端应忽略注释帧 |
| 断线重连 | `?since=<seq>` 回放；回放与实时帧携带同一套序号，不出现空洞或重复 |
| 终止 | **没有 `[DONE]` 哨兵**：终态由状态帧本身表达，连接随之关闭 |

```http
HTTP/1.1 200 OK
Content-Type: text/event-stream
Cache-Control: no-cache
Connection: keep-alive

event: task_status_update
data: {"jsonrpc":"2.0","id":1,"result":{...}}

: keep-alive
```

### 6.1 `POST /a2a`（`message/stream`）

公开，无需会话（路由契约见 §5.2.3）。请求体是 JSON-RPC 信封，`method` 为 `message/stream`，
`params` 形状见 §4.6、§4.7。

成功 `200`：`Content-Type: text/event-stream`。事件名与载荷见 §4.8；`data` 是 **JSON-RPC 信封**
（`task_status_update` / `task_artifact_update` / `message` / `error`）。

- 一次运行的全过程随帧流出；流在终态状态帧（`completed` / `failed` / `canceled`）或
  `input-required` 处结束，没有 `[DONE]` 哨兵。
- 运行中或运行前的拒绝以 `error` 事件承载 JSON-RPC 错误对象（§4.11）。

### 6.2 `GET /a2a/stream`

需要 `tasks:read`（路由契约见 §5.2.4）。查询参数见 §4.4（`task` 必填、`since` 可选）。

成功 `200`：`Content-Type: text/event-stream`。回放既有事件后继续跟随；发送的是**不带 JSON-RPC
信封**的纯事件帧，事件名见 §4.8（含 `task_span_update`）。

- 回放与实时帧共用同一套序号，`?since=<seq>` 不产生空洞或重复。
- 断线重连与终止规则同本节开头约定。

### 6.3 `GET /api/tasks/{id}/events`

需要 `tasks:read`（路由契约见 §5.7.4）。查询参数 `since` 可选，用于回放。

成功 `200`：`Content-Type: text/event-stream`。事件名：`task_status_update` /
`task_artifact_update` / `message`（任务执行状态）；**含 `task_span_update`**（追踪片段），
与 §5.7.4 的口径一致。

- 用于旧任务的事件回放与跟随；无 `[DONE]` 哨兵，终态由状态帧表达。

### 6.4 `GET /api/threads/{id}/events`

需要 `tasks:read`（路由契约见 §5.14.8）。无请求体。

成功 `200`：`Content-Type: text/event-stream`。事件名：`thread.message` / `thread.agent`。

- 先回放线程历史，再跟随被委派任务；断线重连与终止规则同本节开头约定。

### 6.5 `GET /api/sandboxes/events`

需要 `resources:read`（路由契约见 §5.17.4）。无请求体。

成功 `200`：`Content-Type: text/event-stream`。事件名：`sandbox_event`（租约与作业事件）。

- 沙盒实例关闭时该端点返回 `503 feature_unavailable`（见 §7.4）。

### 6.6 `GET /api/router/events`

需要 `tasks:read`（路由契约见 §5.18.14）。无请求体。

成功 `200`：`Content-Type: text/event-stream`。事件名：`router_event`（调度器已提交的领域事件）。

- 调度器关闭时该端点返回 `503 feature_unavailable`（见 §7.4）。

## 7. 执行沙盒

每个触达外部世界的代理动作都在租用的执行环境里运行。控制面从不在宿主进程里执行任何东西；
大脑负责决策，双手可以是容器、用户态内核、microVM、进程沙盒，或你接入的执行节点。

### 7.1 隔离层

| 取值 | 实现 | 隔离强度 | 默认 | 边界 |
| --- | --- | --- | --- | --- |
| `container` | Docker 或无 root 的 podman | 命名空间隔离 | 是 | 每个租约一个容器，只读根、tmpfs 暂存，未声明则无网络 |
| `usermode-kernel` | runsc（gVisor） | 用户态内核 | 否 | 逃逸落在 Go 里而不是宿主内核里 |
| `microvm` | Kata 或 Firecracker | 独立微虚拟机 | 否 | 每个租约一块真正的边界，创建时要启动一次 |
| `process` | bubblewrap、nsjail、isolate | 宿主内核 | 否 | 不依赖容器运行时，命名空间 + seccomp；更轻，强度只等于宿主内核 |
| `platform` | 托管运行时（E2B、Daytona、CubeSandbox、OpenHands） | 见平台 | 否 | 经声明式模板接入，不编译任何厂商 SDK |
| `remote` | 你接入的执行节点（agentbuddy） | 见节点 | 否 | 服务端投递任务，节点在自己的根目录与白名单内执行 |
| `none` | off | 无 | 否 | 拒绝一切执行，什么都不跑，控制台如实显示而不降级 |

### 7.2 资源执行策略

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

| 字段 | 类型 | 必填 | 默认 | 边界 |
| --- | --- | --- | --- | --- |
| `provider` | string | 否 | 实例默认 | 覆盖实例默认的沙盒提供方 |
| `runtime` | string | 否 | 实例默认 | `runsc`（gVisor）/ `kata` |
| `image` | string | 否 | 实例默认镜像 | 容器镜像 |
| `work_dir` | string | 否 | — | 宿主路径，必须落在 `AGENTHUB_SANDBOX_WORKDIR_ROOTS` 内 |
| `readonly_root` | bool | 否 | 继承只读根 | 三态：省略继承，只有显式 `false` 才是申请可写；需实例打开 `AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT` |
| `network` | string | 否 | `none` | `none` / `egress_allowlist` / `bridge` / `platform`，见 §7.3 |
| `egress_allowlist` | string[] | 否 | — | 资源希望访问的主机；当前仅记录，执行上仍按 `none` |
| `cpu` | number | 否 | 实例默认 | 创建租约时被夹到 `AGENTHUB_SANDBOX_MAX_CPU` |
| `memory_mb` | int | 否 | 实例默认 | 被夹到 `AGENTHUB_SANDBOX_MAX_MEMORY_MB` |
| `pids_limit` | int | 否 | 实例默认 | 被夹到 `AGENTHUB_SANDBOX_MAX_PIDS` |
| `timeout_ms` | int | 否 | 实例默认 | 单次执行预算，超时以 `sandbox_timeout` 收场 |
| `max_output_bytes` | int | 否 | 实例默认 | stdout/stderr 截断上限 |
| `env_allowlist` | string[] | 否 | — | 允许直传的环境变量**键名** |
| `args_policy` | string | 否 | — | `none` / `prefix` / `passthrough`，约束调用方给 CLI 资源追加的参数 |
| `args_allowlist` | string[] | 否 | — | `args_policy=prefix` 时允许的参数前缀 |
| `reuse_scope` | string | 否 | 实例默认 | 租约复用范围 |
| `idle_ttl_seconds` | int | 否 | 实例默认 | 空闲回收时长 |

`network` 是唯一不承诺“能通”的字段：只有 `bridge` 与 `platform` 发放连通性，
`egress_allowlist` 只是记下资源希望访问的主机，在出网代理落地之前一律按 `none` 执行。
显式申请可写根需要实例打开 `AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT`。

### 7.3 网络模式

| 模式 | 边界 |
| --- | --- |
| `none` | 完全没有网络接口。未设置或无法识别的取值也归到这里，因为拼错不能变成放行 |
| `egress_allowlist` | 一份主机清单，保留它是为了让存量记录仍能解析；实际按 `none` 执行 |
| `bridge` | NAT 出去的接口，只能出不能进。容器拿到自己的 bridge；bubblewrap 直接共享宿主网络命名空间 |
| `platform` | 宿主运行时所谓的默认网络。容器取守护进程的 bridge；bubblewrap 直接共享宿主网络 |

### 7.4 控制接口可用性的实例开关

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `AGENTHUB_SANDBOX_ENABLED` | `true` | `false` 时沙盒服务不装配，相关端点返回 `503 feature_unavailable` |
| `AGENTHUB_ROUTER_ENABLED` | `false` | `false` 时调度器端点返回 `503 feature_unavailable` |
| `AGENTHUB_FILES_STORE` | `off` | `off` 时文件端点返回 `503 files_disabled` |
| `AGENTHUB_AUDIT_ENABLED` | `true` | `false` 时关闭审计与 `X-Request-Id` |
| `AGENTHUB_PUSH_ENABLED` | `true` | `false` 时推通知方法不可用 |
| `AGENTHUB_A2A_LEGACY_METHODS` | `true` | `false` 时拒绝 v0.1 方法别名 |
| `AGENTHUB_SESSION_TTL` | `12h` | 会话有效期 |
| `AGENTHUB_COOKIE_SECURE` | prod 为 `true` | 会话 Cookie 是否带 `Secure` |

错误码 `feature_unavailable` / `files_disabled` 的定义与 HTTP 状态见 §8.2；本节只登记开关，
不在多处重复错误码词表。

## 8. 错误契约

### 8.1 信封

服务端自造的错误体只有一个形状：

```json
{ "code": "sandbox_lease_lost" }
```

`code` 是稳定标识，界面的自然语言由客户端按 `code` 本地化；**服务端不返回说明文字**，
因此不要解析或展示服务端散文。例外：Go 路由层对“路径存在但方法不匹配”可能直接返回纯文本
405，这种情况没有 JSON 体；SSE 运行中的拒绝则以 `error` 事件承载 JSON-RPC 错误对象。

### 8.2 状态码与错误码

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

### 8.3 适配器错误码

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

## 9. 维护约定

1. **新增/删除路由**：同时改 `internal/handlers/handlers.go`、
   `web/src/lib/docs-content.js`，运行 `make docs-md` 重生成 `docs/docs.md` 与
   `docs/docs_cn.md`，并在本文对应分组补一行；**第 1 节端点总表也要同步补/删一行，并填对
   权限列**。`TestEveryRouteIsDocumented` 对路由表与生成文档做双向差集，
   `TestApiSummaryMatchesRoutes` 对第 1 节总表与路由注册表做双向差集并核对权限列，漏写即红。
   **改变查询语义**：`internal/registry/registry.go` 的 `matches()` 与本文 5.4.1 的 `q`
   参数字段清单由 `TestApiResourceQueryFieldsMatchCode` 双向核对，新增或移除可搜索字段时
   必须同步那一行。
2. **新增错误码**：`internal/httputil/json.go` 加常量与状态码映射，同步
   `web/src/lib/errors.js` 的 `CODE_KEYS` 与 `web/src/lib/copy/errors-copy.js` 的 13 语，
   再补本文 8.2 表。
3. **新增权限码**：`internal/authz/authz.go` 的 `AllPermissions`、管理界面文案与迁移；
   权限码是公开词汇表，改名属于破坏性变更。
4. **A2A 契约冻结**：帧形状只在 `internal/a2a` 定义，任何层不得改写；SSE 没有哨兵帧，
   终止由终态状态事件表达。
5. **服务端保持语言无关**：HTTP 与 JSON-RPC 响应只含字段、枚举与机器码，多语言全部由客户端
   的 copy 层承担。

