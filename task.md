# task.md — agenthub（A2A 互连平台）实施清单

> 由 `requirements.md` 生成的分步清单（M1 已全部落地）。
> 统一验收基线：`go vet ./...` 无告警、`go test -race ./...` 全绿、`bunx vitest run` 全绿、
> `make build` 产出前端产物与二进制。
>
> 子领域实施记录：安全加固 `task-security.md`、执行沙盒 `task-sandbox.md`、
> **数据隔离与全 API 审计 `task-isolation.md`**（方案 `requirements-isolation.md`）。

## M1 — A2A 互连平台首版（已完成）

### 1. 工程骨架

1. [x] `go.mod`（module `agenthub`；生产依赖仅 GORM + postgres 驱动）、`.gitignore`、
   `.env.example`（端口 3500、`DATABASE_URL` 必填）
2. [x] `Makefile`：`run/build/test/test-integration/vet/fmt/db-up/db-down/db-psql/`
   `web-install/web-dev/web-build/web-test/clean`
3. [x] `internal/config`：`LoadDotEnv`（向上 6 层、只补未设置键）+ `Load()` + `Validate()`
   （`DATABASE_URL` 必填、端口/env/并行数/超时/输出上限/事件缓冲/回调保留上限校验；
   `prod` 无 token 拒绝开放模式）
4. [x] `internal/httputil`：`WriteJSON/WriteError/WriteErr/Decode` + SSE
   （`Stream/WriteSSE/WriteRawSSE/Comment/KeepAlive`）
5. [x] `cmd/agenthub-server`：启动顺序 config → `store.Open` → `Migrate` → `Seed` →
   registry/hub → handlers → `http.Server`（`ReadHeaderTimeout: 30s`）→
   信号优雅退出（15s）→ `Hub.Close()` → `store.Close`；全程 `slog` JSON
6. [x] `README_cn.md` / `README.md`：概念地图、持久化表清单、Docker 部署、A2A 端点、冒烟 curl、
   flow 原语、错误码与范围边界

### 2. 协议层（`internal/a2a`，冻结契约）

7. [x] `types.go`：`TaskState`/`States`/`IsTerminal`/`Valid`、`Part`（text/file/data）、
   `Message`、`TaskStatus`/`Artifact`/`Task`/`NewTask`、流式信封、AgentCard 相关类型
8. [x] `jsonrpc.go`：JSON-RPC 2.0 信封、标准码 + A2A 自定义码（`-32001`…`-32008`），
   `error.message` 即 code
9. [x] `methods.go`：方法名常量 + `Canonical(method, legacy)` v0.1 别名映射 + 各 Params 类型

### 3. 资源层（`internal/registry`）

10. [x] `registry.go`：`Kind`/`Health`/`Transport` 枚举、`Entry`（Registry 级字段）、
    `Upsert/Register/Get/Delete/List/SetHealth` + 计数 + `Snapshot`（`RWMutex`）；
    新增 `ResourceStore` 端口，注入后全部方法委托 PostgreSQL（`NewWithStore`），
    未注入时保持内存语义；公开签名零变更
11. [x] `export.go`：聚合 Agent Card（每资源一个 skill）+ MCP server 描述导出

### 4. 适配层（`internal/adapter`）

13. [x] `connector.go`：`Connector` 接口 + `Options` + `For(kind)` 工厂 + 适配器错误码
14. [x] `mock.go`：确定性基元（`digest`/`pick`/`truncate`/`artifact`/`boundedContext`/`metaString`）
    + `MockProviderName` 溯源戳（离线产物一律标注 `provider: mock`）；原 `mockHealth` 已删除
15. [x] `model.go`：`ModelProvider` + `ModelRouter`（provider 注册表 + 回退链）
16. [x] `agent.go`：规划步骤 + **词级**审批判定（`approve`/`confirm`/`approval`；`approved` 不重挂）
17. [x] `mcp.go`：传输无关的 `tools/list` + `tools/call` 协议转换
18. [x] `skill.go`：触发 → 手册 → 步骤 → 报告
19. [x] `cli.go`：白名单 → 超时 → 截断 → 结构化 JSON 回执（含 `truncated` 标记）
19.1 [x] `probe.go`：健康实测——`probeHTTP`（2xx healthy / 401·403 degraded / 其它 unhealthy /
     连不上报 error）+ 六类 `Health`（model `/models` → 必要时 1 token completion；agent 抓 Agent Card，
     200 但非 card 记 degraded；mcp 发 `initialize`，stdio 记 unknown；skill/custom 取 endpoint；
     cli 只做 `PATH` 查找，缺失 unhealthy、不在 allowlist degraded）；`orchestrator.go` 的 invoker
     按调用结果落健康；无可访问目标一律 `unknown`

### 5. 编排层（`internal/hub`）

20. [x] `task.go`：`TaskStore`（Create/Get/List/SetState/AddArtifact/AppendHistory/
    SetPending/Pending/SetPush/Push/Spans）+ `CanTransition` 合法迁移校验
21. [x] `trace.go`：span 时间线（`StartSpan`/`FinishSpan`，含耗时、状态、错误 code）
22. [x] `broker.go`：订阅/channel/退订 + 扇出；慢消费者**丢弃最旧帧**不阻塞运行
23. [x] `flow.go`：`then/branch/parallel` + `MatchCondition`（`""`/`always`/`contains:`/`kind:`/`has:`）
    + `ParseSteps` + `DefaultSteps`；并行数受 `MaxParallel` 截断
24. [x] `orchestrator.go`：`Send/Stream/Get/Cancel/Resume/SetPush/GetPush` + 资源选择 +
    artifact 累积 + 事件发布 + `MockNotifier`（`Repo` 注入时落 `push_records`，失败回退内存；
    `Records()` 优先读库；`Prune` ticker 按 `PushRecordLimit` 保留）+ `Hub.Events`/`Hub.Close`

### 6. 接入层（`internal/handlers`）

25. [x] `handlers.go`：路由注册中心（well-known、`/a2a/agent-card`、`POST /a2a`、
    `/a2a/stream`、`/api/*`、`/healthz`、静态回退）+ `requireAdmin`
26. [x] `a2a.go`：Agent Card、JSON-RPC 分派（七方法 + 别名）、`streamTask`（SSE，无 `[DONE]`）
27. [x] `api.go`：资源 CRUD/health、任务列表/详情/spans/事件回放/cancel/resume、导出端点
28. [x] `writeDomainErr`：领域码 → HTTP 状态码映射（400/404，避免退化为 500）

### 7. 控制台（`web/`）

29. [x] 脚手架：Vite + Vue 3 + Pinia，`vite.config.js` 代理到 3500，产物输出到 `backend/static`
30. [x] `style.css`：单色 token（背景三层 / 描边三级 / 文字三级 / `--grade-*` / 银白 `--sheen`）
    + light 主题 + RTL + `prefers-reduced-motion`
31. [x] `api.js` / `store.js` / `router.js` / `App.vue`（5s 轮询任务）+ 组件
    （`Sidebar`/`Topbar`/`LanguageSwitcher`/`ThemeToggle`/`StateDot`）
32. [x] 三屏：`RegistryView`（筛选 + 卡片 + 抽屉 + **试跑** 跳任务追踪）、
    `TaskTraceView`（列表 + span 时间线 + artifact 原文 + 恢复框）、
    `TopologyView`（五泳道 + 调用边 + 图例 + 详情）
33. [x] `errors.js` + `copy/errors-copy.js`：机器可读 code → 本地化文案，缺失 key 显示 code 本身
33.1 [x] **文档屏 `/docs`**（侧边栏「管理」之后，无权限门控）：
     `lib/docs-content.js`（语言中立：`/a2a` 七方法 + v0.1 别名 + Message/Task 形状、
     **132 条 HTTP 路由**（17 个分组）的方法/路径/权限/请求体/响应体、错误码按状态码分组、适配器码）+
     `lib/copy/docs-copy.js`（仅散文，13 语 × 120 键）+ `views/DocsView.vue`
     （sticky 章节索引 + 滚动高亮、概念/任务状态机/健康图例、端点表就地展开示例、
     鉴权与错误码、页头 `version@commit`）；`use-copy.js` 登记 `docs` 命名空间、
     `shell-copy.js` 补 13 语 `navDocs`、`router.js` 加无 `meta.permissions` 的 `/docs`、
     `copy-fallback.spec.js` 的 `PROSE` 纳入 `docs`
     —— 机器数据进 `docs-content.js` 而非 copy 表，因为该测试断言每个键的非英译文
     异于英文；CRUD 行用「动词模板 + 名词」，HTTP 原因短语原样呈现

### 8. 多语言（13 语）

34. [x] `languages.js`：13 语清单 + `isRTL`/`matchLang`/`hreflangFor`/`ogLocaleFor`（对齐 ariacompute.cn）
35. [x] `use-copy.js`：`resolve` 浅合并 + 英文兜底、语言持久化（`?lang=`/localStorage/`matchLang`）、
    `dir`/`lang` 同步、`enumLabel`
36. [x] 五份 copy 表 ×13 语：`shell` / `registry` / `trace` / `topology` / `enums`（+ `errors`）
37. [x] `LanguageSwitcher.vue` + 字体回退（ar/hi/ru/ja/ko）

### 9. 持久化（PostgreSQL + GORM）

38. [x] `internal/model`：GORM 模型 `Resource`/`Task`/`TaskArtifact`/`TaskSpan`/`TaskPending`/
    `TaskPush`/`PushRecord`/`Event`/`SchemaMigration` + 自实现 `JSONField`（`jsonb`）
39. [x] `migrations/`：`001_resources.sql` / `002_tasks.sql` / `003_events.sql` /
    `004_push_records.sql`（幂等）+ `embed.go`（`//go:embed *.sql`）
40. [x] `internal/store`：`db.go`（`Open`/`Ping`/`Close`/`RedactDSN` + 连接池）、
    `migrate.go`（`schema_migrations` 按序单事务执行）、`seed.go`（`ON CONFLICT DO NOTHING`）、
    `resource_store.go` / `task_store.go`（条件更新）/ `event_store.go` / `push_store.go`（含 `Prune`）
41. [x] `internal/hub/store.go`：`TaskRepository`/`EventRepository`/`PushRepository` 端口 +
    `Persistence`；`task.go`/`trace.go`/`broker.go`/`orchestrator.go` 委托，
    `broker.Start` 有界队列 + 异步 writer（失败只告警、绝不回压）
42. [x] `internal/config`：`DataFile` → `DatabaseURL`（**必填**，缺失即拒绝启动）+ `PushRecordLimit`
43. [x] 部署：`Dockerfile`（`COPY go.sum` + `COPY migrations`、删数据目录）、
    `docker-compose.yml`（`postgres:16-alpine` 宿主 **5434** + healthcheck + `depends_on`）、
    `.env.example`、`Makefile`（`db-up`/`db-down`/`db-psql`/`test-integration`）
44. [x] `handlers`：`/healthz` 增加 `database` 字段（库不可达 503）；
    `/api/tasks/{id}/events?since=<seq>` 走持久化回放

### 10. 测试与文档收口

45. [x] 包级单测（正常 + 异常）：`a2a`、`config`、`registry`、`adapter`、`hub`、`model`、
    `store`、`handlers`、`httputil`；`hub/persistence_test.go` 用 stub 覆盖
    seq 续接 / 队列满丢弃 / Close drain / 回调落库与内存回退 / 持久层失败不静默
46. [x] `tests/e2e_test.go`：httptest 真实 HTTP 端到端（内存模式）——Agent Card + healthz、
    五类适配器各跑通、get/cancel、`input-required` → `tasks/resume` 恢复、流式终态帧与错误帧、
    flow 分支 + 并行、v0.1 别名、pushNotification 计数、控制面注册 → 调用 → 删除
47. [x] `tests/integration_test.go`（`DATABASE_URL` 门控，未设置则 skip）：迁移幂等、
    资源 CRUD 与 jsonb 往返、任务全生命周期 + 级联删除、事件回放、
    push 留痕 + 保留上限、完整 A2A run 落库回读
48. [x] 前端 `web/tests/`：`languages` / `copy-fallback` / `enums-copy` / `api` / `style`（5 文件 22 用例）
49. [x] 验收：`go vet ./...` 通过、`go test -race ./...` 全绿（含真实 PostgreSQL 跑通的集成用例）、
    `bunx vitest run` 22 passed、`make build` 产出 `backend/static` 与 `bin/agenthub-server`
50. [x] 文档同步：`AGENTS.md` / `requirements.md` / 本 `task.md` / `README.md` / `README_cn.md`

## M2 — 目录治理与注册中心互连（已完成）

对照 AWS Agent Registry（对比落在 README 的「AWS Agent Registry 特性对比」章）补齐目录侧能力：
per-kind 注册配置、Model router、上游 MCP/Skill Registry 同步、审批生命周期、
多命名空间、`name + version` 去重启用键与 `custom` 类型。

### 1. 对比文档

51. [x] README / README_cn 的「AWS Agent Registry 特性对比」章：两级模型 / recordType / 协议 schema 校验 /
     `name + recordVersion` 唯一键 / 四角色与审批生命周期 / 发现方式 / 授权 / tags /
     EventBridge·CloudTrail·Organizations·RAM·PrivateLink 逐项对比；三张清单
     （已有 / 本次补齐 / 明确不做）+ recordType ↔ Kind 字段级映射 + 剩余差距优先级

### 2. 领域模型（`internal/registry`，零外部依赖）

52. [x] `kinds.go`：五类 + `custom` 的 per-kind 配置（`ModelConfig`/`AgentConfig`/`MCPConfig`/
     `SkillConfig`/`CLIConfig`/`CustomConfig`）与 `KindConfig` 编解码
53. [x] `validate.go`：`ValidateKind(e)` 按 Kind 分发校验，产出 `invalid_kind_config` 等机器可读码
54. [x] `lifecycle.go`：`Status`（draft/pending/approved/rejected/deprecated）+ `CanTransition`
     合法迁移表 + `Discoverable`（消费方可见性唯一出口，只放行 approved）
55. [x] `namespace.go`：命名空间实体 + `(namespace, name, version)` 去重启用键规则；
     `Entry` 增量扩展（`Namespace`/`Status`/`DisplayName`/`SourceID`/`KindConfig`，全部 `omitempty`）
56. [x] `source.go` / `sync.go`：`RegistrySource` + `Client`/`SourceStore` 端口 + 同步编排
     （单飞 + 拉取 + 解析为 `Entry` + 去重 upsert + `last_sync_*` 回写）
57. [x] `sync_fixture.go`（离线确定性）/ `sync_http.go`（真实 `net/http`：超时 + 限长 +
     鉴权头 + 条目上限，`TODO(real)` 标注协议适配点）
58. [x] `export.go`：MCP server 描述与 Agent Card 只导出 approved，带 namespace 与 kind_config 摘要

### 3. 持久化（迁移 + GORM）

59. [x] `008_registry_governance.sql`：`resources` 治理列（空值回填 approved/default）+ 唯一索引
     `idx_resources_dedup` + `registries` 表（含 default 种子）+ 三个新权限与 admin 关联
60. [x] `009_registry_sync.sql`：`registry_sources`（含 `last_sync_at/status/count/error`）；
     全部 `IF NOT EXISTS` / `ON CONFLICT DO NOTHING`
61. [x] `internal/model`：`Resource` 增列 + `Registry` / `RegistrySource` 模型（复用 `JSONField` jsonb）
62. [x] `store/resource_store.go`：新列往返 + 唯一键冲突返回 `ErrDuplicate` + namespace/status 过滤
63. [x] `store/registry_store.go`：`NamespaceStore` / `SourceStore` 的 GORM 实现（`MarkSync` 只改同步列）

### 4. Model router（`internal/adapter`）

64. [x] `model_openai.go`：OpenAI 兼容 provider（chat completions，`api_key_env` 只取环境变量名，
     限长 + 状态码分类错误码），`TODO(real)` 标注 streaming 边界（M23 已实现）
65. [x] `model.go`：按 `KindConfig.ModelConfig` 装配 `ModelRouter`（主 provider + 有序回退链 + 权重 +
     超时 + 可选 mock 兜底）；`GenerateWith` 返回命中 provider 名并写进 artifact
66. [x] `model_router_test.go`：URL 拼装、mock 离线、回退链顺序、全失败不伪造、401/畸形响应、凭据取 env

### 5. 控制面（`internal/handlers` + `authz` + `config`）

67. [x] `authz`：`registries:manage` / `registry:curate` / `sources:manage` 进 `AllPermissions`
68. [x] `api_registry.go`：命名空间 CRUD + `POST /api/resources/{id}/status` 审批动作 + 待审批队列
69. [x] `api_sync.go`：上游源 CRUD + `POST /api/registry-sources/{id}/sync`（上游失败 502 透传上游 code）
70. [x] `api.go`：`ListFiltered(Filter{Kind,Query,Namespace,Status})`；`writeDomainErr` 补齐
     `invalid_kind_config` / `invalid_status_transition` / `invalid_namespace` / `invalid_source` → 400、
     `sync_in_flight` → 409
71. [x] `hub/orchestrator.go`：A2A 寻址走 `registry.Discoverable`，未批准记录不可被调用
72. [x] `config`：`AGENTHUB_REGISTRY_SYNC_ENABLED` / `_INTERVAL` / `_FIXTURE` /
     `AGENTHUB_MODEL_ROUTER_MODE`（`mock`|`openai_compatible`）+ `Validate`；`main.go` 装配同步 ticker

### 6. 控制台（`web/`）

73. [x] `ResourceKindForm.vue` + `EnvEditor.vue`：六类专属配置区块（Model router 模式 / Agent Card /
     MCP transport 分流 / Skill 步骤与文档 / CLI 白名单 / custom JSON schema）
74. [x] `RegistryView.vue`：kind 分段选择 + 命名空间与状态筛选 + 审批状态徽标与状态机动作
75. [x] `RegistriesView.vue`（命名空间 + 待审批队列）/ `SourcesView.vue`（上游源 + 手动同步与结果计数）
76. [x] copy 与枚举：`registry-copy.js` 58 key、`registries-copy.js` 23 key、`sources-copy.js` 25 key，
     13 语齐全；`enums-copy.js` 增 `custom` / `status` / `providerMode` / `sourceAuth` / `syncStatus`
77. [x] `api.js` / `store.js` / `router.js` / `Sidebar.vue`：新接口、新 state 与 action、新路由与导航入口

### 7. 测试与文档收口

78. [x] `tests/registry_governance_integration_test.go`（`DATABASE_URL` 门控）：命名空间 CRUD、
     治理列 jsonb 往返、去重启用键冲突、源 CRUD 与同步留痕、facade 与 store 行为一致
79. [x] `internal/handlers/api_governance_test.go`：命名空间、审批两步行走、草稿不泄漏到导出、
     待审批队列、源创建/同步/二次同步/上游失败 502、列表按 namespace 与 status 过滤
80. [x] 验收：`go vet ./...` 通过、`go test -race ./...` 全绿（含真实 PostgreSQL 集成用例）、
     `bunx vitest run` 57 passed、`bun run build` 通过
81. [x] 文档同步：`AGENTS.md` / `requirements.md` / 本 `task.md` / `README.md` / `README_cn.md`

### 8. 覆盖率补齐（一轮专项）

82. [x] `internal/registry/kinds_test.go`：六类 per-kind 校验的**完整非法矩阵**（每类每个字段一条）、
     空/缺失区块仍合法、effective 字段回退链（endpoint / model id / transport / provider mode）、
     `KindConfigSummary` 日志安全（不打印凭据名）
83. [x] `internal/registry/store_mode_test.go`：包内假 store（resource / namespace / source）
     驱动**双模分支**——去重启用键、审批状态机、`Register` 重名 id、`FindByKey`、
     持久化错误归一（`ErrNotFound`/`ErrDuplicate`/其他 → 内部错误）、计数与列表兜底、
     命名空间与源走 store 的增删改与 `MarkSync`
84. [x] `internal/registry/sync_http_test.go`：上游客户端的**不可信输入**分支（非 JSON / 未知形状 /
     非 2xx / 超长体 / 畸形 URL / 上下文取消 / 缺凭据不出请求）、`decodeRecords` 全部已知包裹键、
     `entryFromRecord` 的 MCP 与 Skill 两种形态与嵌套 repository / 工具对象
85. [x] `internal/handlers/api_governance_more_test.go`：命名空间与源的改删路径、
     无同步服务时全部 404、列表过滤非法参数 400、三个新权限**互不蕴含**（逐个 403/200 断言）、
     审批接口的畸形体与不存在的边、`deprecated` 移出可发现目录
86. [x] `internal/store/registry_governance_test.go`（`DATABASE_URL` 门控）：治理列与 `kind_config`
     jsonb 真正落库往返、唯一索引冲突、命名空间 CRUD（含 `auto_approve=false` 的零值陷阱）、
     源 CRUD 与同步结果留痕
87. [x] `internal/a2a/jsonrpc_test.go`：`NewResponse` / `WriteResult` / `WriteRPCError` 的状态映射
     （解析与无效请求 400、未知方法 404、其余 200）/ `WriteRPCErr` 归一 / `NewDataPart` / 推送配置别名
88. [x] `internal/auth/oauth_test.go`：仅提供已配置且启用的提供方、`BeginOAuth` 携带 PKCE 与 state
     且不泄露密钥、未配置提供方的回调拒绝、cookie 标志（HttpOnly / Lax / Secure）、
     无 store 时服务保持惰性
89. [x] `internal/authz/principal_test.go`：dev 与匿名两个内置 principal 的权限边界、
     权限词表封闭且无重复、无 store 的惰性服务与可见性
90. [x] `internal/model/model_test.go`：24 张表的 `TableName` 全量断言（含新增两张）+
     `Resource` 治理列与 jsonb 载荷
91. [x] `internal/config/config_test.go`：同步开关与 router 模式的默认值与校验边界、
     环境解析失败回落、`BackupSchedule` 透传
92. [x] `internal/backup/service_accessors_test.go`：`Enabled`/`EngineName`/`Dir`/`Quiesce`、
     下载前校验 checksum（篡改 → 不匹配）、恢复确认、越界路径拒绝、调度只播种一次
93. [x] `make test-cover`：`go test -coverprofile` + `go tool cover -func` 的一键覆盖率入口，
     `coverage.out` 进 `.gitignore` 与 `make clean`

## M2.1 — agentbuddy 协作会话端点（已完成）

为 agentbuddy 桌面客户端（独立仓库，自身无后端，指向 agenthub 服务端）新增多 agent 协作能力。
沿用既有 `resources:read` / `tasks:read` / `tasks:write` 权限，不新增角色或用户组；线程归单一主体
所有，消息中的 `@mention` 经 `Hub.Send` 走 A2A 委派给对应 agent，并以任务 id 关联，实时回复经 SSE 透传。

### 1. 端点（`internal/handlers`）
101. [x] `handlers.go`：`Deps` 新增 `Threads threads.Store`；追加 7 条路由（workspace 用 `resources:read`，
    threads 用 `tasks:read` / `tasks:write`），沿用 `requirePermission` 包装器，不改既有路由
102. [x] `workspace.go`：聚合视图，`visibleEntries(r, Reg.List(agent, ""))` 取可见 agent + `Hub.Store().List()` 近期任务
103. [x] `threads.go`：`handleListThreads` / `handleCreateThread` / `handleGetThread` /
    `handlePostThreadMessage`（解析 `@mention` → `Hub.Send` 建任务并 `UpsertAgentMessage` 占位）/
    `handleThreadEventStream`（SSE：回访历史 + 订阅 `Broker` 跟随被委派任务，经 `UpsertAgentMessage` 落 agent 回复）
104. [x] `threads_test.go`：`taskIDsOf` 单测

### 2. 领域与持久化（依赖倒置）
105. [x] `internal/threads/types.go`：`Thread` / `Message` 类型 + `Store` 端口 + `ErrNotFound`（端口定义在领域包，
    与 `registry.ResourceStore` 同款模式，`internal/threads` 不 import GORM）
106. [x] `internal/store/threads_store.go`：`NewThreadsStore(db)` 的 GORM 实现；`UpsertAgentMessage` 以
    `task_id` 为键 upsert，agent 消息首建以 `resource_id` 写入
107. [x] `migrations/012_threads.sql`：幂等 `threads` + `thread_messages`（`CREATE TABLE IF NOT EXISTS` + `ON DELETE CASCADE`）

### 3. 装配与文档
108. [x] `cmd/agenthub-server/main.go`：`threadsStore := store.NewThreadsStore(db)` 注入 `deps.Threads`
109. [x] `AGENTS.md`：「agentbuddy 接入」章记录端点、权限复用、迁移与桌面壳前缀白名单
    （`/api/workspace`、`/api/threads` 已被 `is_remote_path` 覆盖，新增服务端端点无需改桌面端代码）

### 4. 验证
110. [x] `go build ./...`、`go vet`、全量 `go test ./...` 绿；`store_test.go` 迁移顺序测试补 `012_threads.sql`

## M2.2 — agentbuddy 通道 / 连接器 / 语音 / 形象（已完成）

为 agentbuddy 桌面客户端补齐四类服务端能力：外部通道入站（Slack/Teams/Telegram/SMS）、
外部应用连接器审批网关、语音转写与合成、资源形象（`Persona`）。全部复用既有权限
（`tasks:read`/`tasks:write`/`resources:read`/`resources:write`），不新增角色或用户组。

### 1. 迁移（幂等，全量重放）
111. [x] `migrations/013_persona.sql`：`ALTER TABLE resources ADD COLUMN IF NOT EXISTS persona JSONB;`
112. [x] `migrations/014_channels.sql`：`channels` + `channel_messages`（`external_ref` 唯一键幂等去重），全部 `IF NOT EXISTS` 单行 `;` 结尾
113. [x] `migrations/015_thread_origin.sql`：`ALTER TABLE thread_messages ADD COLUMN IF NOT EXISTS origin TEXT NOT NULL DEFAULT '';`（通道与语音共用）
114. [x] `store_test.go` 迁移顺序测试追加 `013/014/015`

### 2. Persona（编号 183–374）
115. [x] `internal/registry/registry.go`：`Entry.Persona *Persona` + `Persona{DisplayName,Title,Tagline,AvatarURL}`；
    `normalizePersona`（trim + 长度上限 + `AvatarURL` 仅收 http/https，非法丢弃不报错），`Upsert` 值拷贝自动透传
116. [x] `internal/model/model.go`：`Resource.Persona JSONField`（jsonb）
117. [x] `internal/store/resource_store.go`：3 处（`resourceUpdateColumns`、`resourceFromEntry`、`entryFromResource`）映射 persona

### 3. Channels
118. [x] `internal/channels/types.go`：领域类型 + `Store` 端口（`List/Get/Create/Update/Delete/RecordDelivery/ListDeliveries`），`SigningKeyEnv` 仅存环境变量名
119. [x] `internal/channels/verify.go`：`Verify(kind, body, r, signingKeyEnv)` 按 kind 选 Slack(`X-Slack-Signature` v0 HMAC)、HMAC(`v0:ts:body`)、Telegram(`X-Telegram-Bot-Api-Secret-Token`)；5 分钟重放窗；常量时间比较；错误码 `CodeChannel*`
120. [x] `internal/store/channels_store.go`：`NewChannelsStore(db)` 实现 `channels.Store`；`RecordDelivery` 用 `OnConflict{DoNothing}` 返回 `(false,nil)` 去重
121. [x] `internal/handlers/channels.go`：`GET/POST /api/channels`、`GET/PUT/DELETE /api/channels/{id}`、`GET /api/channels/{id}/deliveries`（`tasks:read`/`tasks:write`）；`POST /api/channels/{id}/webhook` **public**，走签名校验 + `external_ref` 去重 + `mentionsOf` → `Hub.Send` 委派进 thread；`channelsReady` 在禁用/无 store 时返 503 `CodeChannelDisabled`
122. [x] `internal/handlers/listen.go` + `listen_test.go`：`Listeners()` 与 `probes` 同步新端点（含 public webhook）

### 4. Connectors 审批网关
123. [x] `internal/hub/orchestrator.go`：`Hub.ParkConnector(ctx, resourceID, action)` 建任务并置 `input-required` + `SetPending(task.ID, "approved")`
124. [x] `internal/handlers/connectors.go`：`GET /api/connectors`（`resources:read`）、`PUT /api/connectors/{id}/policy`、`POST /api/connectors/{id}/actions`、`GET /api/connectors/{id}/actions`（`resources:write`/`read`）；off→403 `CodeConnectorPolicyOff`、ask-first→`ParkConnector` 202、allowed→`Hub.Send` 200

### 5. Speech / 语音
125. [x] `internal/adapter/speech.go`：确定性 mock STT/TTS（无网络/子进程），`Transcribe`(crc32 派生文本)/`Synthesize`(8kHz 单声道 16-bit WAV)；真实对接标 `TODO(real)`（M23 已实现 `speech_openai.go`）
126. [x] `internal/config/config.go`：新增 `ChannelsEnabled`/`SpeechMode`/`AudioMaxBytes`（`Load` 默认 `16<<20`，`Validate` 对 0 兜底为默认）；`AGENTHUB_CHANNELS_ENABLED`/`AGENTHUB_SPEECH_MODE`/`AGENTHUB_AUDIO_MAX_BYTES`
127. [x] `internal/handlers/speech.go`：`POST /api/threads/{id}/audio`（`tasks:write`）；自建 `http.MaxBytesReader` + `multipart.Reader`(`8<<20`)；STT→`Threads.AddMessage`(`origin='voice'`)→委派→TTS 音频作首个 `PartTypeFile` artifact（`a2a.FileContent.Bytes` 内联 base64）
128. [x] `internal/store/threads_store.go`：`thread_messages.origin` 列读写（添加消息时透传 `m.Origin`）

### 6. 装配与验证
129. [x] `internal/handlers/handlers.go`：`Deps` 增 `Channels channels.Store`；注册全部新路由
130. [x] `cmd/agenthub-server/main.go`：`channelsStore := store.NewChannelsStore(db)` 注入 `deps.Channels`
131. [x] `go build ./...`、`go vet`、`go test -race ./...` 全绿；`gofmt` 无差异

132. [x] `internal/channels/deliver.go`：`Deliver(ctx, ch, body)` 出站投递——经 `netutil.ValidateURL`(仅 https) + `netutil.SafeClient`(SSRF 安全、不跟随重定向、限长) 把消息 POST 到 `config.target_url`，回显 Provider 原始响应（状态码 + ≤512B 截断体），不重试、不缓冲；失败映射 `CodeDeliveryFailed`。
133. [x] `internal/handlers/channels.go`：新增 `POST /api/channels/{id}/deliver`（`tasks:write`，通道须 `Enabled`），调用 `channels.Deliver` 并把出站结果记为 `direction=outbound` 的 `ChannelMessage`；`handlers.go` 注册该路由，`listen.go`/`listen_test.go` 同步条目与 probe。
134. [x] `internal/handlers/handlers.go` + `speech.go` + `cmd/agenthub-server/main.go`：将语音引擎以 `Deps.Speech adapter.Speech` 注入（修正此前「直接引用 `adapter.DefaultSpeech` 包级变量」的设计偏差）；`main` 注入 `adapter.DefaultSpeech`，handler 改用 `d.Speech`，单测仍可经零值 `Speech{}`（确定性 mock）运行。

## M4 — eMudhra / emSign 证书私钥泄露响应（2026-10）

背景：eMudhra(emSign) 8 张中间 CA 私钥极弱（P-384 私钥标量 <256），可被反推伪造任意域名证书；
Go/Python/Node/Bun/Rust(webpki-roots) 等自带信任库需升级。站点证书（如部署用 Let's Encrypt）不受影响，无需重签。

### 1. Go 后端 / operator
- `go.mod`：`go 1.27` → `go 1.27.3`（强制构建工具链携带 `crypto/x509` 对 8 张 emSign 中间证书的硬编码封禁）。
- `operator/go.mod`：`go 1.27.0` → `go 1.27.3`。
- `Dockerfile`：构建镜像 `golang:1.27-alpine` → `golang:1.27.3-alpine`；运行时 `alpine:3.21` 已自带 `ca-certificates`（出向 TLS 依赖，更新后移除 emSign 链）。
- `operator/Dockerfile`：构建镜像 `golang:1.27-alpine` → `golang:1.27.3-alpine`（运行时 distroless 自带 CA 包，由 Google 维护）。

### 2. 前端 / 开发镜像（Bun）
- `Dockerfile`：`FROM oven/bun:1-alpine AS web-build` → `oven/bun:1.4.4-alpine`（Bun 1.4.4 修复其 TLS 信任库）。
- `docker-compose.yml`：dev `web` 服务 `image: oven/bun:1-alpine` → `oven/bun:1.4.4-alpine`。
- `web/package.json`：新增 `engines.bun >=1.4.4`，约束本地开发运行时。

### 3. 桌面端（Rust / Tauri，reqwest + rustls —— 属 **agentbuddy** 仓）
- `desktop/src-tauri/Cargo.toml`：显式固定 `webpki-roots = "1.0.10"`（Rust 信任库在 1.0.10 移除 emSign 根；桌面环回代理 SSE/HTTP 出向校验依赖它）。该仓此前无 `Cargo.lock`，首次构建须解析到 ≥1.0.10。**本仓无 Rust 代码、无 `desktop/`，此处仅记录同批响应在另一仓的落点。**

### 4. 检测与验证
- 新增 `scripts/check-emudhra.sh`：离线按 emSign 根（信任锚）指纹扫描 CA bundle，规避前向/拦截代理造成的在线探测假阳性。
- 构建后核验：`docker run --rm <agenthub-image> scripts/check-emudhra.sh /etc/ssl/certs/ca-certificates.crt`。

## M5 — Agent 能力端点（F10–F16 服务端脚手架，已落地）

背景：配合 agentbuddy `requirements.md` 的 F10–F16 标杆特性分析，agenthub 侧落地服务端契约
（迁移 `017/018/019`、机器码、computers/schedules/knowledge 端点、Listeners/probes/`store_test` 同步）；
真实计算机控制 / 调度引擎 / 向量检索统一标 `TODO(real)`，首版为确定性 mock。不新增权限码
（复用 `resources:*` / `tasks:*`），新端点全部落在 `/api` 前缀下（桌面壳环回代理自动覆盖）。

### 1. 迁移（幂等，接 `016` 之后）
- [x] `migrations/017_computers.sql`：`computers`（agent_id, kind∈browser/shell/screen, session_ref, status, last_action, created_at），`IF NOT EXISTS`。
- [x] `migrations/018_schedules.sql`：`schedules`（goal, trigger, cron_expr, enabled, next_run, owner, last_run_at, last_status）。
- [x] `migrations/019_knowledge.sql`：`knowledge`（agent_id, chunk_text, source_ref, created_at），mock RAG。
- [x] `internal/store/store_test.go` 迁移顺序测试（`want` 切片）追加 `017/018/019`。

### 2. 领域与持久化（依赖倒置）
- [x] `internal/model/computers.go` / `schedules.go` / `knowledge.go`：GORM 模型 + `JSONField`。
- [x] `internal/computers` / `internal/schedules` / `internal/knowledge`：类型 + `Store` 端口（镜像 channels 模式）。
- [x] `internal/store/computers_store.go` / `schedules_store.go` / `knowledge_store.go`：GORM 双模实现（`NewComputersStore` 等）。

### 3. 服务层与端点
- [x] `internal/httputil/json.go`：新增 6 个 `Code*`（computer/schedule/knowledge/skill）；`WriteErr` 映射状态（404/403/400/503）。
- [x] `internal/handlers/computers.go`：`GET/POST /api/computers`、`GET /api/computers/{id}`（mock 适配器）。
- [x] `internal/handlers/schedules.go`：`GET/POST /api/schedules`、`PUT/DELETE /api/schedules/{id}`（mock 调度器复用 hub）。
- [x] `internal/handlers/knowledge.go`：`GET /api/knowledge`（mock RAG 检索 + 技能蒸馏触发点记录）。
- [x] `internal/handlers/handlers.go`：`Deps` 增 `Computers/Schedules/Knowledge`，注册 9 条 `/api` 路由。

### 4. 路由发现同步
- [x] `internal/handlers/listen.go` `Listeners()` 追加 9 个端点；`listen_test.go` `probes` 同步（被 `TestListenersCoverRoutes` 兜底）。

### 5. 装配与验证
- [x] `cmd/agenthub-server/main.go`：注入三个新 store 到 `Deps`。
- [x] `go build ./...`、`go vet`、`go test -race ./...` 全绿（含 `TestEmbeddedMigrationsAreOrderedAndIdempotent`、`TestListenersCoverRoutes`）。

## M6 — 调度器（Router 层，已落地）

背景：把 F13 的 mock 调度器换成真正的双层调度（Router 层判定 + Worker 层执行）。新建 `internal/router`
包，遵守「单一写者 / 状态在事务内、外部动作在提交后 / 命令与事实分离」三条纪律；不实现 Effects 持久队列
与 Outbox（Passes 提交后同步驱动 + 单飞 + 幂等重放替代）；cron 复用 `backup.ParseCron` 而非新增依赖；
开关默认关闭，`Deps.Router == nil` 时全线 503 且线程入口保持原直发路径。不新增权限码。

### 1. 领域与端口（零外部依赖）
- [x] `internal/router/types.go`：`Trigger`/`Disposition`/`Thread`/`Subscription`/`Ticket`/`Assignment`/`Decision`/`Event`/`Stats` + 枚举校验 + `TriggerQuery`/`TicketQuery` + 6 个哨兵错误。
- [x] `internal/router/ports.go`：`Store`/`Assessor`/`Executor`/`Clock` 端口（由消费方定义）。
- [x] `internal/router/memory.go`：内存 `Store`（与 GORM 实现同语义，单测零外部依赖）。

### 2. 持久化
- [x] `internal/model/router.go`：8 张表的 GORM 模型（jsonb 列复用既有 `JSONField`）。
- [x] `migrations/020_router.sql`：`router_triggers`/`threads`/`subscriptions`/`tickets`/`assignments`/`decisions`/`policies`/`events`，全 `IF NOT EXISTS` + `(source, dedupe_key)` 与 `(disposition, next_due)` 索引。
- [x] `internal/store/router_store.go`：`NewRouterStore` 实现 `router.Store`；`store_test.go` 的 `want` 切片追加 `020_router.sql`。

### 3. Engine（单写者）
- [x] `internal/router/engine.go`：`Intake`（去重 + 过滤 + 扇出）/ `EvaluateDue` / `Route` / `Bind` / `Unsubscribe` / `Handback` / `CloseTicket` / `Prune`，只写库并返回待执行意图。
- [x] `internal/router/filter.go`：程序层四来源 × `off|candidate|request_only` × 白名单 × `@提及` × 关键词 × 静默时段 × 自回显抑制。
- [x] `internal/router/assess.go`：`RuleAssessor` + `LLMAssessor`（`adapter.ModelRouter`，严格枚举解析，逐条回退规则）。
- [x] `internal/router/compose.go`：工单简报拼装（正文截断 + 最近 N 条 + 关联 ID）。

### 4. 节拍与执行
- [x] `internal/router/passes.go`：节拍单飞 + `Kick()` 请求合并 + panic 隔离 + 健康计数。
- [x] `internal/router/executor.go`：`HubExecutor`（`hub.Send`/`hub.Resume` + 槽位信号量 + `input-required → waiting` + 退避重试）。
- [x] `internal/router/bus.go`：有界事件扇出（慢订阅者丢最旧帧）+ `since` 回放。
- [x] `internal/router/service.go`：对外门面（`Run`/`Stop`/`Stats`/列表/`Cancel`/`Handback`/`Unsubscribe`/`Kick`/`Policies`/`Inject`/`Subscribe`）。

### 5. 控制面与入口
- [x] `internal/httputil/json.go`：新增 `router_ticket_not_found`/`router_trigger_not_found`/`router_thread_not_found`/`router_ticket_closed`/`router_handback_exhausted`/`router_policy_invalid`/`router_resource_unset` 与状态映射。
- [x] `internal/handlers/router.go`：12 个 `/api/router/*` 端点 + SSE；`routerReady` 闸门返回 503 `feature_unavailable`。
- [x] `internal/handlers/handlers.go`：`Deps.Router` + 注册 12 条路由（`tasks:read`/`tasks:write`）。
- [x] `internal/handlers/listen.go` / `listen_test.go`：`Listeners()` 与 `probes` 同步 12 条（不得 404）。
- [x] `internal/handlers/threads.go` / `channels.go`：`Deps.Router != nil` 时改走 `Intake`，否则保留直发 `Hub.Send`。
- [x] `internal/handlers/schedules.go`：`POST /api/schedules/{id}/run` 立即触发；cron 非法返回 `schedule_invalid`，mock 注释删除。
- [x] `internal/schedules/cron.go`：`NextRun`/`ValidateCron`/`Advance`（复用 `backup.ParseCron`）。

### 6. 装配、配置与验证
- [x] `internal/config/config.go`：10 个 `AGENTHUB_ROUTER_*` 配置项 + `Validate()` 边界（interval>0、batch 1..100、tickets 1..64、attempts 1..10、ttl/prune>0、assess mode 枚举）。
- [x] `cmd/agenthub-server/main.go`：建 Store → `router.NewService` → 条件 `Run(ctx)`；关闭时序为 `Service.Stop()` → `Hub.Close()` → `store.Close`。
- [x] 单测：`engine_test.go`/`filter_test.go`/`assess_test.go`/`passes_test.go`/`executor_test.go`/`cron_test.go`/`router_test.go` + `tests/router_e2e_test.go`（内存端到端）。
- [x] `go build ./...`、`go vet ./...`、`go test ./...` 全绿。

### 7. 文档
- [x] `docs/docs-content.js` + `docs-copy.js`（13 语）：新增「调度器」分组与 14 条端点行、路由错误码；`bun scripts/gen-docs-md.mjs` 重生成 `docs/docs.md` / `docs/docs_cn.md`（**不手改生成物**）。
- [x] `README.md` / `README_cn.md`：「调度器（router）」章（双层职责、两级过滤、订阅直通、节拍、开关与配置）。
- [x] `AGENTS.md`：`internal/router`、`internal/schedules`、`handlers/router.go`、`020_router.sql`、持久化表与错误码映射。
- [x] `requirements.md`：§1.5 范围、§4.2 端点、§5.1 错误码、§10 调度器契约（数据模型/行为/安全/配置/验收）。

## M7 — 收敛项（错误码映射守卫与语音体积上限，已落地）

背景：审查 `internal/httputil` 覆盖率（76.0%）时发现两处隐患——`WriteErr` 的状态映射表没有任何兜底测试，
语音端点又把「超限」与「格式不支持」混答成 400。行为变更仅一处：超限上传由 400 `audio_unsupported`
改为 413 `audio_too_large`。不新增错误码，不新增依赖。

### 1. `WriteErr` 映射穷举守卫
- [x] `internal/httputil/httputil_test.go`：新增 `declaredCodes`，用 `go/parser` 解析 `json.go` 收集全部
  `Code*` 常量；`TestWriteErrMapsCodesToStatus` 的期望表必须与常量集**双向**一致——新增码未登记、
  表格残留已删码、重复登记、期望状态不符，四种情况均失败（已用临时常量验证守卫确实会红）。
- [x] 期望表按 400/401/403/404/405/413/429/500/502/503 分组，并显式把 11 个「由 handler 直接
  `WriteError` 写出、`WriteErr` 不产出」的码钉成 500，将这一降级行为写成文档而非隐患。
- [x] `internal/httputil/json.go`：`Decode` 删除与尾随 `return` 完全相同的 `io.EOF` 分支（连带去掉 `io` 导入）。

### 2. 语音体积上限语义
- [x] `internal/handlers/speech.go`：新增哨兵 `errClipTooLarge` 与 `isBodyTooLarge`；`readFirstFile`
  在 `NextPart` 与 `ReadAll` 两处把 `*http.MaxBytesError` 归一化为超限（`MaxBytesReader` 常在
  multipart 填缓冲时就触发，只判 `ReadAll` 会漏掉整类请求），handler 回 413 `audio_too_large`。
- [x] `internal/handlers/speech_test.go`：拆成 `TestThreadAudioRejectsAnEmptyClip`（400）与
  `TestThreadAudioRejectsAnOversizedClip`（413 + 机器码断言）；上限取 `4<<10`、片段 `8<<10`，
  避免旧用例的 `8` 字节上限把任何 multipart 信封都算作超限。

### 3. 验证
- [x] `go build ./...`、`go vet ./...`、`go test ./...` 全绿。
- [x] `internal/httputil` 覆盖率 76.0% → 91.5%；余下未覆盖仅 `WriteJSON` 的编码失败分支与
  `sse.go` 的 KeepAlive 写错误分支，两者都需构造失败 writer 才能触发。

## M8 — /docs 屏与 docs/*.md 补齐沙盒端点（文档同步，2026-11）

背景：`/docs` 屏已有「执行沙盒」概念章节（`sectionSandbox` + 7 层隔离表），但 HTTP 端点表里
**没有任何 `sandbox*` 行**，通道投递重试 `POST /api/channels/{id}/deliveries/{did}/retry` 也缺失；
错误码表同样停在调度器那一轮，`channel_*` / `connector_*` / `audio_*` / `sandbox_*` 全部未登记。
两者都由 `docs-content.js` + `docs-copy.js` 渲染，因此一次修复即可同时更新 `/docs` 屏与
`docs/docs.md` / `docs/docs_cn.md`。

### 1. 机器数据（`web/src/lib/docs-content.js`）
- [x] `endpointGroups`：`capabilities` 与 `router` 之间新增 `sandbox` 分组（`groupKey: 'groupSandbox'`）。
- [x] `httpEndpoints`：新增 15 条 —— `GET /api/sandboxes`、`GET /api/sandboxes/{id}`、
  `GET /api/sandboxes/stats`、`GET /api/sandboxes/events`、`POST /api/sandboxes/{id}/exec`、
  `POST /api/sandboxes/{id}/renew`、`DELETE /api/sandboxes/{id}`、`GET /api/sandbox-providers`、
  `POST /api/sandbox-providers/refresh`、`GET /api/sandbox-nodes`、`POST /api/sandbox-nodes`、
  `DELETE /api/sandbox-nodes/{id}`、`POST /api/sandbox-nodes/{id}/heartbeat`、
  `GET /api/sandbox-nodes/{id}/jobs`、`POST /api/sandbox-nodes/{id}/jobs/{job}`；权限与请求/响应
  形状逐条对齐 `handlers.go` 与各 handler 的实际读写（`GET|POST jobs` 用 `tasks:write`，
  其余 lease 路由 `resources:read|write`）。
- [x] `httpEndpoints`：补 `POST /api/channels/{id}/deliveries/{did}/retry`（`tasks:write`，无请求体，
  502 `delivery_failed` 后回执仍可重试）。
- [x] `errorGroups`：补齐 `channel_payload_invalid` / `connector_action_denied` / `audio_unsupported` /
  `sandbox_unknown_provider`（400），`channel_signature_*` / `channel_timestamp_expired`（401），
  `channel_disabled` / `connector_policy_off` / `sandbox_disabled` / `sandbox_policy_denied`（403），
  `channel_not_found` / `delivery_not_found` / `connector_not_found` / `sandbox_not_found`（404），
  `delivery_not_retryable` / `sandbox_unsupported` / `sandbox_lease_lost`（409），`audio_too_large`（413），
  `delivery_failed`（502），`speech_disabled` / `sandbox_node_offline`（503）；新增 `415`
  （`audio_unsupported`）、`422`（`audio_transcribe_failed`）、`429`（`account_locked`、
  `sandbox_limit_reached`）、`504`（`sandbox_timeout`）四行。

### 2. 文案（`web/src/lib/copy/docs-copy.js`，13 语）
- [x] 新增 `groupSandbox` / `nounSandboxes` / `nounSandboxProviders` / `nounSandboxNodes`、
  12 个 `epSandbox*` 与 `epChannelRetry`，共 14 键 × 13 语；可复用 `verbList`/`verbGet`/`verbDelete`
  的端点只加名词，避免同一句话译 13 遍。

### 3. 守卫与生成
- [x] `web/tests/docs-content.spec.js`：新增两条 —— 每条 `httpEndpoints` 的 `descKey`/`nounKey`
  在 13 语均可解析；每个 `endpointGroups` 都有标题且至少一条端点、每条端点的 `group` 都已声明。
  缺失端点正是此前静默漏掉 15 行的原因，故把「键能解析」变成断言。
- [x] `bun scripts/gen-docs-md.mjs` 重生成 `docs/docs.md`（en）与 `docs/docs_cn.md`（zh），
  两份文件均出现 `### Execution sandboxes` / `### 执行沙盒` 与 16 条新行；生成物不手改。
- [x] 法语 `epSandboxProviderRefresh` 初稿含 `redémarrage`，被 `style.spec.js` 的色相词守卫
  判为独立单词 `red`（`é` 构成词边界），改写为「sans avoir à relancer le serveur」。
- [x] `bun run test` 17 文件 / 303 用例全绿。

## M9 — Web 渲染检查（impeccable，已完成）

### 1. 工具与门禁
- [x] `web/package.json` 新增 `audit`（源码级 `impeccable detect src index.html`）与
  `audit:live`（`http://localhost:5173`），devDependency 精确固定 `impeccable: 4.9.1`；
  `bun install` 刷新 `web/bun.lock`，不使用 `@latest`。
- [x] 新增 `web/.impeccable/config.json`（关闭遥测）；`.gitignore` 忽略缓存与报告、保留共享配置。
- [x] `Makefile` 新增 `web-audit`（依赖 `web-install`）；CI `web` job 在 Vitest 之后新增
  `bun run audit` 门禁。源码扫描无需浏览器，元素级检查仍由本地 live scan 覆盖。

### 2. 扫描与修复
- [x] 源码级扫描 0 finding；浏览器 live 扫描覆盖登录态各屏。修复输入框 placeholder 的默认
  `#757575`（3.9:1）→ `--text-2`；`--text-3` 暗色 `0.44 → 0.55`、亮色 `0.52 → 0.6`，
  满足 WCAG AA。
- [x] trace 屏去掉卡片套卡片：新增 `.trace-detail` 容器，让时间线卡片、续答表单与产物卡片并列。
- [x] `.state-dot.unhealthy` 去掉重复条纹渐变（slop tell），改为实心灰 + 快脉冲；docs 屏
  `.note` 限宽 75ch + `text-wrap: pretty`、`.dim` 限宽 66ch 并允许换行；复扫 0 finding。

### 3. 文档
- [x] `AGENTS.md` / `README.md` / `README_cn.md` / `requirements.md` / `releasenotes*`
  同步 impeccable 工作流、固定版本与本次 UI 修复。

## M3 — 后续项（当前剩余）

94. [x] 真实适配器落地：model（OpenAI 兼容端点 + 回退链，M2-64/65）、agent（Agent Card + `message/send`
     或 `message/stream`）、mcp（Streamable HTTP JSON-RPC）、skill（本地/远端手册解析）、
     custom（受限 schema 分派）、speech（OpenAI 兼容音频端点）、cli（租约沙箱内 `exec`，沿用白名单/超时/截断）。
     第七轮（M23）已补齐 agent / model 的**流式**输出、skill 手册、custom 分派与 speech 真实端点；
     剩余 `TODO(real)` 只属 MCP **stdio 子进程**、沙箱 `egress_allowlist` 的 egress sidecar 与向量检索
95. [x] pushNotification 真实回调（`hub.HTTPNotifier`：https-only + SSRF 白名单 + HMAC-SHA256 签名 +
     `(taskId, state)` 一小时去重 + 留痕落 `push_records`；未配置 `AGENTHUB_PUSH_SECRET` 时仍是只留痕的 mock）
96. [ ] 多实例联邦：Agent Network（跨 agenthub 的 Agent Card 聚合与路由）
97. [ ] eval 钩子接评测编排（**仍不产出分数**；缺凭据 skip 并写 reason）
98. [ ] 控制台增强：拓扑时间窗口持久化、任务筛选与分页、artifact 下载
99. [ ] 目录侧剩余项（对照 README「AWS Agent Registry 特性对比」的「剩余差距」）：语义检索走外部检索源接入
     （批量读 + 列表分页已由 M24 落地，全量 API 调用审计留痕已由 `requirements.md` §1.7 落地）
100. [ ] 覆盖率后续项：`internal/auth` 的 OAuth `Exchange`（端点为常量，需可注入才能离线断言）、
     `internal/backup` 的 `copy.go` / `pgdump.go`（需真实 PostgreSQL 与 `pg_dump` 客户端）

## M4 — 完整度补齐（2026-11-02，对照《agenthub + agentbuddy 完整度评估》§6）

### 1. 沙盒出网语义（D1）
- [x] `sandbox.GrantsNetwork(profile)` 成为「给不给网」的唯一判定：只有 `bridge` / `platform` 返回 true，
      `none` 与 **`egress_allowlist` 都返回 false**。
- [x] `bwrap.go`：`--share-net` 只在 `GrantsNetwork` 为真时出现（此前 `egress_allowlist` 落进给网分支，
      等于把宿主机整个网络交给沙盒）；`Describe().Network` 移除 `NetworkAllowlist`。
- [x] `docker.go`：改用同一判定，`platform` 对齐为守护进程默认网络（此前只有 `bridge` 给网），
      `Describe()` 同样不再宣称 allowlist。
- [x] `types.go` / `requirements-sandbox.md` §2.1：写明词表保留、名单需 egress sidecar（`TODO(real)`）才生效。
- [x] `providers_test.go`：四值 × 两 provider 的参数矩阵 + 「descriptor 不卖自己没有的能力」两条用例；
      `policy_test.go` 补 `GrantsNetwork` 用例。

### 2. RLS 可执行断言（D3）
- [x] 新增 `tests/rls_test.go`：`DATABASE_URL` 未设即 skip；**必须** `store.OpenOptions{RLSEnforce: true}`
      （零值会 `relaxRLS`，否则整份文件假绿）。
- [x] 结构层：8 张表 `ENABLE + FORCE` 与 10 条策略名（`tasks_owner_access` … `audit_log_retention`）逐一断言。
- [x] 行为层：无身份 / 空身份 → 0 行；本人 → 自己的行；他人 → 0 行；`bypass` / `system` → 全量；
      审计表「普通请求不可见、审计员可读不可写、只有 `retention` 能删」。
- [x] `022_task_ownership.sql` 的子表 owner 继承触发器逐表断言（`task_artifacts`/`task_spans`/`task_pending`/
      `task_push`/`events`）；`knowledge` 按 owner 隔离；仓库路径（`identity.With` + `TaskRepository`）闭环。
- [x] `tests/integration_test.go` 的注释从「空承诺」改为指向真实文件与 gating 方式。

### 3. 机器码文案与沙盒策略表单（D5/D6）
- [x] `errors.js` 补 38 个码（channel / delivery / connector / audio / speech / computer / schedule /
      skill / router / sandbox / account_locked / feature_unavailable）；顺带补上此前遗漏的 4 个
      （`invalid_health` / `invalid_transport` / `unknown_kind` / `no_resource_available`），
      现在 **104 个机器码 ↔ 104 个文案键**一一对应，13 语全译。
- [x] `errors.spec.js`：新增「新码可本地化」与「`CODE_KEYS` ↔ `errorsCopy.en` 双向键集一致」两条守卫。
- [x] 新增 `lib/copy/sandbox-copy.js`（13 语，27 键）与 `lib/sandbox-form.js`（纯函数：trim / 数字 / 三态 /
      列表 / 词表校验 / 空对象删除），`ResourceKindForm.vue` 增加「执行沙盒」分区（仅 `agent`/`mcp`/`cli` 渲染；
      `readonly_root` 三态；`network=egress_allowlist` 时直接提示「当前按断网执行」）。
- [x] `docs-content.spec.js` 钉住 132 条端点、`sandbox` 15 条、`router` 14 条、`collaboration` 20 条。
- [x] `sandbox-form.spec.js`：正常路径 + 非法值/清空/词表外取值 + 13 语文案覆盖。

### 4. hub 覆盖率（82.4% → 91.0%）
- [x] `internal/hub/coverage_test.go`：`SendAs`/`StreamAs`、`scopeOf`（ticket/contextID/默认）、
      `ResolveResource`（三种选择键、kind 回退、空注册中心、无注册中心）、`lastUserText`、
      `transitionError`/`isNotFound`、`Events` 仓库失败、`notifyPush` 四重早退、`TaskStore` 读失败降级。
- [x] `HTTPNotifier` 真实投递路径：签名头可由接收端用同一份 body 复算、`(taskId,state)` 去重、
      `Reset` 清缓存、peer 5xx 与传输失败都只留痕、`http://` 目标在拨号前被拒、nonce 随机与
      `markSeen` 的过期清扫。

### 5. Persona 控制台字段（F10 / F14.4 服务端契约）
- [x] `registry.Persona` 增加 `role` / `instruction` / `mbti` / `avatar_ref` / `knowledge_ref`
      （与 agentbuddy 表单字段名一致），全部 `omitempty`，老记录序列化不变，无迁移（复用
      `resources.persona` jsonb）。
- [x] `normalizePersona`：标签 ≤256、`instruction` ≤4096（`maxInstructionLen`）、MBTI 按 16 型白名单
      （`NormalizeMBTI`，非法值清空而不是入库）、整体为空归 nil；`registry_test.go` 覆盖含
      `knowledge_ref` 的往返与「只有知识绑定」两条。
- [x] F14.4：`handlePostThreadMessage` 的 `personaKnowledge` 按每个被提及 agent 的
      `knowledge_ref` 读取 `knowledge` 片段并前置到本次运行 prompt；不写会话消息，语料不可读时
      静默跳过（`threads_api_test.go` 覆盖正常与 store 失败两条）。

### 6. 规格回填（D8）
- [x] `requirements.md` §1.1 适配器现状改写成「真实路径 + 回退 mock」；§1.2 范围外移除已落地的
      真实 CLI 与 MCP Streamable HTTP，只留 stdio 子进程、流式输出与 speech/custom 的 mock；
      §1.4 Persona 段落对齐 `avatar_ref` 与归一化规则。
- [x] `task.md`：「66 条 HTTP 路由」→ 132 条（17 分组）；M3 的 94/95 勾选并写清真实边界。
- [x] `internal/adapter/connector.go` 头注释经核对已准确（不再是「only mock」），无需改动；
      `internal/handlers/schedules.go` 的过时 `TODO(real)` 已不存在（现为正常注释）。
- [x] `README.md` 沙盒表把 Console 行拆成 **API** 与 **Console** 两行（交互式控制台在 agentbuddy
      的 `ComputersView`），并补一行 Network 语义；`task-sandbox.md` S8 的两条声称（`sandbox-copy.js`、
      `ResourceKindForm` 沙盒区块 + 错误码 13 语）本轮之后与代码一致。

## M9 — 服务端与 web 覆盖率补强（2026-11-02，测试为主）

### 1. 服务端逐包抬升
- [x] `handlers` 73.7% → 76.2%：新增 `capabilities_test.go`（schedules 五个端点的 CRUD、未知 id、
      无 store 时整组 503；computers 删除的正常路径、不存在、他人卡片按 404 隐藏、带租约且
      `Terminate` 失败仍删卡片、无 store 503）与 `channels_extra_test.go`（投递回执列表、`itoa` 与
      `strconv` 对拍、`delegateThread` 的调度器/扇出/提及过滤/线程缺失、`redirectWithCode` 与
      `authCodeOf` 全分支）。参与者按**资源 id** 命名、`Registry.Get` 亦按 id，此前测试未触及这点。
- [x] `channels` 71.4% → 82.5%：`Deliver` 的无主机、拨号期拒绝私网、死域名、已取消 context、
      非字符串 `target_url` 五条失败路径（`https` 之外的写法在拨号前就被 `ValidateURL` 拦下）。
- [x] `router` 82.2% → 84.5%：门面访问器（`Engine`/`Bus`/`Resource`/`Clock`/`Kick`/`Live`/`GetTicket`）、
      `Disposition.Settled` 与 `DecisionKind.Disposition` 词汇表、`MemoryStore.SeedPolicy` 的写入与覆盖；
      `eval_apply_test.go` 覆盖 `apply` 的 attach（属主仍在则绑定、已关闭则重建工单）、三类不建单裁决、
      词表外裁决，以及 `ownerOf` 只认属主订阅（context-only 不算）。
- [x] `registry` 88.0% → 91.5%：`Kind.Valid`、`fieldError.Error/FieldOf`、`SandboxConfig.Profile`
      （nil 与全字段拷贝）、`EffectiveArgsPolicy` 六种组合、`validateSandbox` 全部拒绝项（含
      「未知 network 归一为 none 而非报错」），`WithSandboxChecker` 四条路径（查/不查/拒绝/未注入）。
- [x] `auth` 81.4% → 84.5%：`OAuthProviders`、`BeginOAuth`（state/verifier 新鲜、PKCE challenge 与
      redirect_uri 断言、未配置与无授权端点都返回 `ErrOAuthNotConfigured`）、`CompleteOAuth` 未配置；
      删除从未被调用的 `ProviderConfig.scopes`（与 `scopeString` 重复）。
- [x] `secure` 80.5% → 87.8%：密文非 base64 / 短于 nonce / 被篡改 / 错密钥，以及 `rand.Reader` 失败时
      加解密返回错误而不是空串（空串会被误读成「这一列本来就是空的」）。

### 2. 顺带修掉的真实缺陷
- [x] `router.MemoryStore.SeedPolicy` 原先只做结构体浅拷贝，`Allow`/`Keywords` 仍与调用方共享底层
      数组，调用方改一个元素就能在引擎不知情时放宽白名单；现改为写入即复制，
      `TestMemoryStoreSeedPolicyCopiesThePolicyIn` 钉住「播种后再改原结构不影响存储」。

### 3. web
- [x] 新增 `tests/api-stream.spec.js`：`streamTask`（正常帧、error 帧解包、坏 JSON 继续读、拒绝时
      `stream_unavailable`、body 缺失、abort 后 cancel）、`subscribeTaskEvents`（四种帧、路径转义、
      dispose 关闭、坏帧只记日志）、`saveBlob`（点击临时链接触发下载并释放 object URL）、
      `request` 的 204 / 非 JSON / 无 code 三条边界。
- [x] 新增 `tests/use-dismiss-dom.spec.js`：用手写 renderer + document 桩驱动 `useEscape` 的挂载/卸载、
      单一全局监听、栈顶优先、`ref`/函数/布尔三种 active、无 document 时不炸。
- [x] 新增 `tests/use-copy-dom.spec.js`：无 navigator 时回退 en、URL 优先于存储、`setLang` 落盘并镜像
      `<html lang|dir>`（ar → rtl）、未收录语言回退 en、无 window 时仍返回规范码。
- [x] `store.spec.js`：部分载荷的空默认值、无 code 的拒绝记为 `internal_error`、13 个动作的失败路径表
      （返回值 + `errorCode`）、`update` 成功路径。
- [x] `auth-store.spec.js`：`revokeSession` / `revokeUserSessions` 的成功与失败，并断言只有前者重载列表。
- [x] 零碎分支：`autoContinue` 遇未知策略返回 false、`hreflangFor` 未知码透传、`applyList` 的
      `undefined`/`null` 读作空列表、`passwordBytes` 的 `undefined` 记 0 字节、`applyText` 保留非字符串。
- [x] 结果：**21 文件 / 408 用例**，语句 99.85%、分支 95.19%、函数 98.51%
      （基线 18 文件 / 335 用例，98.59% / 91.66% / 93%）。

### 4. store：写后重读的失败回传（行为变更）

补用例时暴露的真问题：`update` 等动作在写入成功后调用 `refreshResources()`，而 `refreshX` 把失败
吞进 `errorCode`，动作随后又执行 `this.errorCode = ''` 并返回 `true`——**保存成功但列表没刷新**
会显示为成功、列表还是旧的、错误码还被抹掉。

- [x] `refreshResources` / `refreshTasks` / `refreshHealth` / `refreshRegistries` / `refreshApprovals` /
      `refreshSources` 一律返回布尔（成功 `true`，失败 `false` 且写入机器码）。仍**不抛异常**：
      多数调用点是 fire-and-forget，空白屏幕比过期列表更糟。
- [x] 新增动作内 `write(call)`：把写入的拒绝统一折算成 `errorCode` + `false`，13 处 try/catch 收敛成一处。
- [x] `register` / `update` / `remove` / `probe` / `saveRegistry` / `removeRegistry` / `saveSource` /
      `removeSource` 的返回值改为**「写入落地且列表已刷新」**：写入成功但重读失败时返回 `false`，
      错误码保留，抽屉不关闭（`errorCode` 的横幅给出的正是原因），也绝不重试写入。
- [x] `curate` 顺序读目录与审批队列，两者都要真读；成功的那次读会清空横幅，故在返回前把先失败
      的那次的码恢复（`catalogueCode || this.errorCode`），不会让第二个读把第一个的原因抹掉。
- [x] `syncSource` 的返回值仍是**同步结果本身**：重读失败时若返回 `null`，等于把服务端已报的
      imported/updated/skipped 藏起来，是第二个更大的谎；失败只体现在 `errorCode`，同样恢复被
      后一次成功读清掉的码。
- [x] `store.spec.js` 增补：「写成功但重读失败」的 8 个动作逐条断言（`false` + 码保留 + 写入只发生一次）、
      `curate` 的三种组合、`syncSource` 的结果保留、6 个 `refreshX` 的 true/false 对照。

### 5. 校验与未覆盖项
- [x] `go vet ./...` 干净；`go test ./...` 全绿，新增 53 条 Go 用例。
- [x] 本机 `go test -race` 不可用（Windows 无 cgo/gcc），已在 CI 侧补跑，不伪称已验证。
- [x] `internal/store`（3.0%）与 `internal/backup` 的 `pg_dump`/`COPY` 路径需 `DATABASE_URL`，
      仍按 skip 处理；`backup.writeArchiveHash` 依赖落盘引擎，未强测。

## M10 — CI 首次 `go test -race` 全绿修正（2026-11-02）

首次跑通的 GitHub Actions（`ci.yml`，postgres:16 服务容器 + `DATABASE_URL`）暴露四类
「本机没条件跑、因此从未被验证」的用例问题。产品代码的行为不变，改的是用例对环境的假设。

### 1. `internal/backup`：引擎选择依赖宿主机有没有装 pg_dump
- [x] `pgdump.go` 增加包级 `lookPath`（默认 `exec.LookPath`），`newPgDumpEngine` 走它；用例
      `withoutClient(t)` 把它换成返回 `exec.ErrNotFound`，`TestSelectEngineFallsBackToTheNativeEngine`
      与 `TestNewPgDumpEngineIsHonestAboutAMissingClient` 不再因 CI 镜像自带 PostgreSQL 客户端而失败
      （后者原先靠 `t.Skip` 回避，实际从未验证「没有客户端」这条路）。
- [x] 顺带把「自动选择必须落在 gonative」写死断言（原先只判 `Name() != ""`，选到 pg_dump 也算过）。

### 2. `tests`：RLS 断言连的是超级用户，等于什么都没断言
- [x] `openRLSDB` 先探测会话角色（`pg_roles.rolsuper` / `rolbypassrls`）。受策略约束的角色直接用；
      超级用户（compose 与 CI 服务的默认）则临时建 `agenthub_rls_test`（`NOSUPERUSER`、
      `NOBYPASSRLS`、无 DDL、只授 DML）并改用它重连，`current_user` 不是属主、不是超级用户，
      `026` 的策略才真正生效；建不出来时整组 skip 并提示 `scripts/provision-db-roles.sql`。
- [x] 运行期角色没有 DDL 权限时（生产形态：`DATABASE_URL=agenthub_app`），`Migrate` 失败但
      schema 已在即继续，不再把「无权限建表」当成断言失败。

### 3. 策略真生效后暴露的两条错误断言（原先被超级用户绕过）
- [x] `UPDATE tasks SET owner_id='bob'`：不是「USING 先滤掉、静默 0 行」，而是 USING 放行旧行、
      WITH CHECK 拒绝新属主 → **报错**。改为断言报错 + 行仍属原主。
- [x] `audit_log` 的 DELETE / UPDATE：策略层已把行滤掉（0 行、不报错），只有在策略不生效的连接上
      才轮到触发器抛错。改为断言「改动 0 行且内容未变」（`affectedIn`），两种收场都算通过，
      断言的是结果而不是哪一道闸先响。

### 4. 其余两条集成用例的期望与当前契约不符
- [x] `TestIntegrationResourceGrantRestricts`：仍按旧规则（「无 grant = 所有人可见」）断言，与
      `c2b5826` 的 fail-closed 改造相反。改为：持有 `resources:read` 也看不到无 grant 的记录；
      授权持有者能读能列；撤销后回到 restricted（再公开是 `visibility=public` 的独立动作）。
- [x] `TestIntegrationAPIKeyLifecycle`：用了词表里根本不存在的 `users:read` / `groups:read`，
      且 `svc.Register` 不像 `handleRegister` 那样自动授予 `role-viewer`。改为显式授予 viewer
      后断言 key 的 scope 交集（`resources:read` / `tasks:read` 保留，`backups:manage` 丢掉）；
      另把「实例所有者」显式化（`BootstrapAdmin` 提权），不再依赖「谁先注册谁就是 owner」的
      跨包时序。

### 5. 校验
- [x] `go vet ./...` 干净；`go test ./tests/ ./internal/backup/` 通过（无 `DATABASE_URL` 时集成
      用例 skip）。本机无 Docker/PostgreSQL，RLS 与其余数据库用例只能在 CI 上验证，不伪称已跑过。

## M11 — `go test ./...` 的并发迁移竞态（bug fix，2026-11-02）

第二次 CI run：RLS 与 backup 的用例全绿（M10 生效），但 `tests` 包有 5 条用例在
`openDBReal` 的第一步就挂了，全部是同一种错：

```
migrate: store: migration 020_router.sql failed:
  ERROR: duplicate key value violates unique constraint "pg_type_typname_nsp_index" (23505)
migrate: store: record migration 024_resource_visibility.sql:
  ERROR: duplicate key value violates unique constraint "schema_migrations_pkey" (23505)
migrate: store: migration 026_rls_policies.sql failed:
  ERROR: duplicate key value violates unique constraint "pg_proc_proname_args_nsp_index" (23505)
```

### 1. 根因：`Migrate` 幂等但不并发安全
- `go test ./...` 并行跑包，`internal/store` 与 `tests` 各自 `store.Migrate` 同一库。
- `CREATE TABLE IF NOT EXISTS` 不是原子的：两个会话都判定「不存在」，都去插系统目录，输的一方
  拿到 23505（表撞 `pg_type_typname_nsp_index`，函数撞 `pg_proc_proname_args_nsp_index`），
  整个迁移事务回滚；`schema_migrations_pkey` 那一条则是两边都认定某文件没跑过、抢写同一行。
- 生产同样成立：两个副本同时启动就会撞，不是 CI 专属问题。

### 2. 修复：事务级 advisory lock + 锁内复查
- `internal/store/migrate.go`：新增 `migrationLockKey`（`0x6167656e74687562`，"agenthub" 的
  ASCII 字节）；建 `schema_migrations` 先在一个持有 `pg_advisory_xact_lock` 的事务里完成
  （锁不需要表存在，因此没有先有鸡还是先有蛋的问题）。
- `applyMigration`：进入事务后先取同一把锁，再 `SELECT count(*) FROM schema_migrations` 复查；
  已被别人跑过就回滚返回 nil（不再写入）——把「判定 + 执行 + 记账」变成锁内的一步。
- 用事务级锁（`pg_advisory_xact_lock`）而不是会话级：提交/回滚即释放，不会因连接回池而泄漏成
  幽灵锁。热启动路径不变：`appliedMigrations` 预扫描命中就完全不加锁。

### 3. 校验与未覆盖项
- [x] `go vet ./...` 干净；`go test ./internal/store/ ./tests/` 通过（无 `DATABASE_URL` 时集成用例
      skip；`gofmt -l internal/store` 无输出）。
- [x] 本机无 PostgreSQL，**并发路径未经本机验证**。该竞态在 CI 里每轮都会由
      `internal/store` 与 `tests` 两个进程真实触发，绿色即证；未另写「两个迁移者并发」的用例——
      它需要临时 schema 与第二个连接池，在无库环境下无法验证，宁可留给 CI 的真实竞态。
      （已由 CI 落实：job `go — test -race` 每轮先 `-p 1` 建 schema 再并行跑测试，run `48692576755` 全绿。）
- [x] 上一轮（M10）改写的 `TestIntegrationResourceGrantRestricts` /
      `TestIntegrationAPIKeyLifecycle` 这次都止步于迁移失败，断言仍未被执行过；其期望已逐条比对
      `authz.CanAccessResource` / `VisibleResourceIDs` / `BootstrapAdmin` 与 `006_rbac.sql`
      的 viewer 权限表，需以 CI 下一轮结果为准。
      （已由 CI 落实：`go — test -race` 在真实 Postgres 上执行并通过，run `48692576755`。）

## M12 — 第四轮完整度报告 §8 收口（2026-11-02）

第四轮报告点出的第一类问题是**跨租户越权**：`schedules` / `channels` / `computers` 的列表
按 owner 过滤，但按 id 取行只认 id——任何登录用户改一个 id 就能读、改、删、投递或「立即触发」
别人的资产。第二类是同三张表没有被数据库行级策略覆盖，应用层是唯一一道闸。本轮先立闸，
再把文档与沙盒的「说了但没做」逐条改正。

### 1. 应用层 owner 作用域（8 处越权）

照抄已被验证的 `threads` 范式：**owner 提到端口签名上**，仓储侧统一走 `store.ownedWhere`：

```go
Get(ctx, id, ownerID)         // WHERE id = ? AND owner_id = ?
GetUnscoped(ctx, id)          // 仅 webhook；调用方必须自带系统身份
Update(ctx, c, ownerID)       // 精确 owner
Delete(ctx, id, ownerID)      // 精确 owner
```

语义定死：`ownerID == ""` 只匹配 `owner_id = ''` 的无主行，**不是「任意 owner」**；越权一律
返回 404（不泄露存在性）。改动面：

| 面 | 改法 |
| --- | --- |
| `handleGet/Update/DeleteSchedule` | 传 `callerID(r)` |
| `handleRunSchedule` | `router.RunSchedule(ctx, id, ownerID)`；非本人 → `ErrTicketNotFound` → 既有 404；`ActorID` 仍记该行 owner，`Meta` 增 `requestedBy` |
| `CronSource.Scan` | 列表与回写都在 `identity.With(ctx, {System:true})` 内，`Update` 传行自身的 `OwnerID` |
| `handleGet/Update/DeleteChannel`、`Deliver`、`RetryDelivery` | 传 `callerID(r)` |
| `handleListDeliveries` | **先**按 owner 取 channel 再列回执（此前完全没有归属校验） |
| `handleChannelWebhook` | `GetUnscoped` + `systemScope(r)`；验签、去重、转发不变 |
| `handleGetComputer`、创建回滚的 `Delete` | 传 `callerID(r)` |

新增 `internal/handlers/ownership_test.go` 覆盖「他人 id → 404」的每一条路径。

### 2. 数据库第二道闸：028 把三表纳入 FORCE RLS

`migrations/028_rls_policies_owned_surfaces.sql`：`channels` / `schedules` / `computers` 三表
`ENABLE` + `FORCE ROW LEVEL SECURITY`，策略 `*_owner_access` 的 `USING` 与 `WITH CHECK`
都走 `agenthub_row_visible(owner_id)`——跨 owner 的 `UPDATE`/`INSERT` 也被数据库拒绝。
受保护表因此从 8 张变 **11 张**，`tests/rls_test.go` 的表清单、策略名断言与三组新用例
（无身份看不到 / 他人看不到 / 跨 owner 写入被拒）同步更新。

`channel_messages` 有意不覆盖：回执只能经其 channel 到达，而 `handleListDeliveries` 已先做
owner 作用域的父行取数，父行就是闸门。

### 3. 认证口径对齐

`requireAuth` 改用 `Principal.Anonymous()` 判定，而不是 `PrincipalFrom(r) == nil`：前者还覆盖
「解析出了 principal 但没有 user id」这一形态，而它正是 owner 作用域下的 fail-open 入口。

### 4. 文档端点补全 + 差集守卫

- `web/src/lib/docs-content.js` 补 `DELETE /api/computers/{id}`（此前 `/docs` 屏漏项），
  `bun scripts/gen-docs-md.mjs` 重生成 `docs/docs.md`；`web/tests/docs-content.spec.js`
  的端点数 132 → 133。
- 新增 `tests/docs_endpoints_test.go`：正则抓 `handlers.go` 的 `mux.HandleFunc("METHOD PATH"`，
  归一化 `{id}` 形态后与 `docs/docs.md` 的表格行做**双向差集**——`TestEveryRouteIsDocumented`
  报漏项、`TestNoDocumentedRouteIsDead` 报幽灵条目。此后任何新路由漏文档都会直接红。

### 5. 沙盒诚实化

- `local` provider 的 `Describe().Network` 从 `[none bridge]` 改为 `[platform]`：裸子进程
  没有自己的网络命名空间，它走宿主的路由与 DNS，声明「可无网」是卖没有的能力。
- `Manager.Exec` 逐 arg 调 `sandbox.Argument(lease.Profile, arg)`（`CodePolicyDenied`）。
  CLI 连接器本来在造租约前就问过 `ArgsAllowed`，但 `Exec` 是所有调用方的唯一漏斗——
  包括 `POST /api/sandboxes/{id}/exec`，此前把调用方参数原样透传给 provider。
  默认 `ArgsNone` 下等价于「不接受任何调用方参数」，合法路径零变化。
- `AGENTHUB_SANDBOX_EGRESS_ALLOWLIST` 保留旋钮，但启动时非空即 `slog.Warn`：当前没有任何
  provider 做主机过滤，列表仍按 `none` 执行；要真正生效需要 egress sidecar。

### 6. 备份覆盖率（有库门控）

新增 `internal/backup/pgdump_client_test.go`（子进程注入密码、失败透传、超时；用
`TestMain` 之外的 helper 进程自证）与 `tests/backup_pgdump_test.go`
（`DATABASE_URL` + `pg_dump`/`pg_restore` 双门控）：`SelectEngine` 命中 pg_dump、
`Dump` 产出可读 manifest、`Restore` 往返、garbage archive 被拒。
本机（Windows，无 PostgreSQL）全部 skip，数字以 CI 为准；`internal/backup` 无库时约 57%，
有库 CI 上抬到 85% 以上——两个数字都如实记录，不合并成一个。

### 7. operator RBAC 评估与 CRD 旋钮

结论写在 `operator/README.md` / `README_cn.md`：K8s RBAC（operator 对 API 的权限）与
应用层 RBAC（14 个权限码 + 组/角色/授予）是两层正交体系，CRD 不建模后者是合理边界，
但必须写明「应用层 RBAC 在控制台配置」，否则运维会以为 CR 能声明用户权限。

真 bug 一个：`config/rbac/role.yaml`（controller-gen 产物）缺 `persistentvolumeclaims`
与 core 组 `events`，而 controller 真会 `buildPVC` + `Owns(PVC)` 并用 core events 记录事件
——非 Helm 安装开 `persistence` 就 403。已补 `+kubebuilder:rbac` 标记并对齐清单。

CRD 另补主服务有而 operator 缺的旋钮：`spec.rls{ mode, acknowledged }`、`spec.audit{…}`、
`spec.sandbox{…}`、`spec.router{…}`、`spec.migrateDatabaseURL`、`spec.legacyMethods`、
`spec.agentTimeout`、`spec.oauth.wechat`，渲染为对应 `AGENTHUB_*` 环境变量；
`rls.mode=off` 必须 `acknowledged=true`，与主服务 `Validate()` 同规则。

### 8. 校验与残余

- [x] `go vet ./...` 干净。
- [x] `go test -count=1 ./...` 全绿（本机无 PostgreSQL，集成用例 skip，属预期；
      结论区分「通过」与「跳过」）。
- [x] CI 上 `go test -race ./...` 需要 cgo；本机 Windows 未装 C 工具链，故只跑无 `-race` 版本。
      （CI 的 `go — test -race` 与 `go — restricted runtime role` 两个 job 都跑 `-race`，
      run `48692576755` 全绿。）
- [x] `tests/rls_test.go` 的三组新断言与 `tests/backup_pgdump_test.go` 需要真实数据库与
      `pg_dump`/`pg_restore`，本机（Windows，无 PostgreSQL）全部 skip。
      （CI 的 `go` / `go-restricted` job 在真实 Postgres 上执行并通过，run `48692576755`；
      本机 WSL 复验一条命令：）

      ```bash
      DATABASE_URL=postgres://agenthub_app:pw@127.0.0.1:5432/agenthub?sslmode=disable \
        go test -race -count=1 -run 'RLS|PgDump' ./tests/ ./internal/backup/
      ```

      （先 `psql -f scripts/provision-db-roles.sql` 建角色并跑过一次迁移。）
- 残余：webhook 的验签与去重语义未改；operator 的 `buildRole`（受管应用自身 Role）保持最小，不动。
  `channel_messages` / `threads` / `thread_messages` 的 `owner_id` 与 RLS 已由迁移 `029`–`031` 补齐。

## M13 — 再一轮覆盖率补强（2026-11-02，测试为主）

只加用例，不改生产代码。新增用例顺带钉死两条此前无人断言的语义：**未知 id 读 404、删 204**
（后半条已被 **M17** 反转：删除现在也回 404，那条用例随之改名改断言）。

### 1. 服务端：`internal/handlers` 76.3% → **79.4%**

- `store_failures_test.go`：给 threads / channels / computers / schedules / knowledge 五个 Store
  端口各挂一个「每次调用都失败」的假实现，跑遍 **22 条 CRUD 路由**，断言一律 5xx 且带机器码。
  这些分支以前只能靠读代码相信：一个吞掉错误的 handler 会回 200 + 空列表，界面显示「你还没有
  任何线程」，而整个功能其实是断的。
- 同文件另加两组：`TestAnUnknownIdIsANotFoundForEverySurface`（未知 id 读 404，含各面自己的码）
  与 `TestDeletingAMissingRowIsStillASuccess`（schedules / channels 删未知 id 回 204——重试不该被
  告知「你搞错了」；**该用例在 M17 中改为 `TestDeletingAnInvisibleRowIsANotFound`**）。
- `admin_edges_test.go`：管理员真会撞上的 4xx——未知用户 404、`invalid_email`、`weak_password`、
  不存在的 `status` → `bad_request`，并断言**拒绝后账户仍在原值**；另有「一次请求同时改状态与口令」
  与「删除即禁用（行必须留下）」两条复合路径。
- `resource_edges_test.go`：资源五条路由未知 id 一律 404；非法 `health` / `visibility` → 400
  （`invalid_visibility` 用 registry 常量比对）；PUT 的 body 不能改 id；连接器未知 id 404。
- `admin_store_failures_test.go`：authz 端口整体故障时，permissions / roles / groups / grants
  十二条路由全部 5xx 带码——防的是「以为删了但没删」。

### 2. web：21 文件 / **413 用例**，语句与行 **100%**、分支 **95.1%**、函数 **99.5%**

- `tests/auth-store.spec.js` 补 5 条，把该文件从 95.05% 推到 100% 语句：`loadConfig` 的
  `providers`/`configured` 映射与两种失败（带码 / 无码回落 `internal_error`），`register` 的成功
  与 `email_taken` 失败（同时断言 `loading` 归零）。注册与实例配置此前**一条都没被执行过**。
- 剩余分支集中在 `api.js`（可选链缺省）、`playground.js`（表单缺省值）与 `auth-store` 的
  `?? []` 回退臂，均为不可达或等价分支，未写假用例。

### 3. 刻意不补的部分

- `internal/store`（2.9%）、`internal/backup`（60.4%）需要真实 PostgreSQL 与 `pg_dump`/`pg_restore`，
  本机 skip，数字以 CI 为准（门控命令见 M12 §8）。
- handlers 里仍空着的主要是三类**没有注入点**的错误分支：concrete 服务（router / sandbox / backups）
  不是端口、auth 的用户仓储在测试 helper 内部构造无法替换、`httputil.Stream` 的「writer 不支持
  Flush」分支需要非 `httptest` 的 ResponseWriter。补它们要么改生产代码加端口，要么写绕过入口的
  假用例，两者都比留白更糟。

## M14 — 检查点不得回滚只追加账本（bug fix，2026-11-02）

**现象**：门控套件全绿，但一旦打开 `AGENTHUB_TEST_BACKUP_RESTORE=true`，
`TestIntegrationBackupRestoreRewindsTheDatabase` 必挂：

```
backup: the dump engine failed: truncate: ERROR: audit_log is append-only: TRUNCATE is not allowed
```

**根因**：`internal/backup` 的 `excludedTables` 只排除检查点清单两张表，`audit_log` 仍在范围里；
`copyEngine.Restore` 用一条 `TRUNCATE TABLE … CASCADE` 清空全部表，而 `025_audit_log.sql` 的
`BEFORE TRUNCATE` 触发器对任何角色（含 owner / superuser）一律 `RAISE`。更深一层：`pg_dump`
引擎的 `--clean` 靠 `DROP` 绕过触发器，等于**默认引擎也在回滚审计历史**——恢复后
`audit.Recorder` 的 `prev` 仍指向已不存在的行，`/api/audit/verify` 会一直报断链。

**方案**（A + 类级防线）：账本不进检查点，也不被恢复改写。

- `excludedTables` 增 `audit_log`：dump 不收、`truncateAll` 不清、manifest 不列、`fixSequences` 跳过。
- `copyEngine.Restore` 对旧归档里残留的 `audit_log` 帧**丢弃而非报错**（`frameDisposition`
  返回 `frameDrop`），昨天写的归档今天仍可读。
- **类级预检**（`ensureRewritable` / `guardedTables` / `refusesTruncate`）：被 dump 的表若带
  `BEFORE TRUNCATE` 触发器，dump 与 restore 都按表名以新码 `backup_table_guarded`（409）拒绝，
  并提示改用 `pg_dump` 引擎。只认 `BEFORE TRUNCATE`——`TRUNCATE` 不触发行触发器，把
  `BEFORE DELETE`/`BEFORE UPDATE` 也算进来会误拒本可恢复的表。
- `pgDumpEngine.Dump` 改为**白名单**（`--table <schema>.<name>` + `archiveSequences`），不再用
  `--exclude-table`：按名排除表时，它的序列与触发器函数仍会进归档，`pg_restore --clean` 随后
  试图删掉它们（实测报 `cannot drop sequence public.audit_log_id_seq` 与
  `cannot drop function public.audit_log_append_only()`）。
- 错误码 `backup_table_guarded` 登记三处：`httputil.Code*` + `WriteErr` 状态码 + `codeOf`
  + handler 映射 + 前端 `CODE_KEYS` / `errors-copy.js` 13 语 / `docs-content.js` 409 组。

**验证**（WSL + `postgres:16-alpine`，scratch 库 `agenthub_ci`）：

- `go test -race ./tests/ ./internal/store/ ./internal/backup/`：三包 ok；恢复三例（含破坏性）
  连跑两轮均 PASS，`TestIntegrationBackupRestoreRewindsTheDatabase` 从必挂转绿。
- `TestIntegrationPgDumpEngineRoundTrips` 追加断言：恢复后账本行仍在、`audit_log_no_truncate`
  仍在、`tasks` 的 RLS 策略与 `events` 的 owner 触发器仍在（白名单 dump 不能丢安全对象）。
- `TestIntegrationBackupRefusesAGuardedTable`：建一张带 `BEFORE TRUNCATE` 的探针表，Dump 与
  Restore 都返回 `ErrTableGuarded` 且错误里带表名。
- 两条破坏性用例加前置清理（`DELETE FROM resources WHERE name LIKE 'it-%'`）：恢复会把检查点
  捕获的行写回，否则同一库第二次跑会撞 dedup 唯一索引。
- web：21 文件 / 413 用例全绿。
- **文档面同步**：`/docs` 屏的备份分组新增 `groupBackupsNote`（13 语，说明「归档只含应用表、
  账本既不导出也不回滚、带 `BEFORE TRUNCATE` 的表以 `backup_table_guarded` 拒绝」），
  由 `endpointGroups[].noteKey` 驱动、`DocsView` 渲染；`scripts/gen-docs-md.mjs` 同一位置输出，
  `docs/docs.md` 与 `docs/docs_cn.md` 重新生成。`docs-content.spec.js` 加一条钉住该说明
  （13 语齐全 + 两个事实：`audit ledger`、`backup_table_guarded`）。`README_cn.md` 同步补齐
  沙盒表 2 行、持久化表 1 行、检查点 2 条。web 414 用例全绿，`bun run build` 通过。

## M15 — 覆盖率补强：store 的仓储与 backup 的引擎（2026-11-02，测试为主）

只加用例，不改生产代码。目标是两处**结构性缺口**：`internal/store` 的仓储实现几乎
没有包内用例（`internal/store` 只有 20.2%，而 `./tests/` 跑通它并不计入包覆盖率），
`internal/backup` 的两个引擎其 Dump/Restore 在包内 0%。

### 1. 服务端

| 包 | 改前 | 改后 |
| --- | --- | --- |
| `internal/store`（有库） | 20.2% | **35.6%** |
| `internal/backup`（有库） | 57.9% | **70.1%**（加 `AGENTHUB_TEST_BACKUP_RESTORE=true` 时 **77.3%**） |

- `internal/store/scope_test.go`：RLS 作用域管道——`scoped` 在无身份时不发布任何设置、
  有身份时五个 `app.*` 按 `flag()` 的 on/off 写入且 `is_local` 使其随事务消失、失败时整体回滚；
  `ownedWhere` 的**空 owner 不是通配**（alice 1 行 / bob 0 行 / "" 0 行）、`relaxRLS` 的三种 DSN 形态、
  连接池 env 的读取与钳制、`Ping`/`Close` 的 nil 语义、`Applied` 排序与行数一致、
  `applyMigration` 对已记录迁移是 no-op 且未知文件报读失败、`Seed` 幂等且 demo 行必须 `public`。
- `internal/store/audit_store_test.go`：账本只能经 `Prune` 清理，因此全部用例用 2001/2003 的
  人造时间戳写、用 2002/2004 的 cutoff 清，**不碰真实行**。覆盖 Append（含空批、重复 event_id、
  metadata 无法编码时丢 metadata 保住事件）、Get 命中/未命中、LastHash 续链、List 的
  outcome/action/source/search/before/limit 钳制、Stats 与 List 同源、Segment 的游标与 from 窗口、
  Prune 不动 cutoff 之后的行。
- `internal/store/task_store_test.go`：任务及其 artifact/span/pending/push 的往返；
  **owner 隔离**（别人的行一律 `ErrTaskNotFound`，系统身份可见）；`SetState` 的条件更新
  （过期写入 `ErrStateConflict`）；`AppendHistory` 三次追加不丢回合；`AddSpan` 重试去重；
  `SetPending`/`SetPush` 的「没有就是 nil」与 upsert 语义。
- `internal/backup/engine_db_test.go`：copy 引擎的 Dump **在 manifest 与帧两个层面**都证明
  `excludedTables` 不在内；表带 `BEFORE TRUNCATE` 触发器时 Dump 以 `ErrTableGuarded` 拒绝并点名；
  pg_dump 引擎产出 `PGDMP` 自定义格式且表清单不含账本；破坏性用例（`AGENTHUB_TEST_BACKUP_RESTORE=true`）
  走 Dump→插入标记行→Restore，并额外塞一帧 `audit_log`，证明恢复**跳过**该帧而不是拒绝整个归档。

### 2. web：21 文件 / **417 用例**，语句与行 **100%**、分支 **95.79%**、函数 **100%**

- `tests/audit.spec.js`：补 `actorLabel` 不传 translator 的默认臂（此前 9 个函数里唯一未执行的）。
- `tests/api-stream.spec.js`：没有 `data:` 行的事件帧被跳过、payload 既非 result 也非 error 时原样透传
  （否则自定义帧会被吞成 undefined）。
- `tests/store.spec.js`：未带 code 的拒绝在**每个** reader 上都要落到 `internal_error`，
  不只是 `refreshResources` 那一个。

### 3. 仍然欠着的（下一步）

`internal/store` 仍是全仓最低：`authz_store.go`（333 条未覆盖语句）、`router_store.go`（214）、
`sandbox_store.go`（118）、`audit_store` 已补、`apikey_store.go`（74）、`schedules_store.go`（60）、
`computers_store.go`（50）、`backup_store.go`（49）、`event_store.go`（36）尚无包内用例。
web 侧剩余分支集中在 `auth-store.js` 的 `?? []` 回退臂与 `playground.js` 的缺省值，属等价分支。

验证：`gofmt -l` 干净、`go build ./...`、`go vet ./...`、无库 `go test ./...` 全绿；
有库 `go test -race ./tests/ ./internal/store/ ./internal/backup/` 三包 ok；
`bun run test`（417）×2 通过，`bun run test:coverage` 见上表。

## M16 — 第五轮完整度收口：归属补齐 / 受限角色可测 / 沙盒诚实化 / 共享文件 / 审批队列（2026-11-03）

对照《agenthub-agentbuddy 完整度评估》第 7 节「补齐建议」1/2/3/5 与 4 的服务端前提。

### 1. 归属与行级隔离（029 / 030 / 031）

- `029_channel_messages_owner.sql`：投递明细加 `owner_id` + 同一事务内按父通道回填 + 索引 +
  `ENABLE`/`FORCE` + `channel_messages_owner_access`。
- `030_threads_rls.sql`：`threads` 早已有 `owner_id`（`012_threads.sql`），本轮只补策略；
  `thread_messages` 加 `owner_id` + 按父线程回填 + 索引 + 策略。**回填与 FORCE 同一事务**。
- `031_shared_files.sql`：新建 `shared_files` 并直接带策略。
- 仓储：`channels` 的四条 message 方法带 owner 走精确匹配；`threads_store.go` 改用
  `scoped(ctx)` / `withIdentity`，写入取父行属主；`RecordDelivery` 的 webhook 路径继承父通道属主。
- 隔离表从 11 张增至 **15 张**；`store_test.go` 的 `want`、`provision-db-roles.sql` 的断言、
  `tests/rls_test.go` 的表清单三处同步。

### 2. 受限角色下可测（`internal/testdb` + CI job）

- `internal/testdb`：`Open` / `CanDDL` / `TempSchema`（`it_<随机>` schema + `search_path` 注入）/
  `RequireDDL`（无 DDL 权限时 `t.Skip` 并给出可执行的提示）。
- 备份引擎与 `TRUNCATE` 触发器探针改在临时 schema 建表；`openGovernanceDB` 容忍「schema 已存在」。
- `.github/workflows/ci.yml` 新增 `go-restricted`：超级用户建库 → 建 `agenthub_migrator` /
  `agenthub_app` → migrator 迁移 → 跑 `provision-db-roles.sql` → 以 `agenthub_app` 跑 `go test ./...`。

### 3. 沙盒能力声明与准入

- 逐后端校正 `Describe()`：`local` 只有 `platform`；`bwrap` 去掉 `bridge`（`--share-net` 是宿主
  命名空间）；`docker` 三项与 `createArgs` 对齐（`platform` 不再发字面 `--network bridge`）；
  `remote` / 平台垫片 / 未声明网络的自定义模板只报 `delegated`；`declarative` 输出 `spec.Network`。
- `Descriptor` 增 `EnvKeys`，新增 `SourcePlatform`；平台垫片把环境变量名从 `Requires` 移出。
- `Manager.Acquire` 用 `SupportsNetwork` 做准入门禁，不匹配即 `sandbox_capability_unavailable`。

### 4. 共享文件（`internal/files` + 5 条路由）

- `types.go` / `service.go` / `local.go` / `s3.go`，元数据仓储 `store/files_store.go`（端口在消费方）。
- 本地后端临时文件 + 原子 rename + 0600 + sha256 分片目录；S3 后端标准库 SigV4、path-style、
  单次 PUT 带 `x-amz-content-sha256`，密钥只从环境变量名读。
- `handlers/files.go` 五条路由；`config` 增 `AGENTHUB_FILES_*` 并在选 `s3` 时校验 endpoint/bucket。
- 用例：`files/service_test.go`（上限 / 哈希 / 命名 / 后端故障 / key 越界 / 取消）、
  `files/s3_test.go`（签名头 / path-style / 3xx 不跟随 / 传输失败 / 体积不符）、
  `handlers/files_test.go`（上传-列表-下载含 Range-删除、415、413、404、502、503）。

### 5. 连接器审批队列（3 条路由）

- `ParkConnector` 把 `action` / `args` / `requestedBy` / `resourceId` 写进
  `metadata.connectorApproval`；队列从 `input-required` 任务派生，**不新增审批表**。
- `hub.TaskStateLister` 是**可选端口**（`TaskRepository` 接口零变更），GORM 实现按 `state` 过滤并
  受行级隔离；内存实现同语义。
- 批准 = `hub.Resume`（动作与参数回填，真跑一次）；拒绝 = `hub.Cancel`；非待审批 404、已决定 409。
- 用例：`handlers/connectors_approval_test.go`（队列内容 / 批准执行一次 / 重复批准 409 / 拒绝后
  批准 409 / 未知与无关任务 404 / Hub 缺失 503）、`hub/orchestrator_park_test.go`（元数据与状态列表）。

### 6. 文档与端点表

- 路由数 133 → **141**；`docs-content.js` 新增 8 行（3 条审批 + 5 条文件）与 `groupFiles`，
  `docs-copy.js` 13 语同步新增键，`bun scripts/gen-docs-md.mjs` 重生成 `docs/docs.md`。
- `tests/docs-content.spec.js` 的计数与分组断言同步（133→141、collaboration 20→23、files 5）。
- 本轮文档同步：`AGENTS.md`、`README.md`、`requirements.md`、`requirements-isolation.md`、
  `requirements-sandbox.md`。
- 第六轮评估 §10.2 收口：`releasenotes_emoji.md` / `releasenotes_cn.md` / `releasenotes.md`、
  `README.md` / `README_cn.md` 与 `AGENTS.md` 的屏数一律对齐为 **十屏** 并补上 `PlaygroundView`
  （`/playground`）——此前 `views/` 实有 10 个屏，文档却停在「九屏 / 八屏」且清单里漏了试跑台。

### 7. 校验

- `gofmt -w internal cmd`、`go build ./...`、`go vet ./...`、`go test ./...` 全绿（本机无
  `DATABASE_URL`，库门控用例按既有口径跳过）。
- `cd web && bun run test`（22 个 spec）、`bun run build` 全绿。
- 残余：本机无 `DATABASE_URL`，带库的 `-race` 与生产角色 `agenthub_app`（`go-restricted`）两个面只能由
  CI 把关；本仓无 Rust / `Cargo.toml`、无桌面端，因此不存在 Rust 侧的验证缺口。

## M17 — 删除语义统一：删不到的 id 与删他人的 id 同为 404（2026-11-03）

对照《agenthub-agentbuddy 完整度评估（第六轮）》§11.3 第 4 条。`schedules` / `channels` 的 DELETE 此前
对未知或他人的 id 一律 204，而 `computers` / `files` 与管理面早已 404，`requirements.md` 的
`DELETE /api/schedules/{id} → 204 | 404` 更是一直这么写着（代码是那个掉队的一方）。本轮选择
「在代码里统一」，而不是「在文档里声明 204 ≡ 404」。

### 1. 判定改在语句里，不在快照里

- `channels.Store.Delete` / `schedules.Store.Delete` 改回 `(bool, error)`，GORM 实现读
  `RowsAffected > 0`（仍由 `scoped` 包住，身份与行级策略不变）。
- 两个 handler 在 `!removed` 时回 404 + 既有码 `schedule_not_found` / `channel_not_found`
  ——错误码与 13 语文案此前就在，零新增。
- **不采用「handler 先 Get 再 Delete」**：那会把答案押在一次随时会变的读上（Get 命中、并发删掉、
  DELETE 影响 0 行 → 仍回 204），而且多一次往返。

### 2. 幂等性挪到客户端

- `SchedulesView.remove` / `ChannelsView.remove` 把 `schedule_not_found` / `channel_not_found` 当作
  「已经没了」：重拉列表、不报错。掉包重试与跨设备删除因此仍是幂等的。
- 两条反向用例改写（原先断言"报错"）：`views.spec.js` 的 channel / schedule 删除各一条，
  改为「重拉列表且不显示错误文案」。

### 3. 文档

- `docs-content.js` 两行：`/api/channels/{id}` → `204 | 404 channel_not_found`、
  `/api/schedules/{id}` → `204 | 404 schedule_not_found`（`web/src/lib/docs-content.js`）。
- `docs-copy.js` 的 `httpBody`（HTTP 接口章引言，13 语）补一句规则：删除与读同一套可见性——
  读不到的 id 一律 404，`已经没了` 与 `是他人的` 是同一个答案，控制台把它当作「已删」。
  该键同时供 `/docs` 屏的引言与生成的 markdown 使用，因此**一处改动两处同步**。
- `bun scripts/gen-docs-md.mjs` 重生成 `docs/docs.md` / `docs/docs_cn.md`（3 行 × 2 语言：
  2 条 DELETE 响应列 + 1 段章节引言）；`TestEveryRouteIsDocumented` /
  `TestNoDocumentedRouteIsDead` / `TestEveryErrorCodeIsDocumented` 三条守卫全绿。
- `requirements-isolation.md` §7 的「越权访问统一按不存在返回」补上删除语义与判定方式，
  不再是一条读得到、删起来带例外的规则。

### 4. 校验

- `go vet ./...`、`go test ./...` 全绿。新增 `TestDeletingAnInvisibleRowIsANotFound`（未知 id →
  404 + 各自机器码）、`TestScheduleDeleteHidesAnotherUsersSchedule` 与
  `TestDeleteChannelHidesAnotherUsersChannel`（他人 id → 404 且行仍在；直接调 handler 以绕开
  测试中间件固定安装的 dev principal）。
- `tests/rls_test.go` 的真库用例同步：他人的删除现在断言 `(false, nil)`，原先只断言不报错。
- web：agenthub 24 文件 / 453 用例、agentbuddy 30 文件 / 713 用例全绿。
- 残余：本机无库，`RowsAffected` 的实库断言与 `-race` 由 CI 把关。

## M18 — 补齐离线用例：把三个 0% 的角落补上，并修掉一个空 200（2026-11-03）

起因是第六轮评估 §10.3（`internal/testdb` 0.0%）与覆盖率看板上三个显眼的空洞：
`cmd/agenthub-server` 与 `internal/testdb` 一条语句都没跑（它们只在库门控用例里被调用），
`internal/handlers` 的守卫分支（依赖未接线、请求体畸形）也没有用例。本机无 `DATABASE_URL`，
因此这一轮只补**不依赖数据库**的部分，并向这个方向倾斜。

### 1. 新增用例

- `cmd/agenthub-server/main_test.go`（新）：`runtimeOrDefault`、`sandboxDefaults`（空配置也要
  是封闭的：无网络、只留五个环境变量、无参策略、15s 上限）、`builtinSandboxProviders`
  （8 个内置 + 每个平台预设一个）、`pickModelEntry`（nil 注册中心 / 错 kind / 未知 id /
  默认取第一个非 unhealthy）、`routerGenerator`（rule 模式、mock provider、缺资源三条都返回 nil，
  条件齐备才切到语义层）、`threadHistory`（尾片截断、宽限制、0 限制、读失败透传）、
  `setupLogger`、`newFilesService`（无库即无服务）、`newBackupService`（目录未配即关闭）、
  `sweepSessions` / `syncSources` / `pruneAudit` 在 ctx 取消后只跑一拍就收手。
- `internal/testdb/testdb_test.go`（新）：`DSN` 的两个答案——配了就原样返回，没配就 skip
  而不是 fail（否则离线 `go test ./...` 会红，或者更糟：带着空 DSN 去连）。
- `internal/handlers/unwired_test.go`（新）：依赖未接线时的整张表。行政接口与 API key 回
  `404 not_found`，权限词表/角色/组/授权列表回空集合 200（词表是内置的，只有保存需要存储），
  router / sandbox 回 `503 feature_unavailable`。全部直接调 handler，因为中间件总会装上
  dev principal 与存储包。
- `internal/handlers/visibility_test.go`（新）：`normalizeVisibility` 的四种输入（空值保持为空、
  public、restricted、拼错），以及 `PUT /api/resources/{id}` 对未知可见性回
  `400 invalid_visibility`、省略该字段不会把记录发布出去；另加一个没有 audit tracer 时
  `noteRefusal` 不 panic。
- `internal/handlers/a2a_envelope_test.go`（新）：JSON-RPC 信封四种拒绝（`-32700` / `-32600` /
  `-32601` / `-32602`）与 `requireCaller` 对匿名调用者回 `-32009`。
- `internal/handlers/malformed_test.go`（新）：写接口收到 `{` 时的契约——已接线的面回
  `400 bad_request`，功能关闭的面在读取请求体之前就回 `503 channel_disabled` /
  `feature_unavailable`，没有存储的面回 `404 not_found`；**永远不能是空 200**。
- web：`store.spec.js` 补"失败不带 code 时回落 `internal_error`"，`auth-store.spec.js` 补
  "密码被接受但 `/me` 读失败"（`login` 仍返回 true，`signedIn` 为 false 且带错误码）。

### 2. 顺带修掉的缺陷

`handleCreateThread` 与 `handlePostThreadMessage` 在 `httputil.Decode` 失败时直接 `return`，
**不写响应**：一个畸形请求体只会换来空的 200，而不是 400 + `bad_request`。两处补上
`httputil.WriteErr`（原来只有它们这么写，其余 handler 都对）。这个洞是 `malformed_test.go`
写出来时抓到的，不是读出来的。

### 3. 覆盖率（离线口径，库门控用例跳过）

| 目标 | 之前 | 之后 |
| --- | --- | --- |
| 全仓语句 | 72.0%（10239/14220） | **73.1%**（10388/14220） |
| `cmd/agenthub-server` | 0.0%（0/304） | **27.0%**（82/304） |
| `internal/testdb` | 0.0%（0/53） | **9.4%**（5/53） |
| `internal/handlers` | 81.1% | **83.2%**（+62 语句） |
| web | 453 用例 / 分支 99.6% | 455 用例 / 分支 99.6% |

**没打算补的三处，理由写在前面**：`internal/store` 与 `internal/backup` 的 COPY / pg_dump 路径
必须连库（4.7% 与 57.9% 是口径问题，不是缺用例）；`channels.Deliver` 的成功分支要一个公网
HTTPS 目标——SSRF 防护会拒掉一切私网地址，本地 `httptest` 桩进不去，只覆盖得到错误路径；
`auth-store.js` 剩下的 2 个分支是 v8 对 `try/finally` 的记账（`finally` 的正常/异常两个出口），
两条路径在用例里都已走过。

### 4. 校验

- `go vet ./...`、`go test ./...` 全绿；`web` `bun run test` 455 用例全绿。
- 本机无库：`internal/store` / `tests/` 的库门控用例仍按既有口径跳过，`RowsAffected`、
  RLS 与 `-race` 由 CI 把关。

## M19 — 本地运行链路修复：宿主端口发布与两套 DSN（bug fix，2026-11-05）

`make run` 报 `dial tcp 127.0.0.1:5434: connect: connection refused`。容器本身 healthy、
postgres 明确在 5434 监听，但 `docker compose ps` 的 PORTS 只有 EXPOSE、
`docker compose port postgres 5434` 返回 `:0`、`NetworkSettings.Ports` 全 null：
`HostConfig.PortBindings` 记了 `5434:5434`，却没有任何宿主发布。根因是网络隔离加固后
postgres 只挂在 `internal: true` 的 `data` 网络上，Docker 不给只连 internal 网络的容器
发布端口；`make db-up` 又只用 `docker compose exec pg_isready` 检查容器内，于是静默放行，
错误一直拖到 `go run`。同一改动还留下几处口径漂移：`.env.example` 的 `localhost` DSN 会被
注入 agenthub 容器、`compose-ports.sh` 仍按容器内 5432 探测、README 端口表仍写
`5434 -> 5432`、compose 默认 DSN 端口硬编码 5434 不跟随 `POSTGRES_PORT`。

### 1. 改动

- `docker-compose.yml`：新增 `hostpg` 网络（仅 postgres 加入、关闭 masquerade，`data` 保持
  internal）；默认容器内 DSN 的端口改跟随 `POSTGRES_PORT`。
- `Makefile`：`db-up` 增加宿主端口 TCP 探测，失败时打印容器内/宿主两项状态和容器状态再退出。
- `.env.example` / 本地 `.env`：`DATABASE_URL` 改为容器内地址 `postgres:5434`；宿主 DSN
  继续由 `make run` 内联提供。
- `scripts/compose-ports.sh`：容器端口常量跟随 `POSTGRES_PORT`，脚注同步。
- `README.md` / `README_cn.md`：两套 DSN 的用途、端口表 `5434 -> 5434`、`hostpg` 的缘由
  与安全边界；`requirements.md` §12 记录边界、契约、异常与验收。

### 2. 校验（WSL2 / Docker 29.1.3）

- `docker compose config -q`、`sh -n scripts/compose-ports.sh`、`make -n db-up` 通过；
  config 里 agenthub 的 DSN 为 `postgres://agenthub:agenthub@postgres:5434/agenthub`。
- `docker compose up -d --force-recreate postgres` 后：`0.0.0.0:5434->5434/tcp`、
  `docker compose port postgres 5434` = `0.0.0.0:5434`、宿主 TCP 可连。
- `make db-up` → `postgres ready on localhost:5434`。
- `make run` 端到端启动成功，`curl :3500/healthz` 返回 `status: ok`，日志中
  Open → Migrate → Seed 与各仓储查询正常；验证结束已停服，3500 无残留监听。
- 宿主 DSN 的真实库用例
  `DATABASE_URL=postgres://agenthub:agenthub@localhost:5434/agenthub go test -count=1 ./internal/store/`
  → `ok 3.026s`。
- `make ports` → `5434 -> 5434` / `inside compose it is postgres:5434`。
- 异常路径：用临时 compose override（`ports: !reset []`，用完即删）制造"容器内 healthy
  但宿主端口未发布"，`make db-up` 30s 后失败并打印
  `container pg_isready=1, host port=0 (hp=0 means the compose port publish is missing)`，
  `make` 以非 0 退出；撤掉 override 重建后 `make db-up` 恢复为 ready。
- 未跑 `make up` 的镜像全量构建（本次无 Dockerfile / Go / 前端改动），容器化 DSN 由
  `docker compose config` 与 `internal/store` 的宿主连库用例间接覆盖。

## M20 — 会话删除端点（2026-11-09，配合 agentbuddy F3.6）

桌面端 `Threads` 屏支持单选 / 多选删除后会发 `DELETE /api/threads/{id}`，而服务端只有
`GET/POST`，请求会被 mux 回 405。本轮只补这一个端点，不新增迁移、权限码或机器码；
行为契约见 `requirements.md` §13。

### 1. 收口

- `internal/threads/types.go`：`Store` 加 `DeleteThread(ctx, id, ownerID) error`，
  与 `GetThread` 同一归属口径——不存在 / 非本人同为 `ErrNotFound`。
- `internal/store/threads_store.go`：`withIdentity` + `ownedWhere(...).Delete(&threadRow{})`，
  `RowsAffected == 0` → `threads.ErrNotFound`；消息历史由 `012_threads.sql` 已有的
  `ON DELETE CASCADE` 连带删除，强制 RLS 下无需逐条清理，也不新增迁移文件。
- `internal/handlers/threads.go`：`handleDeleteThread` 用 `PrincipalFrom(r).UserID`，
  成功 `w.WriteHeader(204)`、`threadError` 把 `ErrNotFound` 映射为 404 `not_found`；
  `d.Threads == nil` 时回 503 `feature_unavailable`，避免无库实例 panic。
- `internal/handlers/handlers.go`：`DELETE /api/threads/{id}` 挂 `tasks:write`。
- 四处 `threads.Store` 实现同步：`memThreads`（真空删 + 消息清空）、`failingThreads`
  （注入 `errStoreDown`）、`cmd/agenthub-server` 的 `fakeThreads`（未使用即报错）。

### 2. 文档与路由守恒

- `web/src/lib/docs-content.js` 新增 1 行（collaboration 23 → 24、全表 141 → 142），
  `web/src/lib/copy/docs-copy.js` 13 语各补 `epThreadDelete`；
  `bun scripts/gen-docs-md.mjs` 重生成 `docs/docs.md` / `docs/docs_cn.md`。
- `web/tests/docs-content.spec.js` 的总数 / 分组断言，`AGENTS.md`、中英 `README.md`、
  `requirements.md` §4.2 的"141 条"全部同步为 142。
- `internal/handlers/listen.go` 的 `Listeners()` 与 `listen_test.go` 的 `probes`
  成对登记（无库时探针回 503，非 404），`compose-ports.sh` 的摘要表无须改动。

### 3. 验证

- 新增 `TestDeleteThread`（204 空体 / 他人与不存在的 404 `not_found` / 消息清空 / 重试）、
  `TestAStoreFailureIsReportedNotSwallowed` 与 `TestDeletingAnInvisibleRowIsANotFound`
  各补一条 threads 用例；`internal/store/threads_store_test.go` 新增 `DATABASE_URL` 门控的
  级联与重复删除用例。
- `go build ./...` / `go vet ./...` / `go test ./...` 全绿（含 `tests/docs_endpoints_test.go`
  双向差集）；`cd web && bun run test` 全绿；`DATABASE_URL` 门控用例本机跳过，留 CI/连库环境实跑。

## M21 — 会话消息清空端点（2026-11-10）

配合 agentbuddy F3.8：会话页要「清空对话框所有消息」但保留线程与任务，M20 的
`DELETE /api/threads/{id}` 会连线程一起删掉，因此补一个只删消息的控制面路由。

### 1. 实施

- `threads.Store` 新增 `ClearMessages(ctx, threadID, ownerID)`；`internal/store/threads_store.go`
  在同一强制 RLS 事务里**先读线程校验归属**再按 `owner_id` 批量删 `thread_messages`：
  空会话删到 0 行仍成功，他人 / 不存在的线程回 `ErrNotFound`，避免「删到 0 行」被伪装成成功。
- `handlers.go` 注册 `DELETE /api/threads/{id}/messages`（`tasks:write`），`threads.go` 新处理器
  成功回 204 空体；`d.Threads == nil` 503、存储故障走 `threadError`。
- `Listeners()` / `listen_test.go` / `docs-content.js` / `docs-copy.js`（13 语 `epThreadClear`）/
  `bun scripts/gen-docs-md.mjs` 两份 md / `docs-content.spec.js` 同步，端点表 142 → 143、
  collaboration 24 → 25。

### 2. 验证

- 新增 `TestClearThreadMessages`（204 空体、线程保留、他人线程不受影响、他人 / 不存在 / 重试）；
  存储故障、隐形 id、未知 id、路由存活探针各补一条；`threads_store_test.go` 新增
  `DATABASE_URL` 门控的归属门禁 + 幂等用例。
- `go build ./...` / `go vet ./...` / `go test ./...` 全绿；`cd web && bun run test` 全绿。
- 文档同步：`requirements.md`（§4.2 / §4.2.1 / 新增 §14）、`task.md`、
  `AGENTS.md` / 中英 README 的路由总数。

## M22 — 任务记录清理端点（2026-11-10，配合 agentbuddy F4.5）

agentbuddy 的 Tasks 页要「清理所有 task」。上一轮只能在本机隐藏，重启就回来，因为服务端
没有任何删除任务的通道。这一轮补上真正的删除，并把「在途任务不是历史」定成契约。

### 1. 实施

- 端口 `hub.TaskRepository.ClearTerminal(ctx) (deleted, kept int, err error)`：一次调用既删又
  计数，避免「先读再逐个删」与刚结束的任务赛跑。`TaskStore.ClearTerminal` 分两条路：
  有仓库走 `repo`，没有仓库在内存 map 上过滤（同一套语义，单测零外部依赖）。
- **只删已结束**：`state.IsTerminal()`（`completed` / `failed` / `canceled`）。`submitted` /
  `working` / `input-required` / `unknown` 保留并计入 `kept` —— 在途任务还有编排协程在写，
  删掉会连挂起的审批一起丢。
- `internal/store/task_store.go`：`withIdentity` 事务里先 `DELETE ... WHERE state IN (...)` 拿
  `RowsAffected`，再 `COUNT` 剩余在途行。归属靠 `owned()`（ctx 身份）+ RLS 双保险；子表
  （artifacts / spans / pending / push / events / push_records）由既有 `ON DELETE CASCADE` 带走。
  **这里传请求 ctx 而不是状态机用的系统身份**：系统身份会看见所有账号的行。
- `handlers.go` 注册 `DELETE /api/tasks`（`tasks:write`），`api.go` 的 `handleClearTasks` 回
  **200 `{deleted, kept}`**；未新增权限码 / 错误码 / 迁移。
- `docs-content.js` + `docs-copy.js`（13 语 `epTasksClear`）+ `bun scripts/gen-docs-md.mjs`，
  端点表 143 → 144；`docs-content.spec.js` 的计数断言同步。

### 2. 验证

- `internal/hub`：`TestTaskStoreClearTerminal`（删已结束 / 留在途 / 重复调用 0 与 kept 不变）、
  `TestTaskStoreClearTerminalRespectsOwnership`（他人与无主记录不动）、
  `TestTaskStoreClearTerminalDelegates`（仓库委托 + 故障 → `internal_error`）。
- `internal/handlers`：`TestClearTasksAPI`（200 + 计数、列表只剩在途、被清任务详情 404、二次调用幂等）。
- `internal/store`：`TestTaskRepositoryClearTerminal`（`DATABASE_URL` 门控：计数、级联删 artifact、
  他人历史保留、幂等）。
- `go build ./...` / `go vet ./...` / `go test ./...` 全绿；`cd web && bun run test`（459 条）全绿。
- 文档同步：`requirements.md`（§4.1 端点表 + 新增 §15）、`task.md`、`AGENTS.md` / 中英 README
  的路由总数 144。

## M23 — 第七轮完整度补齐：六个 Invoke 边界 / e2e SKIP 门控 / netutil 100%（2026-11-16）

对照《agenthub + agentbuddy 完整度评估（第七轮）》§8.1 / §8.2 / §9.1 / §9.3，收口三件事。
原则仍是**两套行为、一个签名**：条目声明了去处就走真实路径，没声明就逐字保留原有确定性 mock。

### 1. 变更

- **流式共用底座**：新增 `internal/adapter/sse.go`。有界行（64 KiB）+ 有界整体（1 MiB）扫描，
  跳过注释/心跳，`[DONE]` 终止，EOF 未闭合帧仍然交付；`errStreamTooLarge` 与协议错误分开，
  调用方分别映射为 `model_provider_malformed` / `resource_unreachable`。
- **`Connector` 接口零变更**：`InvokeRequest` 增加可选 `Stream StreamSink`，零值即非流式。
  `hub.invoker` 仅在 `emit != nil`（`message/stream`）时接线，chunk 走 `publishArtifact` 实时下发
  **但不落库**；`InvokeResult.Artifacts` 的聚合产物仍按原路径落库一次。emit 失败被吞掉，
  掉线的订阅者不会让整个任务失败。
- **model**：`ModelRouter.GenerateStreamWith` 优先 `StreamingModelProvider`，不支持则回落
  `Generate`；**已发出帧的 provider 不再被回退链替换**（避免两个答案拼接）。
  `openAIProvider.GenerateStream` 把 `stream:false` 翻成 `true`，逐帧读 `delta.content` /
  `reasoning_content` / `message.*` / `text`，限长 + ctx 取消，错误码复用既有三种。
- **agent**：卡片 `capabilities.streaming` 为真时走 `message/stream`；把 `artifact-update` 翻译为
  chunk、`status-update` 的消息文本作为聚合兜底（避免与 artifact 重复），
  `final` 或终态（`completed/failed/canceled/cancelled/input-required`）结束。
  未声明能力的卡片仍走 `message/send`；非 SSE 响应按单次 JSON-RPC 结果读取。
- **skill**：`file://` 经改进后的 `localSkillDir`（支持 Windows `file://C:\…` 与 `file:///C:/…`）
  读取 `SKILL.md`，http(s) 端点直接 GET；限长 256 KiB。步骤优先取 `KindConfig.Skill.Steps`，
  否则解析有序列表；每步产出 `skill.step`，最后产出 `skill.manual`。
  端点不可达时回落离线五步计划（与 MCP 的离线语义一致），手册过大则 `model_provider_malformed`。
- **custom**：从 schema 的 `x-agenthub-dispatch` 读取受限描述符，method 仅 GET/POST，
  path 必须是相对路径（拒绝绝对路径、`..`、`\`、`//`、控制字符）；经 `ValidateURL` 与
  `SafeClientWithAllowlist` 发送，回包限长 1 MiB、摘要覆盖全文、正文最多 4 KiB 入制品。
  没有描述符/端点时保持 echo mock，绝不执行任意调用。
- **speech**：`Speech` 保持结构体，新增可选 `provider` 与 `NewSpeech(SpeechOptions)`；
  零值与 `DefaultSpeech` 仍是 crc32/WAV mock。`speech_openai.go` 走 multipart
  `/audio/transcriptions` 与请求 WAV 的 `/audio/speech`，凭据只按环境变量名读取；
  `maxBytes`/超时/egress 白名单来自配置。
- **配置与装配**：`config` 新增 `AGENTHUB_SPEECH_ENDPOINT` / `_API_KEY_ENV` / `_STT_MODEL` /
  `_TTS_MODEL` / `_TIMEOUT` / `_EGRESS_ALLOWLIST`；`Validate` 校验 endpoint 为绝对 http(s)
  URL、env 名形状，空端点允许（回落 mock）。`main.go` 的 `newSpeech(cfg)` 负责映射，
  真实模式缺端点时启动告警一次。`handlers/speech.go` 删除「非 mock 一律 503」的硬门禁。
- **e2e**：新增 `isSandboxEnvironmentError(res)`（仅 `resource_unreachable` +
  `sandbox_unsupported|sandbox_disabled|sandbox_node_offline`）；`04-a2a` 的 per-kind send
  跳过该 kind 并写明 `no container runtime`，全部 kind 都因环境不可用时整例 SKIP，
  混合情况记 note 后通过；其它错误仍交给 `expectRpcOk` 报 FAIL。
- **netutil**：新增包级可替换 `lookupIPAddr` 解析缝（行为不变，无 ignore 注释），
  覆盖私网/多 IP 跳过、allowlist 的 IP/CIDR/主机名、IPv6 字面量与括号形式、
  DNS 解析到私网、非 TCP 网络、`SplitHostPort`/解析失败、redirect 拒绝等分支。

### 2. 验证

- 新增/扩展单测：`sse_test.go`、`model_stream_test.go`、`agent_stream_test.go`、`custom_test.go`、
  `adapter_edge_test.go`，以及 `skill_test.go` / `speech_test.go` / `config_test.go` /
  `hub_test.go` / `main_test.go` 的正常 + 异常双路径。
- `go build ./...` / `go vet ./...` / `go test -count=1 ./...` 全绿（26 包）。
  本机 Windows 无 cgo，`-race` 由 CI 的 Linux 主机执行。
- 覆盖率：`internal/adapter` **96.3%**（新增约 150 条语句后仍高于 95.0% 基线）、
  `internal/netutil` **100.0%**（原 90.4%）。
- `cd e2e && node api/index.js --coverage-only`：**144/144**。
- 文档同步：`requirements.md`（§1.1 / §1.2）、`AGENTS.md`（概述与适配器目录）、
  中英 `releasenotes`（适配层、Model Router 边界、示例说明）、中英 `README`、
  `example/README(.md/_cn.md)`、`e2e/README.md`（SKIP 语义）、`task.md`（本条）。

## M24 — 第八轮收口：分页与批量读 / 文件系统闸门 / 配额上限 / e2e 进 CI（2026-11-16）

对照《agenthub + agentbuddy 完整度评估 v3》的「剩余短板」，收口四项（egress sidecar 按决定不做）。
原则是**缺省行为不变**：分页不传参仍是全量，批量读是新路由，配额上限取宽松默认（4 核 / 4 GiB / 512）。

### 1. 变更

- **分页**：`GET /api/resources` 新增 `limit`（0–200，0/缺省=全量）与 `offset`（≥0），响应补
  `total` / `limit` / `offset`；非法或越界一律 400 `bad_request`（复用既有码，不新增登记）。
  **切片发生在 `visibleEntries` 之后**——可见性是 Go 侧（grants ∪ public）决定的，先切会让非 owner
  拿到长度不定的空页。`counts` / `health` 改成去 kind 的同条件集合计算，因此分页后各标签页计数不再
  归零（顺带修掉一个存量缺陷）。`LIMIT` 不下推 SQL：`q` 跨 jsonb 列、可见性在 Go 侧，下推即改语义；
  取舍写在 `requirements.md`，keyset 下推留作后续项。
- **批量读**：新增 `POST /api/resources/batch`（路由 144 → 145，权限沿用 `resources:read`）。
  `{ids:[]}` 最多 100 条、去重后按请求顺序返回；空数组 / 超 100 / 含空白 id → 400；不可见与不存在
  一律进 `missing`，不泄露存在性。`/api/resources/{id}` 只注册了 GET/PUT/DELETE，字面量段优先于
  通配段，故无冲突；`listen.go` 的端点组表补一行（`TestListenersCoverRoutes` 兜底）。
- **控制台分页**：`RegistryView` 的 kind/namespace/status/搜索改成服务端筛选（输入防抖 250ms），
  加页码与每页 25/50/100 控件、区间与总数摘要（`pagePrev`/`pageNext`/`pageSize`/`pageRange`/
  `paginationLabel` 五键 13 语），样式沿用单色令牌、触控目标 ≥44px、RTL 走逻辑属性。
  `store.refreshResources(params)` 记忆 `resourceQuery`，写操作后按当前参数刷新本页；
  `refreshAllResources()` 显式要全量，`TopologyView` / `PlaygroundView` / `AdminView` / `App.vue`
  统一改走它（图、选择器、授权表都需要完整目录）。`AdminView` 的授权表改用
  `store.resolveResourceNames`（批量读，失败降级为空）解析不在当前页的资源名，否则列表分页后
  名字会退化成裸 id。
- **文件系统闸门**：新增 `sandbox.HostPolicy{WorkDirRoots, AllowWritableRoot}` 与
  `ValidateHostPolicy`——`work_dir` 必须绝对路径、无 `..` 元素、无控制字符/NUL、无逗号
  （`--mount` 分隔符）、非卷根、不在系统目录黑名单；`AGENTHUB_SANDBOX_WORKDIR_ROOTS` 非空时还须
  落在其中一条前缀内（按整段匹配，`/srv/work` 不是 `/srv/workshop` 的父目录，前缀本身非法时
  **跳过而不是放宽**）。`AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT`（默认 false）是**有意的收紧**：
  `readonly_root: false` 在无开关时保存即 `sandbox_policy_denied`，租约期再拒一次。
  docker 侧 `-v` 改 `--mount type=bind,src=...,dst=/work[,readonly]`（源不存在直接失败，不再静默
  mkdir），并补 `--env HOME=/tmp --env TMPDIR=/tmp`；bwrap 首次真正读 `Profile.Readonly()`：
  此前**根与工作目录两侧都写死**（根恒 `--ro-bind` 只读、工作目录恒 `--bind` 可写），于是只读
  profile 拿到可写的工作目录、可写 profile 拿到只读的根，与 docker 的 `,readonly` 语义相反；
  现在两侧都由同一份开关决定（可写时根 `--bind`，只读时工作目录 `--ro-bind`）。
- **配额上限**：新增值类型 `sandbox.Limits{CPU, MemoryMB, PidsLimit}` 与只下调的 `Clamp`、
  注册期用的 `Exceeds`（映射 `sandbox_policy_denied`）；零值 = 无上限，既有 `ManagerOptions{}`
  不受影响。6 个环境变量：`AGENTHUB_SANDBOX_{CPU=1,MEMORY_MB=1024,PIDS_LIMIT=128}` 与
  `AGENTHUB_SANDBOX_MAX_{CPU=4,MEMORY_MB=4096,PIDS_LIMIT=512}`（`envFloat` 新增；`Validate` 在
  `SandboxEnabled` 块内校验正数、上限 ≥ 默认与合理区间），`main.go` 的 `sandboxDefaults` 不再硬编码。
  `Manager.Acquire` 的顺序是 `Limits.Clamp` → `ValidateHostPolicy` → `ValidateProfile`：
  存量记录被夹到上限而不是失败，夹取写 `slog.Warn`（只记 lease/resource 与前后值，不记命令）并在
  租约事件里带 `limitsClamped`；已存在的租约若高于上限则回收重建，避免旧租约长期享更大预算。
  注册期走新端口 `Registry.WithSandboxPolicy(func(*SandboxConfig) error)`，位置在
  `checkSandboxProvider` 之后。**真正过闸的是注册写入那一条路径**（`POST/PUT /api/resources` →
  `Registry.Register` → `Upsert`）；上游同步虽然也走 `Upsert`，但 `entryFromRecord` 从不解析
  `sandbox`，上游因此无法注入执行策略；示例种子（`store.Seed`）直写 GORM、且 demo 条目从不声明
  sandbox 块，所以不需要也不经过闸门。这三条各有用例钉住（`handlers/sandbox_policy_test.go`、
  `registry/sync_gate_test.go`、`store/store_test.go`），`registry` 仍不 import 控制面。
  docker 补 `--memory-swap` = `--memory`（禁 swap 绕过内存上限）。
  `Descriptor.Limits` 新增能力声明（容器类报 `cpu/memory/pids`，bwrap/local 报空，声明式报模板
  实际用到的项，remote 与平台垫片报 `delegated`）——**只作如实展示，不作门禁**：默认 profile 恒带
  cpu/mem，按能力拒绝会让 bwrap 完全不可用，原因写在结构体注释里防后人误加。
- **e2e 进 CI**：`ci.yml` 新增第四个并行 job `e2e`（postgres:16 服务 + go 1.27 + bun 1.4.4）：
  `make build` → `bun install` + `playwright install --with-deps chromium` → 预拉
  `debian:bookworm-slim` → `make e2e-coverage`（静态守卫无需服务，最先跑）→ 后台起服务并轮询
  `/healthz`（60×1s，失败打印日志）→ `make e2e-api` → `make e2e-ui` → 停止服务（`always()`）→
  失败时上传 `e2e/reports`、`playwright-report` 与服务端日志。`AGENTHUB_E2E_STRICT_COVERAGE=1`
  让「文档里有路由、用例表没覆盖」直接失败；`AGENTHUB_FILES_STORE=local` + `AGENTHUB_FILES_DIR`
  避免五条 `/api/files*` 退化成永久 SKIP；`AGENTHUB_E2E_SANDBOX_EXEC=1` 让执行用例真跑。
  新增用例：`02-resources`（分页窗口/翻页不重叠/offset 越界空页/非法窗口 400、批量读保序去重与
  `missing`、空数组与 101 项 400）、`11-sandboxes`（默认 profile 不得 `readonlyRoot:false`、
  系统目录与相对 `work_dir` 一律拒绝、可写根缺开关被拒）。

### 2. 验证

- `go vet ./...` 全绿；`go test ./internal/{handlers,sandbox,registry,config}` 与
  `tests/` 的 `TestEveryRouteIsDocumented` / `TestNoDocumentedRouteIsDead` /
  `TestEveryErrorCodeIsDocumented` 全绿（本机 Windows 无 cgo，`-race` 交 CI）。
- 新增单测：`handlers/api_paging_test.go`（正常 + 非法窗口 + 批量读 401/404 不泄露 + 上限边界）、
  `sandbox` 的 Limits/HostPolicy 与 docker/bwrap 参数、`registry` 的 `WithSandboxPolicy`、
  `config` 的六个新变量；web 侧补 `store` 分页参数/`resourceTotal`/`resolveResourceNames`
  正常与失败路径、`api-endpoints` 的 URL 断言。
- 控制台：`bunx vitest run` **24 文件 / 475 用例**全绿（`docs-content` 的路由计数断言同步到 145）。
- e2e：`bun run api/index.js --coverage-only` → **145/145 documented routes have a case**。
- 路由总数 144 → 145 的六处计数（`web/tests/docs-content.spec.js`、中英 `README`、
  `requirements.md`、`AGENTS.md`）已同步；`docs/docs.md` 与 `docs/docs_cn.md` 由 `make docs-md`
  重新生成，不手改。
- 文档同步：`requirements.md`（分页/批量读契约、计数语义、下推取舍）、`requirements-sandbox.md`
  （文件系统隔离与资源配额两节 + 环境变量表）、`AGENTS.md`（四个 CI job 与分页/闸门约定）、
  中英 `README`、`releasenotes_emoji.md`、`e2e/README.md`（新增「Continuous integration」节）、
  `.gitignore`（`server.log` / `.e2e-files`）、`task.md`（本条）。

## M25 — 第八轮评估的定点修复：环境假设 / 如实陈述 / 三条写入路径（2026-11-16）

对照《agenthub + agentbuddy 完整度评估（第八轮）》的 §7.1 / §7.2 / §7.4 与 §9 第 1、3 条。本轮只动
测试与文档，外加一处被用例照出来的真缺陷；**产品行为除那一处外零变化**。

### 1. 变更

- **依赖环境的断言改成可跳过（§7.1 / §9 第 1 条）**：`TestSafeClientSkipsDangerousAddressesUntilOneIsUsable`
  与 `TestSafeClientWithAllowlistDialsAPublicAddress` 的前提是「`203.0.113.7` 不可达」，此前用
  `t.Fatal` 表达。新增 `requireReservedUnreachable(t)`：**不经过守卫**直拨 `203.0.113.7:80`（400ms），
  连上即 `t.Skip` 并写明「本机有透明代理，这条断言在此不可证」；连不上则原有断言一字不变。
  与本项目对 e2e 的处理保持一致——前提不成立时跳过，而不是硬失败。
- **bwrap 说明补齐两侧（§7.2）**：`task.md` 原文只写「工作目录原先恒 `--bind` 可写」。实测
  `internal/sandbox/bwrap.go` 两侧原先都写死（根恒 `--ro-bind`、工作目录恒 `--bind`），现在两侧
  都读 `Profile.Readonly()`。`task.md`、`requirements-sandbox.md`（§2.3 表格的根一行）、
  `releasenotes.md` / `releasenotes_cn.md` 四处一并改成两侧。
- **「handler、上游同步、seed 三条写入路径共用同一闸门」改为如实陈述**：只有注册接口那一条真过闸
  （`Register` → `Upsert` → `checkSandboxPolicy`）；上游同步虽也落在 `Upsert`，但
  `sync_http.go` 的 `entryFromRecord` 只构造 MCP / skill 块、**从不解析 `sandbox`**，所以上游
  注入不了执行策略；示例种子 `store.Seed` 直写 GORM、demo 条目也不带 `sandbox` 块。三处文档
  （`task.md`、`requirements-sandbox.md`、`releasenotes*`）改写，并各补一条用例钉住。
- **三条写入路径 + 出网白名单的用例（§7.4 / §9 第 3 条）**：
  - `internal/handlers/sandbox_policy_test.go`（新）：`TestCreateResourceStoresAnAllowedSandboxProfile`
    （201，且存下的 `kind_config.sandbox` 与请求一致）、
    `TestCreateResourceRefusesAProfileTheInstanceForbids`（`readonly_root:false` 在未开可写根时
    403 `sandbox_policy_denied`，且列表里没有留下半个记录）。
  - `internal/registry/sync_gate_test.go`（新）：`TestUpstreamRecordsCannotCarryAnExecutionPolicy`
    （记录里塞 `sandbox` 也不会出现在 `KindConfig` 上）、
    `TestSyncNeitherConsultsNorBypassesThePolicyGate`（闸门「拒绝一切」时 fixture 仍导入 3 条、
    `Skipped=0`、闸门一次都没被调用）。没有用 httptest 上游：同步客户端受 SSRF 守卫、拒 loopback，
    而更关键是**上游本来就不可能产出 sandbox 块**，那样测到的只是连接，不是这条契约。
  - `internal/store/store_test.go`：`TestDemoResourcesDeclareNoExecutionPolicy`——seed 绕闸安全
    的前提是 demo 条目从不声明执行策略，这条用例守住前提。
  - `internal/registry/kinds_test.go`：`TestValidateEgressAllowlist`（IP / CIDR / IPv6 / 括号式 /
    主机名 为合法；空串、`*`、URL、`host:port`、带空格、`!`、路径 为非法），并各走一次
    `ValidateKind` 的真实注册路径。
- **顺带修掉一个真缺陷（被上一条用例照出来）**：`validateEgressAllowlist` 的
  `strings.ContainsAny(a, " /\t")` 排在 `net.ParseCIDR` 之前，于是**任何 CIDR 都被拒**、`ParseCIDR`
  分支永远不可达——与函数注释「an exact IP, a CIDR, or a hostname」自相矛盾。现在只拦空白与 `*`，
  斜杠交给 CIDR 解析；非 CIDR 的斜杠串仍被主机名模式（`^[\w.-]+$`）拒绝，URL / `host:port` / 路径
  照旧非法。**这是本轮唯一的产品行为变化**，方向是「让注释说的能力真的可用」。

### 2. 验证（本机 go1.27.4 windows/amd64 实测）

| 项 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/{netutil,registry,handlers,store}/` | 四包全绿 |
| `go vet ./internal/{netutil,registry,handlers,store}/` | 无输出（0 warning） |
| `internal/registry` 覆盖率 | **89.3% → 90.4%** |
| ↳ `validateEgressAllowlist` | **15.4% → 100.0%** |
| ↳ `validateMCP` | 88.2% → 94.1% |
| `internal/handlers` 覆盖率 | 84.2%（未变；注册路径本已被其它用例覆盖，新用例钉的是闸门语义） |
| `internal/netutil` 覆盖率 | 100.0%（未变） |
| `internal/store` 覆盖率 | 4.5%（本机无 `DATABASE_URL`，仍需真实库；新用例不依赖库） |
| 两条 SSRF 用例 | 本机 **PASS**（前提成立，跳过分支未触发；跳过路径只对透明代理环境生效） |

- 未验证：有透明出站代理的环境下两条用例的 SKIP 行为（本机没有该条件，只能由代码路径保证）；
  `store` 的真实库覆盖率仍待 `make test-cover`（`DATABASE_URL` 在场时）。
## M26 — 能力下发：把 mcp / skill 交付给已注册的 agent（2026-11-26）

### 1. 做了什么

- **绑定（零迁移）**：`AgentConfig` 复用 `skills`（语义升级为 skill 资源 id，历史自由文本不报错）
  并新增 `mcp`（mcp 资源 id）。`validateAgent` 只做结构校验（`mcp` ≤ 50、拒绝空串），
  **不在 `Upsert` 持锁路径上调 `Get`**（会死锁），引用解析延迟到渲染时刻。
- **渲染**：新增 `registry.DistributionOf(reg, agent, filter)`。解析走 `GetMany` 并按
  100 分批（历史记录可能带任意长的自由文本列表，截断会把显示问题变成能力缺失）；
  输出 `mcp` / `skills` / `missing` / `unresolved` / `truncated`。`unresolved` 是「引用无法
  解析」（不存在或类型不符），`missing` 是「引用存在、但调用者无权查看、因此本次未交付」——
  三分桶是为了让运维分得清「绑定写错了 id」与「绑定对了但你没权限」。需要说明的是：
  **把 id 放进 `missing` 本身确认了这条记录存在**（同一个 id 直接读记录端点时是刻意 404），
  这是刻意的取舍而非疏漏——该 id 必须已写进 agent 自己的绑定列表、agent 为 public 时本来就在
  `kind_config.agent.skills` 里可见，且记录内容（docs/steps/tools）一条都不进包。包内 env 只出
  key 名，`docs` 单条 8 KiB、整包 32 KiB 并在 rune 边界截断。
- **三条通道**：
  - `GET /api/resources/{id}/distribution`（`resources:read` + `canAccess(read)`）；
  - A2A `message/send` 与 `message/stream` 的消息 `metadata["agenthub.distribution"]`；
  - `POST /api/resources/{id}/distribution`（`resources:write`）：以任务投放，消息带
    `resourceId` 选择器、`distribution: true` 标记与 `agenthub.distribution` data part。
- **包只从服务端上下文进 hub**：`handlers.abilities` 在 `mayInvoke` 之后渲染，经
  `hub.WithDistribution(ctx, dist)` 交给 `hub`，`orchestrator` 填 `InvokeRequest.Distribution`，
  `adapter.agent` 写进 `outboundMessage.metadata`。`params.metadata` 一概不读——
  用例 `TestAClientSuppliedDistributionIsIgnored` 钉住「客户端伪造的包不会到达 agent」。
- **控制台**：agent 抽屉内 `ResourceBindingSelect`（可搜索多选 + 未解析 chip 保留历史值），
  新增加载/预览/下发区块；`store` 新增 `bindingOptions` / `distribution` / `distributionTaskID`
  与失败保留上次成功值的语义。13 语文案（`registry-copy.js` / `docs-copy.js`）齐全。
- **文档同源**：`/docs` 屏与 `docs/docs.md` / `docs_cn.md` 仍由 `web/src/lib/docs-content.js`
  一份数据生成。资源组新增 `groupResourcesNote`（13 语）说明绑定写在 `kind_config.agent`
  上、三条交付通道、只含可见记录、env 只出键名；两条端点的 request/response 写成**单行**
  形状（多行 JSON 会把 md 表格撑破，形状展开与限制写在分组说明里），最后 `make docs-md` 重生成。

### 2. 文件

- 新增：`internal/registry/distribution.go`(+`_test`)、`internal/handlers/distribution.go`(+`_test`)、
  `internal/hub/distribution.go`(+`_test`)、`internal/adapter/agent_distribution_test.go`、
  `web/src/components/ResourceBindingSelect.vue`、`web/tests/distribution.spec.js`。
- 修改：`internal/registry/kinds.go`(+`_test`)、`internal/adapter/{agent,connector}.go`、
  `internal/hub/orchestrator.go`、`internal/handlers/{a2a,handlers}.go`、
  `web/src/{components/ResourceKindForm.vue,views/RegistryView.vue,lib/api.js,lib/store.js,lib/docs-content.js,lib/copy/*}`、
  `e2e/api/cases/02-resources.js`、文档计数六处（`AGENTS.md` / 中英 `README` / 三份 `releasenotes`）。

### 3. 验证（本机 linux/amd64 实测）

| 项 | 结果 |
| --- | --- |
| `gofmt -l` / `go vet ./...` | 无输出 |
| `go test ./...` | 26 包全绿（`no test files` 3 个） |
| `go test -race ./internal/{registry,handlers,adapter,hub}/` | 四包全绿 |
| 覆盖率 | registry **92.1%**、handlers **84.3%**、adapter **96.2%**、hub **91.0%** |
| ↳ 新增函数 | `DistributionOf` 96.7%、`abilities` 100%、`WithDistribution`/`distributionFrom` 100%、`distributionMetadata` 100% |
| `cd web && bun run test` | **26 文件 / 494 用例**全绿（路由计数断言同步到 147） |
| `cd web && bun run build` | 通过（1655 modules） |
| `e2e/api --coverage-only` | **147/147 documented routes have a case** |
| `make docs-md` | 已重生成，无漂移 |

- 未覆盖：`handlers` 里三条防御分支（`loadAgent` 之后的 `distributionOf` 报错、`Hub.Send` 失败），
  只会在 `DistributionOf` 将来新增失败模式时触发；`store` 仍按既有约定依赖 `DATABASE_URL`，
  本机无库时跳过（本次改动不涉及持久层）。

## M27 — e2e 补齐：拓扑 / 自文档两屏 + 线程链断点 + 来源与审计加深（2026-11-26）

### 1. 做了什么

- **两段缺失的界面旅程**：控制台十屏原有六段旅程，`topology` 与 `docs` 从未被真实浏览器点过。
  - `topology.spec.js`：六条 lane 全部渲染（来自 `KINDS` 而非目录，空 kind 也有 lane）、
    点节点后 `.node.selected` 与详情卡同步（选择是 registry/playground 共享的全局状态）、
    边面板与四段 legend 恒在、窗口开关切到「全部」后 lane 与选中不变。
  - `docs.spec.js`：索引 6 章、首章默认 active、点索引跳到 `#sec-http` 且滚动 spy 跟随、
    `version@commit` 徽标非空、端点点开出现 request/response 双样例、再点收起。
- **API 链路断点（真 bug）**：`09-threads-speech.js` 的「create a thread」用
  `res.json?.id || res.json?.thread?.id` 取 id，但 `POST /api/threads` 返回的是
  `threads.Thread` 结构体本身（无 json tag），字段名是 `ID`。于是 `threadId` 永远为空，
  **后续 7 条用例全部以「threadId unavailable」跳过**——它们看起来是「实例不支持」，
  实际是从未执行过。改为先读 `ID`（保留小写与包装形状作为兼容），与
  `05-stream-events.js`、桌面端 `ThreadListView.vue` 的既有读法对齐。
- **线程事件流从恒跳到真跑**：`GET /api/threads/{id}/events` 会先回放已有消息再订阅，
  而用例建的是空线程，只能超时跳过。先投两条不带 mention 的普通消息（不产生委派任务），
  让回放有内容可断言。
- **来源屏从「可达或拦截」升级为真写**：持有 `sources:manage` 时开抽屉、填名字与 URL、
  断言 POST 201、抽屉关闭、卡片出现且 endpoint 与两个操作按钮就位，再走走控制台自己的
  confirm 删除并断言 204 + 卡片消失；无权限的身份仍断言路由守卫（不伪造结果）。
  全程不点同步：fixture 同步会往目录里导入记录，控制台删不掉。
- **审计屏从「过滤栏可见」升级为完整回路**：切时间窗发出的是服务端读（非前端筛选）、
  链校验按钮打出 `/api/audit/verify` 且 `.audit-chain[data-state=ok]`、行点开抽屉且
  `prevHash`/`hash` 两栏都在、Escape 关闭抽屉。

### 2. 文件

- 新增：`e2e/ui/journeys/{topology,docs}.spec.js`。
- 修改：`e2e/api/cases/{05-stream-events,09-threads-speech}.js`、
  `e2e/ui/journeys/{admin,governance}.spec.js`、文档计数四处
  （`AGENTS.md`、`README.md`、`README_cn.md`、`e2e/README.md` 两处）。

### 3. 验证（本机 linux/amd64，对 127.0.0.1:3500 真实例实测）

| 项 | 结果 |
| --- | --- |
| `e2e/api --coverage-only`（严格） | **147/147 documented routes have a case** |
| `make e2e-api` | **186 passed / 0 failed / 35 skipped**（此前 178 / 0 / 43） |
| ↳ 由跳过转为实跑 | 线程创建、历史、发消息、@mention、清空、语音、删除、事件回放，共 8 条 |
| `make e2e-ui` | **14 passed**（6 文件 12 条 → 8 文件 14 条） |
| `gofmt -l` / `go vet ./...` / `go test ./...` | 无输出 / 无输出 / 全绿（本次未改 Go 代码，作为回归基线） |

- 剩余 35 条 SKIP 全部是实例能力或外部依赖：路由相关 17 条（`AGENTHUB_ROUTER_ENABLED=false` 13 条、
  `/api/router/events` 模块未启用 503 两条、由路由禁用派生的 triggerId / ticketId 两条）、
  备份关闭 9 条（`AGENTHUB_BACKUP_MODE=off` 8 条 + 还原用例 1 条）、`AGENTHUB_E2E_*` 开关 8 条
  （pushCallback 一个开关对应两条用例）、无 OAuth provider 1 条。
  「unavailable」类跳过现在只剩路由禁用派生的两条。

## M28 — 第十轮完整度补齐：如实陈述 / owner 隔离 / auth 失败路径 / SKIP 原因下传 / backup 还原覆盖（2026-11-26）

### 1. 做了什么

- **修正一处不准确的声称（行为零变更）**：`/api/resources/{id}/distribution` 的三分桶说明改写为
  如实描述——`unresolved` 是引用无法解析，`missing` 是引用存在但本次未交付，因此**会**确认该 id
  对应一条记录；保留三分桶是为了运维能分辨「绑定写错」与「权限不足」。判定逻辑、JSON 字段名、
  13 语用户文档与 `docs-copy.js` 一律未动。
- **store 的 owner 隔离用例**（`internal/store/owner_isolation_test.go`，`DATABASE_URL` 门控）：
  同一套四步矩阵（列表只见自己 → 空 owner 语义 → 按 id 读他人行得到「不可见」→ 按 id 写/删他人的行
  改不动）覆盖 `schedules` / `channels` / `computers` / `files` / `threads` 五个 store；子表另列
  `channel_messages`（`ListDeliveries`/`GetDelivery`/`UpdateDelivery` + 去重 + 父渠道不存在）与
  `thread_messages`（`ListMessages`/`ClearMessages`）。注释写明这组用例覆盖的是 **Go 侧谓词**
  （`ownedWhere`/`ownedChildWhere`），RLS 由 `tests/rls_test.go` 以 `RLSEnforce: true` 单独断言，
  两类防线不互相替代；`files.List`/`threads.ListThreads` 空 owner 不放宽、`threads` 的
  `ListMessages` 只由策略兜底，都按实际行为断言而不是按期望。
- **auth 失败路径**（`internal/auth/auth_failure_test.go`，零生产改动）：以「嵌入既有 fake 再覆写」
  注入故障，覆盖 `Register`/`Login`（未配置、仅 OAuth 账号、锁定窗口、计数写失败、重置失败、
  会话写失败、UA 截断）、`recordLoginFailure` 的错误臂、`BootstrapAdmin`（读失败、晋升、
  Update 失败、弱口令、默认名）、`Principal`/`Authenticate`（无 store、空 token、令牌查不到、
  用户读失败、账号停用、`authz.Load` 失败、密钥 Touch 失败仍放行）、`Logout`/`Sessions`/
  `RevokeSession`（单条/全部/列表失败）与 `CompleteOAuth` 的 store 臂；`password.go` 覆盖畸形
  编码（盐/密钥非 base64、迭代数为 0/负数/缺失、非本 KDF）返回 false 而非 panic。
- **e2e SKIP 原因向下游传播**：`runner.js` 在三处跳过（`enabled === false`、`enabled` 返回字符串、
  `SkipError`）把原因记进 `ctx.state.skipReasons[<provides>]`，成功或失败时清除；`requireState()`
  把原因拼进派生 SKIP。`provides` 只标在**会因配置而跳过**的生产者上（渠道、连接器、线程、文件、
  执行节点、计划任务、电脑卡、检查点、A2A 可发送资源），因此 `channelId unavailable` 不再掩盖
  「渠道功能未启用」。
- **backup 补覆盖**：
  - `restore_schema_test.go`（外部测试包）：建 `it_backup_<hex>` 临时 schema，用带
    `options=-c search_path=…` 的 DSN 跑 `store.Migrate`，灌一行 resource + 一行 task +
    一行 task_artifact，`Dump` → 改写数据 → `Restore`，断言行数复原、检查点后写入的行消失、
    父子关系完好、`schema_migrations` 与 manifest 一致、序列已推进到还原后的最大值，收尾
    `DROP SCHEMA … CASCADE`。全程不触碰 `public`，因此不需要 `AGENTHUB_TEST_BACKUP_RESTORE`
    （那个开关守的是 `engine_db_test.go` 的破坏性路径）。外部测试包是为了让 `internal/store`
    与 `internal/backup` 同时可用：`store` 反向依赖 `backup`，包内测试会成环。
  - `service_edges_test.go`（包内）：`Reloaders`/`ReloaderFunc`（顺序、nil 成员、首个失败即停）、
    `Quiesce`/`now`/`Dir`/`EngineName`、`Checkpoint`（空 kind 默认、忙碌、目录写失败零残留、
    Finish 失败、静态加密落 `.enc` 且删明文并写 `.sha256`、prune 失败不影响已落盘的检查点）、
    无 catalogue 的读路径、`Path`/`Delete` 的四道闸门（未完成行、丢文件、目录外路径、
    归档/摘要删不掉）、`Restore` 的信任链（未完成行、丢文件、非归档字节、无法解密、
    构建比归档旧、Applied 读失败、无 Applied 直通）、失败臂（回滚检查点、Drain、Migrate、
    Reload、目标行 Finish、归档缺 payload）、`Prune` 的保留规则、`runDue` 五态、
    `Run` 的 MarkInterrupted 两态、`writeArchiveHash`、归档助手（`shortHex`/`shortID`/
    `stageDump` 的 Size/Reader/关闭后报错）、`EncryptFile`/`DecryptFile` 的截断与错钥、
    `ParseDailyTime`/`Schedule.Next`/`Validate`/`ParseCron`/`cronField.has`/`matchDay`、
    `SelectEngine` 在无客户端时的「点名要它」与「可回落」两态。
  - `pgdump_fakeclient_test.go`（包内，`DATABASE_URL` + 非 Windows）：`lookPath` 指向临时 shell
    脚本，在隔离 schema 里真跑 `Dump`/`Restore`，断言 argv（`--format=custom`、正列表
    `--table schema.<表>`、连 SERIAL 的序列一起点名、`--clean --if-exists --single-transaction`、
    归档路径在最后）、非零退出映射为 `ErrEngineFailed` 且口令被抹成 `***`、客户端不产出文件时报错；
    顺带覆盖只有 pg_dump 引擎才走的 `rowCounts` 与 `archiveSequences`。

### 2. 新用例发现的一个真实缺陷（已修）

`channelsStore.RecordDelivery` 用「插入后再 SELECT 一次，查到就算写入」判断去重，而
`ON CONFLICT DO NOTHING` 之后那行**必然**存在（冲突时是上一次写的那行），于是返回值恒为 `true`。
后果不只是统计：`handlers/channels.go` 的幂等短路因此从不生效，同一 webhook 重投会被**再次**
转发进线程并重复委派任务。改为以 `RowsAffected` 判断本次是否真的写入
（`internal/store/channels_store.go:238-247`），去重语义与端口注释一致。

### 3. 文件

- 新增：`internal/store/owner_isolation_test.go`、`internal/auth/auth_failure_test.go`、
  `internal/backup/{restore_schema_test.go,service_edges_test.go,pgdump_fakeclient_test.go}`。
- 修改：`task.md`、`internal/registry/distribution.go`（仅字段注释）、
  `internal/registry/distribution_test.go`（仅注释）、`internal/store/channels_store.go`（上述缺陷）、
  `e2e/lib/{runner.js,assertions.js}`、`e2e/api/index.js`、`e2e/README.md`、
  `e2e/api/cases/{04-a2a,08-channels-connectors,09-threads-speech,10-files,11-sandboxes,12-schedules-computers-knowledge,15-backups}.js`
  （仅新增 `provides` 声明）。

### 4. 验证（本机 linux/amd64，PG 16 实例 :5434）

| 项 | 结果 |
| --- | --- |
| `gofmt -l` / `go vet ./...` | 无输出 / 无输出 |
| `go test ./...`（无 `DATABASE_URL`） | 全绿，DB 用例按命名原因跳过 |
| `go test ./...`（有库，`-count=1`） | 全绿 |
| `go test -race ./internal/{store,auth,backup}/`（有库） | 三包全绿 |
| `internal/store` 覆盖率 | 无库 **4.5%**（门控未变）/ 有库 **36.4% → 44.7%** |
| `internal/auth` 覆盖率 | **84.5% → 91.5%** |
| `internal/backup` 覆盖率 | 无库 **57.9% → 65.7%** / 有库 **65.6% → 86.1%** |
| `cd web && bun run test` | **26 文件 / 494 用例**全绿 |
| `e2e/api --coverage-only` | **147/147 documented routes have a case** |
| `e2e` API（`AGENTHUB_CHANNELS_ENABLED=false`） | **176 passed / 1 failed / 44 skipped**；7 条渠道派生 SKIP 带上游原因 |
| `e2e` API（`AGENTHUB_CHANNELS_ENABLED=true`） | **185 passed / 1 failed / 35 skipped**（PASS 不降，渠道派生 SKIP 消失） |

- 唯一 FAIL 是 `audit chain`：本机共享库的 `audit_log` 在早前会话留下过断点（两次运行断在同一
  事件 id，说明是历史数据而非本轮写入），与本轮改动无关，全新库上不复现。
- 渠道关/开两态的 PASS 差 9 条（创建渠道 + 7 条派生 + 1 条依赖渠道的读），符合预期。

### 5. 已知缺口（不可达或门控，逐条登记）

- `internal/auth`：`HashPassword` 的 `rand.Read` 失败（`Register`、`BootstrapAdmin` 各一处）、
  `openSession` 的 `NewToken` 失败、`NewToken`/`NewID` 自身的随机源失败——都需要包级随机源接缝，
  本轮按「不改生产代码」保留未覆盖。
- `internal/backup`：`aes.NewCipher`/`cipher.NewGCM` 的构造器错误（密钥长度与算法固定，永假）、
  已关闭 `stageDump` 的 `Write`、`tx.Commit`/`tx.Rollback` 失败、系统临时目录创建失败、
  `pgconn` 连接/TLS 失败、`io.Copy` 写端失败——需要注入文件系统或连接，代价大于收益。
- `internal/backup` 的 `writeArchiveHash` 在加密成功后失败那一条（`service.go:216`）只写 WARN，
  不改变检查点结果；要复现得让同一目录「可写归档、不可写 `.sha256`」，没有接缝只能靠 chmod 时序。
- `internal/store`：无库时整体跳过（延续既有约定，文案 `DATABASE_URL not set: skipping
  DB-backed store test (make db-up)`）；有库时余下缺口是各 store 的 `tx.Commit`/`tx.Rollback`
  等驱动错误分支。
- e2e：`triggerId` / `ticketId` 两条派生 SKIP 没有上游原因可带——它们的生产用例**通过了**，只是
  该实例没有产出 id（路由禁用）；这与「上游用例跳过」不是一回事，故不硬凑原因。

## M29 — 修正 e2e 的 audit chain FAIL：测试污染了全局链锚点（2026-11-26）

### 1. 症状与诊断

`e2e/api` 的「the hash chain verifies」在共享库上恒红，`/api/audit/verify` 报
`ok:false`，`brokenAt` 停在**创世行**（id=1，`e3276eea…`），reason 为
`prev_hash does not match the previous row`。两次运行断在同一事件 id。

逐行核对后，链本身是完好的：6743 行逐行重算，`hash == Hash(prev_hash, 内容)`
无一例外，从空种子起整条链 `VerifySegment` 通过。真正的断点是
`audit_chain_anchor` 里的一行：

```
hash = audit-anchor-20261126033136.212200478-new-hash
event_id = audit-anchor-20261126033136.212200478-new
```

这不是任何真实行的 hash，而是 `TestAuditStorePruneRecordsTheChainAnchor` 用
`uniqueName("audit-anchor")` + `"-new-hash"` 造出来的。`Verify` 在该表有行时以它
为 seed（`AnchorRetention`），而表中没有哪一行的 `prev_hash` 等于这个字符串，
于是校验在**第一行**就判定断链——后面的 6742 行根本没被走到。

写入路径：`Prune` 每次都会 upsert 这一行（设计如此，retention 剪枝后幸存头要靠它
做种子），而该测试结束时 `t.Cleanup(auditCleanup)` 又跑了一次 `Prune(2004)`，
把锚点覆盖成最新被删行（2003 年那条测试行）的 hash，随后没有任何代码把它放回去。
`audit_chain_anchor` 是单行全局表，所以这条测试残留对**所有**调用方生效：控制台、
下一个 e2e 运行、任何排查审计的人。

（`audit_log` 的 56 个 id 跳号与断链无关：那是 `Append` 的
`ON CONFLICT DO NOTHING` 与回滚消耗掉的序列值，不是被删的行。）

### 2. 修复

- **测试不再留下自己的种子**（`internal/store/audit_store_test.go`）：
  `requireAuditLedger` 先读出锚点现值再注册 `t.Cleanup` 恢复它。cleanup 是 LIFO，
  它先于 `auditCleanup` 注册，因此在该用例自己的 prune 之后执行；恢复用 retention
  身份 upsert，原有的行写回原值，原本没有行则写回**空 hash**——`Anchor()` 把空
  hash 当作「从未剪枝」，语义与缺行一致，也就不需要 `audit_chain_anchor` 的 DELETE
  权限。同时把 `audit_chain_anchor` 的 UPDATE 权限检查提到
  `requireAuditLedger`：这一组用例都会 prune，都应能写回。
- **数据修复（仅本机共享库，不是发布步骤）**：删除那行测试残留锚点。链从 id=1
  起、从未真正剪枝过，所以正确状态就是「无锚点」。

### 3. 验证

| 项 | 结果 |
| --- | --- |
| `go test ./internal/store -run TestAuditStore`（有库） | 全绿；跑完后 `audit_chain_anchor` 为一行空 hash（无锚点语义） |
| 重建实例后 `GET /api/audit/verify` | `{"checked":6744,"ok":true}` |
| `e2e/api`（对 127.0.0.1:3513） | **177 passed / 0 failed / 44 skipped**，`the hash chain verifies` PASS |

## M30 — 第十一轮补齐：审计链跨实例串行 / CI 必需 DATABASE_URL / router SKIP 原因 / 三个长尾包覆盖（2026-11-26）

### 1. 审计链的"单写者"从进程内变成跨进程

**问题**（第十一轮报告 §5）：`internal/audit/recorder.go` 在进程内按内存 `r.prev` 盖
`prev_hash`/`hash`，`internal/store/audit_store.go` 只负责插入，`LastHash` 与 INSERT 之间
没有任何跨会话串行。两个实例共享一个 PostgreSQL 时，各自按自己看到的尾续链 → 链分叉，
`/api/audit/verify` 从另一实例写下的第一行起报断链（报告用双实例 A/B 撞出 id=1685 的断点）。

**修复**：

- 新增 `audit.Stamp(prev, events) string`：按 PostgreSQL 的微秒精度截断时间、顺序盖
  `prev_hash`/`hash`、返回新链尾。它成为链接规则的**唯一实现**（原 `Recorder.append` 里的
  那段逻辑删除，微秒截断用例随之迁到 `chain_test.go`）。
- `audit.Store.Append` 的签名改成 `(ctx, events) (tail string, err error)`：盖章是"读尾 +
  插入"的一部分，而只有持有事务的实现才能把两者锁在一起，因此盖章责任下沉到 store。
  `Recorder` 只负责有界队列 + 批量交付，`prev`/`prevID`/`mu` 一并删除；`Run` 启动时的
  `LastHash` 保留为连通性探针（`gatedStore` 用例仍以它为闸门）。
- `store.auditStore.Append`：`scopedTx` 开事务 → `SELECT pg_advisory_xact_lock(auditChainLockKey)`
  → 读尾 → `event_id IN (?)` 剔除已存在行 → `audit.Stamp` → 一条批量 `INSERT ... ON CONFLICT
  (event_id) DO NOTHING` → 返回新尾。锁键 `0x61676875622d6175`（"aghub-au"），与
  `migrationLockKey` 不同值，迁移与写入互不阻塞。
- `Prune` 也改走 `scopedTx` 并取同一把锁：否则剪枝可能删掉 append 刚读到的尾行，或让锚点与
  写入交错（锚点是唯一能证明"前缀被合法移除"的地方）。
- `store.scopedTx`：恒开事务（事务级咨询锁只在事务块内合法），ctx 带 identity 时照旧
  `set_config` 注入 RLS 身份；`scoped` 行为不变，不给无身份调用平白加事务。
- 重投批次先剔除已存在的 `event_id` 再盖章：否则会给 `ON CONFLICT` 拒绝插入的行算出 hash，
  下一行就指向一个没有行携带的 hash——断链由写者自己制造。

**性能**：每批（默认 ≤64 行 / 500 ms）多一次主键倒序取一行 + 一次 `event_id` 唯一索引查询，
都是 O(1)；不锁表、不做 `FOR UPDATE` 扫描，持锁时长 = 一次批量 INSERT。没有常驻会话锁，
连接池不会被长期占用。

### 2. 文档不再把"单写者"留给读者猜

`README.md` / `README_cn.md` 的审计段、`requirements.md` 的审计条目、`AGENTS.md` 的硬规则
都写明：串行化由 `pg_advisory_xact_lock` 在"读尾 + 盖章 + 插入"的同一事务内完成，**跨实例成立**；
保留期 `Prune` 取同一把锁。

### 3. 文件

- `internal/audit/{audit.go,chain.go,recorder.go}`：端口签名、`Stamp`、writer 瘦身。
- `internal/store/{audit_store.go,scope.go}`：咨询锁 + 盖章 + 去重、`scopedTx`。
- `internal/audit/{chain_test.go,recorder_test.go}`、`internal/store/{audit_store_test.go,scope_test.go}`、
  `internal/handlers/audit_reads_test.go`：适配新签名；新增 `TestStampLinksTheBatchAndReturnsItsTail`、
  `TestAppendHandsTheBatchToTheStoreUnstamped`、`TestScopedTx*`、
  `TestAuditAppendWaitsForTheChainLock`（另一连接持锁时 Append 必须阻塞，跨进程语义的确定性证明）、
  `TestAuditConcurrentWritersKeepOneChain`（两个独立连接池并发写，窗口内仍是一条可校验的链）。

### 4. 验证（本机 linux/amd64，PG 16 实例 :5434）

| 项 | 结果 |
| --- | --- |
| `go test ./internal/audit/` | 全绿 |
| `DATABASE_URL=… go test ./internal/store/` | 全绿 |
| `DATABASE_URL=… go test -run 'TestAudit|TestScoped' ./internal/store/ -v` | 14 个用例全 PASS，含锁串行与并发两条 |
| 跑完之后 `audit_chain_anchor` | 1 行、空 hash（"从未剪枝"语义，未留测试种子） |

### 5. CI 里 `DATABASE_URL` 从"最好有"变成"必须有"

**问题**（§9.2）：`testdb.DSN` 在变量缺失时 `t.Skip`，这在本地是设计（离线全绿），在 CI 里是陷阱：
每个带库用例自我跳过、整轮绿、覆盖率数字描述的是离线子集，而报告读者以为那是产品。第十一轮
报告正是靠人工比对才发现的。

**修复**（三层，互为兜底）：

- `.github/workflows/ci.yml`：`go` 与 `go-restricted` 两个 job 在 checkout 之后、装 Go 之前各加一步
  `DATABASE_URL is required`，缺失时 `::error::` + `exit 1`；`go` job 另加 `make test-cover` 与
  `coverage.out` 产物上传（`if: always()`，日志里的数字无法再按包重算）。
- `internal/testdb/ci_guard_test.go` 新增 `TestDatabaseURLIsSetInCI`：`CI` / `GITHUB_ACTIONS` 存在而
  `DATABASE_URL` 缺失时 `t.Fatal` 并给出修复指引，否则 `t.Skip` 并在文案里说明"非 CI 下门控跳过是设计"。
  这样 GitLab / Jenkins 之类不读本文件的 CI 也不会静默跳过。
- `Makefile`：`test-cover` 依赖新的 `require-database-url`，无库直接拒出数并说明哪些包会被门控跳过；
  新增 `test-cover-offline`，明确标注"只量离线子集"并列出被门控的包；`.PHONY` 同步。

### 6. e2e 最后一个 SKIP 原因缺口

`e2e/api/cases/13-router.js` 里 `create a trigger` 与 `tickets are listed` 补 `provides: 'triggerId'` /
`'ticketId'`，因此路由被关（`routerOrSkip`）跳过时，下游 `GET .../triggers/{id}`、`.../tickets/{id}`
的 SKIP 行会带上上游原因，而不是只留一句"state missing"。空工单列表是新实例的合法状态，改成
`skip('ticket list: the board has no tickets yet')`，不会再给下游塞一个 `undefined`。运行器
（`e2e/lib/runner.js`）未改，`provides` 机制本就存在。

### 7. 三个长尾包的覆盖率

基线为本机带库实测（router 91.8% / handlers 84.3% / backup 86.1%），全部沿用既有测试骨架，
未新造框架：

- `internal/handlers`（84.3% → **90.5%**）：新增 `a2a_paths_test.go`、`admin_paths_test.go`、
  `apikeys_paths_test.go`、`auth_paths_test.go`、`channels_paths_test.go`、`computers_paths_test.go`、
  `domain_errors_test.go`，走 `store_failures_test.go` 的"嵌入可用 fake 再覆写"故障注入与
  `malformed_test.go` 的畸形输入表，覆盖未接线依赖、请求体畸形、权限边界与各错误码分支。
  **顺手修掉一处真缺陷**：`userView` 里 `roles == nil` / `groups == nil` 的兜底是死代码——
  `append([]string{}, nil...)` 本来就返回非 nil 空切片；用例照出来后删掉这两个分支，保留注释说明
  "空成员必须渲染成 `[]` 而不是 `null`"。
- `internal/router`（91.8% → **95.2%**）：新增 `engine_rule_paths_test.go`（规则命中/未命中/无触发器）、
  `eval_merge_test.go`（决策合并与置信度取舍）、`filter_compose_test.go`、`memory_store_branches_test.go`
  （memory 回退的所有分支），走 `passes` 生命周期与 `compose` / `cron` / `filter` / `assess`。
- `internal/backup`（86.1% → **90.6%**）：新增 `unreached_arms_test.go`，并在 `copy_test.go` 补
  `shortWriter` 用例。覆盖：`Pack` 的父目录不可写 / 目标是目录 / 载荷中途失败（且不留半截文件）/
  **声明长度大于实际载荷**（tar 的 `missed writing` 让 manifest 与载荷对不上，必须失败）；
  `WriteCheckpoint` 的暂存目录不可建、`CreatedAt` 归零补齐、归档名被目录占用；
  `ReadManifest` 的 JSON 损坏 / 版本超前 / 只有载荷没有 manifest / gzip 里不是 tar；
  `Extract` 的目标写入失败与"拒绝时仍带回 manifest"；`FileChecksum` 传目录；只读目录里的
  `newStageDump`；`EncryptFile` 写满设备、`DecryptFile` 源缺失；`SelectEngine` 客户端齐全与
  只有 `pg_dump` 没有 `pg_restore`；`codeOf` 的六个分支；`Checkpoint` 的加密失败（行标
  `backup_encrypt_failed`、明文不落地）与 `.sha256` 写失败（只告警）；加密归档的完整
  `Restore`（解密两次、临时文件清理）与 `TMPDIR` 不可用时拒绝；`Delete`/`SaveSchedule`/
  `SeedSchedule` 的目录层故障；`Run` 记下定时检查点失败后继续跑。`writeFrame` 的五个短写臂
  由 `shortWriter`（第 N 次写入起返回 `ErrClosedPipe`）逐条打穿。

**仍未覆盖、且不打算伪造的臂**（都在 `task.md` 里写明理由，而不是加 seam）：`copy.go` 需要
断连/权限错误的 SQL 臂（属 `tests/backup_integration_test.go` 的真实库语义）、`archive.go` 的
`tar.Close`/`gzip.Close`/`Sync` 失败、`crypto.go` 的 nonce 写成功但密文写失败（需要容量恰好的
写入端）、`newID` 的 `crypto/rand` 失败、`fileSize` 在 checksum 与 stat 之间被删除的竞态。

### 8. 本轮文件

- `internal/backup/unreached_arms_test.go`（新增）、`internal/backup/copy_test.go`。
- `internal/testdb/ci_guard_test.go`（新增）。
- `.github/workflows/ci.yml`、`Makefile`、`e2e/api/cases/13-router.js`。
- `README.md` / `README_cn.md` / `requirements.md` / `AGENTS.md`：审计链表述与 `test-cover` 口径。

### 9. 验证（本机 linux/amd64，PG 16 实例 :5434，`CI=` 空）

| 项 | 结果 |
| --- | --- |
| `gofmt -l ./internal ./cmd ./tests` | 无输出 |
| `go vet ./...` | 干净 |
| `go test -count=1 ./...`（无 `DATABASE_URL`） | 全绿，门控用例 SKIP |
| `CI=1 go test ./internal/testdb/ -run TestDatabaseURLIsSetInCI`（无库） | **按预期 FAIL**，文案点名变量与修法 |
| 同上但带 `DATABASE_URL` | ok |
| `DATABASE_URL=… go test -race -count=1 ./...` | 全绿（1m26s） |
| `DATABASE_URL=… make test-cover` | 全绿；router **95.2%**、handlers **90.5%**、backup **90.6%**，总计 86.2% |
| `cd e2e && bun run api/index.js --coverage-only` | 147/147 |
| `audit_log` 测试种子 | 用例自身用 `preserveChainAnchor` 做 LIFO 还原；本轮未额外落种子（未再手工查表，容器 exec 被拒） |

## M31 — 出站 A2A 正确性：错误映射 / 对端任务续答 / 上下文复用（2026-11-28）

对齐 `aria-agent-cloud`（`agent/docs/adr/0027` dsh 沙箱运行时、`0028` / `followups/agenthub-a2a.md`
的 A2A 服务端契约）。**沙箱侧不需要改动**：dsh 是 agent 自己的回合运行时，与本仓 docker provider
不是同一层（本仓已有 `--cap-drop ALL` / `no-new-privileges` / 非 root / 只读根 / tmpfs / 内存 CPU
pids 限额）；唯一遗留是 `egress_allowlist` 的宿主侧收口仍靠侧车，见 `requirements-sandbox.md` §2.1。
本轮全部是客户端（本仓作为 A2A 调用方）的缺口。

### 1. 做了什么

- **P0 错误映射**：新增 `internal/adapter/a2a_codes.go`——`remoteRPCError` / `remoteHTTPStatus` 把对端
  的数字码映射成本地码（`-32004` 按 `message` 区分 `agent_not_found`），两个新码
  `a2a_remote_error`（502）/ `a2a_insufficient_scope`（403）。取卡、`message/send`、`message/stream`
  （含 SSE 帧）不再一律 `resource_unreachable`；`healthFromInvoke` 把两者记为 `degraded`；
  `adapterError` 保留本地码到 `message` 与 `data.code`；`writeDomainErr` 优先用 `data.code`（状态仍
  取自己的表）。`internal/registry/kinds.go` 只改注释：空 `egress_allowlist` = 未声明策略 = 不限制。
- **P1 对端任务续答（适配器）**：`PeerTask{ResourceID,Endpoint,TaskID,ContextID}`、`PeerClient`
  (`ResumePeer`/`CancelPeer`/`PollPeer`)、`InvokeRequest.PeerContext`、`InvokeResult.Peer/PeerContext`。
  `ResumePeer` 先 `tasks/resume`，`-32602` 用 `metadata.decision`（由答复文本判定 allow/deny）重试一次，
  随后轮询到终态；`CancelPeer` 把 `task_not_cancelable` / `task_not_found` 当成功；轮询/传输超时改报
  `adapter_timeout`（`peerTransportError`），不再把"慢"说成"不可达"。默认超时 120s → **300s**，
  资源可经 `kind_config.agent.timeout_ms` 覆盖（上限 30 分钟，`validateAgent` 校验）。
- **P2 持久化与分支**：`PendingInput.Peer` / `model.TaskPending.Peer`（迁移 `034_a2a_peer.sql`）；
  `hub.park` 携带 peer；`Hub.Resume` 先向对端续答、成功后才追加历史并 CAS 到 `working`——
  `invalid_params` 保留 park（历史不动）、对端已无此任务（`task_not_found`/`task_not_resumable`/
  `method_not_found`/`resource_not_found`）先 best-effort cancel 再走旧路径、其它错误记答复并置 failed；
  `Hub.Cancel` 在本地置 `canceled` 前 best-effort `tasks/cancel`（10s 预算）。flow 的 `Outcome`/`RunResult`
  透传 `Peer`（含 parallel 分支）。
- **P3 上下文复用**：线程消息把线程 id 写进 `message.contextId`（`handlers/threads.go`）；hub 以
  `(owner, resource, scope)` 记住对端 `contextId`（新表 `a2a_peer_contexts`，迁移 `035`，RLS 同
  `031`/`shared_files`），出站时带上；对端 `-32005`（上下文仍被别的任务占用）→ 删缓存并以无
  `contextId` 重试一次，用新 id 修复映射；`default` 匿名桶不缓存；TTL 90 天、写入路径触发清理、
  每小时最多一次。`Origin.Conversation` 与 `Origin.Scope` 分开：后者决定沙箱租约能否复用，前者只
  用来给会话缓存做键，`Send` 不因这条改动获得租约复用。
- **控制台**：`errors-copy.js` 13 语新增两码，`docs-content.js` 补 403/502 行与适配器码表；
  `errors.spec.js` 补本地化用例。`/docs` 的 A2A `Message` 形状补 `contextId`，`mSend` 13 语写明
  「同一 `contextId` 继续同一会话」，`docs-content.spec.js` 钉住；`docs/*.md` 只由 `make docs-md` 重生成。

### 2. 取舍（明确不做 / 未做）

- **空 `egress_allowlist` 不改语义**：由「不限制」改成「全拒绝」是安全策略变更，需单独批准；本轮
  只把注释改成与代码一致。
- **仍在 `working` 的远端任务无法取消**：hub 没有 per-task 的 cancel 函数，A2A 调用不可中断，取消
  只能覆盖"停在 `input-required` 的那一张"。记为后续项（需要 per-task context 取消 + 异步收尾）。
- **`runParallel` 仍会丢掉 `OwnerID` / `Scope`**：`FlowContext` 只克隆 `Text/Kind/Keys`。这是既有
  缺陷，修它会改变并行成员的租约复用语义，不在本轮批准范围内。
- **`Resume` 的并发窗口**：对端续答发生在本地 CAS 之前，两次并发的 `tasks/resume` 会各发一次
  （控制台在 `working` 期间禁用按钮）。加 per-task 锁需要新的 hub 级状态，留作后续。
- **`a2a_remote_error` 的 JSON-RPC 数字码仍是 `-32007`**：P0 已把这映射钉进
  `TestAdapterErrorMapping`，本轮不改；本地码在 `message` 与 `data.code` 里，控制台按本地码本地化。

### 3. 文件

- 新增：`internal/adapter/a2a_codes.go`(+`_test`)、`internal/adapter/agent_peer_test.go`、
  `internal/hub/peer_test.go`、`internal/hub/peer_context.go`(+`_test`)、
  `internal/store/peer_context_store.go`(+`_test`)、`migrations/034_a2a_peer.sql`、
  `migrations/035_a2a_peer_contexts.sql`、`internal/handlers/domain_err_test.go`。
- 修改：`internal/adapter/{agent,connector}.go`、`internal/hub/{orchestrator,flow,task,store}.go`、
  `internal/handlers/{api,threads}.go`、`internal/registry/kinds.go`、`internal/model/model.go`、
  `internal/store/{task_store,store_test}.go`、`cmd/agenthub-server/main.go`、
  `web/src/lib/{errors.js,docs-content.js,copy/errors-copy.js,copy/docs-copy.js}`、
  `web/tests/errors.spec.js`。

### 4. 验证（本机 linux/amd64，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| `gofmt -l` / `go build ./...` / `go vet ./...` | 无输出 / 通过 / 干净 |
| `DATABASE_URL=… go test -race ./...` | 全绿（迁移 `034`/`035` 实跑，store 的 peer 列与 `a2a_peer_contexts` 用例均未跳过） |
| `cd web && bun run build` | 通过 |
| `cd web && bun run test` | 26 文件 / 495 用例全绿 |

- 新增用例覆盖的正常/异常双路径：对端拒绝答复（保持 park）、对端丢失任务（cancel + 旧路径）、
  对端内部错（记答复并 failed）、对端二次挂起（新 peer 地址）、取消被拒仍本地生效、资源被删除后
  resume 回落、缓存读/写故障不影响任务、上下文 `-32005` 重试且修复映射、匿名 scope 不缓存、
  90 天清理只删过期行、owner 隔离。

## M32 — 第十二轮：九个包补到 100%，删掉构造上不可达的分支，修掉复核出的四个缺陷，入口拆成可测的 `run()`（2026-11-29，测试为主）

### 1. 起点与终点（`-coverprofile` 口径，`DATABASE_URL` 必设）

| 包 | 前 | 后 |
| --- | --- | --- |
| `internal/store` | 46.0% | **100.0%** |
| `internal/testdb` | 9.4% | **100.0%** |
| `internal/handlers` | 90.5% | **100.0%** |
| `internal/registry` | 92.0% | **100.0%** |
| `internal/auth` | 91.5% | **100.0%** |
| `internal/router` | 95.2% | **100.0%** |
| `internal/hub` | 98.0% | **100.0%** |
| `internal/adapter` | 99.0% | **100.0%** |
| `internal/sandbox` | 99.9% | **100.0%** |
| `internal/backup` | 90.6% | 98.2%（余 22 条，见 §4） |
| `cmd/agenthub-server` | 26.3% | **95.9%**（余 14 条，见 §4；入口已拆成可测的 `run()`，见 §6） |

全仓一次跑（`make test-cover`）：**15807 条语句、36 条未覆盖、99.8%**；排除 `cmd/` 后
15469 条语句、22 条未覆盖、99.86%。剩余的 36 条恰好只落在上面最后两行（22 + 14），
其余包为**逐语句**全绿。`cmd` 那一行是 §6 的成果：同一个数字从 26.3% 到 95.9%，靠的是把
`main()` 的直线拆成 `run() int` 并用真库启动它，不是加断言凑数。

### 2. 手法（都可复用）

1. **语句级故障注入**：`internal/store/coverage_faults_test.go` 的 `failNthStatement(db, op, n)`
   给 GORM 挂 callbacks，让第 n 条 query / create / update / delete / raw / row 失败。GORM 在
   `db.Error != nil` 时不再执行，这与驱动真的报错走同一条路径——`Stats` 的第三次 `Count`、
   `DeleteRole` 的第二条 `DELETE` 这类"同一语句在同一函数里出现多次"的臂，只有计数到第 n 次才够得着。
2. **私有 schema**：`freshSchemaDB` / `emptySchema` 为每个用例建自己的 schema 并在
   `t.Cleanup` 里 drop，迁移用例因此可以反复跑而不互相污染（M30 之后 CI 强制 `DATABASE_URL`，
   这里不再有"没库就跳过"的假绿）。
3. **包级窄接缝**：只在"机器坏了"或"十分钟后"这类测试拿不到的条件下开一个变量，
   **默认值与改动前逐字一致**，生产代码里没有任何开关：

   | 位置 | 变量 | 默认值 | 驱动的臂 |
   | --- | --- | --- | --- |
   | `internal/auth/auth.go` | `randRead` | `crypto/rand.Read` | 会话 token / id / API key / 口令盐的 RNG 失败 |
   | `internal/registry/registry.go` | `randRead` | 同上 | `NewID` 的兜底后缀 |
   | `internal/router/engine.go` | `randRead` | 同上 | `newID` 的兜底 |
   | `internal/backup/crypto.go` | `readRandom` | 同上 | 归档 nonce / 检查点 id |
   | `internal/registry/sync.go` | `fetchClient` | `NewHTTPClient()` | 不开 socket 的上游目录 |
   | `internal/handlers/handlers.go` | `sseKeepAlive` | `15 * time.Second` | SSE keep-alive 帧 |
   | `internal/handlers/a2a.go` | `canonicalMethod` | `a2a.Canonical` | 协议层认识、分发器还没接的方法名 |
   | `internal/handlers/api_admin.go` | `hashPassword` | `auth.HashPassword` | 口令无法加盐 |
   | `internal/handlers/api_apikeys.go` | `newAPIKeyToken` | `auth.NewAPIKeyToken` | 进程无法铸密钥 |
   | `internal/hub/orchestrator.go` | `pushPruneInterval` | `10 * time.Minute`（原 const） | 回调记录的保留期清理 |

   `Hub.peerPruneAt` 由 `atomic.Int64` 改成 `sync.Mutex + int64`：单飞判定是"间隔到了没有"，
   抢不到锁的一方不该推进它没拿到的那个时间戳；行为与 CAS 版一致，只是不用再写一个
   "CAS 输了"的可达性说明。
4. **构造上不可达的分支直接删**（§3），不为可测给生产代码加开关。
5. **异步断言等效果**：需要"某件事终于发生了"的地方一律轮询到条件成立，不写 `time.Sleep` 当断言。

### 3. 删掉的分支与理由（逐条，均已核对调用路径）

| 位置 | 删掉的臂 | 为什么不可达 |
| --- | --- | --- |
| `handlers/api.go` `streamTaskEvents` | `<-ch` 的 `!open` 返回 | `ch` 只由 `defer` 的 `cancel` 关闭，而 defer 在循环返回之后才跑 |
| `handlers/threads.go` `handleThreadEventStream` | `<-merged` 的 `!open` 返回 | `subscribeMerged` 的 `done` 先逐个 `cancel`、再 `wg.Wait()`、最后 `close(out)`：relay 全部退出后才关 `out`，不可能有 relay 往已关的 `out` 写 |
| `handlers/api_sync.go` `handleSyncSource` | `code == "" → internal` 兜底 | `Sync` 只在两处置 `failed`，两处都写码；`AsError` 对未知错误恒返回 `internal` |
| `handlers/distribution.go`（pull / push 两个端点） | `distributionOf` 的错误分支 | `DistributionOf` 只对 `nil` 与非 agent 记录报错，`loadAgent` 已把两者都挡在前面 |
| `handlers/files.go` `handleUploadFile` | `*http.MaxBytesError` 分支 | 服务自己的上限比外层请求上限更严，`Upload` 对尺寸只返回 `ErrTooLarge` |
| `handlers/sandbox_nodes.go` `handleReportNodeJob` | `queue.Complete` 的错误分支 | `JobQueue` 从不删条目，刚用同一个 id 读到的任务必然还在 |
| `handlers/api_admin.go` `handleCreateUser` | 第二次 `userStore()` 检查 | `Register` 是在 `s.users != nil` 判断之后才写入的，走到这里 store 必然在 |
| `auth/oauth.go` `CompleteOAuth` | `identity.Subject == ""` | google / github / oidc / wechat 四个 `Exchange` 都拒空 subject（它是绑定的主键） |
| `router/engine.go` | `maxAttempts`（默认 3）与 `backoff`（默认 5s）的零值兜底 | 只有 `NewEngine` 能造 `Engine`，它先 `normalize()` 把 ≤0 换成默认值 |
| `registry/sync.go` `UpsertSource` | `ParseNamespaceID` 的错误 | 上一行 `ValidateSource` 用同一个解析器跑同一个字段 |
| `registry/sync_http.go` `Fetch` | `NewRequestWithContext` 的错误 | `ValidateURL` 已用同一个 `url.Parse` 接受过同一个字符串（只剩 nil ctx，见 §5） |
| `registry/sandbox_config.go` `validateSandbox` | 负数上限、`args_prefix` 无前缀两条 | 同一函数第 96 行已经调用 `sandbox.ValidateProfile(c.Profile())`，而 `Profile()` 逐字复制这些字段 |
| `registry/registry_store.go` `sourceRowFromSource` | 空 namespace 补 `default` | 列上有 `default:default`，GORM 省略零值字段 → 数据库补默认值（`TestSourceStoreDefaultsAnEmptyNamespace` 钉住这条行为） |
| `store/db.go` `OpenWithOptions` | `db.DB()` 错误、显式 `sqlDB.Ping()` | 未设 `DisableAutomaticPing`，`gorm.Open` 已经 ping 过同一个连接池 |
| `store/migrate.go` | `fs.ReadDir` 错误、`len(names)==0`、空迁移报错 | 迁移经 `embed` 进二进制，根目录与 `.sql` 文件在编译期就定了 |
| `store/{resource,push,task,threads}_store.go` | `model.NewJSONField` 的错误（12 处） | 入参是 `[]string` / `map[string]string` / 只含字符串的结构体，`json` 对这些恒成功 |
| `sandbox/procgroup_unix.go` | `cmd.Process == nil` 保护 | `exec.Cmd` 只在 `Start` 赋过 `Process` 之后才启动 `watchCtx`，`Cancel` 只从那里被调用 |
| `hub/notifier.go` | `json.Marshal` 错误 | `pushPayload` 是定长字符串结构 |
| `hub/task.go` `CanTransition` | `from == unknown` 与 `switch` 的 `default` | `Valid()` 之后、未终态的状态只剩 submitted / working / input-required / unknown，前三个各有 case，第四个落到末尾那条 `return false` |
| `backup/crypto.go` `EncryptFile` / `DecryptFile` | `aes.NewCipher` 与 `cipher.NewGCM` 的错误分支（各 2 条，共 4 条） | 密钥是 `sha256.Sum256` 的输出，恒 32 字节；AES 的构造只对 16/24/32 之外的长度报错，GCM 接受全部 AES 块长。两处改成带注释的 `block, _ :=` / `gcm, _ :=`——理由写在紧邻的注释里，不是无言的忽略（§5 第 4 条修的正是"无言的忽略"，区别在于那里错误可达） |

### 4. 仍缺的 40 条（如实陈述，未凑数）

- **`internal/backup` 22 条 / 19 块**，全部是"关闭或重新打开时才失败"的真实 I/O 臂：
  `archive.go` 的 `tw.Close()` / `gw.Close()`（2）、`stage.Size()` 紧跟成功的 `Seek`（1）；
  `copy.go` 的 `stage.Size()` / `stage.Reader()`（2）、`stage.Close()`（1）、两处 `f.Close()`（2）、
  重新 `os.Open` 刚写的分块文件（1）；`pgdump.go` 的 `f.Close()`（2）、`os.OpenFile` 刚 `MkdirTemp`
  出来的目录（1）；`service.go` 的 `FileChecksum`（1）、`filepath.Rel` 两个已 `Abs` 的路径（1）、
  刚建目录里的 `os.Create`（1）、恢复时第二次 `toPlaintext`（`verify` 已在同一请求里调过一次，1）、
  自家临时文件的 `Seek`（1）与 `Close`（1）、调度器的 `case <-ticker.C`（1）。
  要覆盖它们只能：给整个 backup 加一层文件系统接口（为测试改生产结构），或用真实写盘故障
  （ENOSPC / 延迟分配回写失败；`/dev/full` 在写 tar 头就失败、管道有 64K 缓冲，都够不着 `Close`）。
  原来还差 4 条在 `crypto.go` 的 `aes.NewCipher` / `cipher.NewGCM`（加解密各两处），属**构造上不可能**
  ——密钥是 `sha256.Sum256` 恒 32 字节，两个构造都不会失败——已按 §3 删除，故 22 条里不再有它们。
- **`cmd/agenthub-server` 14 条 / 11 块**（338 语句的 95.9%）：§6 把 `main()` 拆成 `run() int`
  并用真库起了 13 种装配形态之后，剩下的每一条都要么是真实 I/O 臂，要么要求子系统返回一个
  它当前实现里不返回的错误：
  - `main.go:72` / `:786` 两处 `Close` 失败（进程退出时关连接池、迁移连接收尾）——真实 I/O 臂，
    只有驱动在 `Close` 时报错才走到，与 `internal/backup` 那 26 条同类，不为它造故障。
  - `main.go:179` / `:221` / `:276` 三个后台循环的 `Run` 返回错误（sandbox 清扫 / backup 调度 /
    router 心跳）：三个 `Run` 终止时都返回 `nil`，错误分支是给"以后会返回错误"留的日志口。
  - `main.go:215` 备份策略 `SeedSchedule` 失败：可达，但需要"迁移成功、而 `backup_schedules`
    读不了"的库，构造出来的假库比这条臂本身更假，故不做。
  - `main.go:261` 调度器的 `ThreadLink` 闭包体（2 条）：只有调度器真的为一张票据建了线程才调用，
    要求一次真实票据走完整轮。
  - `main.go:386` `Shutdown` 失败（2 条）：要 15s 超时窗口里仍有活跃连接，只能在用例里挂一条
    长流并故意拖住关停，代价是每条用例必等 15 秒。
  - `main.go:417` 内置 provider 重名：内置清单是编译期常量，不重名。
  - `main.go:659` `SelectEngine(dsn, "")` 出错（2 条）：空 `prefer` 恒回落到 COPY 引擎，而
    `newCopyEngine` 不返回错误——按 §2 第 4 条这本该删，但删掉就得写 `engine, _ :=`，
    与 §5 第 4 条刚修掉的"忽略错误"同形，故保留并在运行期如实断言不可达。
  - `main.go:957` `files.NewService` 出错：唯一错误条件是 `Store == nil`，而
    `store.NewFilesStore(db)` 对非 nil 的 `db` 恒非 nil。同理保留。


### 5. 复核时发现并**在本轮修掉**的问题（四条生产缺陷 + 两处测试污染）

四条生产缺陷都是"复核覆盖率时顺着调用路径读出来的"，不是覆盖率数字逼出来的；每一条都补了在旧代码上
必红、在新代码上必绿的用例，所以下面写的是根因，不是补丁。

1. **`internal/hub/broker.go`：`Publish` 会向已关闭的通道发送（panic）**。
   `Publish` 在 `b.mu` 里拍快照、**锁外**逐个非阻塞发送；`cancel` 在 `b.mu` 里 `close(ch)`。
   两者交错时 `Publish` 手里的快照已经指向被关掉的通道 → `send on closed channel`。
   `subscribeMerged` 在客户端断开时要连着 `cancel` 若干订阅，而任务仍在发布，窗口很宽。
   修法：把扇出挪进 `b.mu`（发送本身是 `select`/`default`，持锁不会阻塞）。
   回归用例 `internal/hub/broker_publish_test.go` 的
   `TestPublishRacingCancelNeverSendsOnAClosedChannel`（60 轮 × 32 订阅者 × 128 次发布）：
   把旧函数体临时还原后 12ms 就 panic，修好后 `-race` 1.5s 通过。
2. **`internal/registry/sync.go` `GetSource` 的接口契约是错的**：store 返回 `(nil, nil)` 时它给出
   `(nil, true)`，`Sync` 紧接着解引用 `src.Enabled`。出货的 `sourceStore` 只返回 `ErrNotFound`，
   所以线上不可达，但契约本身不成立。修法：`if err != nil || src == nil { return nil, false }`。
   回归用例 `TestGetSourceTreatsANilRowAsNotFound`（`sync_edges_test.go`）用一个"返回 nil 行"的
   store 断言拿到 `(nil,false)`，且 `Sync` 报 `CodeNotFound` 而不是解引用。
3. **`internal/store/authz_store.go` `SetUserRoles` / `SetUserGroups` 的去重在 PostgreSQL 上不成立**：
   旧实现逐条 `Create`，撞 23505 就 `continue`——可 23505 会**中止整个事务**，于是紧接着的
   `DELETE` 得到 `current transaction is aborted`。一批角色里带重复 id 就会把这次写入整体搞坏。
   （原用例按"现状"钉住了这个坏行为，属于把 bug 写成契约。）修法：进事务前用 `dedupe()` 折叠 id，
   一次批量 `Create` 配 `clause.OnConflict{DoNothing: true}`，空清单提前返回，不再赌错误码。
   `TestAuthzStoreMembershipValidation`（`authz_store_test.go`）的断言从"重复必须报错"改成
   "重复折成一行"，并通过。
4. **`internal/registry/sync_http.go` `Fetch` 的 `req, _ :=` 会 panic**：`ValidateURL` 只保证解析
   成功，不保证 ctx 非 nil；nil ctx 下 `http.NewRequestWithContext` 返回 `(nil, err)`，下一行
   `req.Header.Set` 直接崩。修法：把错误分支恢复出来，返回 `CodeUpstreamMalformed`。
   回归用例 `TestHTTPClientReportsAMissingContext`（`sync_http_test.go`）直接调 `Fetch(nil, …)`。
5. **（测试污染，非生产缺陷）`tests/` 按 `relname` 查系统表，缺 schema 限定**。
   `TestRLSEveryPolicyTableIsForced` 用 `SELECT … FROM pg_class WHERE relname = ?` 找
   `task_pending` 等 15 张表，没有限定 namespace。§6 的启动用例会在**同一个数据库**里建私有
   schema 并真迁移，于是同一个 `relname` 在 `pg_class` 里有多行，无 `ORDER BY` 的
   `Row().Scan` 可能读到"别人的 `task_pending`"——那张表在迁移跑到 026 之前还没有
   `ENABLE`/`FORCE`。实测在本轮一次 `go test ./...` 里复现：`enabled=false forced=false`、
   包级 FAIL、退出码 1（此前几轮只是**碰巧**先读到 public 那一行）。同一文件的
   `audit_log_no_truncate`「恰好 1 条」与 `tasks` 的策略计数也会被并发 schema 放大。
   这个模糊查询在本轮之前就成立（`internal/store` 的私有 schema 也在这个库里建表），
   §6 把它从"偶尔"变成了"必现"。修法：`tests/rls_test.go` 与
   `tests/backup_pgdump_test.go` 的四处这类查询统一加
   `AND … relnamespace = current_schema()::regnamespace`——"哪张表"本来就该由 schema 决定，
   与 M28（自家测试污染审计链锚点）/ M48（截图 spec 留在中文）是同一类问题。
6. **（测试污染，同一类）两个包共享一条审计链尾**。`internal/store` 的 12 条审计用例断言的是
   "链尾"（`LastHash` 取全表最新一行），而 `tests/rls_test.go` 为验证 `audit_log` 的策略，
   会往**同一个** `public.audit_log` 里直接插 `hash` 为空的行（用完再删）。两个包在
   `go test ./...` 里并行时，"重放没有移动链尾"就变成了"谁最后写"：实测读到了 RLS 用例那行
   未加哈希的 `a replayed batch moved the tail: <hash> -> ""`，包级 FAIL、退出码 1。
   修法：审计用例改在**包级私有 schema**（`TestMain` 里跑完 `DROP SCHEMA … CASCADE`；12 条用例
   本来就串行，只需与已部署的链隔离，不必彼此隔离，所以整包只付一次迁移代价），
   需要第二个连接的用例拿同一个 DSN 再开一个池（`secondAuditHandle(t, dsn)`），
   部署侧的授权断言（`audit_log` 的 `DELETE`、`audit_chain_anchor` 的 `UPDATE`）仍在已部署库上跑，
   `preserveChainAnchor` 保留——同一个 schema 内这 12 条用例之间仍要复原锚点。


### 6. 把入口拆成可测的 `run()`（方案 C）

`main()` 原来是一条直线：10 处 `os.Exit(1)`、最后阻塞在 `ListenAndServe` + 等信号。
它的每一个装配分支都只在生产里存在——环境变量写错、目录不可写、数据库迁移失败，这些
"启动即失败"的行为此前**一条用例都跑不到**。方案 C 的做法是改入口结构，而不是给测试开后门：

1. **`main()` 只剩 `os.Exit(run())`；`run() int` 装全部装配**。10 处 `os.Exit(1)` 改成 `return 1`，
   好处不止是可测：`os.Exit` 会跳过 `defer`，改成 `return` 之后连接池、审计记录器、
   沙箱/调度/备份的 `Stop()` 在**每一条**提前返回的路径上都会跑。
2. **一处行为变更（有意）**：listener 起不来（端口被占）原来 `slog.Error` 之后**退出码 0**，
   现在 `code = 1`。对 supervisor 来说"进程起来了又干净退出"和"进程没起来"必须能区分，
   这是原实现的真缺陷，`TestRunReportsAFailedListener` 钉住它。
3. **`newFilesService` 改为返回 `(*files.Service, error)`**：它原来在三条错误路径里自己 `os.Exit`，
   拆出来后 `run()` 统一记账并 `return 1`，`AGENTHUB_FILES_DIR` 不可用 / S3 配错 / 服务建不出来
   这三种拒绝也就能被用例观察。
4. **三个窄接缝（默认值与改动前逐字一致，生产没有开关）**：

   | 位置 | 变量 | 默认值 | 驱动的臂 |
   | --- | --- | --- | --- |
   | `main.go` | `notifyContext` | `signal.NotifyContext` | 关停路径：用例给自己发一个可取消的 ctx，而不是给测试进程发 SIGTERM |
   | `main.go` | `sessionSweepEvery` | `time.Hour` | 会话清扫的第二个 tick |
   | `main.go` | `auditPruneEvery` | `24 * time.Hour` | 审计保留清理的第二个 tick |

5. **五段匿名闭包提成函数**：`sandboxChecker` / `sandboxPolicy` / `backupReloaders` /
   `backupApplied` / `backupMigrate`。它们此前是无法单独调用的闭包字面量，现在是能直接喂
   依赖的纯装配函数，行为一字未改。
6. **新增 `cmd/agenthub-server/run_test.go`（747 行、23 条用例）**，两类：
   - **13 种启动形态**（15 条用例）：3 条"起来了"（全功能开 / 全功能关 / 降级仍起），
     12 条"拒绝并退出 1"（坏配置、连不上库、迁移失败、沙箱 provider 不可用、文件目录不可写、
     S3 endpoint 非 http、端口被占、seed 写不进去、bootstrap 管理员写不进去、命名空间表读不出来、
     声明式 provider 建不出来、重名声明式 provider）。
   - **8 条纯装配/循环**：`TestMainExitsWithRunsVerdict`（真子进程，钉 `main` → `os.Exit` 的退出码）、
     `sandboxChecker` 的拒绝、`sandboxPolicy` 的根目录与配额、会话清扫的 tick、
     同步源的两种结局、备份的两个 reloader、备份的 schema 钩子、审计保留清理的 tick。
   - **私有 schema**：`schemaDSN(t)` 为每条用例 `CREATE SCHEMA cmd_boot_<纳秒>` 并在
     `t.Cleanup` 里 `DROP … CASCADE`，同时用 `options=-c app.system=on -c search_path=<schema>`
     把迁移、seed、bootstrap 全关在里面。所以用例跑在**真实迁移出来的库**上，
     跑完不共享库留一行（M28 的教训）。`twoSchemas` 再给"运行时库与 DDL 库不是同一个"的
     那三种拒绝用。
   - 没有数据库时 `DATABASE_URL` 为空即 `t.Skip`，与 `internal/store` 等包的闸门一致；
     CI 已强制设置该变量（M30 §5），所以线上不会假绿。

### 7. 文件

- 新增 62 个测试文件：`internal/store/`（`coverage_faults_test.go`、`coverage_schema_test.go`、
  `*_store_test.go` 等 27 个）、`internal/handlers/`（`cov_*.go` 14 个）、`internal/backup/`（6 个，
  含 `fake_pg_test.go` 的进程内假 `pg_dump`）、`internal/registry/`（4 个）、`internal/router/`（3 个）、
  `internal/auth/`（3 个）、`internal/hub/`（`coverage3_test.go` + 本轮新增的 `broker_publish_test.go`）、
  `internal/adapter/agent_peer_edge_test.go`、`internal/testdb/testdb_direct_test.go`、
  `cmd/agenthub-server/run_test.go`（§6）。
- 修改 51 个文件：§2 的接缝与 §3 的删除（生产代码共 25 个文件，含本轮删掉 AES 死臂的
  `internal/backup/crypto.go`；其余是随行为调整的既有测试）、§5 的四处生产修复
  （`internal/hub/broker.go`、`internal/registry/{sync,sync_http}.go`、
  `internal/store/authz_store.go` 及其用例）与第 5、6 条的测试修复
  （`tests/rls_test.go`、`tests/backup_pgdump_test.go`、`internal/store/coverage_schema_test.go`
  的 `TestMain` 与包级私有 schema、`internal/store/audit_store{,_faults}_test.go`）、
  §6 的入口拆分（`cmd/agenthub-server/main.go`、`main_test.go`），外加本文件、
  `requirements.md` §8.1 与 `README.md`。

### 8. 验证（本机 linux/amd64，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| `gofmt -l ./internal ./cmd ./tests` | 无输出 |
| `go build ./...` / `go vet ./...` | 通过 / 干净 |
| `DATABASE_URL=… go test -count=1 ./...` | 全绿（包级 0 FAIL）。`-v` 下 2725 条 RUN：**2708 PASS（含子用例）、14 SKIP、3 FAIL**——那 3 行是 `expectFatal` 用 `testing.RunTests` 在**独立**的 `*testing.T` 里要求失败（证明 `must` 会中止用例），不影响套件退出码 |
| `DATABASE_URL=… go test -count=1 -race ./...` | 全绿，130s，26 个有测试的包全部 `ok`，日志里 0 处 `DATA RACE` |
| `DATABASE_URL=… make test-cover` | 15807 语句 / 36 未覆盖 / **99.8%**（`cmd` 95.9%、`internal/backup` 98.2%，其余逐包 100.0%） |

- §5 第 5、6 条修好后：`./tests/` 与 `./cmd/agenthub-server/` 并发 `-count=2` 连跑两轮全绿
  （此前该组合在 `go test ./...` 里复现过 `enabled=false forced=false`）；`go test -count=1 ./...`
  连跑两轮全绿（86s）；跑完复查 `pg_namespace`，`cmd_boot_%` / `store_audit_%` 残留为 0。

- 那 14 条 SKIP 都不是"没库所以跳过"：3 条 helper 进程用例在父进程里必然跳过、正文在子进程跑；6 条要 `pg_dump` / `pg_restore`（本机未装）或
  `AGENTHUB_TEST_BACKUP_RESTORE=true`（会重写整库，默认关）才跑；1 条要求宿主**没有** `bwrap`，
  本机装了；4 条（`TestRestrictedRoleSkipsEveryGate/*`、`TestDSNSkipsInsteadOfFailingWhenUnset/offline`）
  本身就是"在断言跳过闸门"，跳过即通过。未装 `pg_dump` 时那些引擎路径由 `pgdump_arms_test.go` 的
  进程内假 `pg_dump` 覆盖，所以 `internal/backup` 的数字不受影响。
- 每包精确复测（`-coverprofile` + `go tool cover -func`）：§1 表里九个包均为 `100.0%`，
  不是四舍五入；`cmd` 为 95.9%（338 语句、14 未覆盖）、`internal/backup` 为 98.2%
  （1231 语句、22 未覆盖）。

## M33 — 出站 A2A 的 e2e：本机对端 stub，13 条用例覆盖取卡 / 上下文复用 / park → resume / cancel / 四种失败（2026-11-29）

### 1. 起点：契约有单测，没有 e2e

M31（`internal/adapter/a2a_codes.go`、`PeerClient`、`hub/peer_context.go`）把「agenthub 作为
A2A 调用方」写进了代码，单测在 `internal/adapter/agent_peer_test.go` / `internal/hub/peer_test.go`
里全绿，但 `e2e/api/cases/` 里 **没有任何一条**提到 `peer`、`contextId` 或 `ResumePeer`：

- 种子 `demo-agent` 没有 `card_url`，`agentConnector.Invoke` 直接走 `mockAgentInvoke`，
  于是「取卡 → message/send → 远端 park → tasks/resume → 跟随到终态」整条链路在 e2e 里不存在；
- `-32001 task_not_found` 的回落（重新跑一遍）、`-32602 invalid_params` 的 `metadata.decision`
  重试、`egress_allowlist` 拒绝 —— 三处都只有单测；
- 反过来最坏的假绿是：对端根本不可用，任务却报 `completed`。

### 2. 做了什么

- 新增 `e2e/lib/peer-stub.js`：`node:http` 在 `127.0.0.1:0` 起一个真 A2A 服务
  （`GET /.well-known/agent.json`、`POST /a2a` 的 `message/send` / `tasks/get` `tasks/resume`
  `tasks/cancel`），记录每一次 JSON-RPC 调用（method / params / result / error），
  `byMethod()` / `lastTaskID()` 供断言；`close()` 先 `closeAllConnections()` 再 `close()`，
  否则 Go 客户端的 keep-alive 会让清理等到空闲超时。
  脚本化提示词：`ask:` 挂起、`ask: decision` 拒绝自由文本、`ask: lost` 丢失任务、其余直接完成。
- 新增 `e2e/api/cases/17-a2a-peer.js`（13 条，`route` 只用已文档化的 `POST /a2a` /
  `POST /api/resources`，覆盖守卫仍是 147/147）：
  1. 起 stub 并注册 `kind_config.agent.card_url` 指向它的 `agent` 资源；
  2. `message/send` 完成，答案文本与 `agent.a2a` artifact 的 `provider` = `a2a:e2e peer`
     （证明走的是真调用而不是 mock），并断言 card 真的被取过；
  3. 同一 `message.contextId` 的第二个回合带上对端分配的 `contextId`；
  4. 另一个 `contextId` 不复用（连空 `contextId` 都不带，更不会串到第一个会话）；
  5. `input-required` 的 park 把对端的**问题**原样留在本地任务上（`status.message`）；
  6. `tasks/resume` 把答复发到**对端那张任务**（`params.id`）、带 `metadata.answer`，
     再经 `tasks/get` 跟随到 `completed`，artifact 落到本地任务；
  7. `-32602` 之后用 `metadata.decision=allow` 重试一次（两次调用都断言）；
  8. `tasks/cancel` 真的到达对端（`params.id` = 对端任务 id），本地 `canceled`；
  9. `-32001` 之后回落「把答复当新 prompt 重跑」，本地 `completed`；
  10-13. 连接被拒 → `resource_unreachable`、卡片是 HTML → `provider_malformed`、
      卡片 404 → `resource_not_found`、端点不在 `egress_allowlist` → `sandbox_policy_denied`
      （并断言对端调用计数没变，即拒绝发生在调用之前）。
- `e2e/README.md`：新增「The A2A peer stub」一节（为什么不需开关、脚本化提示词表、
  1s 轮询的代价、端口是临时的），入口清单补一句"最后一组 A2A 是出站方向"，
  目录树补 `peer-stub.js`，排障表补审计链 500 那一行（见 §4）。
- `requirements.md` §17 写下这段边界与验收（不新增开关、四种机器码、失败的用例必须是 FAIL）；
  `AGENTS.md` 的「测试」条补一句：出站 A2A 的可观测面由本机 stub 覆盖，别改成 opt-in。

### 3. 验证（本机 linux/amd64，PG 16 :5434，`AGENTHUB_SEED_DEMO=true`）

| 项 | 结果 |
| --- | --- |
| `bun run e2e/api/index.js --coverage-only` | **147/147**（新增用例没有幽灵路由） |
| 干净库（`agenthub_e2e_clean`，新建 → 跑完 drop）`make e2e-api` 等价命令 | **188 passed / 0 failed / 46 skipped**，新增 13 条全绿 |
| 长期开发库（`:3500`，同一天历史行 1038+ 事件） | 187 passed / **1 failed** / 46 skipped；唯一 FAIL 是审计链校验，见 §4 |
| 本轮新增用例在两次运行中 | 13/13 PASS；stub 的 socket 与 7 个临时 agent 资源均由清理栈回收（报告里 0 cleanup warning） |

- 干净库那一轮是权威数据：它同时证明「审计链校验本身没坏」和「新增用例不依赖开发库的历史」。

### 4. 顺带定位（未修）：`/api/audit/verify` 对历史行报 500

- 现象：开发库上 `the hash chain verifies` FAIL，`expected 2xx, got status=500 code=internal_error`；
  干净库上同一用例 PASS。
- 根因（实测，非推测）：`audit_log` 里有 **43 行** `jsonb_typeof(metadata) = 'array'`，
  `auditEventFromRow` 把 metadata `Decode` 进 `map[string]any` 时失败 → `Verify` 返回 error →
  `httputil.WriteErr` 退化成 500。这些行的时间全在今天 00:54–08:55 UTC，`source`/`path` 为空、
  `path` 形如 `/api/tasks.get`、metadata 是 `{"note":"kept"}` 或 `[]`：**不是本版本写的**
  （当前唯一的构造点 `insertAuditRows` 把 `map[string]any` 序列化成对象，写不出数组；
  那批形状是私有 schema 修复前 `internal/store` 审计用例写进部署库的夹具）。
- 为什么不在本轮修：metadata 参与链哈希（`audit.canonicalMetadata`），非对象文档无法被重算，
  所以这不是「读宽容一点」能解决的；要么定义历史行的重算规则，要么给出专门的机器码
  （现在是裸 500），两者都要改冻结的审计契约并同步 13 语文案 —— 属于独立一轮。
  本轮只把现象、根因与「干净库通过」的量测写进 `e2e/README.md` 的排障表。
- 对 CI 无影响：e2e job 每次用新的 Postgres service，链从空开始，该用例 PASS（本机干净库实测同形）。

### 5. 文件

- 新增：`e2e/lib/peer-stub.js`、`e2e/api/cases/17-a2a-peer.js`。
- 修改：`e2e/api/cases/index.js`（注册 `c17`）、`e2e/README.md`、`requirements.md` §17、
  `AGENTS.md`（测试条一句）、本文件。


## M34 — 审计链：`metadata` 不是对象的历史行不再让 `/api/audit/verify` 裸 500（2026-11-29）

### 1. 现象与根因（实测）

- M33 §4 记的现象：长期开发库上 `the hash chain verifies` FAIL，
  `expected 2xx, got status=500 code=internal_error`；同一份代码在干净库上 PASS。
- 本轮复测根因（不是推测）：开发库 `audit_log` 7570 行里有 **43 行** `jsonb_typeof(metadata) = 'array'`，
  `hash = ''`，`event_id` 形如 `evt-…`，`action = 'tasks.get'`，`source` / `path` / `actor_kind` 为空。
  这 43 行是**已删除的** `TestAuditStoreRefusesUndecodableMetadata` 每次运行 `INSERT … '[]'::jsonb`
  留下的：审计表只有 retention 一条合法 DELETE，`auditCleanup` 的 prune 截止到 2004 年，删不到它们，
  于是跑一次留一行。
- 500 的代码路径：`auditEventFromRow` 把 `metadata` `Decode` 进 `map[string]any` 失败 → `Verify`
  返回 error → `handleVerifyAudit` 交给 `httputil.WriteErr`，而它对这个 error 没有机器码映射 →
  裸 `500 internal_error`。**一个读不出的装饰字段，让整条校验变成第二次故障。**

### 2. 修法：列类型只承诺"合法 JSON"，不承诺"对象"

- `audit.Event` 新增 `MetadataRaw json.RawMessage`（`json:"-"`，永不渲染）：非对象文档原样挂在事件上。
- `canonicalMetadata(e)` 改为：有 map 就 marshal map（与原来一致）；没有 map 就把 `MetadataRaw`
  **解码后重新编码**再入摘要（`canonicalDocument`）。jsonb 交回来的键序/空格不是 `encoding/json` 的形状，
  直接哈希原文会把健康行判成篡改；`"null"` 与空文档同权，与 `model.NewJSONField` 把 JSON null 存成
  SQL NULL 的口径一致；解不开的文档贡献空串，与"map 序列化失败"的既有盲点同形。
- `insertAuditRows` 遵守同一条不变式「**摘要覆盖什么就存什么**」：事件没有 map 但有 `MetadataRaw`
  时按原文写回列里，否则哈希覆盖了文档、列里却是 NULL，store 自己的 verifier 就会判自己断链。
  （该写分支当前没有产品调用方——`Append` 只收新事件；保留它是因为 store 是通用组件，
  读出来的事件被回写时必须不凭空断链，用例 `TestAuditStoreRoundTripsNonObjectMetadataThroughTheChain` 钉住。）
- `auditEventFromRow` 不再返回 error：解不出 map 就把文档放进 `MetadataRaw`、`Metadata` 留空。
  `List` / `Segment` / `Get` 因此对历史行**照常返回**，`/api/audit/verify` 走出 200 + `ok:false` +
  `brokenAt`（第一处断点），而不是 500。**没有新增算法规避断链**：43 行的 `hash` 本来就是空，
  它们从来没有被串进链，报"断在这里"就是事实。

### 3. 行为变更与删掉的用例

- 删除 `TestAuditStoreRefusesUndecodableMetadata`：它断言 `Get` / `List` / `Segment` 对数组 metadata
  **返回 error**，正是本轮要改掉的行为。取而代之的是
  `TestAuditStoreReadsNonObjectMetadataWithoutFailing`（读得出来、`MetadataRaw` 带着文档、
  `Verify` 给出 `ok:false` + 该行 id 而不是报错）与
  `TestAuditStoreRoundTripsNonObjectMetadataThroughTheChain`（写回列里仍是数组、
  行哈希可重算、含该行的链校验通过、无文档时列仍为 NULL）。
- 新增 `internal/audit` 用例 5 条：数组文档改变摘要且空格不影响、从 map 写出的行读回后摘要不变
  （往返等价）、JSON null 等于没有、解不开的文档贡献空串、含一条非对象 metadata 的链仍能通过
  `VerifySegment`。`TestHashCoversEveryField` 补 `metadataRaw` 一项。
- 这两组用例都不再依赖"污染部署库"：`internal/store` 的审计用例本来就在
  私有 schema（`auditScratchSchema`）里跑，删除的那条用例是最后一个直接写部署库的。

### 4. 验证（本机 linux/amd64，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| `go test -count=1 -race ./...`（`DATABASE_URL` 指向开发库） | 全绿，26 个包无 FAIL |
| 覆盖率 | 总计 **99.8%**；`internal/audit` **100.0%**、`internal/store` **100.0%**（`cmd` 95.9% / `internal/backup` 98.2% 为既有决定，未变） |
| e2e 干净库（`agenthub_e2e_auditfix`，建库 → 跑 → drop） | **188 passed / 0 failed / 46 skipped**，`the hash chain verifies` PASS |
| e2e 长期开发库（同一份二进制，`:3500`） | 189 passed / **1 failed** / 44 skipped；唯一 FAIL 是 `the hash chain is broken at c1d242f2…`——**HTTP 200 + `ok:false`**，不再是 500 |
| 端点覆盖守卫（`--coverage-only`） | 147/147 |
| 残留 | 开发库 `resources where id like 'e2e-%'` = 0；验收库已 drop；两个实例均已停 |

- SKIP 数两次不同（44 / 46）来自实例状态（演示资源与已启用模块），与本次改动无关；
  本轮没有新增路由，守卫不变。

### 5. 遗留（数据，不是代码）

- 量测：开发库 7850 行里，**第一处断点其实是 id 7141**（`c1d242f2…`，2026-11-26 05:05:34，
  `GET /healthz`）——它的 `prev_hash` 指向的行已被某次 prune 删掉，属于「保留期删了链条中间一块」，
  与 43 行数组 metadata（id 8012..9289）无关；那 43 行排在断点之后 1471 行，根本没轮到被检查。
  断点之前的 6991 行是完整的（verify 逐行过了 prev+hash 才停在 7141，这是直接证据）。
- 它们删不掉也修不了：DELETE 被触发器拒绝（仅 `app.retention='on'` 例外；该库的 `agenthub`
  是 superuser + BYPASSRLS，所以这条例外实际可用，实测 DELETE 后 ROLLBACK 确认过），
  UPDATE 无条件拒绝，而"重写哈希把链补平"本身就是伪造；单删中间行只会让后继行更断。
- 处置建议：开发库直接重建；部署库把 `ok:false` + `brokenAt` 当作真实数据问题排期处理，
  不再占用一个 500。两类库都不需要改代码，本轮之后也不会再产生这种行。
- **已在同日按方案 A 重建开发库**，见 §7。

### 6. 文件

- 修改：`internal/audit/audit.go`（`MetadataRaw`）、`internal/audit/chain.go`（`canonicalMetadata` /
  `canonicalDocument`）、`internal/store/audit_store.go`（`auditEventFromRow` 不再报错、
  `insertAuditRows` 写回文档）、`internal/audit/chain_test.go`、`internal/store/audit_store_test.go`；
  删除 `internal/store/audit_store_faults_test.go` 里的 `TestAuditStoreRefusesUndecodableMetadata`。
- 文档：`requirements.md`（审计条与 §8.1）、`e2e/README.md`（排障表那一行）、本文件。

### 7. 开发库重建（2026-11-29，方案 A）

- 决策依据（实测，不是估计）：开发库 246 个用户里 245 个是 `@example.com` / `@example.test`
  的 e2e 残留（真账号 1 个），31 个资源 / 13 个任务 / 294 个线程基本是演示种子与 e2e 产物，
  审计 7850 行里 11-26 一天占 3267 行——业务数据可再生产。对比另外两条路：
  留着断点会让本地 `make e2e-api` 长期 1 红（与代码无关的红最容易掩盖真回归）；
  只清审计台账要一次绕过 append-only 的特权 DELETE。故选整库重建。
- 步骤：`pg_dump -Fc` 备份 → `drop database agenthub` → `create database agenthub` →
  带 `AGENTHUB_SEED_DEMO=true` 与 bootstrap 管理员启动（迁移与种子自动跑）。
- 备份：`/home/lemonjia/agenthub-backups/agenthub-dev-20261129-pre-rebuild.dump`（993 KB，
  `pg_restore -l` 数出 50 个 TABLE DATA 段，可读）。要找回某个手工资源/线程的现场，从这份恢复。
- 结果（重启后实测）：

| 项 | 结果 |
| --- | --- |
| schema | 50 张表（迁移全跑） |
| 账号 | 1 个 owner（`admin@example.com`），无残留用户 |
| 全量 API e2e | **188 passed / 0 failed / 46 skipped**，`the hash chain verifies` PASS |
| `GET /api/audit/verify` | `{"checked":272,"ok":true}` |
| `audit_log` 健康度 | `jsonb_typeof(metadata)='array'` **0** 行，`hash=''` **0** 行 |
| 残留 | `resources like 'e2e-%'` = 0；e2e 自注册账号被用例自身软删除（`status='deleted'`），属套件既有行为 |

- 结论：断点自始至终是数据问题，代码侧不需要再改；重建后本地与 CI 同形（干净库从空链开始），
  以后本地 e2e 的数字可以直接与 CI 对齐。

## M35 — e2e：沙箱执行用例不再把"历史租约"当"活租约"；`GET /api/sandboxes` 措辞与行为对齐（2026-11-29）

### 1. 现象与根因（实测）

- 本机完整 e2e（`AGENTHUB_E2E_SANDBOX_EXEC=1`）：`190 passed / 1 failed / 43 skipped`，
  唯一失败 `execution sandboxes › a real command inside a live lease` → `409 sandbox_lease_lost`，
  连跑两次都红。
- 链路：`GET /api/sandboxes` → `sandboxStore.ListLeases` **只按 owner 过滤、不按 state**，
  按 `created_at DESC`；用例直接取 `leases[0]`；`Manager.Exec` → `handleFor` 对 `terminated`
  租约返回 false → `CodeLeaseLost`。库里实测返回 3 条，全是 `terminated`。
- 因此只要库里存在过调用者的租约（跑过 computers / 任意带 computer 卡片的用例），这条必红；
  只有全新库才会走到 `skip`。CI 每次新 Postgres service，
  **这条在 CI 上一直是 skip，从未真正验过执行路径**——与 M33 记的"skip 与绿无从区分"同型。

### 2. 改法

- 用例（`e2e/api/cases/11-sandboxes.js`）：先 `moduleOrSkip` + `expectAvailable`，再过滤
  `state ∈ {ready, starting}` 且 `ref` 非空的租约取第一条；没有就
  `skip('no live lease to execute in (every lease this run held has terminated)')`。
  注释写明"列表含历史租约，第一条不一定是活的"。
- 措辞（两处，同一个事实）：
  - `internal/handlers/listen.go` 的 `GET /api/sandboxes` 从 `live leases` 改为
    `the caller's leases (newest first, terminated included)`（这行只进启动日志；
    `TestListenerUsesAreOneLine` 只钉单行与存在性，不钉文案）。
  - `web/src/lib/docs-content.js` 的响应说明补
    `every lease the caller has held, newest first, terminated ones included`，
    再 `make docs-md` 重新生成 `docs/docs.md` / `docs/docs_cn.md`（各 1 行）。
- 只改用例、不给 `ListLeases` 加 state 过滤：历史租约是控制台的回溯面，
  `GET /api/sandboxes/{id}` 要读已终止租约的执行审计，`renew` 的 409 文案也以"已终止的租约"为前提。

### 3. 验证（WSL2，本机 PG 16 :5434，单 worker）

| 项 | 结果 |
| --- | --- |
| API e2e（`SANDBOX_EXEC=1`） | **190 passed / 0 failed / 44 skipped**；该用例 SKIP 并带原因 |
| UI e2e（Playwright 8 组旅程） | **14/14 passed**（50.0s） |
| 端点覆盖守卫 | 147/147 |
| `go build ./...` / `go vet ./internal/handlers` / `go test ./internal/handlers` | 通过 |
| `cd web && bun run test -- tests/docs-content.spec.js` | 19/19 |
| 启动日志 | 新措辞出现 1 次（实测 grep） |

### 4. 代价与后续

- 代价：这条用例在官方套件里现在只会 SKIP（c11 之前没有任何用例为 admin 造出活租约），
  等于承认它此前从未真正验过执行路径。要真覆盖，得走方案 2：在 c11 里发一个 CLI/A2A 任务，
  在其租约存活期间 exec；或给 sandbox 加 acquire 端点（产品改动，另开一轮）。
- 环境备忘：Playwright 1.64.1 需要 chromium **v1248**，缓存里没有时
  `cd e2e && bun x playwright install chromium`（311 MB）；`make e2e` = API + UI。

## M36 — CI 的 `go test -race ./...` 在 backup 包红：stub 的 WaitGroup 计数与 COPY 应答顺序（2026-11-29）

### 1. 现象（CI，Linux amd64，Go 1.27.4）

- `WARNING: DATA RACE`：write 来自 `testing.(*common).Cleanup.func1`（即 `t.Cleanup` 里的
  `ln.Close()` / `wg.Wait()`），previous read 来自 `fake_pg_test.go:117` 的 `go s.accept()`
  （accept 被内联进 gowrap1，读的是它的计数状态）。
- 同一用例先红：`the rows cannot be written back` →
  `restore = backup: the dump engine failed: copy tasks: write failed: write tcp …: write: broken pipe,
  want ErrEngineFailed naming the refused copy`。

### 2. 根因（两条，互相独立）

1. **WaitGroup 用法**：`startFakePostgres` 起的 accept 循环**不在计数里**，它自己 `wg.Add(1)`
   去记每条连接。清理函数 `ln.Close()` + `wg.Wait()` 可能在「accept 已 `Accept()` 到连接、
   还没 `Add(1)`」的窗口里看到计数 0 直接返回；随后循环再 Add ——
   「计数为 0 时 Wait 返回之后不得再 Add」，`-race` 就报在 goroutine 启动那一行，
   而且那条连接 goroutine 会活过清理。
2. **stub 的 COPY 应答顺序**：`COPY … FROM STDIN` 的 `Q` 一到，stub 立刻回 `E` 并关连接；
   而 pgconn 的 `CopyFrom` 在 `SendQuery` 之后**立刻**起 goroutine 写 CopyData，不等
   CopyInResponse。谁先赢取决于 socket 缓冲与调度：开发机上客户端先读到 `E`（断言通过），
   CI 上写失败先返回（`broken pipe`，表名丢失）。真 PostgreSQL 是**先读完整个 copy 流再应答**。

### 3. 改法（只动 `internal/backup` 的测试替身，生产代码未改）

- `startFakePostgres`：`s.wg.Add(1)` 放到 `go s.accept()` **之前**，`accept` 首行
  `defer s.wg.Done()`。每连接的 `Add(1)` 因此只可能发生在计数 ≥1 期间，`Wait` 不会早退，
  也不会漏 goroutine。
- `serve`：`Q` 是 `COPY … FROM STDIN`（`isCopyIn`）时先 `drainCopyIn` 读到
  `CopyDone`(`c`) / `CopyFail`(`f`) 再交给 handler 与 `reply`；`CopyData`(`d`) 丢弃，
  `Terminate`(`X`) 或读错误返回 false。
- 新增 `TestFakePostgresReadsTheCopyStreamBeforeAnswering`：裸 TCP 走完握手 → 发 COPY 查询 →
  断言 handler 在 `copyAnswerDelay`(250ms) 内**没有**被调用 → 发 `d` + `c` → 断言此时才应答、
  且首条后端消息是 `E`。这是唯一能确定性钉住「流结束前不得应答」的方式：
  试过 1 MiB 大块，开发机上客户端仍先读到错误，压不出 EPIPE。
- 反证（实测）：把 drain 关掉（`if false && …`）该用例 0.05s 红，恢复后 0.29s 绿。
  注意 `a && b && false` 不会关掉 drain——短路顺序让 `b` 仍然执行，我第一次就栽在这上面。

### 4. 验证（本机 linux/amd64，Go 1.27.4，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| `go test -race -count=20 -run TestCopyEngineRestoreRefusesWhatItCannotRead ./internal/backup` | 通过 |
| `go test -race -count=10 ./internal/backup` | 通过（28.4s） |
| `DATABASE_URL=… go test -race ./internal/backup` | 通过 |
| `DATABASE_URL=… go test -race ./...` | exit 0，26 个包 ok，无 `WARNING: DATA RACE` |
| `gofmt` / `go vet ./internal/backup` | 干净 |

- 覆盖率不变：改动全在 `_test.go`，`internal/backup` 仍是 98.2%（其余 22 条语句按 M32 的决定保留未覆盖）。

## M37 — CI 的 `go — restricted runtime role` 在 `internal/store` 红：`CREATE SCHEMA` 是**库级**权限（2026-11-29）

### 1. 现象（CI，Linux amd64，Go 1.27.4）

- `go-restricted` 的 `go test -race -count=1 ./...` 以 `agenthub_app` 跑时，`internal/store`
  一片 `ERROR: permission denied for database agenthub (SQLSTATE 42501)`，落在 `CREATE SCHEMA`
  那一行（`coverage_schema_test.go:38` / `:142`、`migrate_faults_test.go:43` 等），
  失败用例包括 `TestAuditStoreEmptyTrail`、`TestBackupStoreOnEmptyCatalogue`、
  `TestMigrateReportsAFailedMigration`、`TestApplyMigrationStatementFailures/*`、
  `TestEventStoreMaxSeqIgnoresANegativeTail`、`TestRouterStorePrunesOldRows`…
- 本机按 CI 的步骤原样复现（新建库 → 建两个角色 → 只 `GRANT USAGE, CREATE ON SCHEMA public
  TO agenthub_migrator` → 以 migrator 跑 `./internal/store/`）后确认：**`Migrate as the migrator`
  这一步本来就过不去**。所以红的不是"运行时角色"一条，而是这个作业里两个 go 步骤都会红。

### 2. 根因

- `CREATE SCHEMA` 要的是**数据库级** `CREATE`（`GRANT CREATE ON DATABASE`），
  与「schema 内能不能建对象」是两件事。CI 的 "Create the roles" 只给了
  `GRANT USAGE, CREATE ON SCHEMA public TO agenthub_migrator`；
  `scripts/provision-db-roles.sql` 给 migrator 的是 `public` 的 ownership、给 app 的是 DML，
  两者都没有库级 `CREATE`。
- `internal/testdb.RequireDDL` 问的是 `has_schema_privilege(current_schema(), 'CREATE')`，
  对 migrator 恰好为 true，因此拦不住这条路径——它回答的是另一个问题。
- `internal/backup` 早就按「拿不到就带理由 skip」处理（`restore_schema_test.go` 的
  `createSchema` 直接问 `has_database_privilege(current_database(), 'CREATE')`），
  只有 `internal/store` 的两个 scratch helper 与 `cmd/agenthub-server` 的启动用例还在 `t.Fatalf`。
- `TestMigrateReportsAnUnreadableCatalogue` 是另一条同类：它在**已部署的** `public` 上跑
  `Migrate`，bootstrap 的 `CREATE TABLE IF NOT EXISTS schema_migrations` 先被拒，
  注入的「读 catalog 失败」永远到不了，断言因此对不上。

### 3. 改法（生产代码未改）

- `internal/testdb` 新增 `CanCreateSchema`（`has_database_privilege(current_database(), 'CREATE')`）
  与 `RequireSchemaCreation`：拿不到就 `t.Skipf`，消息里带**角色名、库名、缺的授权**。
  包文档里"migrator 是能跑这些用例的角色"这句本来就错（它只拥有 `public`），已改。
- 接上四处建私有 schema 的 helper：`internal/store` 的 `freshSchemaDB` 与 `auditScratchSchema`、
  `internal/store/migrate_faults_test.go` 的 `emptySchema`、`cmd/agenthub-server` 的 `schemaDSN`。
  `TestMigrateReportsAnUnreadableCatalogue` 先 `testdb.RequireDDL`。
- 直接用例（`internal/testdb/testdb_direct_test.go`）：新增
  `TestSchemaCreationGatePassesASchemaCapableRole`（superuser 形态，闸门返回）、
  `TestCanCreateSchemaReportsAFailedProbe`（关掉的连接要报错）、
  以及 `TestRestrictedRoleSkipsEveryGate` 的 `schema creation` 子用例（无权限角色必须 skip）。
- 不改 CI 授权：**不给 migrator 加 `GRANT CREATE ON DATABASE`**。migrator 的职责是把迁移落到
  `public`；为了测试通过而扩大它的库级 DDL 权限不划算，这些 scratch 用例在 `go`（superuser）
  作业里照常真跑，`internal/backup` 也已是同一取舍。
- 文档：`requirements.md` §8.1 补一条「私有 schema 的用例要认库级权限」；`README.md` 与
  `README_cn.md` 的 Database / 数据库段各补一句，说明三个角色都不持有库级 `CREATE`、这类用例带理由 skip；
  `.github/workflows/ci.yml` 里 `Test as the runtime role` 上方的注释同步改成
  "probe table or a scratch schema"（该作业的契约本来就是这条，只是原来只说了一半）。

### 4. 验证（本机 WSL2，Go 1.27.4，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| 复现库 `agenthub_ci_restricted`，以 migrator 跑 `./internal/store/` | 修前 20+ 条 `permission denied for database`；修后 `ok 24.0s` |
| 同一库 provision 后以 `agenthub_app` 跑 `go test -race -count=1 ./...` | exit 0，**26 个包 ok**，无 FAIL |
| superuser（开发库 `agenthub`）跑 `go test -race -count=1 ./...` | exit 0，26 个包 ok |
| store 包以 app 角色 | 177 passed / 20 skipped；skip 文案均含角色与缺失授权 |
| `go test -cover ./internal/testdb ./internal/store` | **100.0% / 100.0%** |
| `gofmt -l ./internal ./cmd ./tests`、`go build ./...`、`go vet` | 干净 |

- 复现用的临时库与两个 CI 角色已删除，本机开发库未改动。

### 5. 顺带记录

- M36 的 backup stub 修复已在 `1a2033e` 提交，本轮开工时工作区是干净的。

## M38 — restricted 作业的第二条红：`tests` 的列表被 `internal/store` 投毒行带崩（2026-11-29）

### 1. 现象（CI，`go — restricted runtime role`，2026-11-29 11:04）

`CREATE SCHEMA` 那一批（M37）修掉之后，同一作业还剩一条：

```
--- FAIL: TestIntegrationResourceCRUD (0.16s)
    integration_test.go:188: list: model: decode json field:
      json: cannot unmarshal object into Go value of type []string
```

同一次运行里 `internal/store` 与 `tests` 是**并行**的（`go test -race ./...`）。

### 2. 根因（本机实测）

- `internal/store/resource_store_faults_test.go` 的 `TestResourceStoreRefusesUndecodableColumns`
  在**已部署的 `resources` 表**上建一行，再把某一列改成 `'{}'::jsonb`（对象）或 `'[]'::jsonb`，
  验证 `Get` / `List` / `GetMany` 会拒绝解不进的列。
- `resources` 没有 `owner_id`，`List(kind=mcp)` 读到**所有**行；`tests/integration_test.go`
  正好在同一条表上按 kind 列表。投毒行是 `KindMCP`，窗口期内的列表就会解到对象。
- 复现：两个包并发跑，`-count=40` 投毒用例 × `-count=30` CRUD，**30 次里 15 次**报同一条
  `decode json field`。错误信息不指向投毒方，排查只能靠猜——所以必须从源头消掉。
- 同文件其他破行用例（`tasks` / `task_artifacts` / `sandbox_events` …）没有这个问题：
  那些表有 `owner_id` 或被别的包的读取条件挡住；`resources` 是唯一「无条件全表列举」的表。

### 3. 改法

- 该用例改用 `freshSchemaDB(t)`：`resources` 建在自己的 schema 里，迁移一回、跑完即 drop。
  这也正是 `freshSchemaDB` 文档里写明的用途（"a statement that is expected to fail, forced by
  renaming or dropping one table inside this schema"），此前漏了这一条。
- 破坏的对象、七个子用例、断言都不变；`t.Cleanup` 的 DELETE 保留（同一 schema 内复用一张表）。
- 不再往共享表写任何形状不对的行；`requirements.md` §8.1 补一条「投毒 / 破行用例要建私有 schema」。

### 4. 验证（本机 WSL2，Go 1.27.4，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| 并发复现（修前） | 投毒用例 ×40 + `TestIntegrationResourceCRUD` ×30：**15/30 红**，均为 `decode json field` |
| 并发复测（修后） | 同一形态：CRUD **30/30 绿**，0 次 `decode json field`；投毒用例 4/4 绿（9.2s） |
| `TestResourceStoreRefusesUndecodableColumns` ×2（superuser） | 通过（2.16s / 2.14s，各建一次私有 schema） |
| `go test -race -count=1 ./...` 以 superuser | exit 0，26 个包 ok |
| 同一命令以 `agenthub_app`（复现库，连跑两次） | exit 0，26 个包 ok，**无 FAIL** |
| `go test -cover ./internal/store` | 100.0% |
| 共享表残留 | `resources` 里 `jsonb_typeof(capabilities)` 非 array 的行 = 0，`tags` 同理 |
| `gofmt -l` / `go build ./...` / `go vet ./internal/store` | 干净 |

- 复现库与临时角色已删除；本机开发库只剩 `agenthub` 与 `agenthub_rls_test`。

## M39 — 完整度评估 v1 的 12 项修正（2026-11-30）

### 1. 来源与两处决策

`agenthub-completeness-assessment-v1.md`（快照 `aadf431`，即本仓库 `v1.17.0-22`）「8. 建议修复顺序」的
F1–F12。分两类：**闸门 / 环境敏感**（F1 e2e 守卫、F2 数据竞争、F3 root 下的只读断言、F6 operator
不在 CI）与**文档 / 文案漂移**（F4、F5、F7–F12）。用户对两处语义做了决定，实施照此：

- **F1**：保留现有信封——`error.message` 与 `error.data.code` **都**是本地机器码，数字码表达 A2A
  语义。改 `requirements.md` §5.2 与 e2e 守卫，**不改 Go 代码**。
- **F5**：守卫覆盖**整张 Go 码表**，不只评估点名的 7 个；为守卫报出的每个缺码补 `CODE_KEYS` +
  13 语文案，白名单**为空**。

### 2. 逐项

**F1 · A2A 错误信封**（`internal/hub/hub_test.go`、`e2e/lib/assertions.js`、`requirements.md` §5.2）：
`adapterError` 本来就把本地码写进 `message` 与 `data.code`，e2e 的 `isSandboxEnvironmentError` 却断言
`message === 'resource_unreachable'`，于是没有容器运行时的主机上 `sandbox_unsupported` 被判成 FAIL。
守卫改为「数字码 `-32007` + `data.code` 在沙盒环境码集合里」，注释写明信封契约；§5.2 改成「message
与 data.code 都写本地码，数字码只表达 A2A 语义」。Go 侧补了 `sandbox_unsupported` / `sandbox_disabled` /
`invalid_kind` 三码的断言（旧循环只覆盖「本地码恰好等于表项」的码，对旧实现也能通过）。
**验证**：`go test -run TestAdapterErrorMapping` 通过；守卫用 node 直调六个形态（新信封 true、旧信封
true、`sandbox_policy_denied` false、错数字码 false、缺 `data.code` false、空响应 false）全部符合；
干净库上的 `make e2e-api` 188 通过。

**F2 · `run()` 不等清扫 goroutine**（`cmd/agenthub-server/main.go`、`run_test.go`）：`sweepSessions` /
`syncSources` / `pruneAudit` 都是 `go ...()` 后直接返回，测试写包级间隔变量时与残留 goroutine 的读构成
数据竞争（评估：写 `run_test.go:576`、读 `main.go:727` ← `run` 起的 goroutine）。改法：三个循环各配
一个 `sync.WaitGroup`，**先 cancel 后 wait**（defer 注册顺序即注释）；`run_test.go` 的两个循环用例也
改成 join 自己的 goroutine 再复原包级变量。**验证**：负向对照（旧 `main.go` + 新测试，
`-race -count=20 -run 'TestRunRefusesANamespaceCatalogueItCannotRead|TestSweepSessionsRunsOnItsTicker'`）
**复现 1 次 DATA RACE，栈正好是评估里的两处**；修复后同一选择 `-count=40` 干净；三个循环用例
`-count=20`；整包 `-race -count=5`（198s）与全量 `-race ./...` 26 包全绿、0 DATA RACE。

**F3 · root 下的只读目录断言**（`internal/backup/unreached_arms_test.go`）：原断言「0500 目录里
staging 必须失败」，而 uid 0 有 `CAP_DAC_OVERRIDE`，评估在 root 沙箱里因此红。改为**能力探针**：
先在同一目录写 `.probe`，写得进去就 `t.Skipf` 说明 uid 并跳过（该错误臂另由「父路径是普通文件」的
用例覆盖），写不进去才断言 `newStageDump` 拒绝。**验证**：本机（非 root）仍走断言分支并通过；
`CGO_ENABLED=0` 编出的测试二进制 `docker cp` 进 postgres 容器以 uid 0 跑 → `SKIP`，理由为
「uid 0, or CAP_DAC_OVERRIDE」。

**F6 · operator 不在 CI**（`.github/workflows/ci.yml`、`AGENTS.md`）：`operator/` 是独立 Go module，
根目录的 `go test ./...` 看不到它，生成的 CRD / RBAC / deepcopy 也可能与类型脱节。新增第五个 job
`operator`：`go build ./...` → `go vet ./...` → `go test ./...` → `make manifests` 之后
`git diff --exit-code -- .` 与「无未跟踪文件」两条闸门（`bin/` 已 git-ignore）。AGENTS.md 的 CI 段落
同步为「五个并行 job」。**验证**：本地 `make manifests`（controller-gen v0.19.0）零漂移；operator 的
build / vet / test 通过；workflow 用 PyYAML 解析出 5 个 job 与正确步骤名。

**F4 · 注册源错误码名**（`requirements.md`、中英发布说明）：`registry/source.go` 一直是
`invalid_registry_source` / `registry_sync_in_flight`，文档写成 `invalid_source` / `sync_in_flight`。
改 §4.2.1 路由表、§5.1 与两份发布说明（各一处）；Go 代码与 task.md 的历史记录不动。

**F5 · 控制台错误码表 + 双向守卫**（`web/src/lib/errors.js`、`copy/errors-copy.js`、
`web/tests/error-codes-contract.spec.js`）：`CODE_KEYS` 比 Go 码表少 20 个（注册源 / 生命周期、
模型 provider、连接器审批、共享文件、上游拉取）。补齐 20 个键 + 13 语各 20 条文案；新增守卫扫描
`internal/` + `cmd/` 非测试 Go 源码里的 `Code* Code = "…"` 与 `httputil.Code("…")`，以及
`a2a/jsonrpc.go` 的 `Msg*`（前端同时映射 JSON-RPC 码），与 `CODE_KEYS` **双向**比对，两侧提取量设
下限，白名单为空。**验证**：27 文件 / 499 用例全绿；两个负向对照各自变红（删 `empty_message` 映射 →
「codes the console cannot localise」；伪造 `task_not_foundd` → 「codes with no Go counterpart」）。

**F7 · §4.2.1 计数**（`requirements.md`）：实测 `handlers.go` 142 条 `/api` + 5 条协议面 = 147 条
`mux.HandleFunc`（正文早已写 142/147，标题仍是 139）；「任务」组漏了 `DELETE /api/tasks`（6 → 7）。
改标题与表格，改后各组计数之和恰为 142。

**F8 · 按实测更新数字**（中英发布说明、emoji 版）：本机 WSL2 / PG 16 :5434 / 干净库实测
`make e2e-coverage` 147/147；`make e2e-api` **188 passed / 0 failed / 46 skipped**；`make e2e-ui`
14 passed / 8 文件（42.1s）；`bun run test` **27 文件 / 499 用例**；`test:coverage` 语句 100% /
分支 98.78% / 函数 100%；`make test-cover`（接库）总 **99.8%**，`backup` 98.2%、`netutil` 97.6%、
`cmd/agenthub-server` 96.0%，其余 22 包 100%，`tests` 无语句。旧口径「不接数据库测得」改为
「没有 `DATABASE_URL` 时 `make test-cover` 直接拒绝测量」。`requirements.md` §17.2 的
「188 passed / 46 skipped」**不改**：它是已定日期小节的当轮记录，本轮在干净库上复测仍是 188/46。

**F9 · 14 个环境变量**（`.env.example`、README 中英、`requirements.md` §1.3）：补沙箱配额 8 个
（`SANDBOX_CPU` / `_MEMORY_MB` / `_PIDS_LIMIT`、`MAX_CPU` / `MAX_MEMORY_MB` / `MAX_PIDS_LIMIT`、
`WORKDIR_ROOTS`、`ALLOW_WRITABLE_ROOT`，默认值取 `config.go`）与语音 6 个（`SPEECH_ENDPOINT` /
`_API_KEY_ENV` / `_STT_MODEL` / `_TTS_MODEL` / `_TIMEOUT` / `_EGRESS_ALLOWLIST`）。README 的语音行
从「只有 mock」改成写明 `openai_compatible` 的端点 / 密钥变量名 / 模型 / 超时 / 出网白名单。核对：
`config.go` 里的 `AGENTHUB_*` 与 `.env.example` 已逐项对应；`AGENTHUB_ADMIN_TOKEN` 没有任何读取，
只剩报错文案里的一句「was removed」（M40 复查并改正了此处先前的说法）。

**F10 · `apikeys:manage`**（`requirements.md`）：API Key 行的权限列改成「`requireAuth`；默认只看 /
管自己的 key，`apikeys:manage` 可管全部」；§4.2.1 的权限段落从「审计新增唯一的 `audit:read`」改成
完整的 **14** 个可授予码（`authz.AllPermissions` 逐条列出）。

**F11 · 示例 43 份**（`example/README*.md`、`README*.md`、发布说明）：`example/resources/` 实测
43 个 JSON（20 ubuntu + 20 windows + 2 个 `*.opt.json` + `model-gateway.json`），`load.sh` 每个平台
加载 21 条（20 普通 + 1 opt）。示例 README 中英各两处、发布说明中英各三处、根 README 中英各一处，41 → 43。

**F12 · task.md 清账**：M3 小节标题从「未开始」改为「当前剩余」；第 99 条只保留「语义检索走外部
检索源接入」——批量读与列表分页由 M24 落地，全量 API 调用审计留痕由 §1.7 落地。

### 3. 全量验证（本机 WSL2，Go 1.27.4，Node 26 / bun 1.4.4）

| 项 | 结果 |
| --- | --- |
| `gofmt -l ./internal ./cmd ./tests` | 无输出 |
| `go build ./...` / `go vet ./...` | 干净 |
| `DATABASE_URL=… go test -race -count=1 ./...` | exit 0，**26 包 ok**，0 FAIL，0 DATA RACE |
| `cd operator && go build/vet/test ./...` | 通过（controller 用例 0.165s，无 envtest 依赖） |
| `cd operator && make manifests` + `git diff --exit-code -- .` | 零漂移，无未跟踪文件 |
| `cd web && bun run build` | 成功；`make build` 同步产出 `backend/static` 与 `bin/agenthub-server` |
| `cd web && bun run test` / `test:coverage` | 499/499；100% / 98.78% / 100% |
| PyYAML 解析 `ci.yml` | 5 个 job：go / go-restricted / operator / web / e2e |
| `bun scripts/gen-docs-md.mjs` | 重生成两份 docs 后 `git status docs/` 为空 |
| `make e2e-coverage` / `e2e-api` / `e2e-ui` | 147/147；188 / 0 / 46；14 passed |

- 临时库 `agenthub_e2e`、容器内的测试二进制与 e2e 服务进程均已清理；开发库 `agenthub` 未改结构。
- 未提交、未推送；提交信息按需再给。

## M40 — M39 的两处遗留：适配器码名写错、以及一个其实早已不再读取的变量（2026-11-30）

### 1. 「Adapter codes」表写的是线上不存在的码

- **现象**：`docs/docs.md` / `docs/docs_cn.md` 的 Adapter codes 表把两个 provider 码写成
  `provider_malformed` / `provider_unauthorized`。`internal/adapter/model_openai.go` 一直发的是
  `model_provider_malformed` / `model_provider_unauthorized`（`adapter.CodeProviderMalformed` /
  `CodeProviderUnauthorized`），`requirements.md` §5.2 的 400 映射与 §6 的健康映射用的也是后者。
- **同一错名**还在 `requirements.md` §5.3 的适配器码清单、§6 的两段散文、`e2e/README.md` 的 peer
  段，以及 `e2e/api/cases/17-a2a-peer.js` 的用例名与断言里。
- **改法**：`web/src/lib/docs-content.js` 的 `adapterCodes` 两行改成真名（附注释说明 `model_` 前缀的
  来历），重生成两份 docs；§5.3 补上这两个码，§6 两段散文改用真名；e2e 的用例名与断言改用真名。
- **为什么此前一直是绿的**：`expectRpcError` 用 `String(message).includes(code)` 判定，
  `model_provider_malformed` 包含 `provider_malformed`，于是错的断言照样通过。该匹配器本轮**不改**
  （现有 12 处断言填的都是精确机器码，收紧留作后续项），但断言本身不再靠子串巧合。

### 2. `AGENTHUB_ADMIN_TOKEN`：M39 的那句话不准确

- M39 写「`config.go` 里的 `AGENTHUB_*` 与本文件只差已废弃的 `AGENTHUB_ADMIN_TOKEN`」，读起来像这个
  变量仍被读取。全仓库检索（排除编译产物）只有三处文字：`config.go:648` 的报错文案
  「the shared AGENTHUB_ADMIN_TOKEN was removed」、`AGENTS.md` 的「已移除」、`requirements.md` §1 的
  「已不再读取」；`config.Config` 里没有对应字段，也没有任何 `os.Getenv("AGENTHUB_ADMIN_TOKEN")`
  或 `LookupEnv`。所以它连「读了但没用」都算不上，早就没有读取点。
- **结论**：不需要改代码，也不该写进 `.env.example`（该文件只列活着的变量）。M39 的那句改成事实，
  并在此记录。

### 3. 验证（本机 WSL2）

| 项 | 结果 |
| --- | --- |
| `bun scripts/gen-docs-md.mjs` | 两份 docs 各 2 行变化，无其它漂移 |
| `cd web && bun run test` | 27 文件 / 499 用例全绿 |
| `make build` + 干净库 `make e2e-api` | 188 passed / 0 failed / 46 skipped；`a card that is not a card is model_provider_malformed` PASS |
| `make e2e-ui` | 14 passed（24.6s） |
| `grep -rn "provider_malformed"`（排除历史条目与编译产物） | 只剩 `docs-content.js` 里说明「从未上线」的注释 |
| `grep -rn AGENTHUB_ADMIN_TOKEN`（排除 `bin/`） | 只剩报错文案与两处「已移除」说明 |

- 临时库 `agenthub_e2e` 已删除，服务进程已停；未提交、未推送。

## M41 — 完整度评估 v2 的八项修正（2026-11-30）

### 1. 来源

`agenthub-completeness-assessment-v2.md`（快照 `844bd39` = `v1.17.0-24-g844bd39`）「8. 建议修复顺序」的
N1 / N2 / N3 / N7 / N5b / N4 / N5 / N6，以及 task.md M39 的两处记录。v1 的 12 项 F 该文档已逐项复核
为真修复，本轮不重开；A2A 信封、错误码值、路由集与权限码都不变。

### 2. 逐项

**N1 · 两个中间件码进控制台 + 守卫扩到手写 JSON**（`web/src/lib/errors.js`、
`web/src/lib/copy/errors-copy.js`、`web/tests/error-codes-contract.spec.js`、`web/src/lib/docs-content.js`、
`docs/*.md`、`requirements.md` §5.1）：`rate_limited`(429) 与 `csrf_origin_mismatch`(403) 由
`middleware/ratelimit.go`、`middleware/csrf.go` 直接写 `{"code":"…"}`，不是 `httputil.Code` 常量；
新守卫只认 `Code* Code = "…"` 与 `httputil.Code("…")`，于是这两个码既漏映射也漏检。改法：
`CODE_KEYS` 补两键（`rateLimited` / `csrfOriginMismatch`），13 语各补两条独立译文；守卫增加第三种
提取形状 `w.Write([]byte(`{"code":"…"}`))`（`internal_error` 也走这条）；`docs-content.js` 的 403/429
两行补码并重生成两份 docs；§5.1 写明 429 的码与 CSRF 的 403 码。**不重构中间件**：该包注释承诺
标准库零依赖，改成 `httputil.WriteError` 只为省一处字面量，不值得引入内部依赖。

**N2 · 守卫正向覆盖 JSON-RPC 消息族**（`web/tests/error-codes-contract.spec.js`）：正向比对从
`httpCodes()` 改为 `new Set([...httpCodes(), ...rpcMessages()])`，另加一条显式用例
「每个 `Msg*` 都必须在 `CODE_KEYS`」；两侧提取量下限（HTTP >100、RPC ≥14）保留，防止正则失效后
守卫空转。反向用例继续用并集。

**N3 · 无密码 DSN 不再假红**（`internal/backup/pgdump_fakeclient_test.go`）：脱敏用例依赖
`$PGPASSWORD` 回显，DSN 不带密码（本地 trust 认证）时断言必然失败。改为子测试开头
`pgconn.ParseConfig(scoped)`，`Password == ""` 时
`t.Skip("DATABASE_URL has no password: there is nothing to scrub")`。不自造带密码 DSN：引擎用同一份
密码既喂 `PGPASSWORD` 又建连，伪造密码会让建连先失败；无密码时脱敏本就无对象可替换。

**N7 · A2A 数字码由 Go 受检**（`e2e/lib/a2a-wire.json`、`e2e/lib/assertions.js`、
`internal/a2a/wire_codes_test.go`）：e2e 原来硬编码 `error.code !== -32007` 与三个沙盒码，Go 侧改
常量/码名不会让它报错——正是 v1 F1「无容器主机上 SKIP 悄悄变 FAIL」的成因。改法：清单只有
`resource_unreachable` 数字码与 `sandbox_environment_codes` 集合，`assertions.js` 以 JSON import 读；
Go 侧新增 `TestE2EWireCodesTrackTheGoConstants`，把清单与 `a2a.CodeResourceUnreachable` /
`httputil.CodeSandboxDisabled|NodeOffline|Unsupported` 对表。清单签入而非运行时生成：e2e 跑在 Bun，
生成器会多一条构建链；漂移由 `go test ./...` 在 e2e 之前拦下，失败信息直接给出期望值。

**N5 · `expectRpcError` 精确匹配**（`e2e/lib/assertions.js`、`e2e/api/cases/04-a2a.js`）：判定从
`message === code || String(message).includes(code) || numeric === code` 改为
`message === code || numeric === code`；`04-a2a.js` 空 push 配置的备选
`['invalid_params', 'invalid_push_config']` 收敛为 `'invalid_params'`——`invalid_push_config` 在 Go 侧
不存在（`hub.SetPush` 对空配置返回 `CodeInvalidParams`）。其余 11 处备选码都是真实码，保留。
现有断言里没有「一个码是另一个码子串」的情形，收紧不会误伤。

**N6 · XFF 的部署约束**（`requirements-security.md` §1/§2、`README.md`、`README_cn.md`）：补明
「反代必须**覆盖** `X-Forwarded-For`（nginx `proxy_set_header X-Forwarded-For $remote_addr;`，
Caddy 默认即覆盖），不得用 `$proxy_add_x_forwarded_for` 追加」；直连暴露时每 IP 限流可被轮换 header
绕过，伪造 `127.0.0.1` 还会命中环回豁免（限流与 CSRF 同时跳过）。浏览器表单 POST 带不了自定义头，
所以不是可直接利用的 CSRF 绕过，但对脚本客户端的凭据填充限流形同虚设。**不加**
`AGENTHUB_TRUSTED_PROXY` 开关：改默认信任策略会破坏现有反代部署，超出 P3 范围。

**N4 · 发布说明的 job 数**（`releasenotes.md`、`releasenotes_cn.md`）：F6 把 CI 从 4 个 job 变成 5 个，
两处「第四个 job」改为「第五个 job」。

**N5b · 覆盖率例外补 `netutil`**（`releasenotes.md`、`releasenotes_cn.md`、`releasenotes_emoji.md`、
`task.md` M39 F8）：F8 改写口径时把 `internal/netutil` 97.6%（未覆盖点是
`netutil/ssrf.go:101` 的 `SafeClientWithAllowlist`）从例外列表里丢了。三份发布说明补上；M39 F8 的
「其余 23 包 100%」同步改成「其余 22 包」，因为 25 个有语句的包里现在有 3 个例外。

**M39 · 每平台 21 条**（`task.md` M39 F11）：`example/resources/` 仍是 43 份（20 ubuntu + 20 windows
+ 2 个 `*.opt.json` + `model-gateway.json`），但 `load.sh` 的循环是
`*-<platform>.json` 加 `*-streamable-http-<platform>.opt.json`，每平台 20 + 1 = **21** 条，不是 22。
只改 task.md 的记录，对外文档的 43 份不受影响。

### 3. 负向对照（临时改动后已复原）

| 对照 | 改动 | 结果 |
| --- | --- | --- |
| N1 | 删 `CODE_KEYS.rate_limited` | `codes the console cannot localise: rate_limited`，1 条失败 |
| N2 | 在 `jsonrpc.go` 加 `MsgProbeRPC = "probe_rpc"` | 并集用例与显式 RPC 用例**各**报 `probe_rpc`，2 条失败 |
| N7 | 清单里 `-32007` 改 `-32008` | `e2e resource_unreachable = -32008, want … (-32007)`，`go test` 红 |

### 4. 验证（本机 WSL2，Go 1.27.4 / bun 1.4.4）

| 项 | 结果 |
| --- | --- |
| `gofmt -l ./internal ./cmd ./tests` | 无输出 |
| `go build ./...` / `go vet ./...` | 干净 |
| `go test ./internal/a2a ./internal/backup -count=1` | 两个包 ok |
| `go test ./internal/backup -run TestPgDumpEngineDrivesTheClient -v` | SKIP：`DATABASE_URL not set`（本机无库，N3 的有/无密码对照未实跑） |
| `cd web && bun run test` | **27 文件 / 500 用例全绿**（原 499 + 新增的显式 RPC 用例） |
| `cd web && bun run build` | 成功（852.44 kB / gzip 320.46 kB） |
| `bun scripts/gen-docs-md.mjs` → `git diff docs/` | 只有 `docs.md` / `docs_cn.md` 的 403 与 429 两行 |
| `make e2e-coverage` | 147/147 |
| `make e2e-api` / `make e2e-ui` | 本轮未跑（需要真实服务端与干净库）；N5/N7 的运行期路径由上面的直接调用与负向对照覆盖 |

- 未提交、未推送。

## M42 — CI `go test -race ./...` 的任务列表被 `internal/store` 故障行带崩（2026-11-30）

### 1. 现象（CI，`go test -race ./...`，用户贴出的 run）

```
2026/11/30 02:47:31 ERROR hub: list tasks error="model: decode json field: json: cannot unmarshal array into Go value of type map[string]interface {}"
--- FAIL: TestIntegrationHubRunPersistsEveryLayer (0.16s)
    integration_test.go:583: task task-5f463990c223b548 missing from the persisted listing
FAIL	agenthub/tests	8.808s
```

本机同形复现还出现 `cannot unmarshal array into Go value of type a2a.Message`（`status_message`
被写成数组），与 CI 的 `metadata` 数组是同一条链上的两种坏形状。

### 2. 根因

- `internal/store/task_store_faults_test.go` 的 `TestTaskStoreRefusesUndecodableRows` 与
  `TestTaskStoreArtifactAndHistoryDecodeFailures` 在已部署的 `tasks` / `task_artifacts` 上写
  `'[]'::jsonb` 状态消息/元数据、`'"not a list"'` 历史以及错误形状的产物列，验证「解不进就报错」。
- `TaskStore.List` 用 `context.Background()`（空 owner）时不带 `owner_id` 过滤，
  `taskRepository.list` 还会一次查出该页全部 artifact。并发的 `tests` 包因此读到坏行，
  `taskFromRow` / `artifactFromRow` 解码失败，`List` 整体返回 nil，刚落库的任务被判「缺失」。
- 与 M38 的 `resources` 投毒是同一类问题：错误既不指向投毒用例，也不指向被改的列。

### 3. 改法

- 两个用例改用 `freshSchemaDB(t)`：私有 schema、迁移、结束时 drop；坏形状与断言都不变。
- 共享表上不再留下这两个用例写的解不进目标类型的任务/产出行；无库级 `CREATE` 的角色按既有约定
  skip（`testdb.RequireSchemaCreation`），不以权限失败冒充业务失败。
- `requirements.md` §8.1 的投毒规则从 `resources` 扩到 `tasks` / `task_artifacts`；README 中英
  测试段补一句私有 schema 的约定。

### 4. 验证（本机 WSL2，Go 1.27.4，PG 16 :5434）

| 项 | 结果 |
| --- | --- |
| 修前定向复现 `-count=3 -run 'TestTaskStoreRefusesUndecodableRows|TestTaskStoreArtifactAndHistoryDecodeFailures|TestIntegrationHubRunPersistsEveryLayer' ./internal/store ./tests` | 1/3 红，报 `a2a.Message`；CI 同形报 `map[string]interface {}` |
| 修后同一命令 `-count=5` | 两包全绿，0 次 `decode json field` |
| `DATABASE_URL=… go test -race -count=1 ./...` | **26 个包 ok**，0 FAIL（含 `tests` 42.0s、`internal/store` 161.9s） |
| `go build ./...` / `go vet ./...` / `gofmt -l` | 干净 |
| 共享表残留 | `tasks` 的形状只剩 `status_message=object/null`、`history=array`、`metadata=null`，`task_artifacts` 只剩 `parts=array`、`metadata=object`；两个用例的私有 schema 随结束 drop |

- 未提交、未推送。

## M43 — 拓扑屏升级：六列 2D 图 + three.js 3D（2026-12-08）

### 1. 目标

控制台拓扑屏（`/topology`）原是「六泳道卡片 + 调用边文本列表」，没有图、没有 2D/3D、没有轮询。
本轮把它做成真正的拓扑图：2D 手写 SVG 与 3D three.js / WebGL 共用同一份投影，口径是
**任务活动 + agent 绑定**。后端不改（`GET /api/resources`、`/api/tasks`、
`/api/tasks/{id}/spans`、`/api/tasks/{id}/events` 已够用）。

### 2. 数据与投影（纯函数）

- `web/src/lib/topology.js`
  - `buildTopology({ resources, tasks, spansByTask, scope, windowSize, maxTasks, maxNodes })`
    - **in-use**：任务本身或其 span 提到的资源成为节点；被用到的 agent 再拉入它绑定的 mcp / skill
      （反向不展开，避免把无关 agent 拖进来）
    - **flow 边**：同一任务内按 `startAt` 排序后的相邻 span；控制 span（branch / parallel，
      `resourceId` 为空）跳过，不臆造节点
    - 同 `from -> to` 合并为一条边：flow 优先于 bind、状态取两端 span 中较差者、时间取最新
    - 目录里已不存在的 id 直接跳过；`MAX_TASKS = 50`、`MAX_NODES = 120`，超出置 `truncated`
  - `pickTaskWindow()`：`status.timestamp` 降序 + id 破平；`layout2d()` 六列固定泳道（列头恒在）；
    `layout3d()` 六簇圆环；`edgePath()` 二次贝塞尔；`themeColors()` 暗/亮两套单色调色板
- `web/src/lib/topology-three.js`：`createTopologyScene(THREE, { canvas, nodes, edges, theme, animate })`。
  three 由调用方注入（node 测试用假 THREE，覆盖渲染器失败、投影、dispose 分支）；WebGL 不可用返回
  `null`。球体承载资源、曲边承载关系、flow 边上的 `Points` 承载数据流，全部单色。

### 3. 界面与文案

- `web/src/views/TopologyView.vue` 重写
  - 工具栏三组：平面 / 立体、使用中 / 全部资产、最近 10 个任务 / 全部任务；刷新按钮
  - 2D：SVG 六列 + 曲线边 + 可聚焦节点（Tab / Enter 打开）；3D：canvas 拖拽旋转、方向键旋转、
    点击拾取（`projectNodes()`）、重置视角；WebGL 缺失时回退 2D 并给出说明
  - 详情卡、键盘可达的资源列表、空态、截断提示；选中状态与注册中心 / 试跑台共用
    `store.selectedResourceID`
  - 数据：挂载即读全量目录 + 任务，之后 **5s 单飞轮询**；已完成任务的 span 不重复拉取；
    活跃任务经 `subscribeTaskEvents` 订阅——`task_status_update` 重拉任务列表并收敛订阅，
    `task_span_update` 重拉该任务 span；卸载时清定时器、关全部 SSE、释放 3D 场景
  - 主题：`MutationObserver` 跟 `<html data-theme>`，切亮色重建配色
- `web/src/lib/copy/topology-copy.js` 重写为 30 键 × 13 语（每键都与英文不同）
- `web/src/style.css`：新增 `--grade-custom`（暗 `#2e2e2e` / 亮 `#a8a8a8`）、`.kind-icon.custom`
  与 `.topo-*`（画布、节点、边、详情、列表、图例），删掉不再使用的 `.lanes` / `.edge-row`
- `e2e/ui/journeys/topology.spec.js`：改断言六列、节点 → 详情、3 条图例、scope / window 切换，
  以及「3D 画布或回退说明」二者其一

### 4. 验证

| 项 | 结果 |
| --- | --- |
| `cd web && bun run test` | **29 文件 / 526 用例全绿** |
| `cd web && bun run test:coverage` | `src/lib/**` 语句 / 行 / 函数 **100%**，分支 **96.5%**（topology.js 100/91.19，topology-three.js 100/85.22） |
| `cd web && bun run build` | 通过；`three` 独立 chunk 753 KB（gzip 193 KB），2D 视图不加载 |
| 依赖 | `three@0.187.0`（写死版本，`bun.lock` 同步） |

未跑：Playwright 旅程需要起服务 + 浏览器；`screenshots/en|zh/04_*` 仍是旧泳道图，需在有运行实例时
重跑 `screenshots/capture.mjs`。后端无改动。

- 未提交、未推送。

## M44 — 前端覆盖率补齐到四项 100%（2026-12-11）

### 1. 起点

M43 的验收行记录 `src/lib/**` 语句 / 行 / 函数已 100%，分支停在 **96.45%**：`topology.js` 91.19、
`topology-three.js` 84.26、`store.js` 94.53、`auth-store.js` 98.27、`binding.js` 94.11。
本轮只补这些分支，不改投影口径、不改界面。

### 2. 三处 try / catch / finally 改成单出口

`store.js` 的 `refreshResources`、`auth-store.js` 的 `login` / `register` 原先在 try 与 catch
里各自 `return`。V8 的块覆盖率会给「try 块结束到 finally 之间」那段隐式落空区间记一条 0 次的
branch：两条路径都提前返回时，它任何用例都走不到，于是 100% 分支永远差三条。改成先写局部
`landed`，`finally` 之后再统一 `return`，返回值与语义不变（登录失败仍 `false`，`loadMe` 的
结果照旧被吞）。agentbuddy `web/src/lib/auth-store.js` 的同名注释记的是同一惯例。

### 3. 用例按「投影 → 场景 → store」落位

- `topology.js`：未知 span 状态归一为 `ok`、health 对象的空状态、无 id 的任务破平、`resources: null`、
  无时间戳的使用记录、同一 `from -> to` 的重复绑定、同 `startAt` 的 span 顺序、`layout2d()` /
  `layout3d()` 无参。比较器还要一条「两侧都有 usage 行」的用例：V8 只在 `?.count` 被跳过时报告
  该块，右边恒为 `undefined` 时它会永远显示 0。
- `topology-three.js`：`nodes` / `edges` 传 `null`、未知 kind 落到原点并取 custom 色、
  inactive flow 边（实线 + 小号低透明度 packet）、flow + `error` 走虚线但仍取 `colors.edge`、
  `rotate(0, 0)`、重建场景时 dispose 标签贴图。
- `store` / `binding` / `distribution`：批量取名与绑定选项的「空信封」和「无 code 的 rejection」、
  push 失败无 code、`filterOptions(options, null)`。

### 4. 验证

| 项 | 结果 |
| --- | --- |
| `cd web && bun run test` | **29 文件 / 539 用例全绿**（M43 为 526） |
| `cd web && bun run test:coverage` | `src/lib/**` 语句 / 分支 / 函数 / 行 **四项 100%** |
| `cd web && bun run build` | 通过，chunk 与 M43 一致（`three` 753 KB / gzip 193 KB） |

前端覆盖率仍只是看板：`vite.config.js` 没有 `thresholds`，CI 与 `make web-test` 只跑 `vitest run`。
要变成门需另立一条（会改 `vite.config.js` 与 CI），本轮不动。后端无改动。

- 未提交、未推送。

## M45 — e2e 补齐：拓扑旅程加深、审计旅程独立、span 契约收紧（2026-12-11）

### 1. 起点

M43 重写拓扑屏后，`e2e/ui/journeys/topology.spec.js` 只断言「六列、点一下、图例、开关」，
且**依赖实例上恰好看得见的任务**：默认 `inUse` 口径在没有任务时是空图，整个 journey 于是
`skip`——一个从不执行的用例比没有更危险。审计屏的旅程则挤在 `admin.spec.js` 里，与后台管理
无关，且只断言了「换一个时间窗」和「算一次链」。

### 2. 拓扑旅程（`topology.spec.js`）

- **先看目录再断言**：挂载后用 `GET /api/resources` 判断「目录为空」才是真的没东西可画；
  默认 `inUse` 为空时切到「全部资产」再继续，旅程不再依赖实例上跑过什么任务。
- 六列标题仍来自 KINDS；新增断言：六列 `topo-column-count` 之和等于已画节点数（掉出泳道的
  节点会在这里露出来）。
- 节点是键盘可达的 `role=button`：`focus()` + Enter 选中，详情卡 `chip strong` 的文本等于
  `aria-label`，`topo-facts` 恰好六行（kind / health / usage / endpoint / capabilities / updatedAt）。
- 刷新按钮走 `GET /api/tasks` 的重新读取，而不是重画上一轮轮询的缓存。
- 3D：canvas 挂载后方向键四个方向、拖拽旋转、重置视角，选中仍留在键盘列表与详情卡上；
  切回 2D 时 SVG 回来且选中不变（同时覆盖 `dispose()` 分支）。

### 3. 审计旅程（新 `audit.spec.js`，从 `admin.spec.js` 搬出并加深）

- 独立成一段旅程，`admin.spec.js` 只留它自己的用户 / API Key / 备份面板。
- 新增请求级断言：结果筛选必须发出 `outcome=denied` 的列表请求，且表格只剩 `data-outcome="denied"`
  的行（或空态），不再只看「控件变成 active」。
- `/` 快捷键把焦点送到 `#audit-search`。
- 行详情走 `GET /api/audit/{eventId}`（不是列表里那份投影），抽屉里两条哈希链字段都在。
- 链校验保持严格 `ok`（干净库必须复算通过，`broken` 就是缺陷），并断言 `checked` 计数非空。

### 4. 接口套件：span 契约（`api/cases/06-tasks.js`）

- `GET /api/tasks/{id}/spans` 不再只断言「是数组」：每条 span 必须有
  `id / taskId / label / startAt / durationMs / status`，`taskId` 等于请求里的任务，
  `startAt` 必须可解析——拓扑按 `startAt` 排序、按 `status` 上色，字段漂移会先在界面上变成乱序。
- 新增 `spans of an unknown task are a clean 404`（`404 not_found`），覆盖同一个端点的错误路径。

### 5. 验证（本机 WSL2，PG 16 :5434，`AGENTHUB_SEED_DEMO=true`，dev 环境）

| 项 | 结果 |
| --- | --- |
| `make e2e-coverage` | **147/147** 文档路由仍有用例（新增用例复用已文档化 route） |
| `make e2e-api` | **213 passed / 0 failed / 25 skipped**（238 条；跳过均为 opt-in 开关或外部依赖） |
| `make e2e-ui` | **14 passed**（9 段旅程文件；原 15 条测试里的一条审计用例已搬出 `admin.spec.js`） |
| 前置 | `make db-up` + `make build`；`docker pull debian:bookworm-slim`——未预拉时沙箱两例会以 `sandbox_timeout` 失败，与代码无关 |

文档同步：`e2e/README.md`（八段 → 九段）、`AGENTS.md` 常用命令注释、`README.md` / `README_cn.md`
的旅程清单各加「audit trail / 审计轨迹」。`releasenotes*` 是历史记录，不改。

- 未提交、未推送。

## M46 — v19 完整度评估四项跟进（2026-12-18）

### 1. 起点与边界

按 `agenthub-completeness-assessment-v19.md` §7 的 N1 / N2 / N4 / N6 四项（全是 P3）收口：
可达却无用例的 boot 拒绝分支、负间隔静默关闭调度器、A2A 状态消息前缀重叠仍重复答案、
compose 透传了令牌变量却没有挂载点。不改数据模型、不新增路由、不引入新的错误码。

### 2. 改动

- `internal/config/config.go`：`Validate()` 在启用块之前拒绝负的 `DshReclaimInterval`
  （`0` 仍是关闭值），字段注释同步；`internal/config/dsh_reclaim_config_test.go` 补结构校验
  表项与环境加载拒绝两条异常路径。
- `cmd/agenthub-server/run_test.go`：新增 `TestRunRefusesANegativeDshReclaimInterval`（配置层
  拒绝，无需 DB）与 `TestRunRefusesAMultilineDshReclaimToken`（两行令牌穿过 config 校验、
  在 `dshreclaim.New()` 被拒，`run()` 返回 1）；后者在私有 schema 上跑迁移，用例结束清理。
- `internal/adapter/agent.go` / `agent_test.go`：`textFromSendResult` 的去重由「全等」改为
  「两个方向都不包含」，新增后缀、换行附注、前缀重叠三种重复形态与「不同状态说明仍追加」
  的正常路径。
- `docker-compose.yml` / `.env.example`：agenthub 服务增加只读令牌绑定挂载，
  `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_FILE` 指定宿主路径，默认与容器路径同为
  `/run/secrets/agent-admin-key`；注释明确 `TOKEN_FILE` 是容器内路径。
- 文档同步：`releasenotes.md` / `releasenotes_cn.md` / `releasenotes_emoji.md` 更正
  「boot tests 只拒绝非法 target」的说法并同步四项行为；`README.md` / `README_cn.md` 增加
  「周期性 dsh 回收」小节；`requirements.md` §18 落契约与验收标准。

### 3. 验证

| 项 | 结果 |
| --- | --- |
| `go build ./...` / `go vet ./...` | 通过 |
| boot 四例（本地 PG :5434，`-race -count=1`） | 全绿；日志确认 `dsh reclaim token must be one line` 分支被走到 |
| `go test -race -count=1 ./...`（本地 PG :5434） | 全绿；首次在 `make db-up` 后立刻跑时 `internal/backup` / `internal/testdb` 因共享 schema 迁移竞态各失败，两包隔离重跑与整套重跑均通过（未改动这两个包） |
| `docker compose config`（默认 / 指定 `TOKEN_HOST_FILE`） | 均解析出 `read_only: true` 的绑定挂载，宿主与容器路径正确 |

- 未提交、未推送。

## M47 — v20 完整度评估六项跟进（2026-12-19）

### 1. 起点与边界

按 `agenthub-completeness-assessment-v20.md` §7 的 N1 / N2 / N3 / N4 / N5 / N6 六项（全是 P3）
收口：短答案吞掉有信息量状态说明、CI 审计只跑正则且 `.vue` 未走 HTML 引擎、compose 验收标准
未进 CI、令牌挂载默认宿主路径落在 `/run`、README RLS 口径 15 vs 17、e2e router 去重夹具固定
`sourceId`。

### 2. 改动

- `internal/adapter/agent.go` / `agent_test.go`：`textFromSendResult` 仅在状态消息不含新信息时
  抑制（答案包含状态消息，或状态消息包含答案且余量仅为 `(done)` / 换行 `已完成` 等状态装饰）；
  短答案（如 `yes`）遇到 `yes, 3 files uploaded` 时保留说明并与答案拼接。新增短答案、带装饰
  新内容与括号装饰用例；`requirements.md` §18.1 同步。
- `web/.impeccable/config.json`：按工具提示在 `detector.extensions` 登记
  `{ "ext": ".vue", "engine": "html" }`；`.vue` 中 10 / 11 / 11.5px 的小字号统一抬到 12px，
  `bun run audit` 退出码恢复 0 且不再静默跳过 `.vue` 元素级规则。`AGENTS.md` / `README.md` /
  `README_cn.md` / `requirements.md` §7.3 同步说明。
- `.github/workflows/ci.yml`：`e2e-compose` 作业新增 `docker compose config --format json`
  校验步骤，步骤级 `AGENTHUB_ENV_FILE=.env.example` 避免 runner 工作区无 `.env` 时服务级
  `env_file` 解析失败；Python 断言默认路径（宿主 `./secrets/agent-admin-key` → 容器
  `/run/secrets/agent-admin-key`）与自定义 `TOKEN_HOST_FILE` / `TOKEN_FILE` 两组都解析出
  `read_only: true` 的 bind 挂载。
- `docker-compose.yml` / `.env.example` / `.gitignore`：宿主侧令牌挂载默认值改为
  `./secrets/agent-admin-key`（普通用户可写、仓库内且已忽略），容器侧仍默认
  `/run/secrets/agent-admin-key`；`internal/config/config.go` 与
  `internal/dshreclaim/service.go` 对令牌路径是目录的情况给出明确的 `is a directory` 提示；
  `README.md` / `README_cn.md` / `requirements.md` §18.2 同步。
- `README.md` / `README_cn.md`：RLS 口径改为 **17 张**（15 张 owner 受控面 + `audit_log` /
  `audit_chain_anchor` 两张审计表），补列 `a2a_peer_contexts` 与迁移 `033` / `035`。
- `e2e/api/cases/13-router.js`：去重用例的 `sourceId` 改用 `uniqueName('e2e-dedupe')`，同一
  实例重复运行不再把首次投递判成重投。

### 3. 验证

| 项 | 结果 |
| --- | --- |
| `go build ./...` / `go vet ./...` | 通过 |
| `go test -race ./internal/adapter ./internal/config ./internal/dshreclaim ./cmd/agenthub-server` | 全绿 |
| `cd web && bun run audit` | 退出码 0（`.vue` 走 HTML 引擎后 27 处小字号已清零） |
| `cd web && bunx vitest run` | 32 文件 / 568 用例全绿 |
| compose CI 步骤等价脚本（默认 / 覆写宿主与容器路径） | 两组均为 `read_only: true` 的 bind 挂载 |
| `node --check e2e/api/cases/13-router.js` | 通过 |

- 未提交、未推送。

## M48 — v21 完整度评估八项跟进（2026-12-19）

### 1. 起点与边界

按 `agenthub-completeness-assessment-v21.md` §7 的 v21-N1…N6 与 §6 的 v18-N2 / v18-N3 收口：
README 路由数口径、全局样式表小字号、A2A 拼接重复与封闭装饰词表、发布说明零记录、compose
令牌挂载在宿主留下目录、推理流式/非流式不一致、5s 轮询被请求序号守卫饿死。不改数据模型、
不新增路由与错误码。

### 2. 改动

- `README.md` / `README_cn.md` / `AGENTS.md`：文档路由数 150 → 151（四处 README + 两处 AGENTS），
  与 `web/src/lib/docs-content.js` 的 `httpEndpoints`（151）和 `docs/docs.md` 对齐。
- `web/src/style.css`：14 处 10 / 11 / 11.5px 的可见文字抬到 12px；`web/tests/style.spec.js`
  新增字号下限守卫，扫描 `.vue` 与 `.css` 的 `font-size` 断言 ≥ 12px（补上正则引擎看不见
  `.css` 的空白）；`requirements.md` §7.3、`AGENTS.md`、`README(.md/_cn.md)` 同步门禁口径。
- `internal/adapter/agent.go` / `agent_test.go`：`statusNoteAddsInformation` 改为返回追加余量的
  `statusNoteExtension`，状态消息包含答案时先剥掉重叠答案再追加（`yes` + `yes, 3 files uploaded`
  → `yes, 3 files uploaded`）；`isStatusDecoration` 改为按字母 / 数字词元形态判定，覆盖
  `all done`、`finished successfully`、`已结束`、纯标点空白，并抑制只是重复答案本身的余量。
  单测同步期望并补多词 / 中文装饰、重复答案、纯标点余量与空状态说明用例；`requirements.md` §18.1 同步。
- `internal/adapter/model_openai.go` / `model_stream_test.go`：流式推理兜底分开缓冲
  `reasoning_content` 与 `reasoning`，两者同时出现优先 `reasoning_content`（与非流式一致），
  并只读主 choice；新增两路径字段一致性、主 choice 隔离与 `reasoning` 单字段兜底用例。
- `docker-compose.yml` / `.env.example` / `.github/workflows/ci.yml` / `requirements.md` §18.2–18.3：
  令牌挂载改为宿主目录 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR`（默认 `./secrets`）到容器
  `/run/secrets` 的只读绑定，compose 只会创建 `./secrets` 目录而不会在 `./secrets/agent-admin-key`
  留下同名目录；`AGENTHUB_DSH_RECLAIM_TOKEN_FILE` 在 compose 环境默认
  `/run/secrets/agent-admin-key`。CI 断言改为目录挂载 + 解析出的 `TOKEN_FILE`。
- `web/src/lib/store.js` / `App.vue` / `tests/store.spec.js`：5s 任务刷新改走单飞的
  `pollTasks()`（上一轮未返回则跳过本 tick），避免请求序号守卫把每次慢响应判成过期；
  新增「慢读仍能落地」用例。
- `releasenotes.md` / `releasenotes_cn.md`：新增 §26 记录本轮全部改动（M47 六项与上述修复）。

### 3. 验证

| 项 | 结果 |
| --- | --- |
| `gofmt -l .` | 0 |
| `go build ./...` / `go vet ./...` | 通过 |
| `go test ./internal/adapter ./internal/config ./internal/dshreclaim` | 全绿 |
| `cd web && bun run test` | 32 文件 / 570 用例全绿（新增 pollTasks 与字号守卫用例） |
| `cd web && bun run audit` | 退出码 0 |
| `docker compose config --format json`（默认 / 覆盖 `HOST_DIR` + `TOKEN_FILE`） | 目录只读绑定与 `TOKEN_FILE` 断言均通过 |

- 未提交、未推送。

## M49 — v22 完整度评估四项跟进（2026-12-19）

### 1. 起点与边界

按 `agenthub-completeness-assessment-v22.md` §7 的 v22-N1、v22-N2、v22-N4、v22-N5 收口：
流式/非流式多 choice 规则对齐、单飞轮询看门狗与请求超时、emoji 版发布说明补齐、12px
字号守卫覆盖 rem/em/pt。不改数据模型、不新增路由与错误码。v22-N3（已删除的
`TOKEN_HOST_FILE` 迁移说明）不在本轮范围。

### 2. 改动

- `internal/adapter/model_openai.go` / `model_stream_test.go`：流式按 choice 分桶累积，
  答案取最低 index 上第一个带可见字段的 choice，与 `Generate` 跳过空前缀的规则一致；
  主 choice 有内容时仍即时下发。补「主 choice 为空」的两路径对照、无 index 双 choice、
  推理兜底与 sink 失败用例。
- `web/src/lib/api.js` / `store.js`：控制台请求默认 20s 超时，发送/续跑/探测/同步/备份
  退出超时；`pollTasks` 连续跳过三拍后释放单飞锁并记下 `internal_error`，挂死请求的
  `finally` 不能解开新一轮的锁。
- `web/tests/style.spec.js`：字号守卫同时匹配 `px` / `rem` / `em` / `pt`，`rem`/`em` 按
  16px 根字号、`pt` 按 96/72 换算后再与 12px 比较。
- `releasenotes_emoji.md`：补 §25 / §26，并把 dsh 回收一节的已删除 `TOKEN_HOST_FILE`
  改成 `TOKEN_HOST_DIR`；`releasenotes.md` / `releasenotes_cn.md` 新增 §27。

### 3. 验证

| 项 | 结果 |
| --- | --- |
| `gofmt -l`（本轮 Go 文件） / `go vet ./internal/adapter` | 0 / 通过 |
| `go test -race -count=1 ./internal/adapter` | 全绿；包覆盖率 100% |
| `cd web && bun run test` | 32 文件 / 580 用例全绿 |
| `cd web && bun run test:coverage` | 语句 / 分支 / 函数 / 行 100 / 100 / 100 / 100 |
| `cd web && bun run audit` | 退出码 0 |

- 未提交、未推送。

## M50 — PC / 手机浏览器双端适配与前端依赖升级（2026-12-20）

### 1. 起点与边界

控制台此前是桌面优先：固定侧栏窄屏只收成 68px 图标轨道，顶栏无换行 / 隐藏策略，登录页
没有任何断点，高度用 `vh` 且无 `safe-area-inset`。本轮在不改数据模型、不新增路由与错误码、
不加 PWA / 离线缓存、不改 git tag 与构建版本号的前提下，补齐手机浏览器场景并升级前端依赖。

### 2. 改动

- [x] `web/package.json` / `web/bun.lock`：Vue 3.5.48、vue-router 5.7.6、Pinia 4.1.1、
  Vite 8.4.4、`@vitejs/plugin-vue` 6.1.2、Vitest 5.1.2、`@vitest/coverage-v8` 5.1.2；
  补 Pinia 4 的非可选 peer `@vue/devtools-api`；`impeccable` 保持精确 `4.9.1`。
- [x] `web/vite.config.js`：`defineConfig` 改从 `vitest/config` 导入以识别 `test` 配置块。
- [x] 19 个组件的图标导入由已废弃的 `lucide-vue-next` 换成 `@lucide/vue@1.94.0`；
  Lucide 1.x 移除品牌图标，登录页 GitHub 入口改用 `GitBranch`。
- [x] `web/src/lib/use-mobile-nav.js`（新增）：模块级 `ref` + `open/close/toggle`，作为
  `Topbar.vue` 与 `Sidebar.vue` 的唯一抽屉状态源。
- [x] `web/src/components/Topbar.vue`：44px 汉堡按钮（`aria-expanded` / `aria-controls` /
  13 语 `aria-label`），窄屏隐藏状态 chip、账号与登出收成图标。
- [x] `web/src/components/Sidebar.vue`：传送到 `body` 的手机抽屉，复用权限过滤的导航项；
  遮罩 / Esc（共享 `useEscape` 栈）/ 路由跳转关闭，打开时锁滚动并聚焦关闭按钮，RTL 镜像。
- [x] `web/src/lib/copy/shell-copy.js`：13 个语言块全部补 `navMenuOpen` / `navMenuClose`。
- [x] `web/src/style.css`：断点规范写在文件头；手机外壳布局、`dvh` + `vh` 回退、
  `safe-area-inset`、44px 触摸目标；登录 / 注册表 / 演练场 / 追踪 / 管理 / 文档 / 审计
  逐屏补手机规则；3D 画布高度在手机端降为 360px。
- [x] `web/src/views/TopologyView.vue`：画布容器新增 `ResizeObserver`，侧栏折叠导致的宽度
  变化也会重新测量渲染器，并在卸载时断开。
- [x] `e2e/playwright.config.js`：新增 `mobile-chromium`（Pixel 7）项目，手机用例放
  `mobile-*.spec.js`；桌面项目用 `testIgnore` 隔离，避免手机旅程在桌面宽度误跑。
- [x] `e2e/ui/helpers.js` / `e2e/ui/journeys/mobile-shell.spec.js`（新增）：菜单按钮 / 抽屉
  结构选择器与 4 条手机旅程（登录注册无横向溢出、抽屉打开—跳转—关闭、遮罩与 Esc 关闭、
  44px 触摸目标）。
- [x] `web/tests/mobile-nav.spec.js`（新增）：共享抽屉状态 3 条单测。
- [x] `releasenotes.md` §28 / `releasenotes_cn.md` §28 / `releasenotes_emoji.md` §27、
  `AGENTS.md`、`requirements.md` §7.4 与 §8.6、`task.md` M50 同步。

### 3. 验证

| 项 | 结果 |
| --- | --- |
| `cd web && bun run build` / `make build` | 通过（Vite 8；Go 二进制与 `backend/static` 正常产出） |
| `cd web && bun run test` | 33 文件 / 583 用例全绿 |
| `cd web && bun run audit` | 退出码 0（单色与 12px 下限守卫未触发） |
| `make e2e-compose`（API） | 252 passed / 0 failed / 21 skipped |
| `make e2e-compose`（UI） | 24 passed（桌面 20 + Pixel 7 手机 4） |

- 未提交、未推送。
