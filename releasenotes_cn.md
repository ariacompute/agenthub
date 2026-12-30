# AgentHub 发布说明

## 一、平台总览

`agenthub` 把 model（大脑）/ agent（数字员工）/ mcp（万能转接头）/ skill（岗位手册）/
cli（对讲机）五类异构资产统一注册、发现、路由与编排，对外以标准 A2A 端点被任何遵循协议的
Agent 调用。

### 五层单向依赖

- **分层依赖**：`a2a`（协议）→ `registry`（资源）→ `adapter`（适配）→ `hub`（编排）→
  `handlers`（接入），依赖方向严格单向。
- **持久层依赖倒置**：`ResourceStore` / `TaskRepository` / `EventRepository` /
  `PushRepository` 四个端口由消费方包定义，实现落在 `internal/store`，
  因此 `hub`、`registry` 不 import `store`。
- **单二进制**：Go 1.27 + 标准库 `net/http`，无框架；生产依赖为 GORM + pgx。
- **默认端口 3500**，compose 数据库宿主端口 **5434**（避开 5432 / 5433）。
- **受治理的目录**：条目归属一个命名空间、带审批状态、按
  `(namespace, name, version)` 去重；消费方只见已批准的条目。

### 资产概念地图

- **model**：provider 注册表 + 回退链，输出 completion；可通过自身 router 配置指向真实的
  OpenAI 兼容网关。
- **agent**：目标驱动、可挂起待输入，步骤规划产物 `agent.plan`。
- **mcp**：`tools/list` + `tools/call` 协议转换，stdio 走租约、其余走 Streamable HTTP，
  `transport` 决定这条路径；调用方可以按名指定白名单内的工具。
- **skill**：触发 → 手册 → 步骤 → 报告。
- **cli**：白名单 → 超时 → 截断 → 结构化 JSON 回执。
- **custom**：任意合法 JSON schema，用于五类之外的记录。

---

## 二、A2A 协议层

对外只暴露一套标准 A2A 端点：任何遵循协议的 Agent 都能发现、调用并接管任务编排。

### 端点与方法

- **服务发现**：`GET /.well-known/agent.json`（兼容 `GET /a2a/agent-card`），
  一资源渲染为一个 skill。
- **单入口调用**：`POST /a2a`，JSON-RPC 2.0 信封，`Content-Type: application/json`。
- **七种方法**：`message/send`、`message/stream`、`tasks/get`、`tasks/cancel`、
  `tasks/resume`、`tasks/pushNotification/set`、`tasks/pushNotification/get`。
- **v0.1 别名**：`tasks/send` / `tasks/sendSubscribe`，由 `AGENTHUB_A2A_LEGACY_METHODS`
  控制开关。
- **资源选择**：`metadata.resourceId|resource_id|resource`（精确 id → 名称 → kind）→
  `metadata.kind` 兜底 → 无选择器时优先 agent，否则按 id 字典序首个。候选集是
  `registry.Discoverable`，未获批准的记录选不中、也调不动。

### 任务状态机

- **生命周期**：`submitted → working → input-required → completed / failed / canceled`，
  终态不可再迁出，`unknown` 不可作为起点或终点。
- **挂起恢复**：`input-required` 可**无限期挂起**，凭 `taskId` 通过 `tasks/resume` 续接恢复；
  未挂起任务恢复返回 `task_not_resumable`（-32008）。

### SSE 流式契约

- **帧名**：`task_status_update` / `task_artifact_update` / `message`，错误帧名 `error`。
- **无 `[DONE]` 哨兵**：终止由 `completed` / `failed` / `canceled` / `input-required`
  状态事件表达，客户端不得依赖任何哨兵帧。
- **控制台旁路**：`GET /a2a/stream?task=<id>` 提供无 JSON-RPC 封装的 SSE。

### 统一错误模型

- **机器可读 code**：`bad_request`(400) / `unauthorized`(401) / `not_found`(404) /
  `method_not_allowed`(405) / `payload_too_large`(413) / `internal_error`(500)。
- **JSON-RPC 码**：标准 `-32700` / `-32600` / `-32601` / `-32602` / `-32603`；
  自定义 `-32001 task_not_found` … `-32008 task_not_resumable`，另有 `-32009 unauthenticated`
  ——匿名调用者使用了需要身份的方法时返回。
- **error.message 即 code 字符串**：不含空格与自然语言，多语言 100% 由前端 copy 层承担。
- **适配器码**：`unknown_kind` / `cli_command_not_allowed` / `adapter_timeout` /
  `resource_unreachable`。
- **状态映射穷举**：`WriteErr` 是「码 → 状态」的唯一出口，而用例会解析 `json.go` 证明每个已声明的
  `Code` 都钉住了状态——漏登记在构建期就失败，而不是运行时悄悄回 500。

---

## 三、资源注册层

`registry` 以 MCP Registry 风格的条目模型登记五类资产与 `custom` 记录，并提供发现、导出与聚合。

### 条目模型（五类 + custom）

- **Registry 级元数据**：`version` / `repository` / `tags` / `env` / `auth_schemes`，
  以及 `endpoint` / `transport`（MCP 连接器按 `transport` 选路：`stdio` 在租约内跑声明的命令，
  其余走 Streamable HTTP；其它 kind 仍只作描述）。
- **能力与健康**：`capabilities`（MCP 为工具名、skill 为步骤工具）；
  `health` 取 `healthy` / `degraded` / `unhealthy` / `unknown`。
- **id 规则**：形如 `<kind>-<hex>`，缺省自动生成；重复 id 注册返回 400。
- **去重启用键**：`(namespace, name, version)`，由唯一索引保证——同名换版本是
  新记录，同名单同版本再注册返回 400。

### 目录治理

目录不再是平铺清单，而是一个受治理的 registry。驱动本次工作的 AWS Agent Registry 逐项对比
见 `README_cn.md` 的「AWS Agent Registry 特性对比」一章，其中包含 agenthub **明确不做**的项
（语义 hybrid search、CloudTrail 等价审计、跨账号 RAM 共享、VPC PrivateLink）。

- **per-kind 配置**：六类在注册抽屉各有专属配置区块，后端按同一结构校验
  （`ValidateKind`，`invalid_kind_config`）——model 声明 provider 模式、agent 填 Agent Card
  与能力、MCP 按 transport 决定填命令还是 URL、skill 填步骤与手册、CLI 填命令白名单、
  custom 填任意 JSON schema。
- **审批生命周期**：`draft → pending → approved / rejected`，另有 `deprecated`，经
  `POST /api/resources/{id}/status` 推进（`registry:curate`）。`registry.Discoverable`
  是唯一过滤出口：列表、MCP 导出、Agent Card 与 A2A 寻址共用它，未批准的记录既找不到也
  调不动。空 `status` 按 `approved` 处理，保证升级后既有目录不会集体消失。
- **命名空间**：`registries` 表存命名空间，各自带审批策略（`auto_approve`）；`default`
  由迁移种子创建且不可删除。
- **上游注册中心同步**：源（MCP / Skill）按手动或定时把外部记录拉入本地目录，按
  `(name, version)` 合并，并把结果（`last_sync_at` / `status` / `count` / `error`）写回源。
  导入的记录与手工注册走同一条 `Upsert`，因此上游目录无法绕过校验与审批。真实客户端是
  `net/http`（超时 + 限长 + 按源鉴权），fixture 客户端离线确定性；`AGENTHUB_REGISTRY_SYNC_FIXTURE`
  （默认开）把所有源钉在离线客户端上——开启同步绝不等于静默开启出网。
- **新增错误码**：`invalid_kind_config`、`invalid_status_transition`、`invalid_namespace`、
  `invalid_registry_source` → 400；`registry_sync_in_flight` → 409；上游不可达 → 502 并透传上游 code。

### 控制面与导出

- **CRUD 与发现**：`GET/POST /api/resources`、`GET/PUT/DELETE /api/resources/{id}`、
  `POST /api/resources/{id}/health`，支持 `?kind=`、`?q=`、`?namespace=` 与 `?status=`
  过滤和计数。
- **分页**：`GET /api/resources` 另收 `?limit=`（0–200，`0` 或不传仍是历史上的一次返回全量）与 `?offset=`，响应回带 `total` / `limit` / `offset`。无意义的窗口（`limit=abc`、`limit=201`、`offset=-1`）回 `400 bad_request`，而不是被悄悄忽略。切片**发生在可见性之后**：可见性由 Go 侧决定（grants ∪ public），先切会让非 owner 拿到长度说明不了任何事的一页。`counts` 与 `health` 改成按去掉 kind 的可见集合计算，因此筛了类型之后其余标签页的计数不再归零。`LIMIT` 刻意不下推 SQL：`q` 跨 jsonb 列、可见性在 Go 侧，下推会改答案——取舍记在 `requirements.md`，keyset 下推留作后续项。
- **批量读**：`POST /api/resources/batch` 收 `{"ids": […]}`（最多 100 条，去重，按请求顺序回），返回 `{resources, missing}`。不存在与"存在但看不见"的 id 一律进 `missing`，与「`GET` 别人的记录回 404 而不是 403」同一条规矩：批量读不能变成存在性探针。空数组、超过 100 条、含空白 id 都是 `400`。
- **技能正文**：`GET /api/resources/{id}/manual` 逐字返回技能记录所指的 `SKILL.md`，形状为 `{resource_id, name, version, title, content, bytes, sha256}`。记录本身只写「去哪儿找」——容器内的目录，或客户端读不到的 URL——所以这是 Agent 运行时唯一能取到正文、而不是一个路径字符串的地方。可见性沿用记录自身：无权读即 `404`，与详情路由同口径，正文不会比记录活得更久。非 skill 为 `400 invalid_kind`，正文超过 256 KiB 为 `413 payload_too_large`，端点无应答为 `502 resource_unreachable`，记录身后没有可读手册为 `404`——不新增需要控制台翻译的机器码。
- **实测健康探针**：`POST /api/resources/{id}/probe` 让资源自身的 connector 去测它到底好不好——agent 去拉它的 Agent Card、MCP 去 ping 它的 `initialize`——并把结论存回；探针若测不到，则记为 `unhealthy` 而非保留旧值。它与 `…/health` 不同：后者记录的是运维人员的判断。
- **身份与会话**：`GET /api/auth/config` 返回已启用的 OAuth 提供方；`GET /api/auth/sessions` 与
  `DELETE /api/auth/sessions/{id}` 供用户查看并吊销自己的会话，而 `DELETE /api/users/{id}/sessions`
  （`sessions:manage`）可吊销其他用户的全部会话。会话是入库的随机令牌（无 JWT/JTI），吊销即时生效、不可重放。
- **命名空间与审批**：`GET/POST /api/registries`、`PUT/DELETE /api/registries/{id}`、
  `GET /api/registries/approvals`（待审批队列）、`POST /api/resources/{id}/status`。
- **上游源**：`GET/POST /api/registry-sources`、`PUT/DELETE /api/registry-sources/{id}`、
  `POST /api/registry-sources/{id}/sync`。
- **MCP 导出**：`GET /api/export/mcp` 输出 MCP server 描述——仅 approved。
- **聚合 Agent Card**：`GET /api/export/agent-card`，每资源渲染为一个 skill——仅 approved。
- **协作（agentbuddy）**：`GET /api/workspace` 聚合可见 agent + 近期任务活动；`GET/POST /api/threads`、
  `GET /api/threads/{id}`、`POST /api/threads/{id}/messages`（每个 `@mention` 经 `Hub.Send` 走 A2A
  委派，以任务 id 关联）、`GET /api/threads/{id}/events`（SSE 回访 + 被委派任务实时回复）。复用
  `resources:read` / `tasks:read` / `tasks:write`，不新增角色或用户组。
- **连接器审批**：`GET /api/connectors/approvals` 与
  `POST /api/connectors/approvals/{id}/approve|reject`，把 `ask_first` 挂起的任务变成人真的能决策的
  队列（见 §十六）。
- **共享文件**：`GET/POST /api/files`、`GET /api/files/{id}`、
  `GET /api/files/{id}/content`（支持 Range 的附件下载）、`DELETE /api/files/{id}`（见 §十六）。
  默认关闭；部署没配后端时统一回 `files_disabled`。

---

## 四、适配层

`adapter` 以同一个 `Connector` 接口收敛六类资产的调用面。每个 connector 在条目声明了
**去哪儿找**时走真实路径，没声明时逐字回落确定性 mock：无网络、无子进程、离线可跑通。
所有真实出向复用 `netutil` 的 SSRF 加固客户端，凭据只按环境变量名读取。

### 六类连接器

- **model**：provider 注册表 + 回退链；`Generate` 取单次 completion，`GenerateStream` 把 SSE 帧
  发成增量 artifact；产物 `model.completion` 带上命中的 provider 名。
- **agent**：先取 Agent Card，再走 `message/send`；卡片声明 `capabilities.streaming` 时走
  `message/stream`，把 `artifact-update` / `status-update` 帧翻译为增量 artifact，
  聚合后的答案只落库一次。
- **mcp**：`tools/list` + `tools/call` 协议转换，产物 `mcp.tools` / `mcp.call`；
  `metadata.mcpTool` / `mcpArgs` 按名指定白名单内的工具，`mcp.call` 的元数据记下调用的工具。
- **skill**：从 `file://` 目录或声明端点读取 `SKILL.md`，解析有序步骤，每个解析出的步骤产出
  `skill.step`，最后产出 `skill.manual`；没有手册时保留离线五步计划。同一份严格读取器
  （`ReadSkillManual`）既供这次调用取正文，也供上面的手册路由，因此拉取方落盘的文本与调用解析的
  文本不会漂移：调用路径保持宽容（无手册或端点不可达仍走离线计划），超限则在两条路径上都被拒。
- **custom**：读取 schema 里的 `x-agenthub-dispatch`，校验 method（GET/POST）与相对 path 后调用端点；
  没有描述符时回显 schema，而不是编造一次调用。
- **cli**：白名单 → 超时 → 截断 → JSON 回执，产物 `cli.receipt`（含 `truncated`）。
- **speech**：第六个连接器。配置 `AGENTHUB_SPEECH_ENDPOINT` 时走 OpenAI 兼容的
  `/audio/transcriptions` 与 `/audio/speech`；零值仍是 `POST /api/threads/{id}/audio` 使用的
  crc32/WAV 确定性 mock。

### 安全与可靠性

- **确定性约束**：同输入同输出（按输入哈希派生）、不触网、不起进程，离线产物一律标注 `provider: mock`。
- **健康状态改为实测**：不再由 mock 声明（`mockHealth` 已删除）。每类 connector 去测自己真正要调的东西——
  model 的 `/models`（无法定论时退到 1 token 的 completion）、agent 的 Agent Card、mcp 的 `initialize`、
  skill/custom 的 endpoint、cli 的 `PATH` 查找；一次运行则记录这次调用证实的结论。确实没有可访问目标时
  回答 `unknown`，而不是填一个没人测过的值。
- **CLI 四步底线**：白名单前置校验 → 单次超时（默认 15s）→ 输出截断 → 结构化 JSON 回执，
  四步缺一不可。
- **artifact 累积**：支持 `append` / `lastChunk`，任务结束时按累积列表返回。

### Model Router

条目声明 `provider_mode=openai_compatible` 时，`endpoint` 可指向任意 OpenAI 兼容网关
（LiteLLM / OpenRouter / 自建路由），由真实 chat completions provider 承接。

- **配置**：`model_id`、`api_key_env`、有序回退链 + 权重、超时、可选 mock 兜底。router
  按条目的 `KindConfig` 装配，因此两个 model 资源可以指向两个网关。
- **凭据**：`api_key_env` **只存环境变量名**；密钥本体不入库、不落日志。
- **绝不伪造**：全部 provider 失败时连接器返回错误。只有显式开启 `fallback_mock` 才由
  确定性 mock 应答，且产物标注 `provider: mock`，不会被误认作真实 completion。
- **边界**：model 与 agent 的流式输出均已实现；剩余 `TODO(real)` 标记描述的是**另外的面**
  （MCP **stdio** 子进程、沙箱 `egress_allowlist` 的 egress sidecar、向量检索），
  不再是适配器 Invoke 路径。

---

## 五、Hub 编排层

`hub` 把一次入站消息编排成可追踪、可挂起、可恢复的任务。

### 状态机与挂起恢复

- **合法迁移校验**：`CanTransition` 显式校验，非法迁移返回
  `invalid_state_transition`（-32005），绝不静默降级。
- **挂起态持久化**：`input-required` 的提问与提问时间随任务落 `task_pending`，恢复后清空。

### flow 三原语

- **`then`**：顺序执行一个资源，输出接下一步。
- **`branch`**：按 `when` 选**首个匹配臂**，无匹配则整臂跳过（span 记 `skipped`）。
- **`parallel`**：并发执行成员，成员只读各自上下文副本；分支数受
  `AGENTHUB_MAX_PARALLEL`（默认 8）截断；任一成员失败则整个 `parallel` 失败。
- **`when` 语法**：`""` / `always` / `true`（默认臂）、`contains:<text>`、`kind:<kind>`、
  `has:<key>`；任一节点要求输入 → 流程**提前停止**并挂起。

### span 时间线与事件扇出

- **span 时间线**：每步一个 span，含耗时、状态（`ok`/`error`/`input-required`/`skipped`）
  与错误 code，是「任务追踪」屏数据源。
- **事件扇出**：每任务订阅 channel，慢消费者**丢弃最旧帧**而非阻塞运行，
  缓冲上限 `AGENTHUB_EVENT_BUFFER`（默认 512）。
- **错误码透传**：编排失败把错误 code 带到对应 span，前端可直接呈现。

---

## 六、持久化（PostgreSQL + GORM）

资源、任务、产物、span、挂起问题、回调配置、事件流与回调留痕全部落库；服务重启后
可回读与回放，容器本身无状态。

### 数据表

- **`resources`**：条目全字段 + 治理列（`namespace`、`status`、`display_name`、
  `source_id` 与 per-kind 的 `kind_config`），`tags` / `capabilities` / `auth_schemes` /
  `env` / `metadata` / `kind_config` 为 `jsonb`；`(namespace, name, version)` 唯一。
- **`registries`**：命名空间，各带审批策略。
- **`registry_sources`**：上游注册中心源与最近一次同步结果
  （`last_sync_at` / `status` / `count` / `error`）。
- **`tasks` + 子表**：任务主体与状态；`task_artifacts`、`task_spans`、`task_pending`、
  `task_push` 随任务级联删除。它们与 `events` 都带 `owner_id`，行级策略（见十五）读的就是它。
- **`events`**：每个 broker 帧，`(task_id, seq)` 主键，供 `since=<seq>` 回放。
- **`push_records`**：每次回调留痕（url / state / config 快照），
  按 `AGENTHUB_PUSH_RECORD_LIMIT`（默认每任务 100 条）保留。
- **`audit_log`**：只追加，每次 `/api` 与 `/a2a` 调用一行，逐行哈希链接——删或改任一行都会断开
  其后所有链接（见十五）。不存请求体与响应体，路径已脱敏。
- **`api_keys` / `api_key_scopes`**：长期持有的 bearer 凭据。库内只存令牌的
  `sha256`（`token_hash`）与展示用 `prefix`（`ahk_xxxxxxxx`），**绝不存密钥本身**；
  另含可选 `expires_at` 与软删除 `revoked_at`（吊销后仍保留行以留存审计线索，但
  立即失去认证能力）；`api_key_scopes` 是 key → permission 的边。
- **`threads` / `thread_messages`**：协作线程与其中的消息。两者都带 `owner_id` 且在行级安全之下；
  被委派 agent 写入的消息继承线程属主，而不是凭空造一个。
- **`channel_messages`**：通道投递。`owner_id` 继承自父通道，因此入站 webhook（此时还没有任何会话）
  写下的行属于通道属主，而不是「无人」。
- **`shared_files`**：只有文件元数据——`name` / `mime` / `size` / `sha256` / `backend` /
  `object_key` / `owner_id`；字节落在本地磁盘或 S3 兼容存储（见十六）。
- **`schema_migrations`**：已执行的迁移文件，启动时跳过。
- **jsonb 载荷**：由自实现 `model.JSONField`（`driver.Valuer` / `sql.Scanner`）承载，
  **不引入** `gorm.io/datatypes`。

### 迁移与写入策略

- **内嵌幂等迁移**：`migrations/*.sql` 经 `//go:embed` 内嵌，按文件名顺序、每文件单事务
  执行；SQL 自身幂等，可重复执行、可审计、可回滚。`008_registry_governance.sql` 与
  `009_registry_sync.sql`补上治理列、去重启用唯一索引、命名空间与上游源——
  语句全部 `IF NOT EXISTS` / `ON CONFLICT DO NOTHING`，升级前已存在的条目保持 `approved`。
  后续迁移沿用同一契约：`010_api_keys.sql`（API 密钥表）、`011_login_protection.sql`（账户锁定列）、
  `012_threads.sql`（协作线程）、  `013_persona.sql` / `014_channels.sql` / `015_thread_origin.sql`
  （Persona / Channels / 语音 origin），以及 `016_wechat_login.sql`（放开 `users.email` 非空约束，
  以便仅由 OAuth 绑定 `(provider, subject)` 标识的微信账号也能入库），`017_computers.sql` /
  `018_schedules.sql` / `019_knowledge.sql`（agent 沙箱 / 主动调度 / mock RAG 片段）、
  `020_router.sql` / `021_sandboxes.sql`（调度器与沙盒控制面）、`022`–`024`（任务与知识归属、
  资源可见性显式化）、`025_audit_log.sql`、`026`–`028`（行级策略），以及
  `029_channel_messages_owner.sql` / `030_threads_rls.sql` / `031_shared_files.sql`——后三个都
  在**打开 `FORCE` 的同一个事务里**回填自己继承来的归属，因此不存在「策略已生效、历史行却还不
  满足它」的窗口。
- **条件更新防丢更新**：任务状态迁移走 `UPDATE ... WHERE id=? AND state=?` 并校验
  `RowsAffected`，0 行时区分「任务不存在」与「并发冲突」。
- **持久化不阻塞运行**：状态 / artifact / span 同步写；`events` 与 `push_records`
  **尽力而为**（有界队列 + 异步 writer，队列满或失败只告警，**绝不回压任务执行**）。
- **客户端断连不丢状态**：所有持久层调用统一走 `context.Background()`。
- **移除 JSON snapshot**：`DATABASE_URL` 必填，缺失即 `config.Validate` 拒绝启动，
  不存在无库降级路径。

### 事件回放与回调留痕

- **断线重连回放**：`GET /api/tasks/{id}/events?since=<seq>` 先回放该 seq 之后的持久化帧，
  再接实时流；无 `since` 时回放 span / artifact / status 后订阅直播。
- **seq 续接**：事件序号在启动后从库内最大 seq 续起，回放帧与实时帧不会撞号。
- **回调留痕**：`MockNotifier` 每次回调落 `push_records`，失败只告警并回退内存，
  **不得影响任务终态**；真实 HTTP 投递仍属 M2。

---

## 七、控制台

Vue 3 + Vite（bun）构建产物由 Go 进程托管于 `/`，既是运维界面，也是 A2A 契约的可视化
检查器。

### 十屏

- **注册中心**：六类（含 `custom`）筛选 + 搜索、命名空间与状态筛选、健康指示与统计条、
  单资源「试跑」。注册抽屉改为按 kind 切换专属配置区块——model 看 router、MCP 看 transport、
  skill 看步骤与手册；每张卡片带审批徽标，只给出当前状态允许的迁移动作。筛选改为**服务端**执行（键盘输入防抖），列表**可翻页**：上一页 / 下一页、每页 25 / 50 / 100，并显示「第 1–25 条，共 137 条」——区间取自服务端的 `total`，不是前端猜的。写操作后刷新的是「当前这一页」，而拓扑、试跑台、授权表与启动预取显式要全量目录，因此一个屏的分页不会饿着另一个屏。
- **命名空间**：命名空间与其审批策略，外加待审批队列（行内批准 / 驳回）。
- **上游源**：上游注册中心源、手动「立即同步」，以及最近一次同步的
  导入 / 更新 / 跳过三计数。
- **任务追踪**：任务列表 + 状态过滤、span 时间线回放、artifact 原文可复制。
- **拓扑视图**：五泳道资产与调用边，线型区分活跃与失败。
- **试跑台**（`/playground`，需 `tasks:write`）：两种模式共用一个屏。单次调用可选同步或 SSE
  流式，并可挂 `then` / `branch` / `parallel` 编排（提交前先校验 JSON 形状与分支条件前缀）；
  多参与者对话按轮次发言，可携带最近几轮作为上下文、可设定固定轮数或手动停止。
  hub 不在任务之间共享记忆，因此转录文本留在本屏，只在操作员要求时随消息发出；
  `input-required` 的任务可在此直接「继续」（`tasks/resume`）。
- **登录注册**：首个账号即 owner，`/api/*` 无会话一律关闭。
- **管理**：用户、组、角色、权限与资源授权，外加第四个子页「数据库检查点」
  （打点 / 下载 / 恢复 / 定时），以及新增的**API 密钥**子页——为非交互式访问
  签发、限定范围、轮换与吊销长期持有的 bearer 凭据。
- **审计**（新增，需 `audit:read`）：时间窗预设与筛选、四枚水位指标、明细表（毫秒级时间、
  请求 ID、主体、动作、资源、状态码与耗时条形图），以及并排展示 `prev_hash` 与 `hash` 的取证抽屉；
  链校验会指出第一处断链的行。空态与无权限态都是正经界面，不是一张空表。
- **文档**（`/docs`）：控制台自带文档，随构建发版、离线可读。五章——核心概念、A2A 方法、
  HTTP 接口、认证与权限、错误码——左侧索引随滚动高亮。  端点表覆盖**完整路由表（151 条，含批量读、能力下发、技能手册与 MCP 工具列表）**，
  逐条给出方法、路径、所需权限，以及取自各 handler 真实编解码结构的请求/响应示例。
  入口位于侧边栏「管理」之后，**不加权限门控**：任何已登录账号都可读；而「管理」自身
  仍按其权限显隐，文档项不随之消失。
  内容与文案分家：`lib/docs-content.js` 承载机器形状的一半（方法、路径、权限码、字段名、
  JSON 示例、HTTP 原因短语），各语言原样渲染；`lib/copy/docs-copy.js` 只放散文，13 语齐备。
  这条边界由 `web/tests/copy-fallback.spec.js` 强制——它断言每条非英译文都异于英文，
  因此在任何语言下都相同的串**不能**进 copy 表。

### 多语言与单色体系

- **13 种语言**：en / zh / zh-TW / es / fr / de / it / ru / ja / ko / pt / ar / hi，
  全量母语翻译，英文兜底，`ar` 为 RTL；运行时切换同步 `<html lang>` 与 `dir`。
- **零硬编码自然语言**：组件内一律 `t()`，后端枚举由 `copy/enums-copy.js` 映射。
- **纯黑/白/灰单色**：所有 hex 满足 **R=G=B**，禁止任何有彩色相；状态靠
  填充 / 描边 / 动效编码，各类资产以「灰阶明度 + 专属图标 + 文字标签」三重冗余区分。
- **自动护栏**：`web/tests/style.spec.js` 校验色彩；`prefers-contrast` 与
  `prefers-reduced-motion` 均有降级。

---

## 八、部署与运维

### 交付形态

- **Go 单二进制**：`bin/agenthub-server` + 构建期生成的 `backend/static`。
- **三段构建镜像**：`oven/bun` 构建控制台 → `golang:1.27-alpine` 编译 →
  `alpine:3.21` 运行时；以**非 root 用户**（uid 10001）启动，`/healthz` 为健康检查端点。
  运行镜像安装 `postgresql16-client`（构建参数 `POSTGRES_CLIENT_VERSION=16`，与
  PostgreSQL 16 服务端同大版本），供自定义格式 `pg_dump` / `pg_restore` 备份使用。
- **docker compose**：一条 `docker compose up -d` 起 `postgres:16-alpine`（宿主 5434）+
  `agenthub`，数据库 healthy 后服务才启动，启动时自动执行迁移与种子；
  `--profile dev` 另起 bun 开发服务器（5173）。
- **健康检查**：`/healthz` 返回版本、协议版本、资源与任务计数、模式、鉴权模式与
  **`database`（up / down / unknown）**；库不可达返回 503。

### 配置与安全治理

- **必填项**：`DATABASE_URL`（缺失即拒绝启动）。
- **端口与环境**：`AGENTHUB_HTTP_PORT`（默认 3500）、`AGENTHUB_ENV`
  （dev / staging / prod）。
- **dsh 沙箱回收调度**：`AGENTHUB_DSH_RECLAIM_TARGETS`（逗号分隔的 agent-cloud
  基础 URL；为空即关闭）与 `AGENTHUB_DSH_RECLAIM_INTERVAL_SEC`（默认 `60`，`0` 关闭）
  启用周期性单飞回收，向每个配置实例 `POST /v1/admin/dsh-sandboxes/reclaim`；
  `AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC`（默认 `30`）限制单个目标，
  `AGENTHUB_DSH_RECLAIM_TOKEN_FILE` 指向含 agent 管理员 bearer 令牌的文件（启动时读一次）。
  目标须为绝对 `http(s)` 基础 URL，不含内嵌凭据、query 或 fragment；令牌文件须非空且单行。
  非环回目标必须使用 `https://`（见第三十一节）。
- **鉴权**：真实账号 + 会话 + RBAC——首个账号即 owner，`/api/*` 无会话一律关闭，
  `AGENTHUB_COOKIE_SECURE` 把会话 cookie 钉在 HTTPS 上；**生产红线**：
  `AGENTHUB_ENV=prod` 未配 `AGENTHUB_BOOTSTRAP_ADMIN_EMAIL` 时拒绝启动
  （共享 admin token 已移除）。OAuth 支持 Google、GitHub、通用 OIDC 与**微信**网页登录
  （`snsapi_login`）；微信账号仅以 `(provider, subject)` 绑定标识，故 `users.email` 放开非空
  （迁移 `016_wechat_login.sql`）。
- **限额**：`AGENTHUB_MAX_PARALLEL`（8）、`AGENTHUB_CLI_TIMEOUT`（15s）、
  `AGENTHUB_CLI_ALLOWLIST`（git / ls / cat / echo / date / aria-memo）、
  `AGENTHUB_MAX_OUTPUT_BYTES`（65536）、`AGENTHUB_EVENT_BUFFER`（512）、
  `AGENTHUB_PUSH_RECORD_LIMIT`（100）。
- **共享文件**：`AGENTHUB_FILES_STORE`（默认 `off` / `local` / `s3`）、`AGENTHUB_FILES_DIR`、
  `AGENTHUB_FILES_MAX_BYTES`（32 MiB）；S3 后端另需 `AGENTHUB_FILES_S3_ENDPOINT` / `_BUCKET` /
  `_REGION` / `_PATH_STYLE` / `_ACCESS_KEY_ENV` / `_SECRET_KEY_ENV`。选了 `s3` 却没给 endpoint
  或 bucket 时 `config.Validate()` 在启动就失败；密钥本身只从被点名的环境变量读取。
- **安全中间件**（见第十三节）：按 IP 限流（认证端点 10 次/分钟/IP，其余 200 次/分钟/IP）、
  对变更型请求做 CSRF 同源 `Origin` 校验、以及安全响应头（HSTS 仅在 TLS 下发出）。账户暴力破解
  防护为**连续 5 次失败锁定 15 分钟**（迁移 `011_login_protection.sql`）。
- **目录相关**：`AGENTHUB_MODEL_ROUTER_MODE`（`mock` | `openai_compatible`，
  默认 `mock`——条目自身配置优先于这个全局默认）、`AGENTHUB_REGISTRY_SYNC_ENABLED`
  （默认 **false**）、`AGENTHUB_REGISTRY_SYNC_INTERVAL`（默认 `1h`，开启同步时须为正）
  与 `AGENTHUB_REGISTRY_SYNC_FIXTURE`（默认 **true**，把所有源钉在离线客户端上——要真正
  出网，运维必须显式关掉它）。
- **API 密钥认证**：面向非交互式访问（脚本、CI、其他语言）的长期 bearer 凭据
  （形如 `ahk_…`）。密钥以其**持有者**身份完成认证，但仅拥有创建时选定的**权限子集**；
  该子集与持有者自身权限取交集，因此密钥永不能超过其持有者、也**不能静默签发更多密钥**
  （`apikeys:manage` 是独立权限，不被任何其他权限隐含）。原始令牌在
  `POST /api/api-keys` 时**仅返回一次**；库内只存其 `sha256`（`token_hash`）与展示用
  `prefix`（`ahk_xxxxxxxx`），绝不存密钥本体。密钥带可选 `expires_at` 与软删除
  `revoked_at`，吊销后行保留、立即失效。在任意 `/api/*` 路由与 A2A 端点上，可经
  `Authorization: Bearer ahk_…` 或 `X-AgentHub-Key` 头携带；不可用的密钥直接回退为
  匿名，因此公开端点依旧可用。
- **治理权限**：`registries:manage`（命名空间）、`registry:curate`
  （批准 / 驳回 / 废弃）、`sources:manage`（上游源与同步）、`apikeys:manage`
  （为任意用户列出 / 创建 / 轮换 / 吊销 API 密钥——密钥可行动但不可再签发密钥），以及
  `audit:read`（读审计；它是独立权限，避免「能查发生了什么」被顺带解释成「能管理用户」）。
  owner 持有全部权限。
- **隔离与审计**（见十五）：`AGENTHUB_RLS`（默认 `enforce`；`off` 仅供本地，`AGENTHUB_ENV=prod`
  下需 `AGENTHUB_RLS_ACK=1` 才放行）、`AGENTHUB_MIGRATE_DATABASE_URL`（DDL 连接，缺省回退
  `DATABASE_URL` 并告警）、`AGENTHUB_AUDIT_ENABLED`（true）、`AGENTHUB_AUDIT_RETENTION`（4320h）、
  `AGENTHUB_AUDIT_QUEUE`（8192）、`AGENTHUB_AUDIT_BATCH`（64）。
- **加密与数据库加固**：`AGENTHUB_ENCRYPTION_KEY`（生产须 ≥ 32 字节，由 `config.Validate`
  强制；缺失则回退会话密钥并告警）隔离静态加密、并为备份归档加密。`AGENTHUB_PUSH_SECRET`
  （设置时须 ≥ 16 字节）开启 HMAC 签名的 A2A 回调。连接池经 `AGENTHUB_DB_MAX_OPEN_CONNS`（25）/
  `AGENTHUB_DB_MAX_IDLE_CONNS`（10）/ `AGENTHUB_DB_CONN_MAX_LIFETIME`（30m）可调；运行期凭据
  改用 `scripts/provision-db-roles.sql` 生成的 migrator / `app` / `readonly` 角色，其中运行角色
  **非表属主、无 `BYPASSRLS`**。
- **日志**：`slog` JSON，不打正文、密钥与向量；DSN 经 `store.RedactDSN` 脱敏后再记录。

---

## 九、测试与验收

- **`go vet ./...` 无告警**：`go test -race ./...` 全绿，覆盖 a2a、config、registry、
  adapter、hub、model、store、handlers、httputil。
- **纯逻辑用例零外部依赖**：未注入仓库时 registry / TaskStore / Broker / MockNotifier
  退化为内存语义，无 DB 也能全绿。
- **DB 门控集成用例**：`tests/integration_test.go` 覆盖迁移幂等、资源 CRUD 与 jsonb 往返、
  任务全生命周期与级联删除、事件回放、push 留痕与保留上限、完整 A2A run 落库回读；
  **未设置 `DATABASE_URL` 则 skip，绝不伪造结果**。
- **治理用例**：`registry` 的 store 分支由**包内假 store** 驱动
  （`store_mode_test.go`），因此去重启用键、审批状态机与持久化错误归一都无需数据库即可覆盖；
  `internal/store/registry_governance_test.go` 与
  `tests/registry_governance_integration_test.go` 覆盖真正需要 PostgreSQL 的部分——治理列与
  per-kind 配置的 jsonb 往返、唯一索引拒绝重复、命名空间 CRUD、同步结果留痕。两者均以
  `DATABASE_URL` 门控。
- **覆盖率**：`make test-cover` 跑 `-coverprofile` 并打印 `go tool cover -func`；
  没有 `DATABASE_URL` 时它直接拒绝测量——否则每个数据库用例都会跳过，数字描述的是离线子集，
  看起来却像全量。`backup` 98.2% 是长期存在的固定例外；另有两处读数取决于宿主机而不是产品：
  `internal/netutil` 在保留地址 SSRF 探针能执行时为 **100%**，宿主机有透明出向代理时该探针
  跳过、读数为 97.6%；`cmd/agenthub-server`（只有整个进程才走得到的装配层）在有容器运行时的
  主机上读数为 96.1%，无容器运行时为 95.8%，因为 `builtinSandboxProviders` 的 docker/podman
  探测在那里走不到。`tests/` 只有 e2e 用例，本身没有可统计的语句；`knowledge` / `threads`
  仅为端口与类型定义（实现落在 `internal/store`，由 `internal/handlers` 的用例覆盖），
  不是覆盖缺口。

  v11 评估 §7-N6 指出的五条未覆盖语句（工具清单的两个拒绝分支、编排器里 `MCPCall` 的接线、
  `validateMCP` 的两处凭据校验）现在都有用例。离线跑 `make test-cover-offline`（它自己声明
  这是子集）时，`internal/adapter` / `internal/hub` / `internal/registry` / `internal/handlers`
  均为 **100%**：`/healthz` 的数据库探针用桩 SQL 连接器覆盖了可达与不可达两个回答，无需
  PostgreSQL；熵源故障用例覆盖了 `prepareModelCredential` 的内部错误分支。DB 门控的集成用例
  仍对着真实数据库验证同一个探针。技能手册路由现在复用
  同一条 `resourceConnector` 缝，三条防御分支都有用例，这个数字重新与代码对齐（v13-N1）。
  本节原先那句「其余包均为 100%」描述的树已经不存在，予以撤回。
- **只有故障才走得到的分支**：先新增 11 个 `*_edges_test.go`（75 条用例），覆盖健康机器
  永远走不到的臂——`Put` 中途失败的文件系统步骤、授权查询背后的存储故障、限流器清扫
  过期窗口、操作系统拒绝的 `.env` 键名、管道已被占用的会话、始终不领取任务的远端节点；
  第二轮把 `adapter` 与 `hub` 推到 100%（`adapter_coverage_test.go` 32 条 +
  `hub/coverage2_test.go` 42 条，后者的仓储故障走包内假 store）。三条规则让这件事不至于
  变成「为了覆盖而覆盖」：
  - **构造上不可能的分支直接删掉，而不是绕过去测**：固定 32 字节密钥下的
    `aes.NewCipher` 与 AES 分组下的 `cipher.NewGCM` 不可能失败；`authz.Load` 已在
    开头对 nil store 返回；`NormalizeNetwork` / `NormalizeArgsPolicy` 是满射，它们身后
    的 `default` 是死代码；`json.Marshal` 定长载荷、写进 `bytes.Buffer` 的 multipart、
    `ValidateURL` 已经筛过目标的 `NewRequest`、供应商链走完后的模拟兜底，同样不可能
    失败或不可达。
  - **本机不可能、别处真实存在的分支抽成纯函数**，用例可直接调用：`normalizeExitCode`
    （「被信号杀死记 1，不是 -1」，Windows 主机永远产生不出来）、`dockerRefusalReason`
    （stderr 为空时的兜底文案，`-cover` 构建会把它污染掉）、`namesNoDirectory`
    （`C:` 卷根会被 Unix 的绝对路径判断提前拦掉）。
  - **真实但需要注入故障的分支只开一处窄接缝**，每处都注明「生产代码从不重新赋值」：
    `files.fsOps` 对应 `Put`/`Open`/`Delete`/`Probe` 的十一个 `ErrStore` 分支，
    `sandbox.commandContext` 与 `sessionFrameTimeout` 对应管道接线与两分钟兜底，
    `sandbox.remoteJobGrace`、`config.getwd`、`channels.deliverClient`（出厂客户端
    按设计拒绝回环，否则投递的成功路径永远只能看到失败），用
    `io.ReadFull(rand.Reader, …)` 取代 `rand.Read`，让随机源故障可达——这正是
    `secure` 既有用例已经在用的手法；第二轮又加了 `adapter.randRead`（消息 ID 是关联
    标识，不是密钥）、`adapter.hostOS`（`file://` 的盘符规则只有 Windows 主机走得到）
    与 `hub.nonceRand`（签名 nonce 是新鲜度，不是密钥）。
  没有 `t.Skip`、没有覆盖率排除、没有拿 `Sleep` 当断言：涉及时序的用例缩小包内间隔，
  而不是去等出厂值。
- **隔离与审计用例**：`internal/identity` 覆盖「没有身份」的四种形态；`internal/audit` 覆盖
  重启续链、插入失败只计数不致命、队列满丢帧而不阻塞、`Verify` 定位断点、保留期两种分支；
  `internal/handlers` 逐一驱动审计的每个筛选参数、非法游标/上限/窗口的 400、未接线的 503，
  并断言「读审计不会被提权为 system 身份」。`model_test.go` 用 46 张表的表名钉住迁移
  （含审计链锚点表），`auth-store.spec.js` 直接读 Go 源码里的 `authz.AllPermissions`，
  两端词表无法再悄悄漂移。
- **端到端用例**：`tests/e2e_test.go` 以 httptest 真实 HTTP 走 **12 个用例**——发现与健康检查、
  五类资源各发一次、任务生命周期与取消、`input-required` 后续接、流式（含错误帧）、flow 分支与
  并行、v0.1 别名、推送通知、控制面往返与坏输入、备份关闭时的如实报告。
- **前端**：`bunx vitest run` 31 个文件 **559 项通过**（languages / copy-fallback / enums-copy /
  api / api-endpoints / audit / auth-store / format / errors / error-codes-contract / backup-api / docs-content /
  playground / store / user-form / use-copy / use-dismiss / style 护栏，外加沙盒、调度、
  共享文件、分页、能力下发与启动各面）。`src/lib/**` 的语句/分支/函数覆盖率以
  `bun run test:coverage`（v8）的当前输出为准；发布说明不再写死会被新增代码改写的数字。
- **同一套用例也以生产角色跑**：CI 的第二个 job 依据 `scripts/provision-db-roles.sql` 建出
  `agenthub_migrator` / `agenthub_app`，用 migrator 迁移，再以 `agenthub_app`（只有 DML、
  `NOBYPASSRLS`、无 DDL）跑完整 `go test ./...`。需要建表的用例统一走 `internal/testdb`：
  `TempSchema` 建一个 `it_<随机>` schema 并把 `search_path` 指过去，`RequireDDL` 把「这个角色
  建不了表」变成带原因的跳过（`production role: no DDL, use a migrator DSN`），而不是失败——
  否则生产形态第一次进流水线时会报一个根本不是缺陷的「权限不足」。
- **成品也进 CI**：新增第六个 job，先 `make build`（控制台 + 二进制），再依次跑路由覆盖
  守卫、接口套件与九段 Playwright 旅程，对着真实 Postgres 与真实进程——单测证明的是零件，
  这条证明的是产品。接口套件的通过/跳过拆分**不是契约，因此不引用某个宿主的读数**：每条用例
  都会跑，只有在实例答不了它时才跳过——未开 `AGENTHUB_FILES_STORE`（`files_disabled` 的文件
  用例）、没有容器运行时（sandbox 事件流与沙盒执行用例）、模块关闭
  （`AGENTHUB_ROUTER_ENABLED=false`、sandboxes / computers / speech）、未开的 `AGENTHUB_E2E_*`
  组（真实 agent 卡）、缺少凭据（OAuth、webhook、S3、推送），以及前置用例自己跳过后、依赖它
  状态的用例（级联跳过）。项目自己的 CI 跑的是又一种配置——有容器运行时 +
  `AGENTHUB_FILES_STORE=local` + `AGENTHUB_E2E_SANDBOX_EXEC=1`——所以宿主的通过/跳过数是读数，
  不是套件的形状。界面套件 9 个文件 17 条用例，覆盖全部十屏。
  此前线程那一段把创建响应里的 `ID` 读成 `id`，于是整段以「threadId 缺失」静默跳过——改正后
  8 条用例由跳过转为实跑。守卫放最前，因为它不需要服务：`docs/` 里加了路由却没有用例，
  失败在流水线而不是在评审。Chromium 与沙盒默认镜像预先装好（首个租约会耗在拉镜像上，
  然后以超时报错，看起来像缺陷）；失败时报告、Playwright HTML 报告与服务端日志一并归档。
- **部署形态本身也进测试**：`make e2e-compose` 起的是 README 描述的那套独立栈——`.env.example`
  的临时副本（部署自己的 `.env` 既不读也不写）、`docker compose`，再对着容器跑同两套套件——项目名、
  容器名、卷、镜像 tag 与宿主端口全部隔离，因此能和开发者已在跑的栈并存。它会等 `/healthz`
  报出 `database=up` 且 commit 就是本次 checkout，才启动套件，结束后连同卷一起销毁（除非显式要求
  保留）。Dockerfile、compose 或 env-file 契约一旦写坏，就以自己的信号失败，而不是被宿主机上
  编好的二进制掩盖。由于目录默认为空（`AGENTHUB_SEED_DEMO=false`）且容器从 docker 网关而不是
  环回访问服务端，界面旅程会在没有可跑记录时自建离线 mock 模型，并在身份端点上保留转发头，
  因此被验证的正是「按文档部署出来的那套」。
- **目录分页与批量读**：`internal/handlers/api_paging_test.go` 钉住窗口（`limit` / `offset` 回显、`total` 准确、offset 越界为空页、`abc` / `-1` / `201` / 负 offset 的 400）、去 kind 的计数、批量读（请求顺序、去重、不存在与不可见都进 `missing`、恰好 100 条可用、空数组 / 空白 id / 101 条为 400），以及「被拒的记录不会从这两条路径漏出来」。`e2e/api/cases/02-resources.js` 再以真实 HTTP 把同一套契约钉一次。
- **技能手册**：`internal/handlers/api_skill_manual_test.go` 钉住响应正文（标题、字节数、SHA-256，且不泄露服务端端点）、记录身后无手册与未知 id 的 404、`invalid_kind`、`413` 与 `502`，以及「受限记录对获授者可读、陌生人仍读 404」这一对；`internal/adapter/skill_test.go` 覆盖严格读取器在 `file://` 与 http 两条路径上的成功、已取消的上下文，以及两种传输共用的 256 KiB 上限。`e2e/api/cases/02-resources.js` 声明该路由——404 / 400 / 502 三种拒绝，外加一次逐字校验（按实际正文重算 `bytes` 与 `sha256`，实例上没有已部署的 SKILL.md 时带原因跳过）——路由覆盖守卫因此回到 151/151。
- **MCP 工具面**：`internal/adapter/mcp_readwrite_test.go` 钉住传输头（只有 `auth_scheme` + 已设置的
  `credential_env` 成对时才发 Bearer，另带 JSON `Accept`）、按名调用与参数、白名单外的工具在
  `tools/call` **发出之前**即被拒（HTTP 与 stdio 一致）、未指定工具时沿用旧的参数形状、以及列表
  接口的每种拒绝；`internal/handlers/mcp_tools_test.go` 驱动
  `GET /api/resources/{id}/mcp/tools`（真实公布的工具、404、`invalid_kind`、
  `invalid_transport`、`resource_unreachable`），并断言调用方的 metadata 确实到达连接器。
  `e2e/api/cases/18-mcp.js` 再对着 Streamable HTTP stub 把线上契约钉一次：列表带记录的 Bearer
  且不出现 `tools/call`、`mcpTool` + `mcpArgs` 落到服务端与产物里、白名单外的工具回
  `sandbox_policy_denied` 且服务端从未被调用、凭据未设置的记录回 500 `resource_unreachable`、
  仍在 2 MiB 预算内的 100 KiB SSE `data:` 长行能正常列出工具、超过预算的应答回 500
  `resource_unreachable` 而不是截断 JSON。
- **A2A 与控制面冒烟**：send（五类各一次）、stream（无 `[DONE]`、终态帧结尾）、
  `input-required` → `tasks/resume`、`tasks/get` 历史裁剪、v0.1 别名、flow 分支与并行、
  错误码路径、注册 → 调用 → 删除闭环。
- **API 密钥覆盖**：`internal/handlers/api_apikeys_test.go` 以内存密钥仓库覆盖列表
  （本人 vs 全部）、创建时范围钳制、管理守卫（403 / 404 / 400）、更新与吊销，以及
  bearer 密钥认证；`tests/apikey_integration_test.go` 以 `DATABASE_URL` 门控 PostgreSQL
  路径（迁移、令牌哈希查找、范围往返、吊销 + 审计行）。
- **异常路径护栏**：新增用例开始钉住过去会「静默降级」的失败面。`internal/httputil/httputil_test.go`
  断言**每个**已声明错误码的状态，并用 `go/parser` 解析 `json.go`，因此新码漏登记会直接失败，
  而不是运行时回 500；`internal/handlers/wrap_test.go` 钉住 panic → JSON 错误与 HSTS / 安全头；
  `internal/auth/apikey_test.go` 覆盖令牌生成、生效窗口、范围钳制、principal 优先于会话以及
  secure-cookie 告警；`internal/handlers/api_admin_lists_test.go` 覆盖管理端列表端点与授权资源过滤；
  `internal/router/bus_test.go` + `internal/router/service_test.go` 驱动调度门面
  （inject / run / cancel / hand back / bind / policies / stream + replay）与事件总线
  （主题过滤、慢消费者、关闭、nil 安全）；`internal/netutil/ssrf_test.go` 钉住 SSRF 护栏
  （loopback、可信私网、拒绝跟随重定向）；`internal/handlers/speech_test.go` 把空片段（400）
  与超限片段（413）拆成两条用例。
- **脚本化接口测试**：`scripts/test-api.sh` 现在是 `e2e/` 套件的转发壳，旧引用继续可用，
  用例只有一处。其中治理段落建命名空间、记录走 `draft → pending → approved`（并验证
  `draft → approved` 被拒、草稿不进可发现列表）、去重启用键、fixture 源同步两次
  （首轮导入、次轮刷新）。对着运行中实例，实例答得了的用例全部通过；跳过项就是上文接口套件
  列出的能力与开关分组，因此拆分随宿主变化，这里不给固定总数。
- **示例装载脚本**：`example/load.sh` 对着运行实例灌入全部 43 份示例载荷——首轮
  43 条 created，后两轮各 43 条 updated，经 `GET /api/resources?namespace=…` 回读全部为
  `approved` 且 `healthy`。

---

## 十、示例目录

`example/` 随仓库交付一份可直接灌进运行实例的目录：**43 份完整 `registry.Entry` 载荷**加一个
可重复执行的装载脚本，于是新实例不再只能靠五条 `demo-*` 种子起步。目录里实际有 50 个文件：
43 份载荷、`load.sh`、4 个部署脚本（`deploy-agent.sh` / `deploy-cli.sh` /
`deploy-mcp.sh` / `deploy-skill.sh`）与 2 份 README；`load.sh` 每个平台装载 20 个
`*-<platform>.json` 加 1 个 `*-streamable-http-<platform>.opt.json`，共 21 条。

```bash
cp .env.example .env       # 然后把 AGENTHUB_EXAMPLE_ENABLED 改成 true，
                           # 并填 AGENTHUB_EXAMPLE_MODEL_ID / EMAIL / PASSWORD
./example/load.sh          # 按 uname -s 选平台
./example/load.sh --all  # 两个平台都灌
```

装载是显式开启的：未设置 `AGENTHUB_EXAMPLE_ENABLED=true` 时装载脚本拒绝执行；
示例相关配置统一使用 `AGENTHUB_EXAMPLE_` 前缀，避免与服务端自身配置撞名。

| 类别 | 注册了什么 |
| --- | --- |
| model | OpenAI 兼容网关；`kind_config.model.api_key_env` 只存环境变量名，凭据既不进 JSON 也不入库 |
| agent | Google ADK、LangGraph、CrewAI、Pi、DeepSeek Harness |
| mcp | 官方 filesystem server，外加 GitHub、Google Drive、Google Docs、Gmail、Slack、Stripe、微信、钉钉、飞书 |
| skill | `anthropics/skills` 与 [skills.sh](https://www.skills.sh) |
| cli | `gh`、`hf`（HuggingFace）、`modelscope` |

- **两个命名空间**：`example-ubuntu` 与 `example-windows`，因为去重启用键是
  `(namespace, name, version)`；model 记录共享在 `example` 下。
- **装载幂等**：先 POST（201），命中 `resource_already_exists` 再回退 PUT——
  `PUT /api/resources/{id}` 不是 upsert，id 不存在直接返回 404。
- **凭据纪律**：网关密钥只留在服务端进程环境（`AGENTHUB_EXAMPLE_API_KEY`）；CLI 命令要先写进
  `AGENTHUB_CLI_ALLOWLIST` 才能跑，且该白名单按**整串**忽略大小写匹配。
- **是配置意图、不是可执行对接**：示例载荷描述的是配置。一次调用是否真的发生，取决于宿主机
  能到达什么：模型端点、Agent Card、`file://` 技能目录、带 `x-agenthub-dispatch` 的 schema，
  或 MCP/CLI 所需的沙箱。都没有时，connector 用确定性 mock 应答。

`example/README.md` 另附载荷契约（21 个可用键、`kind` / `transport` / `health` / `status`
四类枚举、以及 per-kind 的 `kind_config` 与其校验），以及每类上游项目在两个平台上的安装与
启动命令。

---

## 十一、Persona、Agent 能力、Channels、Connectors 与 Speech（M2）

在 M1 的资源注册与 A2A 编排之上，agenthub 新增 agentbuddy 消费的协作面：资源 **Persona**、
外部 **Channels**、策略网关 **Connectors** 与 **Speech**（离线 STT/TTS）。全部新端点复用既有
`resources:read` / `tasks:read` / `tasks:write` 权限，不新增角色或用户组。

- **Persona（F10）**：`Entry.Persona`（`DisplayName` / `Title` / `Tagline` / `AvatarURL`）由
  `normalizePersona` 归一化——各文本字段去除首尾空格并截断到 256 字符、`AvatarURL` 仅限
  http(s)（否则置空）、整体为空时归 nil——落 `resources.persona` JSONB（迁移 `013_persona.sql`）。
- **Channels**：绑定到线程的 Slack / Teams / Telegram / SMS 通道。入站走签名校验的公开
  webhook（`POST /api/channels/{id}/webhook`，密钥仅存环境变量名）转发进线程；出站走 SSRF 安全的
  `Deliver`（`POST /api/channels/{id}/deliver`，`netutil.ValidateURL` + `SafeClient`，回显
  Provider 原始响应 ≤512B，不重试）投递到 `config.target_url`。落 `channels` + `channel_messages`
  （迁移 `014_channels.sql`）。
- **Connectors**：`kind=mcp` 资源的策略网关——`GET /api/connectors` 列出、`PUT /api/connectors/{id}/policy`
  设 `off` / `ask_first` / `allowed`；`ask_first` 经 `Hub.ParkConnector` 挂起一个 `input-required`
  任务等待人工批准。`GET/POST /api/connectors/{id}/actions` 触发动作。
- **Speech**：`POST /api/threads/{id}/audio` 上传语音片段，服务端离线转写（STT mock）后作为
  `origin=voice` 消息委派进线程，并把 agent 回复合成 TTS 音频作为 artifact。受
  `AGENTHUB_SPEECH_MODE` / `AGENTHUB_AUDIO_MAX_BYTES` 控制；迁移 `015_thread_origin.sql` 为
  `thread_messages` 增加 `origin` 列。片段超过体积上限时返回 **413 `audio_too_large`**（而非
  `400 audio_unsupported`），控制台因此能区分「录短一点」与「这个格式永远不行」；上限在
  multipart 填缓冲阶段与读取文件阶段都会拦截——`http.MaxBytesReader` 实际是在前一阶段触发的。
- **Agent 能力端点（F10–F16 脚手架）**：在 Persona 之外，agenthub 新增 agent 能力面的首片——
  agent 沙箱、主动调度与 mock RAG。全部为确定性脚手架：深层能力（真实 browser / shell / screen
  控制、真实调度引擎、向量检索）统一标 `TODO(real)`，留待后续里程碑。不新增角色或权限码，端点复用
  既有 `resources:*` 与 `tasks:*`。
  - **Computers（F11）**：绑定到 agent、种类为 `browser` / `shell` / `screen` 的沙箱。
    `GET/POST /api/computers` 与 `GET /api/computers/{id}` 创建、列出沙箱并读取单个。首版只记录
    控制台可挂载的会话（`session_ref` / `status` / `last_action`）；真实沙箱驱动标 `TODO(real)`。
    落 `computers`（迁移 `017_computers.sql`）。
  - **Schedules（F13）**：hub 按 cron 或外部触发主动推进的目标。`GET/POST /api/schedules`、
    `GET/PUT/DELETE /api/schedules/{id}` 管理目标；首版只存意图（`goal` / `trigger` / `cron_expr` /
    `enabled` / `next_run`），mock 调度器在被触发时复用 `Hub` 创建任务——把表达式注册进真实调度器
    标 `TODO(real)`。落 `schedules`（迁移 `018_schedules.sql`）。
  - **Knowledge（F14）**：mock RAG 检索。`GET /api/knowledge?agentId=…` 返回为该 agent 存储的
    `chunk_text` / `source_ref`，现在支持分页：`limit`（0 = 全量，单页最多 200）与 `offset`
    在倒序语料上开窗，响应为 `{ chunks, total, limit, offset }`，`total` 是整个过滤集——
    `offset` 越界为空页，非法窗口返回 400 `bad_request`，而该端点过去返回的裸数组
    `Knowledge[]` 现在是 `chunks` 键。真实向量嵌入与相似度排序标 `TODO(real)`。落 `knowledge`
    （迁移 `019_knowledge.sql`）。
  - **权限与错误**：Computers 挂 `resources:read` / `resources:write`，Schedules 挂
    `tasks:read` / `tasks:write`，Knowledge 挂 `resources:read`。未知 id 返回 `computer_not_found`
    / `schedule_not_found`（404），无目标调度返回 `schedule_invalid`（400），而 store 未接入时端点直接
    返回 `feature_unavailable`（503）而非 404——因此未建这些表的部署可干净降级。
- **文档**：`/docs` 控制台已在 Collaboration 分组用 13 语完整记录全部新端点，含 agent 能力、
  Channels、Connectors 与 Speech（见 `web/src/lib/docs-content.js` 与 `web/src/lib/copy/docs-copy.js`）。

## 十二、Kubernetes Operator（运维控制器）

面向 Kubernetes 原生部署，`agenthub-operator` 对 `AgentHub` CRD
（`agenthub.ai/v1alpha1`）做调和（reconcile），为每个实例拉起完整工作负载：
ConfigMap（`<实例>-config`）、Secret（`<实例>-secrets`）、ServiceAccount、
应用侧最小权限的 Role + RoleBinding、Deployment、Service，以及（开启持久化时）
PersistentVolumeClaim。子资源都带 owner 引用，随 CR 删除而回收，控制器 watch
全部被管类型。

- **托管值 vs. 外部 Secret**：CR 内联字段（数据库 URL、引导管理员密码/邮箱、
  加密密钥、推送密钥、OAuth 客户端密钥）写入托管 Secret `<实例>-secrets`；
  某字段也可改设 `ExistingSecret`——此时 operator 不再托管其值，而是渲染一个
  指向你自备 Secret 的 `SecretKeyRef`，部署因此引用的是你自己掌控的 Secret。
- **Helm 安装**：`helm install agenthub-operator operator/deploy/agenthub-operator
  -n agenthub-operator --create-namespace` 一键铺好 Deployment、operator 自身的
  Role/RoleBinding/ServiceAccount 以及 CRD。
- **调和策略**：`upsert` 创建被管对象并以 merge patch（而非整体 `Update`）更新，
  避免应用侧的并发状态写触发乐观锁冲突。

---

## 十三、安全加固

agenthub 现已自带可直连公网所需的全部防护：安全响应头、按 IP 限流、CSRF 防御、账户锁定、
SSRF 防护的出站调用、签名 A2A 回调、静态加密与最小权限数据库角色。未引入任何新的生产依赖——
全部由标准库 + GORM 实现。设计同构于 `ariacompute/serve` 五大域加固，并按 agenthub 的单二进制、
入库会话架构适配（完整方案见 `requirements-security.md`，实施记录见 `task-security.md`）。

### 传输与边缘

- **安全响应头**（`internal/middleware`）：`X-Content-Type-Options`、`Referrer-Policy`、
  `Cross-Origin-Opener-Policy`、`Cross-Origin-Resource-Policy`，以及灰度期的
  `Content-Security-Policy-Report-Only`。HSTS 仅在 `AGENTHUB_ENV=prod` 或请求已走 TLS
  （`r.TLS` / `X-Forwarded-Proto: https`）时发出。二进制本身不终止 TLS——生产须在前面前置 TLS
  终止反代（Caddy / nginx）。

### 认证与限流

- **账户锁定**（`migrations/011_login_protection.sql`）：连续 **5 次**失败登录锁定账户
  **15 分钟**；登录成功清空计数与锁定。不存在的账户返回同一错误，无法被枚举；锁定期内返回新的
  `account_locked`（429）码。
- **按 IP 限流**：认证端点 **10 次/分钟/IP**；`/api` 与 `/a2a` 共用 **200 次/分钟/IP**
  （超出返回 `429` + `Retry-After`）。静态、`/healthz` 与发现路径不限。
- **CSRF**：变更型请求须携带同源 `Origin`；`GET/HEAD/OPTIONS`、无 `Origin` 的请求，以及非浏览器客户端
  （如脚本）放行——同源的控制台 fetch 不受影响。
- **审计卫生**：日志只记 IP 与 user id，绝不记密码、令牌或 PII。
- 会话是入库的随机令牌（无 JWT / 无 JTI），吊销即时生效、不可重放。

### A2A 回调与上游同步（SSRF）

- **真实推送通知**：`HTTPNotifier` 取代仅留痕的 mock，向调用方提供的 `URL` 发起 POST。目标仅限
  https，且永不会解析到环回 / 私网 / 链路本地 / 多播地址（`internal/netutil.SafeClient`）；当
  `AGENTHUB_PUSH_SECRET` 设置时，载荷以 HMAC-SHA256（时间戳 + nonce + body）签名，供接收方验证
  真实性、新鲜度（±5 分钟）与重放；`(taskId, state)` 做 **1 小时幂等**去重。投递失败只告警，
  绝不回压任务。
- **受防护的同步客户端**：上游注册中心同步客户端复用同一 `SafeClient`，并在 `Fetch` 入口校验 URL。

### 密钥、数据与数据库

- **静态加密**：`AGENTHUB_ENCRYPTION_KEY`（生产须 **≥ 32 字节**，否则拒绝启动）隔离未来的静态
  加密；缺失时回退会话密钥并告警，并支持旧密钥回退的密钥轮换。
- API 密钥以哈希存储（`token_hash`）；OAuth 客户端密钥是环境变量引用，绝不入库。注入审计确认全部
  SQL 均参数化。
- **数据库**：运行期改用最小权限角色，且该角色**不得是表属主、不得有 `BYPASSRLS`**——任一条件成立都会
  静默跳过十五节的行级策略。`scripts/provision-db-roles.sql` 生成 `agenthub_migrator`（schema 属主，
  执行 DDL）、`agenthub_app`（只有 DML）与 `agenthub_readonly`。连接池经 `AGENTHUB_DB_MAX_OPEN_CONNS`
  （25）/ `AGENTHUB_DB_MAX_IDLE_CONNS`（10）/ `AGENTHUB_DB_CONN_MAX_LIFETIME`（30m）可调；
  数据库连接是否启用 TLS 由 DSN 自行决定（`sslmode=…`）。
- **备份加密**：设置 `AGENTHUB_ENCRYPTION_KEY` 时，检查点归档以 AES-256-GCM 静态加密为
  `<file>.tar.gz.enc` 并附 `<file>.enc.sha256` 清单；定期用 `scripts/backup-restore-drill.sh`
  演练可恢复性。

---

## 十四、执行沙盒

大脑与双手分离。`internal/sandbox` 是按 `(归属人, 资源, 作用域)` 租用执行环境的控制面，平台
不再以宿主进程身份替 Agent 执行任何东西。

### 内核

- **目录而非分支**：`sandbox.Registry` 把名字映射到 `Provider` 与 `Descriptor`（隔离层、强度、
  依赖二进制、来源）。可用性探测结果缓存 30 秒并单飞，绝不进请求热路径。
- **单写者**：`Manager` 负责解析键、复用或创建、执行、落审计、到期回收。`Service` 是门面，持有
  唯一的常驻 goroutine（单飞清扫 + 合并一次 kick），与 `internal/router` 同构。
- **四层加平台层**：容器（`docker`、`podman`）、用户态内核（`runsc`）、microVM（`kata`）、
  进程沙盒（`bwrap`，以及声明式的 `nsjail` / `isolate` / `systemd-run` / `local`），平台层
  （`e2b`、`microsandbox`、`daytona`、`cubesandbox`、`openhands`）以配置模板接入。`mock`
  确定性离线；`off` 拒绝一切。
- **三条扩展路径**：编译期实现接口、声明式 argv 模板、节点协议。新增一类后端不改注册表以上的
  任何 Go 代码。
- **能力先声明、再执行**：每个 `Descriptor` 只报自己真能兑现的东西。`local` 只声明 `platform`
  （裸子进程没有自己的网络命名空间）；`bwrap` 去掉了 `bridge`——它的 `--share-net` 是宿主命名
  空间而不是 NAT 接口；`docker` 声明 `none|bridge|platform` 且 `createArgs` 逐项对齐，`platform`
  交给守护进程默认网络而不再发字面 `bridge`；远端节点、平台垫片与未声明网络的模板只声明
  **`delegated`**，因为本进程不施加约束、约束发生在节点。`Descriptor` 另增 `EnvKeys`（垫片需要的
  环境变量名）、`Limits`（真正能施加的配额项：容器报 `cpu` / `memory` / `pids`，`bwrap` 与 `local`
  报空，远端节点与平台垫片报 `delegated`）与 `SourcePlatform`，编译进二进制的垫片不再假装自己是
  「带一个二进制」的声明式模板。`Limits` **只作如实展示**：默认 profile 恒带 cpu 与内存，若像网络
  模式那样按它做门禁，bubblewrap 会直接不可用。
- **准入失败即拒绝**：`Manager.Acquire` 先 `Describe()`，profile 的网络模式不在声明内就返回
  `sandbox_capability_unavailable`，后端一次都不会被调用。向 bubblewrap 要 `bridge` 过去会拿到
  宿主的网络命名空间，现在它得到的是一个答复。

### 保证

- **默认 Docker，拒绝是设计的一部分**：`AGENTHUB_SANDBOX_PROVIDER=docker`。套接字不可达返回
  `sandbox_unsupported`，目录端点与 `/healthz` 如实显示原因，**不回落宿主执行**。
- **租约活过任务**：任务取消不销毁环境；环境消失也不使任务失败，下一次调用透明重建。
- **按 ticket 复用**：作用域解析 `metadata.ticket` → `metadata.contextId` → `default`，同一
  ticket 的多步共享一个环境；`Hub.SendAs` 让归属人贯穿，租约不再落进「匿名不复用」分支。
- **并发联动**：启动时校验 `SANDBOX_MAX_TOTAL ≥ ROUTER_MAX_TICKETS`；取不到租约返回可重试的
  `sandbox_limit_reached`，交给调度器退避。
- **凭据不进上下文**：远端 Agent 调用由服务端从 `credential_env` 注入，任务元数据与产物只留
  变量名。

### 文件系统闸门

- **能碰宿主机哪里，是运营者的策略，不是资源的策略**：资源只报一个目录，实例决定这个目录是否可达。`sandbox.HostPolicy` 配 `ValidateHostPolicy` 拒绝这些 `work_dir`——不是绝对路径、含 `..` 元素、含控制字符 / NUL、含逗号（`--mount` 把它当选项分隔符）、是卷根、落在系统目录（`/etc`、`/proc`、`/sys` 等）之下。`AGENTHUB_SANDBOX_WORKDIR_ROOTS`（绝对路径、逗号分隔）把它变成白名单：按整段匹配，`/srv/work` 不是 `/srv/workshop` 的父目录；前缀本身不合法时**跳过而不是放宽**。
- **可写根要运营者点头**：`AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT` 默认 **false**——能自己放宽文件系统视野的资源，正是不该由资源自己决定的那一类。没有这个开关时 `readonly_root: false` 在保存那一刻就回 `sandbox_policy_denied`，租约期再拒一次。这是**有意的收紧**：依赖它的存量记录需要显式开启。
- **两个后端说的是同一件事**：docker 改用 `--mount type=bind,src=…,dst=/work[,readonly]` 而不是 `-v`——源目录不存在现在直接失败，不再被静默建在宿主上（过去一个手误会变成一份空的、宿主所有的共享目录）；同时把 `HOME` / `TMPDIR` 指到临时目录，于是往 `$HOME` 写的 CLI 会因为它自己的原因失败，而不是报一个来自只读镜像的权限错误。`bwrap` 改为读 `Profile.Readonly()`：此前根与工作目录**两侧都写死**（根恒 `--ro-bind /` 只读、工作目录恒 `--bind` 可写），只读 profile 拿到可写的工作目录、可写 profile 拿到只读的根；现在同一份开关决定两侧，同一份策略在两个后端产出同一个沙盒。

### 资源配额

- **三个数字、一条上限**：`sandbox.Limits{CPU, MemoryMB, PidsLimit}`，`Clamp` 只下调 profile，`Exceeds` 用于注册期。资源继承的是 `AGENTHUB_SANDBOX_CPU`（1）/ `_MEMORY_MB`（1024）/ `_PIDS_LIMIT`（128）；它永远越不过的是 `AGENTHUB_SANDBOX_MAX_CPU`（4）/ `_MAX_MEMORY_MB`（4096）/ `_MAX_PIDS_LIMIT`（512）。两组都只在沙盒开启时校验，从不启用沙盒的实例因此与过去一样合法。
- **超限在写入处就被拒**：注册走 `Registry.WithSandboxPolicy`，由 manager 用的同一批 `AGENTHUB_SANDBOX_*` 装配，被拒的 profile 一次都到不了租约。过闸的是注册接口这一条路径（`Register` → `Upsert`）；上游同步也落在 `Upsert` 上，但上游记录不解析 `sandbox`，注入不了执行策略；示例种子直写库且不带 `sandbox` 块。`registry` 仍然不 import 控制面。
- **存量记录超限是夹取而不是失败**：`Manager.Acquire` 夹到上限、写日志（只记租约与资源标识和前后数字，绝不记命令），并在租约事件里带 `limitsClamped`——「资源要了 64 核、拿到 4 核」因此是可见的。已在跑但高于（被下调后的）上限的租约会被回收重建，不会继续享受旧预算。
- **swap 换不回内存额度**：docker 让 `--memory-swap` 与 `--memory` 同值——这是「给单个容器禁掉 swap」的官方做法；只给 `--memory` 时 swap 不受限，额度就成了建议。

### 收口的执行面

- CLI 不再用提示词首词推导命令：命令必须等于登记命令，参数按 `args_policy` 校验，提示词最多
  成为标准输入；回执是真实的（`exitCode`、`durationMs`、`truncated`、`provider`）。
- MCP stdio 在租约内启动，工具白名单在进程真正运行的地方生效。
- 计算机指向真实租约（`provider` / `lease_id` / `node_id` / `expires_at`），可在控制台试跑一次。
- 远端 Agent 出网经服务端代理，并受白名单约束。

### 持久化、API 与控制台

- `021_sandboxes.sql` 新增 `sandbox_leases` / `sandbox_execs` / `sandbox_nodes` /
  `sandbox_jobs` / `sandbox_events` 与 `computers` 新列；审计表只存摘要，不存输出。
- `/api/sandboxes`、`/{id}`、`/stats`、`/events`（SSE 支持 `since`）、`/api/sandbox-providers`
  （按层分组并给出原因）、`/api/sandbox-nodes`（注册、心跳、长轮询、回报）。
- 未接线的实例返回 `503 feature_unavailable`；已接线但后端跑不起来的返回
  `sandbox_unsupported`。两者刻意区分：一个是「去配置」，一个是「去安装」。

### 测试

- `internal/sandbox/sandbox_test.go`：复用、作用域隔离、匿名不复用、每人上限、审计行、终止、
  续租上限、清扫、目录原因、重复注册、统计、事件回放，以及任务队列（单次领取、能力匹配、
  未知回报）。
- `tests/sandbox_e2e_test.go`：真实 HTTP 打控制台端点、空命令被拒、未知租约 404、他人租约不可见、
  未接线 503、节点注册 → 领取 → 回报（第二台节点被拒），以及 SSE 回放。
- `internal/sandbox/policy_test.go` 与 `manager_test.go`：宿主路径闸门（相对路径、`..`、系统目录、
  卷根、逗号、白名单命中与未命中、非法前缀被跳过）、可写根开关的两侧、`Limits.Clamp` /
  `Exceeds`、夹取留在租约事件上，以及高于下调后上限的在跑租约被回收重建。
- `e2e/api/cases/11-sandboxes.js`：默认 profile 不得放弃只读根；系统目录或相对 `work_dir` 带机器码
  被拒；未开启实例开关时可写根被拒——开启了的实例按该原因 SKIP，而不是判失败。
- agenthub 前端：`docs-content.spec.js` 钉住 13 语的沙盒文档分组，单色守卫继续覆盖新增文案。

---

## 十五、数据隔离与审计（M3）

评估留下的两个缺口：隔离只活在应用层，少写一个过滤条件，任务连同它的 artifact 与事件就成了所有人的；
而「谁在什么时候调用了什么」只存在于日志文本里——不可校验，且任何能执行 `DELETE` 的人都能裁掉一段。

### 行级安全

- **归属列**：`tasks` 及其子表（`task_artifacts`、`task_spans`、`task_pending`、`task_push`），
  以及 `events`、`knowledge`、`schedules`、`channels`、`computers`，与本轮补齐的 `threads`、
  `thread_messages`、`channel_messages`、`shared_files`，都带 `owner_id TEXT NOT NULL DEFAULT ''`；
  `''` 表示进程自己写入的行。存量任务行**不做回填**——没有人去猜历史数据的归属；但归属**可推导**的
  地方就照抄而不是编：线程消息继承线程、投递继承通道，`029` / `030` 都在打开 `FORCE` 的同一个事务里
  完成这件事。
- **策略**（`026_rls_policies.sql`、`028_rls_policies_owned_surfaces.sql`、`029`、`030`、`031`
  ——共**十五张表**）：上述各表与 `audit_log` 一律 `ENABLE` + `FORCE ROW LEVEL
  SECURITY`（`FORCE` 让表属主同样受约束），`agenthub_row_visible(owner_id)` 读三个事务内设置——
  `app.owner_id`（登录用户）、`app.bypass`（管理员）、`app.system`（进程内路径：任务状态机、事件扇出、
  seed、迁移、备份、审计写入）。设置未注入时读作 NULL，于是忘记注入身份的请求**什么也看不到**：
  失败方向是关，不是开。
- **短事务**：`internal/store.scoped` 每次仓储调用开一个事务并用 `set_config(..., true)` 注入身份。
  请求不持连接——否则 SSE 路径会把 25 个连接吃光。
- **角色分离**：`scripts/provision-db-roles.sql` 生成 `agenthub_migrator`（schema 属主，执行 DDL）、
  `agenthub_app`（只有 DML、非表属主、无 `BYPASSRLS`）与 `agenthub_readonly`，并在任何受保护表缺
  `FORCE` 策略时直接中断。DDL 走 `AGENTHUB_MIGRATE_DATABASE_URL`。
- **`AGENTHUB_RLS=off`** 在 DSN 追加 `options=-c app.system=on`，让全部策略通过。它只用于本地开发与
  测试：`AGENTHUB_ENV=prod` 下需 `AGENTHUB_RLS_ACK=1` 才放行，且无论哪种情况启动日志都会写明边界已放松。

### 资源可见性改为显式（破坏性变更）

- `resources.visibility` 取值 `restricted` / `public`，默认 **`restricted`**。可读判据是
  `public || 有 grant`；`authz` 不再把「没有 grant」当作「可以」。既未公开也未授权的资源既不可见
  也**不可调用**——匿名 A2A 对端同样如此。
- 因此升级会隐藏所有过去「隐式公开」的资源，且没有回填：由运维标 `public` 或补 grant
  （`requirements-isolation.md` §3.1）。演示数据以 `public` 写入。

### 审计

- **每次调用一行**：每个 `/api` 与 `/a2a` 请求追加 `event_id`、`ts`、`source`、`action`、`read_only`、
  `actor_*`、`ip`、`method`、脱敏后的 `path`、`resource_*`、`status`、`error_code`、`latency_ms`、
  `user_agent` 与 `request_id`。query 的**值**一律置 `REDACTED`；绝不存请求体与响应体，
  `token` / `key` / `secret` / `password` / `authorization` / `cookie` 这些敏感键从不入库。
- **两道关锁成只追加**：触发器对 `UPDATE` / `DELETE` / `TRUNCATE` 一律拒绝（**包括表属主**；
  仅保留期清理在 `app.retention` 事务里例外），运行角色对该表只被授予 `INSERT` / `SELECT`。
- **哈希链**：`hash = sha256(prev_hash ‖ canonical(event))`，canonical 是固定字段序且不含 hash 本身。
  启动时读末行续链，因此重启不会另起一条链。单写者串行维护：有界队列 + 批量插入（默认 8192 / 64 条 /
  500 ms），队列满则丢帧并计数，**绝不阻塞业务请求**。
- **端点**：`GET /api/audit`（过滤 `from`、`to`、`actor`、`action`、`resource`、`source`、`outcome`、
  `q`、`before`、`limit`）、`GET /api/audit/{id}`、`GET /api/audit/verify?from=&to=`
  → `{ ok, checked, brokenAt }`，`brokenAt` 是第一处断链的行。三者都需要新权限 `audit:read`，
  由 `027_audit_permission.sql` 授予 admin 角色。
- **控制台**：第十屏——时间窗与筛选、水位指标、明细表，以及并排展示 `prev_hash` 与 `hash` 的取证抽屉。

### A2A 授权与参数兼容

- `message/send|stream` 必须先解析出具体 `resourceId`（来自 `metadata.resourceId`，或从选择反推），
  解析不到就以 `resource_not_found` 拒绝。
- `tasks/get|cancel|resume` 与 `tasks/pushNotification/set|get` 要求调用者是任务归属人或管理员；
  他人任务一律返回 `task_not_found` 而非 403，避免 ID 枚举；匿名调用这些方法返回 `-32009 unauthenticated`。
- `pushNotification/set` 用 `taskId`、`get` 用 `id` 的历史不一致：两个字段都接受，同时出现时以规范字段为准，
  且全部任务维度方法共用一个解析函数——客户端一套实现即可覆盖全部。

---

## 十六、共享文件与连接器审批（M4）

两个此前只停留在设想上的能力：一份人真的能交给 agent 的文件，一个 `ask_first` 之后人真的能回答的决定。

### 共享文件

字节存在数据库之外，库里只放元数据。

- **开关**：`AGENTHUB_FILES_STORE=off|local|s3`，默认 **off**。关着时所有 `/api/files*` 一律回
  `503 files_disabled`，界面直接说明，而不是显示空列表。
- **端点**：`GET /api/files`（`{ files, maxBytes, backend }`）、`POST /api/files`（multipart，取第一个
  文件分片）、`GET /api/files/{id}`、`GET /api/files/{id}/content`（经 `http.ServeContent` 的附件下载，
  因此 `Range` 可用、大文件可续传）、`DELETE /api/files/{id}`。权限沿用 `tasks:read` /
  `tasks:write`，不新增权限码。
- **上限与完整性**：`AGENTHUB_FILES_MAX_BYTES`（32 MiB）在字节**流入临时文件的过程中**判定，超限的
  上传根本到不了存储（`413 file_too_large`）。每行都带 sha256 与嗅探出的 MIME；只有嗅探给不出结论时
  才采信客户端声明的类型。文件名只保留基名，空名回落 `upload.bin`。
- **本地后端**：先写临时文件，再以 `rename` 原子就位（最终键下永不出现半个文件），权限 `0600`，
  目录按摘要前两位十六进制分片。键不符合 `<2 位十六进制>/<64 位十六进制>`（含任何 `..`）时，
  在碰到文件系统之前就被拒绝。
- **S3 兼容后端**（RustFS、MinIO、AWS）：SigV4 用标准库手写，模块**零新依赖**。必须 path-style
  （RustFS/MinIO），单次 `PUT` 带 `x-amz-content-sha256`（不做分片、不做 chunked 签名——单文件本来就
  有上限），密钥只从 `_ACCESS_KEY_ENV` / `_SECRET_KEY_ENV` **点名的**环境变量读取。日志只记后端、
  对象键前缀与字节数，绝不记签名、密钥或带 userinfo 的 endpoint。
- **归属**：`shared_files.owner_id` + `FORCE` 行级安全，第二个账号即使拿到 id 也无法列出、读取或删除
  别人的文件；不是你的行回 `404 file_not_found`，而不是 `403`。
- **测试**：`internal/files`（上限、哈希、文件名处理、后端故障、键穿越、取消）语句覆盖 **100%**
  ——存储故障经 `fsOps` 接缝注入，`sync` / `close` / `chmod` / `rename` / `stat` / `seek` 任一步失败
  与临时文件建不出来都被钉住；`s3_test.go` 用 `httptest` 桩验证签名头、路径转义、不跟随重定向、
  传输失败、体积不符、虚拟主机式 URL 与「体积未知时的上限兜底」；
  `internal/handlers/files_test.go` 覆盖 HTTP 面——上传 → 列表 → 元数据 → 带 `Range` 下载 → 删除，
  外加 413 / 415 / 404 / 502 / 503。

### 连接器审批

`ask_first` 此前只挂起一个任务；现在它把「人做决定所需的一切」一并留下，队列由这些任务派生，
因此**没有审批表**。

- **挂起什么**：`Hub.ParkConnector` 把 `metadata.connectorApproval =
  { action, args, requestedBy, resourceId }` 写进 `input-required` 任务。控制台因此能显示连接器、
  动作名与参数，而不是一串任务 id。
- **队列**：`GET /api/connectors/approvals`（`tasks:read`）直接读这些挂起任务。`hub.TaskStateLister`
  是**可选端口**——GORM 仓储按 `state` 过滤（索引 + 行级隔离），内存实现过滤切片；既有
  `TaskRepository` 接口一字未改，因此没有测试替身被打破。
- **决策**：`POST /api/connectors/approvals/{id}/approve` 带着挂起的参数恢复任务，连接器**恰好执行
  一次**；`POST .../reject` 取消任务，什么都不执行。不是待审批、已决策、或不属于调用者的任务回
  `404 connector_approval_not_found`；重复决策回 `409 connector_approval_closed`。
- **测试**：`handlers/connectors_approval_test.go` 覆盖派生队列、批准只跑一次、重复批准冲突、
  拒绝后再批准冲突、未知与无关任务，以及 Hub 未接线时的 `503`；`hub/orchestrator_park_test.go`
  钉住挂起元数据。

---

## 十七、删除语义（M5）

删除此前不管行在不在都回 `204`；现在它和读一样回答，而这正是隔离章一直在写的那条规则：

- **读不到的一律 404。** `DELETE /api/schedules/{id}` 与 `DELETE /api/channels/{id}` 对
  「已经没了」和「是别人的」回同一个 `schedule_not_found` / `channel_not_found`——两种情况一个答案，
  于是删除也不能拿来问「这行存不存在」。`computers`、`files` 与全部管理面本来就是这么做的，
  这两个是掉队的那一对。
- **判定落在语句上，不靠先读一次。** `channels.Store.Delete` / `schedules.Store.Delete` 改回
  `(bool, error)`，由 `RowsAffected` 给出，状态码描述的是真正执行的那条 `DELETE`。先读再删会把
  答案押在一次随时会变的快照上，而且多一次往返。
- **幂等重试挪到客户端。** 工作台把删除时的 `*_not_found` 当作「已经没了」：重拉列表，而不是报
  一个并没发生的拒绝——掉包重试与跨设备删除因此仍读作成功。
- **零新增。** 两个机器码与 13 语译文此前就在；控制台文档在这两行补了 `204 | 404 …`，
  HTTP 章引言也用 13 语写明了这条规则。
---

## 十八、出站 A2A：把对端的任务跟到底（M6）

委派给远端 agent 此前止于第一个回答：对端 `input-required` 会让本地任务挂起，但续答是把 prompt
再发一遍，对端那张任务就此永远挂着——而在沙箱化对端上，挂起的任务会一直占着容器与池位。客户端
现在会把自己创建的那张任务跟到底。

- **挂起就挂在对端。** 对端 `input-required` 时本地任务同样挂起，提问用对端的问题原文（合成的
  `approval_required:<id>` 只作兜底），地址 `{resourceId, endpoint, taskId, contextId}` 记在
  `task_pending.peer`（迁移 `034`）。
- **续答回答的是那张任务。** `tasks/resume` 发生在本地状态推进**之前**：对端拒绝这个答复
  （`-32602`，例如它要的是决定、给的是自由文本）时任务保持 `input-required`、历史不动，人可以换
  个答案再答；对端已经没有这张任务（`task_not_found` / `task_not_resumable` / `method_not_found` /
  `resource_not_found`）时先 best-effort 取消，再走旧的「当新 prompt 重跑」路径；其它失败记录答复
  并置 failed，而不是把同一个答复再问一遍。对端要的是审批时，第二次尝试带
  `metadata.decision`（`allow` / `deny`，由答复文本判定）。
- **取消也到对端。** 本地置 `canceled` 之前先 `tasks/cancel`（10s 预算）：「本实例不跑了」两种情况
  都成立，但远端那张没人续答的任务只会继续占着池位。
- **会话会被续上。** 线程消息把线程 id 写进 `contextId`，hub 按 `(owner, resource, scope)` 记住对端
  分配的 `contextId`（`a2a_peer_contexts`，迁移 `035`，强制 RLS，90 天惰性清理）。同一线程的下一轮
  继续同一个远端会话，不再付容器拉起与 initialize 握手；匿名的 `default` 桶永不缓存——那等于把
  一个人的会话历史交给下一个调用者。对端回 `-32005`（上下文仍被别的任务占用）时以新上下文重试
  一次，返回的新 id 顺手修复映射。
- **拒绝有名字。** 对端错误按 JSON-RPC 数字码与 HTTP 状态映射，不再一律 `resource_unreachable`：
  `a2a_remote_error`（502）与 `a2a_insufficient_scope`（403）说明对端回了话，而回了话的资源不该
  被标成宕机。
- **超时就是超时。** 轮询或流式把预算耗尽时报 `adapter_timeout`；单轮默认预算改为 300s
  （`AGENTHUB_AGENT_TIMEOUT`），单条记录可用 `kind_config.agent.timeout_ms` 覆盖（上限 30 分钟）。

控制台 13 语补齐两个新码，控制台内文档补了 403/502 两行与适配器码表。

---

## 十九、MCP 工具调用（M7）

MCP 记录此前是「按提示词调用」：连接器先 `tools/list`，挑出白名单允许的第一个工具，然后指望
提示词正好对得上这个选择。已经知道要用哪个工具的调用方——先取到 schema 的运行时，或者从真实
`inputSchema` 里选工具的模型——没有任何办法说出来。现在读、写两侧都可以按名寻址。

- **调用方可以点名工具。** `message/send`（以及 `message/stream`）接受 `metadata.mcpTool`
  （工具名）与 `metadata.mcpArgs`（参数对象），stdio 与 Streamable HTTP 两条路径都会用这组参数
  调用**那个**工具。`mcpTool` 为空或不是字符串时被忽略：回落到原来的提示词式选择，而且这份
  metadata 永远不能把任务从 hub 已解析、已授权的资源上带走。
- **白名单仍是边界。** 点名的工具要在 `kind_config.mcp.tool_allowlist` 里核对**之后**才会发出
  `tools/call`；不在名单里或名字为空一律回 `sandbox_policy_denied`，MCP 服务端根本看不到这一帧。
  stdio 与 HTTP 共用 `toolAllowed`，两边无法各自长出一套更松的规则。
- **schema 来自服务端。** `GET /api/resources/{id}/mcp/tools`（`resources:read`，与其余读接口一样
  做可见性判定）返回 `{ id, tools: [{ name, description, inputSchema }] }`——就是服务端自己的
  `tools/list`，因此运行时注册的是真实 schema，而不是替一个通用工具猜参数。
- **凭据属于记录。** 只有 `kind_config.mcp.auth_scheme` 为 `bearer` 且 `credential_env` 指向的变量
  确实有值时，列表与调用才带 Bearer；值只在调用时从进程环境读取，不入库、不写日志、不进产物。
  不完整的一对（有 scheme 没变量名、有变量名没值）干脆不发 `Authorization` 头。
- **不支持形态如实拒绝。** 列表接口对非 MCP 记录回 `invalid_kind`，对 `stdio` 与 legacy SSE 回
  `invalid_transport`（枚举它们需要一次独立租约），`tools/list` 答不出来时回
  `resource_unreachable`——绝不返回空列表，因为「列不出来」与「没有工具」是两件事。
- **产物写明真正调用的工具。** `mcp.call` 的元数据带 `tool`，数据部分是
  `{ tool, arguments, result }`（同一数据部分也重复公布的工具清单），因此任务追踪记下的是
  这次调用，而不是提示词。

列表接口让文档路由表达到第 150 个端点（技能手册加入后为 151 个）；控制台自带文档与 `docs/api.md` 一并描述，端到端用例落在
`e2e/api/cases/18-mcp.js`。

## 20. v11 跟进：审计归属、MCP 两种媒体类型、文档欠账

v11 评估指出了一处真实的审计归属缺口、一个没人写进文档的调用方字段，以及一处与 MCP 规范
相悖的传输取舍；本轮三类问题一并闭合，v10 留下的三项文档欠账也一并还清。

- **审计行不再采信调用方声明的任务号。** `message/send` 与 `message/stream` 原先在 hub 运行
  **之前**就把 `message.taskId` 落到审计行上，于是「点别人的任务号、又在建出任务之前失败」的
  调用会挂到那张任务的审计视图里——而这个号正是运控库关联 Agent 会话事件的键。现在这一行只写
  hub 解析出的任务号；`Send` / `Stream` 在失败路径同样回传任务，因此被拒的调用仍归在自己创建的
  任务下。任务维度方法（`tasks/get`、`cancel`、`resume`、推通知）保留提前打戳：它们的参数本身
  就是任务号，且这些路径要求会话身份。
- **MCP 客户端两种媒体类型都能读。** `Accept` 为 `application/json, text/event-stream`——正是
  Streamable HTTP 规范对客户端的要求——读取端两种应答都接受：纯 JSON-RPC 报文，或同一个报文以
  SSE `data:` 帧发出。取到第一个响应帧就结束读取（流里先到的通知帧与心跳跳过），不等 EOF，
  因为合规服务端在应答之后可以继续
  持有该流发通知。整条流里没有任何帧时仍按 `resource_unreachable` 处理，绝不退化成空工具列表。
  `tools/list` 与 `tools/call` 共用同一套解析。

## 21. v13 跟进：闭合本轮未修项

v13 评估留下 12 项未闭合。本轮闭合其中 6 项：v12 遗留的三项，以及技能手册端点新引入的三项 P3。

- **MCP 两种应答媒体类型共用同一份体积上限（v12-N1）。** `mcpReadFrame` 的 JSON 分支此前按
  `2<<20` 截断，SSE 解码器却把整条流限在 `1<<20`。现在两者都用 `mcpFrameLimit`，服务端改回
  `text/event-stream` 应答不能再多交一倍正文。默认预算用例已按新上限放大，另有用例钉死两个常量相等。
- **控制台把审计归属规则写进全部语言（v12-N2）。** 审计分组的说明现在写明：审计行只记录 hub
  解析出的任务号，调用方声明的 `message.taskId` 不予采信。该说明以 `groupAuditNote` 落到 13 语，
  Vue 文档屏与由它生成的 `docs/docs.md` / `docs/docs_cn.md` 表述一致。
- **`message.taskId` 被写明为完全惰性字段（v12-N3）。** 在 `message/send` 与 `message/stream`
  上这个字段完全不起作用：既不参与选路，也不写进审计行，落库的只有 hub 解析出的任务号。任务维度
  方法仍在自身参数里点名任务并从那里取号，那是另一条路径。
- **技能手册端点的防御分支已补覆盖（v13-N1）。** 路由改为与工具清单共用 `resourceConnector`
  缝，新增用例覆盖「连接器构造不出」「连接器不是 `SkillManualReader`」「读取故障不在既定码内」
  三条分支。离线 `internal/handlers` 覆盖率现为 100%：`handleHealthz` 的数据库分支已有
  可达 / 不可达两个桩连接器用例，模型凭据封装的失败分支也有熵源故障用例；§9 的覆盖率段落
  继续与代码对齐。
- **SKILL.md 的信任边界已写进文档（v13-N2）。** `docs/api.md`、`requirements.md`、
  `requirements-security.md` 与两份 README 现在都明确写出：凡能写资源的人都能让服务读宿主上任意 SKILL.md。`file://` 端点没有受控根目录，唯一约束是文件名，因此可读范围由握有 `resources:write`
  的主体决定（operator 角色即有此权限）。这不是任意文件读取，但部署者必须自行判断这条信任边界，
  并收紧服务账号的文件系统权限；要收口只能引入显式的技能根目录配置，而不是隐含约定。
- **技能手册端点的 200 路径在 e2e 里真跑（v13-N3）。** 原先实例没部署技能时该用例只能 SKIP，
  而静态路由守卫仍记满 151/151。现在用例自己往 `e2e/.skills/` 写一份 SKILL.md、注册对应的
  `file://` 记录，并在结束时清理；compose 场景把该目录挂载到容器内的
  `AGENTHUB_E2E_SKILL_ROOT`。用例逐字校验正文、字节数与摘要，种子实例和空实例上都会真跑。
- **`metadata.mcpTool` / `mcpArgs` 写进了集成方会看的地方。** `docs/api.md` 描述这两个字段、
  `tool_allowlist` 边界，以及「已发布的 MCP 记录会把整张白名单（含写工具）开放给匿名 A2A 对端」
  这一事实；控制台文档屏给出 13 语同款说明与一个键名为线上字段的「MCP call」形状，因此由它渲染的
  `docs/docs.md` / `docs/docs_cn.md` 与 API 参考一致；`requirements.md` §4.1 写明该约束。
- **`AGENTMEM_MCP_TOKEN` 移出 `.env.example`。** 该文件如今是 compose 与 CI 的环境基线，因此只留
  变量名与说明，不再携带凭据形状的值；原始 token 属于部署自己的 `.env` 或密钥库。
- **v10 的三项文档欠账已还。**「全部迁移都用 `IF NOT EXISTS`」改成「全部迁移幂等」——那五个文件
  实际用的是 `ON CONFLICT DO NOTHING`、`DROP … IF EXISTS`、可重复执行的 `ALTER` 或带条件的
  `UPDATE`；迁移指针从 `035_a2a_peer_contexts.sql` 更新到 `037_audit_log_task_id.sql`；§3.3 补上
  `shared_files` 与 `audit_chain_anchor` 两张此前在规格里一次都没出现过的表，并指明 8 张
  `router_*` 表列在 §10.2。
- **e2e 覆盖 SSE 应答。** `e2e/lib/mcp-stub.js` 可以按 SSE 应答，`18-mcp.js` 据此注册两次：一次
  只列工具，一次经 `message/send` 点名工具，两次都对着 stub 真正收到的帧做断言。

## 22. v14 跟进：闭合本轮三项新发现

v14 评估 §7 的三项新发现在此闭合。

- **MCP 两种应答媒体类型的失败语义已一致（v14-N1）。** `mcpReadFrame` 的 JSON 分支改走
  `readBounded`，读取 `mcpFrameLimit+1` 字节并在超限时返回 `errStreamTooLarge`，不再静默截断
  成 HTTP 200 + `"tools": null`。SSE 分支返回同一错误，两臂现在经 `ListTools` 都映射为
  `500 resource_unreachable`。SSE 解码器以固定 4 KiB 读缓冲持有同一份 2 MiB 预算，单条长
  `data:` 行只要仍在总预算内就被接受；传输层上限比预算多一个字节，只作兜底而不是判定者。
  Handler 用例钉死 JSON 超限 500、SSE 超限 500 以及单行 100 KiB 返回 200；adapter 集成用例
  经真实 SafeClient 走同一批路径。
- **流式预算与各自非流式路径一致（v14-N2）。** MCP 帧预算与通用 SSE 流预算拆成两个常量：
  `mcpFrameLimit`（2 MiB）只给 MCP SSE 分支，`streamDefaultLimit = DefaultModelMaxBytes`（1 MiB）
  服务于模型与 Agent 连接器；抬高 MCP 预算不再顺带把它们的流式上限翻倍。测试钉死两个预算，并把
  模型流用例改回 1 MiB。
- **`netutil` 的 maxBytes 真正约束响应体（v14-N3）。** `SafeClient` 与
  `SafeClientWithAllowlist` 用 `bodyLimitTransport` 包裹 Transport，以
  `http.MaxBytesReader(nil, resp.Body, maxBytes)` 限制响应体，并把容易误导的请求体文案换成
  面向响应体的 `ResponseTooLargeError`。`ReadLimited` 读取到超过语义预算的一个字节并明确拒绝，
  客户端的 `maxBytes` 则配置为预算加一，作为后备兜底。custom 与 speech 连接器超限返回
  `resource_unreachable`，registry sync 返回 `upstream_unreachable`；SSE 解码器自行执行预算，
  不再依赖把传输层错误归一化。


## 23. v16 跟进：闭合本轮发现

v16 评估指出的三项新发现与三项跨轮老账在此闭合。

- **前端覆盖率口径不再自曝过期数字（v16-N1）。** 两个模型凭据 helper 补齐了空值兜底与环境变量
  模式分支，并删掉了 `resource-required.js` 里按构造不可达的 default 分支；
  `bun run test:coverage` 在 `src/lib/**` 上语句、分支、函数均为 100%。发布说明改为以该命令的
  当前输出为准，不再重复一个会被新 helper 改写的数字。
- **鉴权模式在 API 层显式化（v16-N2）。** `kind_config.model.api_key_mode` 接受 `env` 或 `direct`。
  `direct` 要求提交 `api_key` 或在更新时保留已保存密钥；缺密钥、与 `api_key_env` 并存、mock
  模式或 direct 模式下 `clear_api_key` 都返回 `400 invalid_kind_config`。显式 `env` 会清除已保存
  的直接密钥，未知取值按字段名拒绝，省略该字段保持旧客户端语义。控制台每次保存都会发送该模式，
  待清除时 helper 自动切到 `env`，界面不会请求服务端保存一条无密钥的 direct 记录。
- **只有 model 记录才能持有模型凭据（v16-N3）。** `TakeModelAPIKey` 先剥离只写字段，再拒绝任何
  `kind != model` 记录上的 `api_key` / `clear_api_key`（即使它带了 model 块）；不写密文，
  `api_key_configured` 也只为 model 记录派生。
- **转发头必须来自显式可信代理（v5-N4）。** 共享的 `internal/clientip` 解析器取代无条件取最左跳：
  默认忽略 `X-Forwarded-For`，只有直连对端命中 `AGENTHUB_TRUSTED_PROXIES`（逗号分隔 IP/CIDR，
  默认空）时才从右向左遍历并取第一个非可信跳。限流、CSRF 环回豁免、审计 `sourceIPAddress` 与
  会话记录统一使用它，因此直连暴露的实例既不能轮换限流桶，也不能伪造 `127.0.0.1`。e2e compose
  夹具只为自己的临时服务声明网桥网段。
- **截图与发布标签（v6-N5、v9-N5）。** 控制台截图按当前构建重新采集（不再停留在 v1.19.0）。
  本轮的 `v1.23.0` 标签**已发布**（随后还有 `v1.23.1`、`v1.23.2`），按标签升级前请先确认
  该标签已存在。

## 24. dsh 沙箱回收调度与 v17 跟进

本轮跟进让 agenthub 可以定时触发 dsh 沙箱回收，使备份客户端与 PostgreSQL 16 服务端对齐，
并闭合了 A2A、流式、控制台与完整度评估遗留的问题。

- **默认关闭的周期性管理员触发** —— `AGENTHUB_DSH_RECLAIM_TARGETS` 为逗号分隔的
  agent-cloud 基础 URL 列表；仅当它非空且 `AGENTHUB_DSH_RECLAIM_INTERVAL_SEC`（默认
  `60`）大于零时启用调度：`0` 是关闭开关，负数会在启动时被拒绝，不再静默关掉调度器。
  每个 tick 按顺序对每个目标调用
  `POST /v1/admin/dsh-sandboxes/reclaim`，携带 `Authorization: Bearer <令牌>` 与
  `Accept: application/json`。令牌在启动时从 `AGENTHUB_DSH_RECLAIM_TOKEN_FILE` 一次性
  读取；启用时该文件必填、非空且单行，令牌本身不进环境变量。目标必须是绝对 `http(s)`
  基础 URL，不能内嵌凭据、query 或 fragment；非环回目标必须使用 `https://`，避免管理员
  bearer 明文出网（仅环回主机允许 `http://`）。末尾 `/` 会被裁掉，重复目标会去重。
  `docker-compose.yml` 已传入四个回收配置项，并把令牌所在宿主目录只读挂进容器：服务的
  `TOKEN_FILE` 是容器内路径（默认 `/run/secrets/agent-admin-key`），
  `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` 指定宿主目录（默认 `./secrets`），挂到 `/run/secrets`。
  **破坏性变更**：旧的 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_FILE` 已删除，仍在使用该变量的部署
  需改为 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` 并把令牌文件放进该目录。
  agent 侧回收端点要求管理员密钥。
- **单飞执行、逐目标隔离** —— 同一时间最多运行一轮：上一轮尚未结束时到点的 tick 会告警并
  跳过。每个目标各自受 `AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC`（默认 `30`）超时限制，因此慢或
  失败的实例最多拖到自己的超时，不会阻塞后续目标；传输、非 2xx、读取或解码失败都会记录
  目标、状态与错误，并在下一个 tick 重试。2xx 响应最多读取 64 KiB 并解析为
  `{idle_sessions, containers_removed, volumes_removed, failures}`，成功日志会记录这些
  计数；内置 HTTP 客户端不跟随重定向。取消上下文会停止 ticker，服务优雅停摆时会等待调度器
  循环退出。
- **调度器只负责触发，由所属 agent 判定** —— agenthub 本身不检查容器：只有 agent 实例知道
  本机哪些 dsh 会话仍有在途 turn，所以每个 agent 实例都要列进
  `AGENTHUB_DSH_RECLAIM_TARGETS`。启用状态下，非法目标、缺失 / 不可读 / 空 / 多行令牌文件或
  非正超时都会导致启动失败；间隔为负数时即使没配目标也会拒绝启动。
- **备份客户端钉在 PostgreSQL 16** —— 运行镜像安装 `postgresql16-client`（构建参数
  `POSTGRES_CLIENT_VERSION=16`），与本栈的 PostgreSQL 16 服务端同大版本。较新的
  `pg_restore` 会输出 PG16 拒绝的 PG17 专有 `SET transaction_timeout = 0`，因此客户端大版本
  与服务端保持对齐。恢复失败现在用 `%w` 包装底层错误，错误链中同时保留
  `ErrRestoreFailed` 与原始原因，便于诊断。
- **A2A 发送结果不再重复答案** —— `message/send` 结果若在 `status.message` 中重复了产物里的
  答案，过去会把两者都拼接起来，调用方收到重复文本。现在 `status.message` 仅在产物没有文本时
  作为兜底，或与产物文本不重叠（例如 "done" 这类状态说明）时追加；带 "(done)" 后缀或换行附注
  的重复答案不再追加，回复只输出一次。
- **推理内容不再混进流式模型回复** —— 流式 OpenAI 兼容响应中的
  `reasoning_content` / `reasoning` 不再被当作答案文本。可见的 `content` 帧正常流式输出并
  组成回复；推理增量另行缓冲，仅在整条流完全没有可见内容时作为兜底，与非流式路径一致。
  新增单元测试、模型 stub 以及 API / UI 端到端用例覆盖推理流。
- **流式产物合并、SSE 帧不再因转义换行丢失** —— 控制台 playground 的 reducer 现在按同一
  `artifactId` 合并 append 分片为一个产物，非 append 更新则替换同 id 的已有产物，多分片
  回复不再被渲染成多个碎片产物。控制台 SSE 解析器现在直接对 `data:` 行做 `JSON.parse`，
  不再先改写 `\n` 转义，因此含转义换行的文本帧不再被丢弃，终态 `task_status_update` 帧也
  不会让 Playground 运行卡在 "working"。
- **v17 完整度跟进** —— 共享客户端 IP 解析器对 nil receiver 做了保护，并在启动时只构造一次，
  由审计 / CSRF / 限流中间件与会话 / 审计地址记录共用，不再每请求重新解析。控制台视图加入
  请求序号守卫，旧筛选或旧分页的过期响应不会覆盖更新的审计、备份、任务追踪、拓扑或注册表
  状态；用例覆盖了守卫与之前未覆盖的语句。
- **回收调度器测试** —— 配置测试覆盖默认值、环境变量解析、空白与重复项、空目标 / 零间隔
  关闭以及非法目标 / 令牌文件；调度器测试覆盖上一轮未完成时跳过、逐目标超时、已取消上下文、
  传输 / 响应 / 解码错误、禁止重定向与优雅退出；启动测试用桩 agent 驱动 `run()`，并拒绝非法
  目标、负间隔与多行令牌文件；`tests/dsh_reclaim_e2e_test.go` 对两个回环 agent 发起真实 HTTP 调用（其中一个先返回
  一次 503、下一个 tick 恢复），断言方法、路径、bearer 令牌、`Accept`、目标归一化与上下文
  取消。

## 25. Web 渲染检查（impeccable）

- **固定版本的渲染门禁** —— 控制台现在用 `impeccable` 检查设计反模式，版本在
  `web/package.json` 精确固定为 `4.9.1` 并锁进 `web/bun.lock`。`make web-audit` 与 CI 的
  `web` job 跑源码级检查；`bun run audit:live` 用浏览器覆盖登录态屏幕的对比度、小字号、
  行长等元素级规则。共享配置在 `web/.impeccable/config.json`（关闭遥测）。
- **按 live 扫描结果修复可读性** —— 三级文字在明暗两主题都满足 WCAG AA（`--text-3` 暗色
  `0.44 → 0.55`、亮色 `0.52 → 0.6`）；输入框占位符改用 `--text-2`，不再用浏览器默认
  3.9:1 的灰色；文档说明限宽 75ch 并启用 `text-wrap: pretty`，长机器码单元格限宽 66ch
  并允许换行；任务追踪详情列去掉卡片套卡片；异常状态点改为实心灰，不再用重复条纹。
  单色不变量保持不变。

## 26. v20 跟进：一致性门禁、去重语义与部署修复

- **A2A 状态说明保留信息且不再重复答案** —— `status.message` 包裹短答案时（`yes` 与
  `yes, 3 files uploaded`），只追加与答案不重叠的余量，结果为 `yes, 3 files uploaded`，
  不再出现 `yesyes, 3 files uploaded`。装饰判定改为按余量词元形态匹配而不是整段字符串的封闭
  清单：`(done)`、`all done`、`finished successfully`、`已完成`、`已结束`、纯标点空白以及
  只是在重复答案本身都被抑制，带内容词的余量则保留。`requirements.md` §18.1 同步。
- **Web 审计门禁覆盖 `.vue`，全局样式表也受 12px 下限约束** ——
  `web/.impeccable/config.json` 在 `detector.extensions` 登记
  `{ "ext": ".vue", "engine": "html" }`，tiny-text 等元素级规则随 `bun run audit` 与 CI
  在 `.vue` 上运行。`.vue` 中 17 处与 `web/src/style.css` 中 14 处小于 12px 的字号
  （含 10px 的 `.sidebar-build-note`）全部抬到 12px，`web/tests/style.spec.js` 同时扫描
  `.vue` 与 `.css` 钉住 12px 下限，全局样式表不再无人看守。
- **CI 校验 compose 回收令牌挂载** —— `e2e-compose` 作业渲染
  `docker compose config --format json`，对默认路径与覆盖后的宿主目录都断言只读绑定挂载与
  解析出的容器 `TOKEN_FILE`。挂载的是宿主目录 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR`
  （默认 `./secrets`）到 `/run/secrets`，而不是令牌文件本身，因此 compose 只会创建目录，
  不会在 `./secrets/agent-admin-key` 留下同名目录挡住令牌文件；容器内路径默认
  `/run/secrets/agent-admin-key`。配置与调度器校验在令牌路径是目录时给出明确
  `is a directory` 提示，并告知运维先在宿主准备令牌文件。
- **文档口径跟随生成源** —— RLS 表数写明 **17 张（seventeen tables）**（列出
  `audit_log` / `audit_chain_anchor` / `a2a_peer_contexts` 与迁移 `033` / `035`）；
  README 与 AGENTS 的文档路由数由 150 改为 151，与 `httpEndpoints` 及 `docs/docs.md` 一致。
- **e2e router 去重可重复运行** —— 去重用例的 `sourceId` 改用
  `uniqueName('e2e-dedupe')`，同一实例重跑 API 套件不再把首次投递判成重投。
- **推理兜底在流式/非流式两条路径一致** —— 流式路径把 `reasoning_content` 与 `reasoning`
  分开缓冲，两者同时出现时优先 `reasoning_content`，与非流式路径一致；备选 choice 彼此隔离，
  不再拼进兜底答案。
- **控制台任务轮询单飞** —— 5s 任务刷新改走 `store.pollTasks()`，上一轮轮询尚未返回时跳过
  本次 tick，请求序号守卫不会再丢掉每一次慢响应导致任务列表永不更新。

## 27. v22 跟进：流式 choice 回退、轮询看门狗与发布说明对齐

- **流式补全与 `Generate` 使用同一条 choice 规则** —— 两条路径都取上游数组中首个带可见字段的
  choice。流式按 choice 首次出现顺序归一化：备选 choice 彼此隔离，即使网关把 `index: 1` 排在
  `index: 0` 之前，`message/stream` 与 `message/send` 也给出同一个答案。首个 choice 为空时，
  采用其后第一个带内容或推理的 choice；因此上游以 `n>1` 返回空前缀时，`message/stream` 与
  `message/send` 一样完成，而不再以 `model_provider_malformed` 失败。
- **挂死的任务轮询可以恢复** —— 控制台 `fetch` 在 20s 后超时（`AbortSignal.timeout`），
  发送 / 续跑 / 探测 / 同步 / 备份等长调用退出该超时；`pollTasks` 在连续跳过三拍后释放
  单飞锁并记下 `internal_error`，任务列表不会再无提示地冻到刷新页面。
- **备份下载加超时并干净映射错误** —— `downloadBackup` 现在带 `AbortSignal.timeout`，下载卡住时会失败而不是一直挂起；响应体没有机器可读错误码时回退到 `internal_error`（由 `web/tests/api-branches.spec.js` 钉住）。
- **12px 下限看穿简写与变量** —— 守卫还解析 `font:` 简写并求值 `var()` / `calc()` 的长度项，藏在变量或表达式里的字号同样受 12px 下限约束。
- **12px 下限覆盖 rem / em / pt** —— `web/tests/style.spec.js` 按 16px 根字号与
  96/72 的 pt 换算后再比较，`0.7rem` 不能再绕过只认 px 的匹配。
- **emoji 版发布说明补齐** —— `releasenotes_emoji.md` 现已记录渲染门禁、v20/v21 跟进
  与本轮改动；dsh 回收一节改为 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR`，不再写已删除的宿主文件变量。

## 28. 手机浏览器适配与前端依赖升级

- **手机导航抽屉** —— 视口小于 768px 时隐藏固定侧栏与折叠按钮，顶栏的 44px 汉堡按钮打开
  一个传送到 `body` 的抽屉，复用同一份按权限过滤、覆盖 13 语的导航项。点击遮罩、按 Esc
  （走共享的 `useEscape` 覆盖层栈）或路由跳转都会关闭；打开时锁住页面滚动并把焦点移到关闭
  按钮，RTL 下抽屉镜像到行尾。新增 `web/src/lib/use-mobile-nav.js` 以模块级 `ref` 作为
  `Topbar.vue` 与 `Sidebar.vue` 的唯一状态源，不另建 Pinia store。
- **响应式外壳与控件** —— `web/src/style.css` 明确桌面 / 平板 / 手机三档断点
  （`>=1024` / `768–1023` / `<768`），新增手机规则统一用 `max-width: 767px`。
  `.shell` / `.drawer` / `.task-list` 的高度改用 `dvh` 并保留 `vh` 回退；刘海设备补
  `safe-area-inset` 内边距，手机端控件统一 44px 最小触摸目标，但不放宽 12px 字号下限。
  顶栏在窄屏隐藏状态 chip、把账号与登出收成图标；登录、注册中心、演练场、任务追踪、管理、
  文档、审计各屏均补手机布局。3D 拓扑画布改用 `ResizeObserver` 监听容器，侧栏折叠不再触发
  window resize 的问题随之消失，渲染器会重新测量尺寸。
- **依赖升级** —— Vue 3.5.48、vue-router 5.7.6、Pinia 4.1.1、Vite 8.4.4、
  `@vitejs/plugin-vue` 6.1.2、Vitest 5.1.2 与 `@vitest/coverage-v8` 5.1.2；
  `vite.config.js` 改从 `vitest/config` 导出 `defineConfig`。已废弃的 `lucide-vue-next`
  在 19 个组件中换成官方后继 `@lucide/vue@1.94.0`；Lucide 1.x 移除品牌图标，GitHub 登录入口
  改用 `GitBranch`。为 Pinia 4 的非可选 peer 补 `@vue/devtools-api`，
  `impeccable` 按项目规则继续精确锁定 `4.9.1`。
- **手机端到端** —— `e2e/playwright.config.js` 新增 `mobile-chromium` 项目（Pixel 7），
  用 `testMatch` 只跑 `mobile-*.spec.js`；桌面项目加 `testIgnore`，手机旅程不会在桌面宽度下误跑。
  新增 `e2e/ui/journeys/mobile-shell.spec.js` 覆盖登录/注册无横向溢出、抽屉打开—跳转—关闭、
  遮罩与 Esc 关闭、44px 触摸目标；`web/tests/mobile-nav.spec.js` 钉住共享抽屉状态。13 个语言块
  全部补上 `navMenuOpen` / `navMenuClose`。
- **验证** —— `make build` 与 `bun run audit` 通过；Vitest 33 文件 / 602 用例全绿；
  `make e2e-compose` 报告 API 252 通过 / 0 失败 / 21 跳过，UI 24 通过（含 4 条手机旅程）。
  本轮未加入 PWA 或离线缓存，也未改动 git tag 与构建版本号。

## 29. v24 跟进：抽屉生命周期、12px 盲区与 API 端点表门禁

- **手机抽屉在卸载与桌面断点时复位** —— 抽屉的模块级状态改由卸载钩子关闭（登出不再把打开的抽屉泄漏到下一次登录），并由 `matchMedia` 监听在视口进入桌面宽度时关闭（此时汉堡按钮已隐藏）。`web/tests/mobile-nav.spec.js` 钉住"卸载—再挂载"路径与断点切换。
- **12px 守卫补上三类新盲区** —— 末尾省略分号的声明也能解析；变量的全部声明值都纳入检查（含 `@media` 改写，按最小值判定）；未定义的 `var()` 按"无法证明合规即拦截"处理而非跳过。`AGENTS.md` 与 `requirements.md` 已描述新边界；`env()` 仍是已知盲区。
- **发布说明自我补齐** —— 三份副本现在记录 v23 的 `downloadBackup` 超时与 12px 守卫扩展，过期的"583 用例"计数更正为实测的 602。
- **手写 API 端点总表加上门禁** —— `TestApiSummaryMatchesRoutes` 对 `docs/api.md` §1 与路由注册表做双向差集并核对权限列；§9.1 现要求同步总表。
- **验证** —— Vitest 33 文件 / 602 用例全绿；Go 文档门禁（`TestApiSummaryMatchesRoutes`、`TestEveryRouteIsDocumented`、`TestNoDocumentedRouteIsDead`、`TestEveryErrorCodeIsDocumented`）通过。

## 30. v26 跟进：运行时版本的可见性、新鲜度、多目标与开关解耦

- **运行时版本轮询**：当 `AGENTHUB_DSH_RECLAIM_TARGETS` 已配置且
  `AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC` 为正时，agenthub 启动即用共享 admin 令牌轮询各
  agent-cloud 的 `GET /v1/admin/runtime-version`；单飞、逐目标超时、不跟随重定向、响应体上限
  64 KiB，令牌不落日志。`/healthz` 保留 `agentVersion` / `dshVersion`，新增顶层
  `updatedAt` / `stale` / `mixed` 镜像，以及 `runtimeVersions` 对象（含同名镜像字段与按目标的
  `targets` 映射）。
- **开关解耦**：`AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC`（默认 60，0 关闭，负数拒绝）现在只控制
  轮询本身，与 dsh reclaim 共用目标、令牌文件与超时但不再跟随其开关。`reclaim=0` 且开启轮询
  时版本照常轮询且不发 reclaim POST；`runtime=0` 时 reclaim 照常运行。任一功能启用时，共享的
  目标 / 令牌 / 超时校验都会生效。
- **多目标确定且完整**：顶层摘要改取已成功目标中 URL 字典序最小者，不再受 `TARGETS` 顺序
  影响；成功目标的版本不一致时 `mixed=true`，`runtimeVersions.targets` 保留每个目标的最近
  成功版本与新鲜度。
- **新鲜度显式可见**：`updatedAt` 是最近一次成功轮询时间（RFC3339）；超过两个轮询间隔未刷新
  即 `stale=true`，但仍保留上次成功值供诊断，逐目标也各有 `stale`。侧栏在 stale 时追加
  `stale` 并置灰、加删除线。
- **默认几何下侧栏版本可见**：配套版本从 `version@commit` 一行拆到可换行的独立行，
  `buildNote` 继续独占一行，默认 236px 侧栏不再把 `agent ... · dsh ...` 裁成残缺片段。
  `@media (max-width: 1023px)` 的隐藏规则收窄到桌面 `.sidebar`，手机抽屉继续显示完整标签并
  允许换行，`title` 仍保留完整文本。
- **文档与发布说明同步**：`requirements.md` §4.3 补上 `agentVersion`、`dshVersion` 与
  `runtimeVersions`，§18/§19 记录共享变量与轮询契约，三份发布说明均记录本轮改动。

## 31. v29 跟进：文档漂移、展示名可辨识、技能根目录、TLS 与字号守卫

- **查询字段清单纳入门禁（v29-N1）**：`GET /api/resources?q=...` 现在可匹配 `display_name`；
  `docs/api.md` §5.4.1 的 `q` 行补齐六个字段，`TestApiResourceQueryFieldsMatchCode` 从
  `internal/registry/registry.go` 的 `matches()` 推导实际匹配字段并做双向核对，§9.1 记录维护约定。
  三份发布说明与 `requirements.md` 同步记录展示名检索与六面统一显示。
- **展示名不再遮蔽唯一键（v29-N2）**：`display_name` 是自由文本且无唯一约束，两条合法记录可以
  同名。注册表卡片保留原始 `name`/`id` 作为次要等宽行，并附 `title` 与 `data-resource-key`；
  拓扑节点与详情 chip 带 `data-raw-name`（节点列表也显示原始键），审批队列在展示名旁显示原始键。
  `nameOf` 仍是唯一标题口径，六面展示名行为不变。新增 UI 旅程造两条同名记录并断言仍可分辨。
- **可配置的技能根目录（v13-N2）**：`AGENTHUB_SKILL_ROOT` 指定一个已有目录，所有 `file://`
  技能端点必须解析到该目录内（含 `..` 与符号链接校验，越界返回 `400 invalid_entry`）。配置后
  普通登录用户可提交根目录内的 `file://` 技能记录（状态强制为 `pending`，由策展人审批），
  无需全局 `resources:write`；未配置时保持原有的宿主级信任边界。`docs/api.md`、两份 README、
  `requirements.md`、`requirements-security.md` 与 `.env.example` 已同步。
- **非环回目标强制 TLS（v19-N3）**：`ValidateTarget` 拒绝非环回主机的 `http://`，避免管理员
  bearer 明文出网；环回主机（`localhost`、`127.0.0.0/8`、`::1`）仍允许 `http://` 供本地桩与
  开发桥接使用。`.env.example` 示例改为 `https://agent-cloud:8080`。
- **发布说明与迁移文案修正（v18-N1、v22-N3）**：§23 更正为 `v1.23.0` 已发布（随后还有
  `v1.23.1`、`v1.23.2`），不再写「待发布」；§24 与 `docker-compose.yml` / `.env.example` 对齐为
  `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR`，并明确写出已删除的 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_FILE`
  及迁移办法；`TestRemovedReclaimEnvVarIsDocumentedAsRemoved` 防止旧变量名以现行配置身份回潮。
- **12px 字号守卫盲区与 calc 误判（v25-N1、v25-N2）**：`web/tests/style.spec.js` 现在剥离注释 /
  `!important` / 内联引号，解析 `calc()` 中的 `var()` 与 `clamp()` / `min()` / `max()` / `env()`
  回退值；百分比与视口单位视为无法静态证明的相对长度，不再误判。`AGENTS.md` 与 `requirements.md`
  同步更新口径。

## 32. 上游源范围的目录清理（`POST /api/registry-sources/{id}/prune`）

- **显式、按源限定清理**：`sync` 仍只增量导入与刷新，避免故障上游清空目录。新增
  `POST /api/registry-sources/{id}/prune`（`sources:manage`）重新读取该源的上游载荷，只删除
  `source_id` 属于该源、且 `(namespace, name, version)` 不在当前载荷中的记录；手工登记与其它源的
  记录不受影响，`last_sync_count` 不改写。响应为 `{ deleted, deleted_ids, at }`。
- **失败即拒绝（fail-closed）**：空载荷、超过 `MaxSyncRecords` 上限、含空记录或空名称、源被禁用、
  同步/清理进行中、未知源或上游不可达，分别以 `400` / `404` / `409` / `502` 返回且不删除任何记录。
  `registry.Filter.SourceID` 与 `resource_store.List` 增加按源过滤，确保清理范围严格限定。
- **文档与守卫同步**：`docs/api.md` §5.6.6、`docs/docs.md` / `docs/docs_cn.md`、控制台 `/docs`
  屏（13 语）、`requirements.md`、两份 README 与 `AGENTS.md` 均已收录该端点（总计 152 条）。
  `internal/registry/sync_prune_test.go`、`internal/handlers/api_sync_prune_test.go`、治理权限探针、
  文档内容单测与 e2e 覆盖用例表均钉住行为与路由。

## 33. 全链路文件附件、清理护栏与跨轮还账

- **附件能力面文档补齐（v31-N3）**：`docs/api.md` §4.12 明确三种本地共享文件 URI 写法、内联
  base64 字节、三道上限（`/a2a` 请求体 1 MiB 且超限 `413 file_too_large`、内联解码 700 KiB、
  上传 32 MiB）、单份 256 KiB 截断、文本 / 二进制 / `image/*` data URL 共用的 1 MiB 总预算、
  `[Attachment: …]` 与 `[Further attachments omitted]` 标记、错误码（`file_unsupported` /
  `file_not_found` / `file_too_large` / `files_disabled`）、跨用户语义及 `tasks/resume` 支持。
  §5.15.2、`requirements.md` §11.1 与 `tests/docs_endpoints_test.go` 交叉引用并加门禁。
- **多模态预算恢复精确（v31-N1）**：`modelContent` 把图片 `data:` URL 与文本、二进制附件计入
  同一 1 MiB 预算，编码前先估算大小，避免 32 MiB 共享图片被放大为约 42.7 MB 外发字符串；
  按 `remaining` 精确卡点，放不下的附件以 `[Further attachments omitted]` 省略。
- **内联护栏可达且错误码诚实（v31-N2）**：`inlineAttachmentLimit` 调整为解码后 700 KiB
  （在 1 MiB base64 信道内可达）；请求体超信道上限返回 `413 file_too_large`（含
  `data.code`），不再是 `400 parse_error`。
- **控制台恢复输入支持附件（v31-N4）**：两处 `resumeTask` 调用传入附件 parts，单次与聊天恢复区
  均挂载 `AttachmentPicker`。
- **清理护栏与控制台入口（v30-N2 / v30-N3）**：`POST /api/registry-sources/{id}/prune`
  新增 `dry_run`（预览候选 id 不删除）与 `confirm_all`（整源替换显式确认；否则
  `409 prune_confirm_required`）；候选按 `source_id` 查找，命名空间迁移后遗留的旧归属记录也会被
  清理。上游源屏新增「清理陈旧记录」与「预演」按钮，先预览再确认。
- **技能根符号链接与运行时版本修复（v30-N1 / v27-N1 / v27-N2）**：`SKILL.md` 为符号链接时
  解析目标并校验 `AGENTHUB_SKILL_ROOT`，目录在根内也不能读到根外手册。`/healthz`
  `runtimeVersions.targets` 列出全部配置目标（未成功目标版本为空），`mixed` 忽略陈旧值，
  重复不可达告警去重。侧栏配套版本行去掉叠加 opacity 改用 `--text-2` / `--text-3`
  （明暗主题新/陈旧均 ≥ 4.5:1），`web/tests/style.spec.js` 设置对比度守卫。
- **发布说明同步（v30-N4）**：`releasenotes_emoji.md` 补齐 §32（prune）与本节，三份发布说明与
  `docs/api.md`、`requirements.md` 一致。
