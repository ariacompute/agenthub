# 🚀 AgentHub 发布说明

> 把模型、Agent、MCP 工具、技能与命令行注册到同一目录，经标准 A2A 端点被任何遵循协议的 Agent 发现与编排。
> 本说明按能力面组织，既写「做了什么」，也写清「边界在哪里」。

---

## 📦 一、平台总览

- 🧱 **五层单向依赖**：`a2a`（协议）→ `registry`（资源）→ `adapter`（适配）→ `hub`（编排）→ `handlers`（入口）；持久化走依赖倒置，四个端口由使用方声明、实现落在 `internal/store`，上层从不 import store。
- 🧩 **五类资产 + 自定义**：模型（大脑）、Agent（数字员工）、MCP（万能转接头）、技能（岗位手册）、CLI（对讲机），另有自定义条目的自由 JSON schema。
- ⚙️ **单二进制**：Go 1.27 + 标准库 `net/http`，生产依赖只有 GORM 与 pgx；默认端口 3500，compose 的 Postgres 发布宿主端口 5434（避开 5432 / 5433）。
- 🏛️ **受治理目录**：条目归属命名空间、带审批状态，按 `(namespace, name, version)` 去重，消费方只看得到已批准条目。

---

## 🛰️ 二、A2A 协议层

- 🔍 **发现与调用**：`GET /.well-known/agent.json`（及 `/a2a/agent-card`）给出 Agent Card，每个资源呈现为一个 skill；`POST /a2a` 收 JSON-RPC 2.0 信封。
- 🧭 **七个方法**：`message/send`、`message/stream`、`tasks/get`、`tasks/cancel`、`tasks/resume`、`tasks/pushNotification/set` 与 `get`；v0.1 别名 `tasks/send` / `tasks/sendSubscribe` 由 `AGENTHUB_A2A_LEGACY_METHODS` 控制。
- 🎯 **资源选择**：`metadata.resourceId|resource_id|resource`（精确 ID → 名称 → 类型）→ `metadata.kind` 兜底 → 都没给就优先 agent。候选只取 `registry.Discoverable`，未审批条目选不到也调不到。
- 🔁 **任务状态机**：已提交 → 执行中 → 等待人工输入 → 完成 / 失败 / 取消；挂起可凭任务 ID 续接。
- 🌊 **SSE 真流式**：状态、产物、消息各走一类事件帧，结束由终态帧说明，不靠额外结束标记；控制台另有一条不经 JSON-RPC 封装的订阅通道。
- 🧾 **统一错误模型**：机器码与 13 语文案一一对应，定位串带请求 ID；错误码表由静态守卫与 Go 源码双向钉住。

---

## 🗂️ 三、资源注册层

- 🧾 **条目模型**：版本、仓库、标签、环境变量、认证方式等元数据，加上能力与健康度；六类各有自己的配置区块，后端按同一套结构校验。
- ✅ **审批流程**：草稿 → 待审 → 通过 / 驳回，另有废弃状态；命名空间可设自动通过。资源可见性是显式的，读、列、删都以「能不能看见」为准。
- 🔄 **上游同步**：MCP 与技能源支持手动或定时拉取，记录最近同步时间、结果、条数与错误；同步客户端走 SSRF 护航的 `SafeClient`。
- 🧰 **资源级沙盒策略**：后端、运行时、镜像、网络与出网白名单、CPU / 内存 / 进程数上限、参数规则、凭据来源；未知或暂不可用后端在注册阶段就挡下。
- 📄 **分页与批量读**：列表支持 `limit`（0–200，缺省全量）与 `offset`，回带 `total`，各标签页计数不被类型筛选清零；批量接口一次按请求顺序取回最多 100 条，查不到或无权看的统一归入缺失，不泄露存在性。
- 📖 **技能正文按需取**：`GET /api/resources/{id}/manual` 逐字返回技能记录所指的 `SKILL.md`（含 `bytes` 与 `sha256`，上限 256 KiB）；可见性与记录自身一致，无权读回 404、非技能 400、端点不可达 502，拉取方比对摘要后再覆盖本地副本。

---

## 🔌 四、适配层

- 🧩 **六类连接器**：配置写明去处就走真实路径，没写就逐字回落确定性模拟实现——不发网络、不起子进程，离线照样跑通。模型与远端 Agent 支持 SSE 流式，帧翻译成增量产物；技能解析手册（同一份读取器也供 `/manual` 逐字取正文），自定义条目按 schema 声明的受限方法调用，CLI 在租约沙盒里执行，语音可接真实转写与合成。
- 🧠 **模型路由**：按注册表挑供应商并设回退链，也能接 OpenAI 兼容网关；单次调用取完整结果，流式逐帧翻译，已经发出帧的供应商不会再被替换；全部失败才退回模拟。
- 🛡️ **安全与可靠性**：API 密钥只填环境变量名；CLI 走白名单、超时与输出截断；出向地址过 SSRF 检查（私网、IPv6、域名解析到内网都挡）。
- 🧷 **MCP 与远端 Agent**：stdio 服务在租约内启动、工具白名单在执行处生效——按名点选的工具同样在执行处核对后才发出 `tools/call`；远端 Agent 先取 Agent Card，按能力单次发送或流式接收，出网由服务端代发并注入凭据，密钥不进上下文与产物。

---

## 🎛️ 五、Hub 编排层

- 🧵 **任务状态机**：只接受合法迁移，更新带条件；等待人工输入的任务可挂起、可恢复。
- 🪄 **流程三原语**：顺序、分支、并行。
- 📊 **调用链**：每次运行留下可回看的耗时时间线；事件一边推给订阅端，一边异步落库，断线后按序号补播。
- 🔔 **回调通知**：模拟实现也记录每次回调供回查；真实回调走签名 + SSRF 护航的 HTTPS POST。
- 🧯 **优雅停摆**：恢复期间先挡新任务、等在途跑完，不半途截断。

---

## 🗄️ 六、持久化

- 💾 **检查点与恢复**：PostgreSQL 原生导出恢复工具 + 纯 Go 表数据导出写回两条引擎，支持 interval / daily / cron 三种模式与五段 cron；恢复期间只允许一个任务在跑并拒绝新任务。
- 🔐 **身份与授权**：PBKDF2 口令、会话 Cookie、Google / GitHub / 通用 OIDC / 微信登录（带 PKCE）、API 密钥；组、角色、权限与资源级授权齐备，owner 持全部权限。
- 🧪 **沙盒记录**：租约、执行、节点、任务、事件各有一张表；审计只留命令摘要、退出码、耗时与输出摘要的校验值，不存完整输出。
- 🧾 **审计账本**：只追加不修改，每次接口调用一行，逐行哈希成链；删改任意一行都会断链，校验接口指出第一处断点。
- 📁 **共享文件**：库里只存名称、类型、大小、校验值、存储位置与属主，字节落在本地磁盘或 S3 兼容存储。

---

## 🖥️ 七、控制台

- 🧭 **十屏**：注册中心、命名空间、上游源、任务追踪、拓扑、试跑、登录、管理、审计、文档。
- 🌐 **13 种语言**：简体 / 繁体中文、英、西、法、德、意、俄、日、韩、葡、阿、印地；阿拉伯语下整站从右向左。
- 🎨 **单色令牌**：纯黑 / 白 / 灰明度轴，样式守卫拦住任何带色相的取值；明暗主题成对翻转。
- 📚 **文档内嵌**：文档页用 13 种语言列出全部端点，可导出双语 Markdown。
- 🔍 **审计屏**（需审计查看权限）：时间窗预设与筛选、四项水位指标、明细表；点开一条并排看前后哈希并当场校验链。

---

## 📦 八、示例目录

- 🧰 **43 份完整条目**：`example/` 随仓库提供可一键灌入的注册表条目与可重复执行的加载器，新部署不再只有五个 `demo-*` 种子。
- 🗃️ **50 个文件**：43 份载荷、`load.sh`、4 个部署脚本（`deploy-agent.sh` / `deploy-cli.sh` / `deploy-mcp.sh` / `deploy-skill.sh`）与 2 份 README；`load.sh` 每个平台装载 20 条 `*-<platform>.json` 加 1 条 `*-streamable-http-<platform>.opt.json`，共 21 条。
- 🔐 **显式 opt-in**：加载器在 `AGENTHUB_EXAMPLE_ENABLED=true` 之前拒绝运行；示例配置统一带 `AGENTHUB_EXAMPLE_` 前缀，不与服务自身配置冲突。
- 🗂️ **两个命名空间**：`example-ubuntu` 与 `example-windows`（去重键含 namespace），模型条目共享在 `example`。
- ↩️ **幂等加载**：先 POST（201），遇 `resource_already_exists` 再 PUT；`PUT /api/resources/{id}` 不是 upsert，未知 id 返回 404。
- 🎯 **描述而非执行**：载荷描述配置，是否真发调用取决于宿主能否触达模型端点、Agent Card、`file://` 技能目录或沙箱；否则连接器按确定性模拟回答。

---

## 🤖 九、Persona、Agent 能力、通道、连接器与语音（M2）

- 🎭 **人像档案**：名称、标题、一句话简介与头像，归一化后存进资源扩展字段。
- 📨 **通道**：Slack / Teams / Telegram / SMS 绑定到线程；入站 webhook 验签、密钥只存环境变量名，出站过 SSRF 检查，回显原始响应最多 512 字节且失败不重试。
- 🧩 **连接器审批**：MCP 资源可设「关闭 / 每次询问 / 直接允许」；「每次询问」把动作挂起为等待人工输入，记下动作名、参数与发起人，审批页显示「在批准什么」并可直接批准或拒绝。
- 🎙️ **语音**：上传片段默认离线模拟转写；配置 `AGENTHUB_SPEECH_ENDPOINT` 后改走 OpenAI 兼容转写与合成，密钥只填环境变量名。转写结果作为消息委派，回复合成音频附回；文件过大与格式不支持分别返回不同错误码。
- 🖥️ **能力端点**：计算机卡片（浏览器 / shell / 屏幕）指向真实租约并可试跑一次；目标调度接上触发路由器。

---

## ☸️ 十、Kubernetes Operator

- 🧬 **CRD 驱动**：`agenthub-operator` 调谐 `agenthub.ai/v1alpha1`，为每个实例生成 ConfigMap、Secret、ServiceAccount、最小权限 Role/RoleBinding、Deployment、Service 与可选 PVC；子对象带 owner reference，随 CR 一起回收。
- 🔐 **外部密钥优先**：CR 内联的口令 / 密钥写进受管 Secret；字段设置 `ExistingSecret` 时改为 `SecretKeyRef` 引用你自己的 Secret，operator 不再管理其值。
- 📦 **Helm 安装**：`helm install agenthub-operator operator/deploy/agenthub-operator -n agenthub-operator --create-namespace` 一次装好控制器、RBAC 与 CRD。
- 🔁 **调谐策略**：`upsert` 用 merge patch 打补丁而非整体 `Update`，避免与应用并发写 status 撞上乐观锁。

---

## 🛡️ 十一、安全加固

- 🚧 **边缘与响应头**：`X-Content-Type-Options`、`Referrer-Policy`、`COOP` / `CORP` 与观察期 CSP；HSTS 仅在 `prod` 或请求已由 TLS 终止时发出。二进制不终止 TLS，生产需在前面放 Caddy / nginx。
- 🔒 **登录与限流**：连续五次失败锁定 15 分钟，未知账号回同一错误、不可枚举；认证接口 10 次/分/IP，其余 `/api` 与 `/a2a` 共 200 次/分/IP；状态变更请求校验同源 `Origin`，脚本类无 Origin 客户端豁免。
- 📡 **SSRF 护航**：A2A 回调与上游同步共用 `SafeClient`——只走 HTTPS，拒绝环回 / 私网 / 链路本地 / 组播地址；设置 `AGENTHUB_PUSH_SECRET` 后回调以 HMAC-SHA256 签名（时间戳 + nonce + 正文），接收方可验真、验新鲜度（±5 分钟）与防重放。
- 🔑 **密钥与加密**：API key 只存哈希；OAuth client secret 只存环境变量名；`AGENTHUB_ENCRYPTION_KEY` 生产必填且 ≥32 字节，检查点归档以 AES-256-GCM 写成 `<file>.tar.gz.enc` 并附 SHA256 清单。
- 🗄️ **数据库**：用非表属主、无 `BYPASSRLS` 的最小权限角色，`scripts/provision-db-roles.sql` 提供 migrator / app / readonly 三套；连接池与 DSN 的 `sslmode` 由部署自行决定。

---

## 🧪 十二、执行沙盒

- 🪜 **四层加平台层**：容器、用户态内核、microVM、进程沙盒各成一层，e2b 一类平台层用声明式模板接入；默认 Docker，另有离线模拟与「全部拒绝」的关闭模式。
- 🎫 **租约活过任务**：按工单、上下文、默认作用域依次匹配，同一工单多步任务共用一个环境；取消不清环境，环境消失后下次调用自动重建。
- 📏 **并发联动**：启动时校验沙盒并发上限不小于调度工单上限；拿不到租约返回可重试错误，交由调度器退避。
- 🧱 **文件系统闸门**：工作目录必须是宿主绝对路径，不能含 `..`、控制字符或逗号，不能是卷根或系统目录；`AGENTHUB_SANDBOX_WORKDIR_ROOTS` 再收一层白名单，`AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT=false` 默认只读，违规在保存时返回 `sandbox_policy_denied`。
- 📐 **配额上限**：CPU / 内存 / 进程数有实例默认值（1 核 / 1024 MiB / 128 进程）与硬上限（4 核 / 4096 MiB / 512 进程）；资源只能收紧不能放大，注册期拒绝超限、租约期夹取并留日志。
- 🔒 **四个执行面收口**：CLI 只从登记信息取命令，MCP stdio 在租约内启动且白名单生效，计算机卡片指向真实租约，远端 Agent 出网由服务端代理注入凭据。

---

## 🛡️ 十三、数据隔离与审计（M3）

- 🏷️ **归属列**：任务及子表、事件、知识片段、调度、通道、计算机、线程与消息、共享文件全部加属主字段；线程消息与通道投递继承父记录属主。
- 🚧 **行级安全**：十五张表全部启用并强制 RLS；策略读三个事务内变量，没注入就查不到任何数据。
- ⚡ **短事务注入**：每次仓储调用开短事务设置上下文，请求不长期占连接，SSE 不会吃光连接池。
- 👥 **角色分离**：迁移账号建表，应用账号只有 DML 且不能绕过 RLS，另有只读账号；启动脚本发现受保护表缺强制策略直接中断。
- 🧾 **审计链**：每次调用一行、哈希串成链，单写者有界队列（8192）批量落库，每 500ms 写 64 条；队列满记丢帧数但不拖慢请求；删改属主同样被数据库触发器拒绝。
- 🛰️ **A2A 授权**：发消息与订阅须先定位具体资源；查询、取消、续接与推送通知要求属主或管理员，他人任务一律当作不存在，匿名调用得到明确鉴权错误。

---

## 📁 十四、共享文件与连接器审批（M4）

- 🗃️ **功能开关**：默认关闭，关着时文件接口统一回「功能未启用」；开启后支持列表、上传、详情、下载（断点续传）与删除，权限沿用任务读写权限。
- 💾 **两个后端**：本地存储用临时文件加原子改名、文件仅属主可读、按校验值前两位分目录；S3 兼容存储（RustFS / MinIO / AWS）手写签名，密钥只从环境变量读取，不引入新依赖。
- 🚀 **生产落地**：compose 挂载 `agenthub-files` 命名卷到 `/var/lib/agenthub/files`，一次性 `files-init` 服务在启动前把卷属主改成 `10001:10001`；`AGENTHUB_FILES_STORE=local` 时才真正写对象，单文件上限默认 32 MiB 且流式限流。

---

## 🗑️ 十五、删除语义（M5）

- 🚫 **看不见就是 404**：`DELETE /api/schedules/{id}` 与 `DELETE /api/channels/{id}` 对「已删除」和「属于别人」回同一个机器码，删不掉就不能借此探测存在性。
- 🧮 **由语句决定**：存储层从 `RowsAffected` 返回 `(bool, error)`，不先读再删——避免快照漂移，也省一次往返。
- 🔁 **幂等交给客户端**：工作台把删除时的 `*_not_found` 当作「已经没了」，刷新列表而不是报错。
- 🧾 **无新码**：两个机器码与 13 语文案早已有之，控制台文档在对应行补上 `204 | 404 …` 规则说明。

---

## 🔗 十六、出站 A2A：把对端的任务跟到底（M6）

- 📌 **挂起就挂在对端**：对端 `input-required` 时本地任务挂起，提问用对端原文，地址记在 `task_pending.peer`（迁移 `034`）。
- ↩️ **续答回答那张任务**：`tasks/resume` 在本地状态推进之前发出；对端要审批时用 `metadata.decision` 重试一次，拒绝则任务保持可续答、历史不动；对端已无此任务才退回「当新 prompt 重跑」。
- 🛑 **取消也到对端**：本地置 `canceled` 前先 best-effort `tasks/cancel`（10s 预算），避免挂起的远端任务长期占着容器与池位。
- 🧠 **会话会被续上**：以线程 id 把对端 `contextId` 记在 `a2a_peer_contexts`（迁移 `035`，强制 RLS，90 天清理）；匿名桶不缓存，对端回 `-32005` 时以新上下文重试一次并修复映射。
- 🏷️ **拒绝有名字**：`a2a_remote_error`（502）与 `a2a_insufficient_scope`（403）取代笼统的「不可达」，13 语与控制台文档同步。
- ⏱️ **超时就是超时**：轮询与流式耗尽预算报 `adapter_timeout`；单轮默认 300s，单条记录可覆盖（上限 30 分钟）。
- 🔗 **真实 agent 可联调**：对端 `A2A_PUBLIC_URL` 必须是 agenthub 可达源（同宿主 Compose 用 `http://host.docker.internal:3000`，不要写 `localhost`）；`agent` 资源用 `kind_config.agent.card_url` + `credential_env` 指向它，令牌只留在 agenthub `.env`，e2e 用 `AGENTHUB_E2E_REAL_AGENT_CARD_URL` 断言回答来自对端卡片（`a2a:` provider），不再被 mock 冒充。

---

## 🧰 十七、MCP 工具调用（M7）

- 🎯 **调用方可以点名工具**：`message/send` / `message/stream` 的 `metadata.mcpTool` + `mcpArgs` 直接指定工具与参数，stdio 与 Streamable HTTP 两条路径都照此调用；`mcpTool` 为空或类型不对时回落到原来的提示词式选择，绝不会把任务从已解析、已授权的资源上带走。
- 🛡️ **白名单在执行处核对**：点名的工具要先在 `kind_config.mcp.tool_allowlist` 里命中才会发 `tools/call`；不在名单里回 `sandbox_policy_denied`，服务端根本收不到这一帧。stdio 与 HTTP 共用同一套判定。
- 📡 **schema 向服务端要**：`GET /api/resources/{id}/mcp/tools`（`resources:read`，照常判可见性）返回 `{ id, tools: [{ name, description, inputSchema }] }`，运行时据此注册真实 schema，不必替通用工具猜参数。
- 🔑 **凭据仍是记录的**：只有 `auth_scheme=bearer` 且 `credential_env` 指向的变量有值时才带 Bearer，值只在调用时读进程环境，不入库、不打日志、不进产物；不完整的一对干脆不发 `Authorization`。
- 🚧 **不支持形态如实拒绝**：非 MCP 记录回 `invalid_kind`，`stdio` 与 legacy SSE 回 `invalid_transport`（枚举需要独立租约），`tools/list` 答不出来回 `resource_unreachable`——绝不退化成空列表。
- 🧾 **产物写明工具**：`mcp.call` 的元数据带 `tool`，数据部分是 `{ tool, arguments, result }`，任务追踪记的是这次调用而不是提示词。
- 🔢 **第 150 条路由**：列表接口让文档路由表达到 150 条（技能手册加入后为 151 条），`docs/api.md` 与控制台 `/docs` 同步，端到端用例在 `e2e/api/cases/18-mcp.js`。

---

## 🚀 十八、部署与运维（生产环境）

- 📦 **交付形态**：一个 Go 二进制 + compose；三段式镜像用 bun 构建控制台、golang 编译、alpine 运行，以非 root（uid 10001）启动，`/healthz` 是健康检查，数据库不可达时返回 503。
- 🔧 **从模板起步**：`cp .env.example .env` 后按「生产环境部署」小节填值；`.env` 被 git 忽略，真实密钥不进受版本控制的模板，`.env.sec.example` 仅作加固参考。
- 🚨 **生产红线**：`AGENTHUB_ENV=prod` 必须配 `AGENTHUB_BOOTSTRAP_ADMIN_EMAIL` 与 ≥32 字节 `AGENTHUB_ENCRYPTION_KEY`，且不允许 `AGENTHUB_SEED_DEMO=true`；`config.Validate` 在启动阶段拒绝，绝不带占位密钥启动。
- 🧾 **加固基线**：`AGENTHUB_RLS=enforce` + `AGENTHUB_RLS_ACK=false`、审计开启、registry 同步与示例目录关闭、A2A v0.1 别名关闭；`AGENTHUB_COOKIE_SECURE=false` 仅用于明文 HTTP，上 TLS 反代后改 `true`。
- 🗂️ **挂载先行**：`agenthub-files` 命名卷提供共享文件持久化，`files-init` 修正属主；宿主 `/var/run/docker.sock` 直接挂进 agenthub，`group_add` 按 `DOCKER_GID` 加入 socket 属组。这样在拉不到第三方代理镜像的宿主上也能起栈，但等同宿主 root，只用于可信宿主。
- ▶️ **启动**：`docker compose up -d --build --force-recreate`；改完 `.env` 必须 `--force-recreate`，否则 plain `up -d` 可能跳过重建、容器内仍是旧环境变量。
- 💾 **备份**：`AGENTHUB_BACKUP_DIR=/var/lib/agenthub/backups` 落在 `agenthub-backups` 卷，`AGENTHUB_BACKUP_MODE=daily`，归档由加密密钥保护，恢复演练用 `scripts/backup-restore-drill.sh`。运行镜像钉 `postgresql16-client`（`POSTGRES_CLIENT_VERSION=16`），与 `postgres:16-alpine` 同大版本，避免较新 `pg_restore` 输出 PG16 不认的 `SET transaction_timeout = 0`；恢复失败以 `%w` 保留原因链。
- ♻️ **dsh 回收调度（按需）**：`AGENTHUB_DSH_RECLAIM_TARGETS`（逗号分隔的 agent-cloud 基础 URL）非空且 `AGENTHUB_DSH_RECLAIM_INTERVAL_SEC`（默认 60，0 关闭）为正时启用；每 tick 向每个目标 `POST /v1/admin/dsh-sandboxes/reclaim`，Bearer 令牌启动时从 `AGENTHUB_DSH_RECLAIM_TOKEN_FILE` 读取一次（文件须只读挂入容器），`AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC`（默认 30）限制单个目标。目标限绝对 `http(s)` 基础 URL（无凭据 / query / fragment，末尾 `/` 裁掉并去重），未配 TARGETS 时关闭。

### 🏭 生产环境部署步骤

1️⃣ **复制模板并填值**：`cp .env.example .env`，`.env` 被 git 忽略，真实密钥不进受版本控制的模板（`.env.sec.example` 仅作加固参考）。生产基线：

```dotenv
AGENTHUB_ENV=prod
AGENTHUB_BOOTSTRAP_ADMIN_EMAIL=admin@ariacompute.com  # 生产必填
AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD=<strong-random-string>
AGENTHUB_SESSION_TTL=8h
AGENTHUB_COOKIE_SECURE=false                          # 走 HTTPS 时改成 true；false 仅用于明文 HTTP
AGENTHUB_PUBLIC_BASE_URL=                             # 填对外可见的 HTTPS 源
DATABASE_URL=postgres://agenthub:<runtime-password>@postgres:5434/agenthub
AGENTHUB_ENCRYPTION_KEY=<32+ byte random secret>      # 生产必填；同时加密检查点归档
AGENTHUB_PUSH_SECRET=<16+ byte random secret>         # 签名 + SSRF 护航的 A2A push 回调
AGENT_REAL_A2A_KEY=<agent-bearer-token>               # 可选：真实 agent A2A 令牌；credential_env 只引用变量名
AGENTHUB_SEED_DEMO=false
AGENTHUB_EXAMPLE_ENABLED=false
AGENTHUB_RLS=enforce
AGENTHUB_RLS_ACK=false
AGENTHUB_AUDIT_ENABLED=true
AGENTHUB_BACKUP_DIR=/var/lib/agenthub/backups
AGENTHUB_BACKUP_MODE=daily
# AGENTHUB_DSH_RECLAIM_TARGETS=https://agent-cloud:3000
# AGENTHUB_DSH_RECLAIM_TOKEN_FILE=/run/secrets/agent-admin-key
AGENTHUB_DSH_RECLAIM_INTERVAL_SEC=60
AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC=30
AGENTHUB_REGISTRY_SYNC_ENABLED=false
AGENTHUB_FILES_STORE=local
AGENTHUB_FILES_DIR=/var/lib/agenthub/files
AGENTHUB_FILES_MAX_BYTES=33554432
AGENTHUB_SANDBOX_ENABLED=true
AGENTHUB_SANDBOX_PROVIDER=docker
AGENTHUB_SANDBOX_DOCKER_HOST=unix:///var/run/docker.sock
DOCKER_GID=108                                        # 宿主上 stat -c '%g' /var/run/docker.sock 的值
```

2️⃣ **带外生成密钥**：`openssl rand -base64 48` 与 `openssl rand -base64 32` 分别生成加密密钥与 push 签名密钥，只写进 `.env`。`config.Validate` 在 `prod` 下缺管理员邮箱、密钥不足 32 字节或开着 demo 种子时直接拒绝启动。

3️⃣ **轮换数据库口令**：同时改 `docker-compose.yml` 的 `POSTGRES_PASSWORD`、上面的 DSN，并在已有 `agenthub-pgdata` 卷里 `ALTER USER` 后再重启；用 `scripts/provision-db-roles.sql` 建 DDL 角色并设置 `AGENTHUB_MIGRATE_DATABASE_URL`，让运行时角色不持有表（表属主会绕过 RLS）。

4️⃣ **确认挂载**：compose 已提供 `agenthub-files` 命名卷（启动前由 `files-init` 改成 `10001:10001` 属主），并把宿主 `/var/run/docker.sock` 直接挂进 agenthub、`group_add` 用 `DOCKER_GID` 加入 socket 属组（本机 108）。这不需要额外镜像，但等同宿主 root，仅限可信宿主；socket 不可达时目录报 `available: false`、执行被拒绝，不会回退到宿主。

5️⃣ **启动**：`export ALPINE_MIRROR=https://mirrors.aliyun.com` 后执行 `docker compose up -d --build --force-recreate`。改完 `.env` 必须 `--force-recreate`，否则 plain `up -d` 可能跳过重建、容器内仍是旧环境变量。

6️⃣ **验证**：

```bash
curl -fsS http://127.0.0.1:3500/healthz
docker compose exec -T agenthub sh -c 'echo ok > /var/lib/agenthub/files/.probe && cat /var/lib/agenthub/files/.probe && rm /var/lib/agenthub/files/.probe'
docker compose logs --tail=50 agenthub  # 启动时 provider 探测结果
```

登录后访问 `GET /api/sandbox-providers`，`sandbox` profile 运行时 docker provider 应显示 `available: true`。检查点以 `<file>.tar.gz.enc` 落在 `agenthub-backups` 卷，恢复演练用 `scripts/backup-restore-drill.sh`。

7️⃣ **出站 A2A 对接真实 agent（按需）**：对端 `A2A_PUBLIC_URL` 填 agenthub 可达源（同宿主 Compose 用 `http://host.docker.internal:3000`，不要写 `localhost`）；在 agenthub `.env` 加 `AGENT_REAL_A2A_KEY=<agent-bearer-token>` 并 `--force-recreate`，注册 `agent` 资源时 `kind_config.agent` 写 `card_url` / `credential_env` / `timeout_ms`。e2e 用 `AGENTHUB_E2E_REAL_AGENT_CARD_URL` 验证回答来自对端卡片（`a2a:` provider），详见两份 README 的「生产环境部署」。

---

## 🧪 十九、测试与验收

- ✅ **后端**：构建、静态检查与全量单测通过；纯逻辑用例不依赖外部服务，数据库用例没配连接串就跳过，不伪造结果。
- 📈 **覆盖率**：接上 Postgres 后用 `make test-cover` 测量（无 `DATABASE_URL` 时它直接拒绝测量）；固定例外为 `backup`（98.2%）。两处读数取决于宿主机而非产品：`internal/netutil` 在保留地址 SSRF 探针可执行时为 100%，宿主机有透明出向代理时该探针跳过、读数为 97.6%；`cmd/agenthub-server`（装配层）在有容器运行时为 96.1%，无容器运行时为 95.8%（`builtinSandboxProviders` 的 docker/podman 探测走不到）。v11 评估指出的五条未覆盖语句（工具清单的两个拒绝分支、编排器的 `MCPCall` 接线、`validateMCP` 的两处凭据校验）现已补上用例：离线跑 `make test-cover-offline` 时 `adapter` / `hub` / `registry` 为 100%，`handlers` 为 99.9%（唯一缺口是 `handleHealthz` 的数据库分支）。原先「其余包均为 100%」的说法描述的是已经变化的树，予以撤回。前端覆盖率以 `bun run test:coverage`（v8）的当前输出为准，不再在发布说明里写死数字。
- 🎯 **只有故障才走得到的分支**：为文件系统步骤失败、授权查询后的存储故障、限流器清扫、管道已占用、远端节点不领任务等新增边缘用例；构造上不可能的分支删掉，本机不可能而别处真实的抽成纯函数，真实但需注入故障的只开一处窄接缝。没有 `t.Skip`、没有覆盖率排除、没有拿 `Sleep` 当断言。
- 🟡 **环境门控**：端到端用例遇到「没有容器运行时」记为跳过并写明原因，其他错误仍判失败；静态守卫保证 151 条已文档化路由都有用例。
- 🔁 **端到端纳入 CI**：真实 Postgres、真实二进制与已构建控制台上跑路由覆盖守卫、接口套件与九条 Playwright 旅程；接口套件只在实例答不了某条用例时按能力跳过（`AGENTHUB_FILES_STORE` 未开、无容器运行时、模块与 `AGENTHUB_E2E_*` 开关关闭、缺凭据，前置用例跳过还会级联），所以通过/跳过数随宿主变化、不作为固定读数；项目 CI 用的是有容器运行时 + `AGENTHUB_FILES_STORE=local` + `AGENTHUB_E2E_SANDBOX_EXEC=1`。界面 9 文件 17 条用例。
- 🐳 **部署形态也测**：`make e2e-compose` 用 `.env.example` 的临时副本起独立 compose 栈（项目名、容器名、卷、镜像 tag、宿主端口全隔离，不读也不写部署自己的 `.env`），等 `/healthz` 报 `database=up` 且 commit 匹配本树后才跑同两套套件，结束连同卷销毁；Dockerfile/compose/env-file 写坏就以自己的信号失败。空目录下界面旅程自建离线 mock 模型，身份端点保留转发头，验证的正是「按文档部署出来的那套」。
- 🧰 **MCP 工具面**：适配器单测钉住传输头（Bearer 只在 `auth_scheme` + 已设置的 `credential_env` 成对时才发）、按名调用与参数、白名单外的工具在 `tools/call` 发出前即被拒（HTTP 与 stdio 一致）、未点名时沿用旧参数形状；处理器单测驱动 `GET /api/resources/{id}/mcp/tools` 的 404 / `invalid_kind` / `invalid_transport` / `resource_unreachable` 并断言 metadata 到达连接器；`e2e/api/cases/18-mcp.js` 对着 Streamable HTTP stub 复验列表带 Bearer 且不出现 `tools/call`、点名的工具与参数落到服务端、白名单外被拒且服务端未被调用、凭据未设置时回 500 `resource_unreachable`。
- 🧷 **护栏**：46 张表清单钉住迁移脚本；审计续链、丢帧计数与断点定位、权限集合前后端比对、错误码全量穷举与语法树守卫、SSRF 白名单与重定向拒绝；沙盒覆盖租约复用、隔离、上限、审计、终止、清扫与事件回放。

---

## 🩹 二十、v11 跟进：审计归属、两种媒体类型、文档欠账

- 🪪 **审计行只写 hub 解析出的任务号**：`message/send` / `message/stream` 不再把调用方在 `message.taskId` 里声明的值落到审计行——那是运控库关联会话事件的键，未经校验就能指向别人的任务。被拒的调用仍归在自己创建的任务下（`Send` / `Stream` 在失败路径也回传任务）。
- 📡 **MCP 客户端两种媒体类型都能读**：`Accept` 为 `application/json, text/event-stream`（Streamable HTTP 规范对客户端的要求），纯 JSON 报文与 SSE `data:` 帧共用一套解析；取到第一个响应帧即结束读取（其前的通知帧与心跳跳过），不等流关闭；整条流没有帧时仍是 `resource_unreachable`，不是空工具列表。
- 📝 **`metadata.mcpTool` / `mcpArgs` 进文档**：`docs/api.md` 写明字段、`tool_allowlist` 边界与「已发布的 MCP 记录对匿名 A2A 对端开放整张白名单（含写工具）」；控制台文档屏 13 语同款说明 + 「MCP call」形状，`docs/docs.md` / `docs/docs_cn.md` 由同源渲染；`requirements.md` §4.1 同步。
- 🔐 **`AGENTMEM_MCP_TOKEN` 移出 `.env.example`**：该文件是 compose 与 CI 的环境基线，只留变量名与说明，凭据值属于部署自己的 `.env`。
- 📚 **v10 三项文档欠账已还**：「全 `IF NOT EXISTS`」改成「全部幂等」（那五个文件用 `ON CONFLICT DO NOTHING` / `DROP … IF EXISTS` / 可重复 `ALTER` / 条件 `UPDATE`）；迁移指针 035 → 037；§3.3 补上 `shared_files` 与 `audit_chain_anchor`，并指明 8 张 `router_*` 表在 §10.2。
- 🧪 **e2e 覆盖 SSE 应答**：`e2e/lib/mcp-stub.js` 可流式应答，`18-mcp.js` 用它验证「列工具」与「点名调用」两条路，断言对着 stub 实际收到的帧。

## 🩹 二十一、v13 跟进：闭合本轮未修项

- 📏 **两种媒体类型共用体积上限**：MCP 的 JSON 应答与 SSE 流此前分别为 2 MiB / 1 MiB，现在统一走 `mcpFrameLimit`，改用 `text/event-stream` 不能再多拿一倍正文。
- 🪪 **审计归属规则进控制台 13 语**：文档屏审计分组写明审计行只记 hub 解析出的任务号，调用方的 `message.taskId` 不予采信，渲染出的中英文档同步。
- 🧊 **`message.taskId` 完全惰性**：`message/send` / `message/stream` 上这个字段既不选路也不落审计，只有 hub 解析的任务号会被记录。
- 🧪 **技能手册端点补齐防御覆盖**：复用 `resourceConnector` 缝，覆盖连接器构造失败、不是 `SkillManualReader`、读取故障不在既定码内三条分支；离线 handlers 覆盖率回到 99.9%。
- ⚠️ **SKILL.md 信任边界写明**：凡能写资源的人都能让服务读宿主上任意 SKILL.md——`file://` 没有受控根目录，只有文件名受限；部署者需自行判断，收紧服务账号权限。
- ✅ **手册 200 路径在 e2e 真跑**：用例自己写 SKILL.md、注册 `file://` 记录并清理，compose 场景把目录挂进容器；不再 SKIP 而静态守卫仍记满 151/151。

## 🩹 二十二、v14 跟进：闭合本轮三项新发现

- 🔊 **MCP 两种媒体类型失败语义一致**：JSON 分支改为 `readBounded` 读 `limit+1` 判长，超限返回 `errStreamTooLarge` → 500 `resource_unreachable`，不再是 200 + `"tools": null`；`sseMaxLineBytes` 对齐 2 MiB，单条 100 KiB `data:` 行不再提前分叉。
- 📉 **流式预算回到 1 MiB**：MCP 帧预算（`mcpFrameLimit`）与通用 SSE 流预算（`streamDefaultLimit = DefaultModelMaxBytes`）拆开，模型/Agent 连接器流式不再被顺带翻倍。
- 🔒 **netutil 的 maxBytes 真正生效**：Transport 层用 `http.MaxBytesReader` 包裹响应体，超限返回 `*http.MaxBytesError`；SSE 解码器经 `IsBodyTooLarge` 归一化为 `errStreamTooLarge`，错误码契约不变。

## 🩹 二十三、dsh 沙箱回收调度与 v17 跟进

- ♻️ **周期性管理员回收调度（默认关闭）**：`AGENTHUB_DSH_RECLAIM_TARGETS`（逗号分隔的 agent-cloud 基础 URL）非空且 `AGENTHUB_DSH_RECLAIM_INTERVAL_SEC`（默认 60，0 关闭，负数拒绝启动）为正时启用；每个 tick 按顺序向每个目标 `POST /v1/admin/dsh-sandboxes/reclaim`，携带启动时从 `AGENTHUB_DSH_RECLAIM_TOKEN_FILE` 读取一次的 Bearer 令牌与 `Accept: application/json`。目标限绝对 `http(s)` 基础 URL（无内嵌凭据 / query / fragment，末尾 `/` 裁掉并去重），`AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC`（默认 30）限制单个目标。compose 已透传四项配置并把令牌所在宿主目录只读挂进容器（`TOKEN_FILE` 是容器内路径，默认 `/run/secrets/agent-admin-key`；`AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` 指定宿主目录，默认 `./secrets`）；agent 回收端点要求管理员密钥。
- 🧵 **单飞与逐目标隔离**：上一轮未结束时跳过并告警；每个目标独立超时，一个慢或失败的实例最多拖到自己的超时；传输 / 非 2xx / 读取 / 解码失败记录目标、状态与错误后下个 tick 重试；成功时最多读 64 KiB JSON 计数（`idle_sessions`、`containers_removed`、`volumes_removed`、`failures`）；内置客户端不跟随重定向；取消后停 ticker，停摆等待调度器退出。调度器不检查容器，所有 agent 实例都须列入 TARGETS；启用时非法目标 / 多行令牌文件 / 超时在启动期失败，负间隔即使无目标也会拒绝启动。
- 💾 **备份钉在 PG16**：运行镜像安装 `postgresql16-client`（`POSTGRES_CLIENT_VERSION=16`），与 PostgreSQL 16 服务端同大版本，避免较新 `pg_restore` 对 PG16 发 `SET transaction_timeout = 0`；恢复失败以 `%w` 保留 `ErrRestoreFailed` 与原始原因链。
- 🤐 **A2A 不重复答案**：`message/send` 的 `status.message` 只在没有产物文本或与产物文本不重叠时追加，带 "(done)" 后缀 / 换行附注的重复回答也不再输出两遍。
- 🧠 **推理流隔离**：`reasoning_content` / `reasoning` 不进入流式答案；可见 `content` 正常流式输出，推理增量仅在全流无可见内容时兜底，与非流式路径一致。
- 🧩 **流式产物与 SSE**：playground 按 `artifactId` 合并 append 分片为一个产物（非 append 更新替换同 id 条目）；SSE 解析直接 `JSON.parse`，不再预替换 `\n` 转义，多行文本帧与终态帧不再丢失。
- 🛡️ **v17 收口**：共享客户端 IP 解析器启动时构造一次并由审计 / CSRF / 限流中间件与会话 / 审计地址共用（nil receiver 安全）；控制台加入请求序号守卫，过期响应不会覆盖新的筛选 / 分页 / 拓扑 / 注册表状态；补齐对应测试。

## 🩹 二十四、Web 渲染检查（impeccable）

- 🎯 **固定版本门禁**：`impeccable` 精确固定为 4.9.1 并锁进 `web/bun.lock`，`make web-audit` 与 CI `web` job 跑源码级检查；`bun run audit:live` 在浏览器里覆盖登录态各屏的对比度、小字号与行长，共享配置关闭遥测。
- 🔍 **按扫描结果修可读性**：三级文字明暗两主题都过 WCAG AA（`0.44→0.55` / `0.52→0.6`），输入框占位符改用 `--text-2`；文档说明限宽 75ch 且 `text-wrap: pretty`，长机器码单元格限宽 66ch 可换行；任务追踪不再卡片套卡片；异常状态点改为实心灰而非重复条纹，单色禁令不变。

## 🩹 二十五、v20 跟进：一致性门禁、去重语义与部署修复

- ✂️ **A2A 状态说明保留信息且不再重复答案**：`status.message` 包裹短答案时只追加与答案不重叠的余量；装饰按词元形态判定，覆盖 `all done`、`已结束` 与纯标点余量。
- 🔡 **全局样式表也受 12px 下限约束**：`.vue` 与 `web/src/style.css` 中小于 12px 的可见文字抬到 12px，`web/tests/style.spec.js` 同时扫描两类文件。
- 📁 **compose 回收令牌改挂宿主目录**：`AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR`（默认 `./secrets`）只读绑定到容器 `/run/secrets`，不再把令牌文件本身当作挂载点；CI 对默认与覆盖路径都校验只读目录挂载与解析出的 `TOKEN_FILE`。
- 🔢 **文档口径跟随生成源**：文档 HTTP 路由数为 151，RLS 表数为 17。
- 🧠 **推理兜底两条路径一致**：流式分开缓冲 `reasoning_content` 与 `reasoning`，两者同时出现时优先前者；备选 choice 彼此隔离。
- 🔄 **控制台任务轮询单飞**：5s 刷新走 `store.pollTasks()`，上一拍未返回则跳过本拍，慢读仍能落地。

## 🩹 二十六、v22 跟进：流式 choice 回退、轮询看门狗与发布说明对齐

- 🧩 **流式补全与 `Generate` 用同一条 choice 规则**：两条路径都取上游数组顺序中首个带可见字段的 choice；流式按首次出现顺序归一化，即使 `index: 1` 排在 `index: 0` 前也一致；首个 choice 为空时取其后首个带内容或推理的 choice，`n>1` 空前缀不再以 `model_provider_malformed` 失败。
- ⏱️ **挂死的任务轮询可以恢复**：控制台请求 20s 超时，长调用退出该超时；单飞轮询连续跳过三拍后释放锁并记下 `internal_error`。
- ⬇️ **备份下载加超时并干净映射错误**：`downloadBackup` 带 `AbortSignal.timeout`，卡住即失败；无机器码的错误体回退到 `internal_error`。
- 🔍 **12px 下限看穿简写与变量**：`font:` 简写、`var()` / `calc()` 的长度项都受同一 12px 下限约束。
- 📏 **12px 下限覆盖 rem / em / pt**：`0.7rem` 按 16px 根字号换算后同样被守卫拦住。
- 📚 **本文件纳入每次发布必更清单**：与 `releasenotes.md` / `releasenotes_cn.md` 同步记录能力面与边界，不再停留在已删除的 `TOKEN_HOST_FILE` 写法。

## 🩹 二十七、手机浏览器适配与前端依赖升级

- 📱 **手机导航抽屉**：视口 <768px 时收起固定侧栏，顶栏 44px 汉堡按钮打开传送到 `body` 的抽屉；复用权限过滤后的 13 语导航项，点遮罩 / 按 Esc / 路由跳转都会关闭，打开时锁滚动并聚焦关闭按钮，RTL 自动镜像到行尾。共享状态放在 `web/src/lib/use-mobile-nav.js`。
- 📐 **响应式外壳**：`style.css` 明确桌面 / 平板 / 手机三档断点（≥1024 / 768–1023 / <768），新规则统一 `max-width: 767px`；用 `dvh`（保留 `vh` 回退）与 `safe-area-inset` 适配移动浏览器，手机控件 ≥44px 触摸目标，12px 字号下限与单色禁令不放宽。顶栏窄屏隐藏状态 chip、账号与登出收成图标；登录 / 注册表 / 演练场 / 任务追踪 / 管理 / 文档 / 审计逐屏适配。
- 🧊 **3D 拓扑不再被折叠拉伸**：画布用 `ResizeObserver` 监听容器，侧栏折叠这类不触发 window resize 的宽度变化也会重新测量渲染器。
- 📦 **依赖升级**：Vue 3.5.48 / vue-router 5.7.6 / Pinia 4.1.1 / Vite 8.4.4 / plugin-vue 6.1.2 / Vitest 5.1.2；废弃的 `lucide-vue-next` 换成 `@lucide/vue`（GitHub 品牌图标改为 `GitBranch`）；`impeccable` 仍精确锁定 4.9.1。
- 🧪 **手机端 E2E**：Playwright 新增 Pixel 7 项目并只跑 `mobile-*.spec.js`，桌面项目用 `testIgnore` 隔离；新旅程覆盖登录无横向溢出、抽屉开关与跳转、遮罩 / Esc 关闭、44px 按钮，配套单测钉住共享抽屉状态。
- ✅ **验证**：`make build` / `bun run audit` 通过，Vitest 33 文件 602 用例全绿；E2E API 252 通过 / 0 失败 / 21 跳过，UI 24 通过（含 4 条手机旅程）。未加 PWA / 离线缓存，未改版本号。

## 🩹 二十八、v24 跟进：抽屉生命周期、12px 盲区与 API 端点表门禁

- 📱 **抽屉在卸载与桌面断点时复位**：模块级状态改由卸载钩子关闭（登出不再把打开的抽屉泄漏到下一次登录），`matchMedia` 监听在视口进入桌面宽度时关闭抽屉（此时汉堡按钮已隐藏）；单测钉住"卸载—再挂载"与断点切换。
- 🔡 **12px 守卫补上三类盲区**：省略末尾分号的声明、变量在 `@media` 内的改写（取全部值的最小值）、未定义的 `var()`（按无法证明合规即拦截）都不再漏放；`env()` 仍是已知盲区。
- 📝 **发布说明自我补齐**：三份副本补记 v23 的 `downloadBackup` 超时与 12px 守卫扩展，过期的"583 用例"更正为实测 602。
- 📋 **手写 API 端点总表加门禁**：`TestApiSummaryMatchesRoutes` 对 `docs/api.md` §1 与路由注册表做双向差集并核对权限列，§9.1 要求同步总表。
- ✅ **验证**：Vitest 33 文件 602 用例全绿；Go 文档门禁（`TestApiSummaryMatchesRoutes` 等四项）通过。

## 🩹 二十九、v26 跟进：运行时版本的可见性、新鲜度、多目标与开关解耦

- 🧭 **运行时版本轮询**：配置 `AGENTHUB_DSH_RECLAIM_TARGETS` 且 `AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC` 为正时，启动即用共享 admin 令牌轮询各 agent-cloud 的 `GET /v1/admin/runtime-version`；单飞、逐目标超时、不跟随重定向、响应体上限 64 KiB，令牌不落日志。`/healthz` 保留 `agentVersion` / `dshVersion`，新增顶层 `updatedAt` / `stale` / `mixed` 镜像与 `runtimeVersions`（同名镜像字段、按目标 `targets`）。
- 🔀 **开关解耦**：`AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC`（默认 60，0 关闭，负数拒绝）只控制轮询，与 dsh reclaim 共用目标 / 令牌 / 超时但独立开关；`reclaim=0` 仍轮询版本且不发 reclaim POST，`runtime=0` 时 reclaim 照常运行；任一启用即校验共享配置。
- 🎯 **多目标确定且完整**：顶层摘要取已成功目标中 URL 字典序最小者，与 `TARGETS` 顺序无关；版本不一致时 `mixed=true`，`runtimeVersions.targets` 保留每个目标的最近成功版本与新鲜度。
- ⏱️ **新鲜度显式可见**：`updatedAt` 为最近成功时间（RFC3339）；超过两个轮询间隔未刷新即 `stale=true` 并保留上次成功值，逐目标同样标记；侧栏版本不一致时追加 `mixed`，stale 时追加 `stale` 并置灰加删除线。
- 👁️ **侧栏默认宽度可见**：配套版本独立成可换行的一行，`buildNote` 继续独占一行，默认 236px 侧栏不再裁切 `agent ... · dsh ...`；`<=1023px` 隐藏规则只作用于桌面 `.sidebar`，手机抽屉保持完整标签可见并允许换行，`title` 保留全文。
- 📚 **文档与发布说明同步**：`requirements.md` §4.3 补 `agentVersion` / `dshVersion` / `runtimeVersions`，§18/§19 记录共享变量与轮询契约，三份发布说明同步本轮改动。

## 🩹 三十、v29 跟进：文档门禁、展示名可辨识、技能根目录、TLS 与字号守卫

- 📐 **查询字段清单加门禁（v29-N1）**：`GET /api/resources?q=...` 已支持 `display_name`，`docs/api.md` §5.4.1 补齐六个字段，`TestApiResourceQueryFieldsMatchCode` 与 `matches()` 双向核对；三份发布说明与 `requirements.md` 同步记录统一展示名与检索行为。
- 🪪 **展示名不再盖住唯一键（v29-N2）**：注册表卡片保留原始 `name`/`id` 副行与 `data-resource-key`，拓扑节点 / 详情 chip 带 `data-raw-name`，审批队列显示原始键；新增同名展示名 UI 旅程断言仍可分辨。
- 🔒 **技能根目录（v13-N2）**：`AGENTHUB_SKILL_ROOT` 收口 `file://` 端点（含 `..` 与符号链接校验）；配置后普通登录用户可提交根目录内 `file://` 技能（状态强制 `pending`），无需全局 `resources:write`。未配置时保持原信任边界。
- 🔐 **非环回目标强制 HTTPS（v19-N3）**：`AGENTHUB_DSH_RECLAIM_TARGETS` / 运行时版本轮询拒绝非环回 `http://`，管理员 bearer 不再明文出网；环回主机仍可用 `http://`。
- 📚 **发布说明与迁移文案修正（v18-N1、v22-N3）**：`v1.23.0` 更正为已发布；§24 对齐 `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` 并写清旧 `..._HOST_FILE` 的删除与迁移，新增防回潮门禁。
- 🔡 **12px 守卫补盲区、去误判（v25-N1、v25-N2）**：覆盖注释 / `!important` / 内联引号 / `var()` fallback / `clamp` / `min` / `max` / `env()` 回退，含百分比与视口单位的 `calc()` 不再误判。

## 🩹 三十一、上游源清理、全链路文件附件与跨轮还账

- 🧹 **上游源清理进控制台且加护栏（v30-N2 / v30-N3 / v30-N4）**：`POST /api/registry-sources/{id}/prune` 新增 `dry_run` 预览与 `confirm_all` 整源替换确认（零重合载荷返回 `409 prune_confirm_required` 与 `candidates`）；候选按 `source_id` 全量查找，命名空间迁移后留在旧命名空间的归属记录也能清理。上游源屏新增「清理陈旧记录 / 预演」按钮，先预览再确认。本节同时补齐上一版缺失的 §32（prune）记录。
- 📎 **A2A 文件附件全链路文档（v31-N3）**：`docs/api.md` §4.12 写明内联 base64 与三种本地共享文件 URI、`/a2a` 1 MiB 请求体（超限 `413 file_too_large`）、内联解码 700 KiB、上传 32 MiB、单份 256 KiB 截断与 1 MiB 总预算、`[Further attachments omitted]` 标记、错误码（`file_unsupported` / `file_not_found` / `file_too_large` / `files_disabled`）、跨用户语义与 `tasks/resume`；`requirements.md` §11.1 与 `tests/docs_endpoints_test.go` 同步加门禁。
- 🖼️ **多模态预算不再失真（v31-N1）**：图片 `data:` URL 计入同一 1 MiB 预算，编码前估算大小，避免 32 MiB 共享图片外发约 42.7 MB；预算按 `remaining` 精确卡点，超限附件以 `[Further attachments omitted]` 省略。
- 📏 **内联护栏可达（v31-N2）**：内联上限对齐到解码后 700 KiB；超 1 MiB 信道返回 `413 file_too_large`（含 `data.code`），不再报 `400 parse_error`。
- 🔁 **恢复输入也能带附件（v31-N4）**：单次与聊天两处 `resumeTask` 均传入 parts，两个恢复区都挂 `AttachmentPicker`。
- 🔒 **技能根目录符号链接收口（v30-N1）**：`SKILL.md` 符号链接解析后同样校验 `AGENTHUB_SKILL_ROOT`，目录在根内也不能读到根外内容。
- 🎯 **运行时版本目标与侧栏对比度（v27-N1 / v27-N2）**：`/healthz` `runtimeVersions.targets` 收录全部配置目标，`mixed` 忽略陈旧值，重复不可达告警去重；侧栏配套版本行去叠加 opacity，明暗主题新/陈旧均 ≥ 4.5:1，并由 `web/tests/style.spec.js` 守卫。
