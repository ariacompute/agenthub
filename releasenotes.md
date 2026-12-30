# AgentHub Release Notes

## 1. Platform Overview

`agenthub` registers, discovers, routes and orchestrates five kinds of heterogeneous
assets — model (the brain) / agent (the digital worker) / mcp (the universal adapter) /
skill (the playbook) / cli (the walkie-talkie) — and is callable through standard A2A
endpoints by any agent that speaks the protocol.

### Five-Layer One-Way Dependency

- **Layered dependency**: `a2a` (protocol) → `registry` (resources) → `adapter`
  (adapters) → `hub` (orchestration) → `handlers` (ingress); the direction is strictly
  one-way.
- **Persistence by dependency inversion**: the four ports — `ResourceStore`,
  `TaskRepository`, `EventRepository`, `PushRepository` — are declared by their
  consuming packages, with implementations in `internal/store`, so `hub` and
  `registry` never import `store`.
- **Single binary**: Go 1.27 + the standard library `net/http`, no framework;
  production dependencies are GORM + pgx.
- **Default port 3500**; the compose database publishes host port **5434** (avoiding
  5432 / 5433).
- **Governed catalogue**: a record belongs to a namespace, carries a curation
  status, and is deduplicated on `(namespace, name, version)`; consumers only ever see
  approved ones.

### Asset Map

- **model**: provider registry with a fallback chain, emits a completion; can point at a
  real OpenAI-compatible gateway through its own router configuration.
- **agent**: goal-driven and suspendable, plans steps into the `agent.plan` artifact.
- **mcp**: `tools/list` + `tools/call` protocol translation over a leased stdio server or
  Streamable HTTP; `transport` selects that path, and an allowlisted tool can be named
  explicitly by the caller.
- **skill**: trigger → playbook → steps → report.
- **cli**: allowlist → timeout → truncation → structured JSON receipt.
- **custom**: a free-form JSON schema, for records that are none of the five.

---

## 2. A2A Protocol Layer

Exactly one standard set of A2A endpoints is exposed: any agent that speaks the
protocol can discover, invoke, and take over task orchestration.

### Endpoints & Methods

- **Discovery**: `GET /.well-known/agent.json` (also `GET /a2a/agent-card`); each
  resource is rendered as one skill.
- **Single call entry point**: `POST /a2a` with a JSON-RPC 2.0 envelope and
  `Content-Type: application/json`.
- **Seven methods**: `message/send`, `message/stream`, `tasks/get`, `tasks/cancel`,
  `tasks/resume`, `tasks/pushNotification/set`, `tasks/pushNotification/get`.
- **v0.1 aliases**: `tasks/send` / `tasks/sendSubscribe`, toggled by
  `AGENTHUB_A2A_LEGACY_METHODS`.
- **Resource selection**: `metadata.resourceId|resource_id|resource` (exact id → name →
  kind) → `metadata.kind` fallback → with no selector, prefer agent, otherwise the first
  id in lexicographic order. The candidate set is `registry.Discoverable`, so
  a record that has not been approved cannot be selected or invoked.

### Task State Machine

- **Lifecycle**: `submitted → working → input-required → completed / failed / canceled`;
  terminal states cannot be left, and `unknown` is neither a valid source nor target.
- **Suspend & resume**: `input-required` can park **indefinitely** and is resumed by
  `tasks/resume` with the `taskId`; resuming a task that is not parked returns
  `task_not_resumable` (-32008).

### SSE Streaming Contract

- **Frame names**: `task_status_update` / `task_artifact_update` / `message`, with
  `error` as the error frame name.
- **No `[DONE]` sentinel**: termination is expressed by the `completed` / `failed` /
  `canceled` / `input-required` status events; clients must not depend on any sentinel
  frame.
- **Console bypass**: `GET /a2a/stream?task=<id>` serves the same stream without the
  JSON-RPC wrapper.

### Unified Error Model

- **Machine-readable codes**: `bad_request` (400) / `unauthorized` (401) /
  `not_found` (404) / `method_not_allowed` (405) / `payload_too_large` (413) /
  `internal_error` (500).
- **JSON-RPC codes**: standard `-32700` / `-32600` / `-32601` / `-32602` / `-32603`;
  custom `-32001 task_not_found` … `-32008 task_not_resumable`, plus `-32009
  unauthenticated` for an anonymous caller that used a method requiring an identity.
- **`error.message` is the code string itself**: no spaces, no natural language —
  localization is 100% the frontend copy layer's job.
- **Adapter codes**: `unknown_kind` / `cli_command_not_allowed` / `adapter_timeout` /
  `resource_unreachable`.
- **Exhaustive status mapping**: `WriteErr` is the single place a code becomes a status, and
  a test parses `json.go` to prove every declared `Code` has a pinned status — a forgotten
  mapping fails the build instead of answering 500 at runtime.

---

## 3. Resource Registry

`registry` records the five kinds of assets — plus the `custom` record type —
with an MCP-Registry-flavoured entry model, and provides discovery, export and aggregation.

### Entry Model (five kinds + custom)

- **Registry-level metadata**: `version` / `repository` / `tags` / `env` /
  `auth_schemes`, plus `endpoint` / `transport` (the MCP connector honours
  `transport`: `stdio` runs the declared command inside a lease, anything else speaks
  Streamable HTTP; other kinds keep it descriptive).
- **Capabilities & health**: `capabilities` (tool names for MCP, step tools for skill);
  `health` is `healthy` / `degraded` / `unhealthy` / `unknown`.
- **Id rule**: shaped `<kind>-<hex>`, auto-generated when omitted; registering a
  duplicate id returns 400.
- **Dedup key**: `(namespace, name, version)`, enforced by a unique index — the
  same name at a new version is a new record, the same name at the same one returns 400.

### Registry Governance

The catalogue is a governed registry rather than a flat list. The item-by-item comparison
against the AWS Agent Registry that drove this work is the *AWS Agent Registry comparison*
section of `README.md`, including what agenthub deliberately does not do (semantic hybrid
search, CloudTrail-equivalent auditing, cross-account RAM sharing, VPC PrivateLink).

- **Per-kind configuration**: each of the six kinds has its own block in the register
  drawer and its own backend validation (`ValidateKind`, `invalid_kind_config`) — a model
  declares a provider mode, an agent its Agent Card URL and capabilities, an MCP server a
  transport that decides whether a command or a URL is asked for, a skill its steps and
  manual, a CLI its command allowlist, and a custom record any JSON schema.
- **Approval lifecycle**: `draft → pending → approved / rejected`, then `deprecated`,
  driven through `POST /api/resources/{id}/status` (`registry:curate`).
  `registry.Discoverable` is the single choke point: the listing, the MCP export, the
  Agent Card and A2A addressing all read through it, so an unapproved record cannot be
  found or invoked. An empty status is treated as `approved`, which is what keeps a
  catalogue that predates the feature visible after an upgrade.
- **Namespaces**: the `registries` table holds namespaces, each with its own approval
  policy (`auto_approve`); `default` is seeded and cannot be deleted.
- **Upstream registry sync**: a source (MCP or Skill) pulls records from an external
  registry on demand or on an interval, merges them on `(name, version)` and records the
  outcome (`last_sync_at` / `status` / `count` / `error`) on the source. Imported records
  go through the same `Upsert` path as a hand-written registration, so an upstream
  catalogue can never bypass validation or curation. The real client is `net/http` with a
  timeout, a size cap and per-source auth; the fixture client is deterministic and
  offline, and `AGENTHUB_REGISTRY_SYNC_FIXTURE` (on by default) pins every source to it —
  enabling synchronisation never silently enables outbound traffic.
- **New error codes**: `invalid_kind_config`, `invalid_status_transition`,
  `invalid_namespace`, `invalid_registry_source` → 400; `registry_sync_in_flight` → 409; an unreachable
  upstream registry → 502 with the upstream code passed through.

### Control Plane & Export

- **CRUD and discovery**: `GET/POST /api/resources`, `GET/PUT/DELETE /api/resources/{id}`,
  `POST /api/resources/{id}/health`, with `?kind=`, `?q=`, `?namespace=` and `?status=`
  filtering and counts.
- **Paging**: `GET /api/resources` also takes `?limit=` (0…200, `0` or absent keeps the
  historical "everything") and `?offset=`, and reports `total` / `limit` / `offset` back.
  A nonsensical window (`limit=abc`, `limit=201`, `offset=-1`) is a `400 bad_request` rather
  than something silently ignored. The window is applied **after** visibility, because that
  is decided in Go (grants ∪ public) — slicing first would hand a non-owner a page whose
  length says nothing. `counts` and `health` are computed from the kind-agnostic visible
  set, so a filtered tab no longer reports zero for the others. `LIMIT` is deliberately not
  pushed into SQL: `q` spans jsonb columns and visibility is Go-side, so a pushdown would
  change the answer; the trade-off is recorded in `requirements.md` and keyset paging stays
  a separate future item.
- **Batch read**: `POST /api/resources/batch` takes `{"ids": […]}` (up to 100, deduplicated,
  answered in request order) and returns `{resources, missing}`. Absent ids and ids the
  caller cannot see both land in `missing`, the same way a `GET` of somebody else's record
  is a `404` rather than a `403` — a batch must not become an existence oracle. An empty
  list, more than 100 ids or a blank id is a `400`.
- **Skill manual**: `GET /api/resources/{id}/manual` serves the `SKILL.md` a skill record
  points at, verbatim, as `{resource_id, name, version, title, content, bytes, sha256}`.
  The record itself only names where to look — a directory inside this container or a URL
  the client cannot read — so this is the one place an agent runtime can pull the procedure
  instead of a path string. Visibility is the record's own: without a grant the answer is
  `404`, exactly like the detail route, so the body never outlives the record. A non-skill
  is `400 invalid_kind`, a manual past 256 KiB is `413 payload_too_large`, an endpoint
  nobody answers is `502 resource_unreachable` and a record with nothing readable behind it
  is `404`; no new codes had to be translated.
- **Measured health probe**: `POST /api/resources/{id}/probe` asks the resource's own
  connector how it is actually doing (an agent's Agent Card is fetched, an MCP server's
  `initialize` is pinged) and stores the answer; a probe that cannot be answered records
  `unhealthy` rather than keeping a stale value — distinct from `…/health`, which records an
  operator's judgement.
- **Identity & sessions**: `GET /api/auth/config` reports the enabled OAuth providers;
  `GET /api/auth/sessions` and `DELETE /api/auth/sessions/{id}` let a user list and revoke
  their own sessions, while `DELETE /api/users/{id}/sessions` (`sessions:manage`) revokes
  every session for another user. Sessions are DB-stored random tokens, so revocation takes
  effect immediately and a revoked session cannot be replayed.
- **Namespaces and curation**: `GET/POST /api/registries`,
  `PUT/DELETE /api/registries/{id}`, `GET /api/registries/approvals` (the curator's
  queue), `POST /api/resources/{id}/status`.
- **Upstream sources**: `GET/POST /api/registry-sources`,
  `PUT/DELETE /api/registry-sources/{id}`, `POST /api/registry-sources/{id}/sync`.
- **MCP export**: `GET /api/export/mcp` emits MCP server descriptions — approved records
  only.
- **Aggregated Agent Card**: `GET /api/export/agent-card`, one skill per resource —
  approved records only.
- **Collaboration (agentbuddy)**: `GET /api/workspace` aggregates visible agents + recent task
  activity; `GET/POST /api/threads`, `GET /api/threads/{id}`, `POST /api/threads/{id}/messages`
  (each `@mention` delegates to that agent over A2A via `Hub.Send`, keyed by task id) and
  `GET /api/threads/{id}/events` (SSE replay + live delegated-task replies). Reuses
  `resources:read` / `tasks:read` / `tasks:write`; no new roles or groups.
- **Connector approvals**: `GET /api/connectors/approvals` plus
  `POST /api/connectors/approvals/{id}/approve|reject` turn the parked `ask_first` tasks into a
  queue a person can actually decide (§16).
- **Shared files**: `GET/POST /api/files`, `GET /api/files/{id}`,
  `GET /api/files/{id}/content` (Range-capable attachment download) and `DELETE /api/files/{id}`
  (§16). Off by default; `files_disabled` when the deployment has no backend.

---

## 4. Adapter Layer

`adapter` converges the invocation surface of all six kinds behind a single
`Connector` interface. Every connector runs its **real path when the record says where
to reach it**, and falls back to the deterministic mock when it does not: no network,
no subprocess, fully runnable offline. Real outbound calls go through the SSRF-hardened
`netutil` client and credentials are read from environment variables by name only.

### Six Connectors

- **model**: provider registry with a fallback chain; `Generate` for one completion and
  `GenerateStream` for SSE frames published as incremental artifacts; artifact
  `model.completion`, which carries the name of the provider that answered.
- **agent**: Agent Card first, then `message/send`, or `message/stream` when the card
  advertises `capabilities.streaming`; `artifact-update` / `status-update` frames become
  incremental artifacts and the aggregated answer is persisted once.
- **mcp**: `tools/list` + `tools/call` translation; artifacts `mcp.tools` / `mcp.call`.
  `metadata.mcpTool` / `mcpArgs` select one allowlisted tool instead of the prompt-shaped
  default, and the `mcp.call` metadata names the tool that ran.
- **skill**: reads `SKILL.md` from a `file://` directory or the declared endpoint, parses
  the ordered steps, and emits one `skill.step` artifact per resolved step plus
  `skill.manual`; no manual keeps the offline five-step plan. One strict reader
  (`ReadSkillManual`) backs both that invocation and the manual route above, so the text a
  puller stores and the text an invocation parses cannot drift: the invocation stays
  lenient — a missing or unreachable manual still runs the offline plan — while an
  oversized one is refused on both paths.
- **custom**: reads `x-agenthub-dispatch` from the declared schema, validates the method
  (GET/POST) and relative path, then calls the endpoint; without a descriptor it echoes
  the schema instead of inventing a call.
- **cli**: allowlist → timeout → truncation → JSON receipt; artifact `cli.receipt`
  (including `truncated`).
- **speech**: a sixth adapter. With `AGENTHUB_SPEECH_ENDPOINT` it uses an OpenAI-compatible
  `/audio/transcriptions` and `/audio/speech`; the zero value stays the deterministic
  crc32/WAV mock used by `POST /api/threads/{id}/audio`.

### Safety & Reliability

- **Determinism**: same input, same output (derived from an input hash), no network, no
  subprocess, and every offline result stamped `provider: mock`.
- **Measured health**: health is no longer declared by a mock (`mockHealth` is gone). Each
  connector probes what it will actually call — the model's `/models` (falling back to a one
  token completion), an agent's Agent Card, MCP's `initialize`, a skill's or custom record's
  endpoint, a CLI's `PATH` lookup — and a run records what it proved. Anything with nothing to
  reach answers `unknown` instead of a value nobody measured.
- **CLI four-step baseline**: allowlist pre-validation → single-shot timeout (15s
  default) → output truncation → structured JSON receipt; none of the four may be
  skipped.
- **Artifact accumulation**: supports `append` / `lastChunk`, returned as the accumulated
  list when the task ends.

### Model Router

An entry with `provider_mode=openai_compatible` points `endpoint` at any
OpenAI-compatible gateway — LiteLLM, OpenRouter or a self-hosted router — and is served
by a real chat-completions provider.

- **Configuration**: `model_id`, `api_key_env`, an ordered fallback chain with weights, a
  timeout, and an optional mock fallback. The router is built per entry from its
  `KindConfig`, so two model resources can route to two gateways.
- **Credentials**: `api_key_env` holds the **name of an environment variable** only. The
  key itself is never stored in the database and never logged.
- **Failure is never faked**: when every provider fails the connector returns an error.
  Only an explicit `fallback_mock` answers from the deterministic mock, and the artifact
  says `provider: mock` so nobody mistakes it for a real completion.
- **Boundaries**: streaming is implemented for both model and agent connectors; the
  remaining `TODO(real)` markers describe other surfaces (MCP **stdio** subprocess, the
  sandbox `egress_allowlist` sidecar, vector retrieval), not the adapter invocation path.

---

## 5. Hub Orchestration Layer

`hub` turns one inbound message into a task that is traceable, suspendable and
resumable.

### State Machine & Suspend/Resume

- **Explicit transition validation**: `CanTransition` validates every move; illegal
  transitions return `invalid_state_transition` (-32005) and never degrade silently.
- **Parked state is persisted**: the `input-required` question and its timestamp land in
  `task_pending` and are cleared once the task resumes.

### flow Primitives

- **`then`**: runs one resource in sequence, feeding its output to the next step.
- **`branch`**: picks the **first matching arm** by `when`; with no match the whole arm is
  skipped (span recorded as `skipped`).
- **`parallel`**: runs members concurrently, each reading its own context copy; the branch
  count is capped by `AGENTHUB_MAX_PARALLEL` (default 8), and any member failing fails
  the whole `parallel`.
- **`when` syntax**: `""` / `always` / `true` (default arm), `contains:<text>`,
  `kind:<kind>`, `has:<key>`; if any node asks for input the flow **stops early** and
  parks.

### Span Timeline & Event Fan-out

- **Span timeline**: one span per step with duration, status
  (`ok`/`error`/`input-required`/`skipped`) and error code — the data source of the
  "task trace" screen.
- **Event fan-out**: one subscription channel per task; slow consumers get the **oldest
  frame dropped** rather than blocking the run, bounded by `AGENTHUB_EVENT_BUFFER`
  (default 512).
- **Error codes carried through**: an orchestration failure puts its code on the
  corresponding span so the console can render it directly.

---

## 6. Persistence (PostgreSQL + GORM)

Resources, tasks, artifacts, spans, parked questions, callback configs, the event stream
and callback records are all durable: they can be read back and replayed after a restart,
while the container itself stays stateless.

### Tables

- **`resources`**: every entry field plus the governance columns — `namespace`, `status`,
  `display_name`, `source_id` and the per-kind `kind_config` — with `tags` /
  `capabilities` / `auth_schemes` / `env` / `metadata` / `kind_config` stored as `jsonb`;
  unique on `(namespace, name, version)`.
- **`registries`**: namespaces, each with its own approval policy.
- **`registry_sources`**: upstream registry sources and the outcome of their last
  sync (`last_sync_at` / `status` / `count` / `error`).
- **`tasks` plus children**: the task body and state; `task_artifacts`, `task_spans`,
  `task_pending`, `task_push` cascade with the task. Every one of them carries
  `owner_id` (and so does `events`), which is what the row-level policies in §15
  read.
- **`events`**: one row per broker frame, primary key `(task_id, seq)`, powering
  `since=<seq>` replay.
- **`push_records`**: one row per callback (url / state / config snapshot), capped by
  `AGENTHUB_PUSH_RECORD_LIMIT` (default 100 per task).
- **`audit_log`**: append-only, one row per `/api` and `/a2a` call, hash-chained so
  a deleted or edited row breaks every later link (§15). No request or response
  body is stored, and the paths are redacted.
- **`api_keys` / `api_key_scopes`**: long-lived bearer credentials. Only the `sha256`
  of the token (`token_hash`) and a display `prefix` (`ahk_xxxxxxxx`) are stored — never
  the secret — alongside an optional `expires_at` and a soft `revoked_at` (a revoked
  key keeps its row for the audit trail but stops authenticating); `api_key_scopes` is
  the key → permission edge.
- **`threads` / `thread_messages`**: collaboration threads and their turns. Both carry `owner_id`
  and are under row-level security; a message written by the delegated agent inherits the
  thread's owner rather than inventing one.
- **`channel_messages`**: channel deliveries. `owner_id` is inherited from the parent channel, so
  the inbound webhook (which runs before any session exists) still writes a row that belongs to
  the channel's owner instead of to nobody.
- **`shared_files`**: file metadata only — `name` / `mime` / `size` / `sha256` / `backend` /
  `object_key` / `owner_id`. The bytes live on disk or in S3-compatible storage (§16).
- **`schema_migrations`**: migration files already applied, skipped at startup.
- **jsonb payloads**: carried by the in-house `model.JSONField` (`driver.Valuer` /
  `sql.Scanner`) — `gorm.io/datatypes` is **not** introduced.

### Migrations & Write Strategy

- **Embedded idempotent migrations**: `migrations/*.sql` is embedded with `//go:embed`,
  executed in filename order, one transaction per file; the SQL itself is idempotent, so
  it is repeatable, auditable and rollback-friendly. `008_registry_governance.sql` and
  `009_registry_sync.sql` add the governance columns, the unique dedup index, the
  namespaces and the upstream sources — every statement is `IF NOT EXISTS` /
  `ON CONFLICT DO NOTHING`, and rows written before the upgrade keep their status as
  `approved`. Later migrations extend the same contract: `010_api_keys.sql` (API-key
  tables), `011_login_protection.sql` (account lockout columns), `012_threads.sql`
  (collaboration threads), `013_persona.sql` / `014_channels.sql` / `015_thread_origin.sql`
  (Persona / Channels / voice origin), and `016_wechat_login.sql` (nullable `users.email`
  so a WeChat account keyed only by its OAuth binding can be stored), and
  `017_computers.sql` / `018_schedules.sql` / `019_knowledge.sql` (agent sandboxes /
  proactive schedules / mock RAG chunks), `020_router.sql` / `021_sandboxes.sql` (the scheduler and
  the sandbox control plane), `022`–`024` (task and knowledge ownership, explicit resource
  visibility), `025_audit_log.sql`, `026`–`028` (row-level policies), and
  `029_channel_messages_owner.sql` / `030_threads_rls.sql` / `031_shared_files.sql` — each of the
  last three backfills the rows it inherits **inside the same transaction** that turns `FORCE` on,
  so there is no window where a policy exists and the historical rows do not satisfy it.
- **Conditional updates prevent lost updates**: task transitions use
  `UPDATE ... WHERE id=? AND state=?` plus a `RowsAffected` check, and zero rows is split
  into "no such task" vs "concurrent conflict".
- **Persistence never blocks a run**: state / artifact / span writes are synchronous,
  while `events` and `push_records` are **best effort** (bounded queue + async writer;
  a full queue or a failed write only warns and **never becomes back pressure**).
- **A client disconnect cannot discard task state**: every persistence call uses
  `context.Background()`.
- **JSON snapshot removed**: `DATABASE_URL` is mandatory and `config.Validate` refuses to
  start without it — there is no database-less fallback path.

### Event Replay & Callback Records

- **Reconnect replay**: `GET /api/tasks/{id}/events?since=<seq>` replays every persisted
  frame after `seq` and then follows the live stream; without `since` it replays spans /
  artifacts / status before subscribing.
- **Sequence continuation**: the counter resumes after the highest persisted seq, so a
  replayed frame and a live one can never share a seq.
- **Callback records**: `MockNotifier` writes one `push_records` row per callback; a
  failure only warns and falls back to memory and **must not affect the task's terminal
  state**. Real HTTP delivery remains M2.

---

## 7. Console

The Vue 3 + Vite (bun) bundle is hosted at `/` by the Go process — both an operations
screen and a visual inspector for the A2A contract.

### Ten Screens

- **Registry**: six-kind (including `custom`) filtering + search, namespace and status
  filters, health indicators and a stats bar, and a per-resource "trial run". The register
  drawer now switches per kind — a model shows its router, an MCP server its transport, a
  skill its steps and manual — and every card carries a curation badge that offers exactly
  the transitions the status allows. Filtering is now **server-side** (keystrokes are
  debounced) and the list is **paged**: previous / next, 25 / 50 / 100 per page, and a
  "1–25 of 137" summary taken from the server's `total` rather than inferred. A mutation
  refreshes the page it was made on, while topology, playground, the grant table and the
  boot prefetch ask for the whole catalogue explicitly — so paging one screen never
  starves another.
- **Registries**: namespaces with their approval policy, plus the curator's
  pending-review queue with approve / reject in place.
- **Sources**: upstream registry sources, a manual "sync now", and the imported /
  updated / skipped counts of the last run.
- **Task trace**: task list with status filtering, span timeline replay, and copyable
  artifact text.
- **Topology**: five asset lanes with invocation edges, line style distinguishing active
  from failed.
- **Playground** (`/playground`, needs `tasks:write`): two modes on one screen. A single
  call runs synchronously or over SSE and may carry a `then` / `branch` / `parallel` flow
  (validated for JSON shape and branch-condition prefixes before it is submitted); a
  multi-participant chat takes turns, optionally carrying the last turns as context, and
  stops either at a fixed round count or when the operator says so. The hub keeps no
  memory across tasks, so the transcript lives on this screen and only travels to the
  participants when the operator asks for it; a task parked in `input-required` can be
  continued right here (`tasks/resume`).
- **Login & registration**: the first account becomes the owner; every `/api/*` route
  is closed without a session.
- **Administration**: users, groups, roles, permissions and resource grants, plus
  database checkpoints (dump / download / restore / schedule) as a fourth tab, and
  now an **API keys** tab for minting, scoping, rotating and revoking long-lived
  bearer credentials for non-interactive access.
- **Audit** (new, `audit:read`): range presets and filters, four water-level counters,
  the row table (time to the millisecond, request id, actor, action, resource, status and
  a latency bar) and a forensics drawer showing `prev_hash` and `hash` side by side, plus
  a verifier that reports the first row whose hash does not link. Empty state and the
  denied state are both real screens, not a blank table.
- **Documentation** (`/docs`): the console explains itself, offline and shipped with the
  build. Five sections — concepts, A2A methods, HTTP API, authentication, errors — with a
  sticky index that follows the reader. The endpoint table covers the full route table
  (151 routes, batch reads, ability distribution, the skill manual and the MCP tool
  listing included) with method, path, required permission and request/response samples
  taken from the handlers themselves — now including the
  agent-capability, channel, connector, speech and API-key endpoints. It sits after
  Administration in the sidebar and is
  deliberately **not**
  permission-gated: anyone who can sign in may read it, while Administration itself still
  appears and disappears with its permissions.
  Content and copy are split in two: `lib/docs-content.js` holds the machine-shaped half
  (methods, paths, permission codes, field names, JSON samples, HTTP reason phrases) and
  renders it verbatim in every locale, while `lib/copy/docs-copy.js` holds only prose in
  13 languages. The boundary is enforced by `web/tests/copy-fallback.spec.js`, which
  asserts that every non-English translation differs from English — a string that is
  identical everywhere cannot live in the copy table.

### i18n & Monochrome System

- **13 languages**: en / zh / zh-TW / es / fr / de / it / ru / ja / ko / pt / ar / hi,
  fully native translations with English fallback and RTL for `ar`; switching syncs
  `<html lang>` and `dir` at runtime.
- **No hardcoded natural language**: components always call `t()`; backend enums are
  mapped by `copy/enums-copy.js`.
- **Pure black / white / grey**: every hex satisfies **R=G=B** and any hue is banned;
  state is encoded by fill / stroke / motion, and the kinds are distinguished with
  triple redundancy (grey level + dedicated icon + text label).
- **Automated guards**: `web/tests/style.spec.js` checks colours; `prefers-contrast` and
  `prefers-reduced-motion` both have degraded modes.

---

## 8. Deployment & Operations

### Delivery

- **Single Go binary**: `bin/agenthub-server` plus the build-time `backend/static`.
- **Three-stage image**: `oven/bun` builds the console → `golang:1.27-alpine` compiles →
  `alpine:3.21` runs; it starts as a **non-root user** (uid 10001) with `/healthz` as the
  healthcheck. The runtime installs `postgresql16-client` (build arg
  `POSTGRES_CLIENT_VERSION=16`, pinned to the PostgreSQL 16 server) for custom-format
  `pg_dump` / `pg_restore` backups.
- **docker compose**: one `docker compose up -d` brings up `postgres:16-alpine` (host port
  5434) plus `agenthub`; the server starts only after the database reports healthy and
  then runs migrations and seeding itself. `--profile dev` adds a bun dev server (5173).
- **Health check**: `/healthz` reports version, protocol version, resource and task
  counts, mode, auth mode and **`database` (up / down / unknown)**; it returns 503 when
  the database is unreachable.

### Configuration & Security

- **Required**: `DATABASE_URL` (startup is refused without it).
- **Port & environment**: `AGENTHUB_HTTP_PORT` (3500), `AGENTHUB_ENV`
  (dev / staging / prod).
- **dsh sandbox reclaim scheduler**: `AGENTHUB_DSH_RECLAIM_TARGETS` (comma-separated
  agent-cloud base URLs; empty disables) and
  `AGENTHUB_DSH_RECLAIM_INTERVAL_SEC` (default `60`, `0` disables) enable periodic
  single-flight `POST /v1/admin/dsh-sandboxes/reclaim` calls on every configured
  instance; `AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC` (default `30`) bounds each target and
  `AGENTHUB_DSH_RECLAIM_TOKEN_FILE` names the file holding the agent admin bearer
  token, read once at startup. Targets must be absolute `http(s)` base URLs without
  embedded credentials, query or fragment; the token file must be non-empty and
  single-line. Non-loopback targets must use `https://` (see §31).
- **Auth**: real accounts, sessions and RBAC — the first account becomes the owner and
  every `/api/*` route is closed without a session; `AGENTHUB_COOKIE_SECURE` pins the
  session cookie to HTTPS. **Production red line**: `AGENTHUB_ENV=prod` without
  `AGENTHUB_BOOTSTRAP_ADMIN_EMAIL` refuses to start (the shared admin token was
  removed). OAuth supports Google, GitHub, generic OIDC and **WeChat** web login
  (`snsapi_login`); a WeChat account is keyed only by its `(provider, subject)` binding,
  so `users.email` is nullable (migration `016_wechat_login.sql`).
- **Limits**: `AGENTHUB_MAX_PARALLEL` (8), `AGENTHUB_CLI_TIMEOUT` (15s),
  `AGENTHUB_CLI_ALLOWLIST` (git / ls / cat / echo / date / aria-memo),
  `AGENTHUB_MAX_OUTPUT_BYTES` (65536), `AGENTHUB_EVENT_BUFFER` (512),
  `AGENTHUB_PUSH_RECORD_LIMIT` (100).
- **Shared files**: `AGENTHUB_FILES_STORE` (`off` default / `local` / `s3`),
  `AGENTHUB_FILES_DIR`, `AGENTHUB_FILES_MAX_BYTES` (32 MiB), and for the S3 backend
  `AGENTHUB_FILES_S3_ENDPOINT` / `_BUCKET` / `_REGION` / `_PATH_STYLE` / `_ACCESS_KEY_ENV` /
  `_SECRET_KEY_ENV`. Choosing `s3` without an endpoint or a bucket fails `config.Validate()` at
  startup; the credentials themselves are only ever read from the named environment variables.
- **Security middleware** (see §13): per-IP rate limiting (auth 10/min/IP, the rest 200/
  min/IP), CSRF origin checks on state-changing requests, and security response headers
  (including HSTS only on TLS). Account brute-force lockout is **5 failures → 15-minute
  lock** (`migrations/011_login_protection.sql`).
- **Catalogue**: `AGENTHUB_MODEL_ROUTER_MODE` (`mock` | `openai_compatible`,
  default `mock` — the per-entry configuration always wins over this global default),
  `AGENTHUB_REGISTRY_SYNC_ENABLED` (default **false**),
  `AGENTHUB_REGISTRY_SYNC_INTERVAL` (default `1h`, must be positive once sync is on) and
  `AGENTHUB_REGISTRY_SYNC_FIXTURE` (default **true**, which pins every source to the
  offline client — a deployment must opt out explicitly before agenthub will open a
  connection to an upstream registry).
- **API key authentication**: long-lived bearer credentials (`ahk_…`) for
  non-interactive access — scripts, CI, other languages. A key authenticates as its
  owner but only with the permission subset chosen at creation; scopes are intersected
  with the owner's permissions, so a key can never exceed what its owner can do and can
  never silently mint further keys (`apikeys:manage` is its own permission, not implied
  by any other). The raw token is returned exactly once on `POST /api/api-keys`; only its
  `sha256` (`token_hash`) and a display `prefix` (`ahk_xxxxxxxx`) are stored — never the
  secret. Keys carry an optional `expires_at` and a soft `revoked_at`, so a revoked key
  keeps its row for the audit trail but stops authenticating immediately. Send a key as
  `Authorization: Bearer ahk_…` or the `X-AgentHub-Key` header on any `/api/*` route and
  on the A2A endpoint; an unusable key simply falls back to anonymous, so public endpoints
  stay open.
- **Governance permissions**: `registries:manage` (namespaces),
  `registry:curate` (approve / reject / deprecate), `sources:manage` (upstream sources and
  their synchronisation), `apikeys:manage` (list / create / rotate / revoke API keys for
  any user — a key can act but never issue more keys), and `audit:read` (read the trail;
  its own permission, so reviewing what happened never implies administering users). The
  owner holds all of them.
- **Isolation & audit** (see §15): `AGENTHUB_RLS` (`enforce` default, `off` for local work
  and refused under `AGENTHUB_ENV=prod` without `AGENTHUB_RLS_ACK=1`),
  `AGENTHUB_MIGRATE_DATABASE_URL` (DDL connection; falls back to `DATABASE_URL` with a
  warning), `AGENTHUB_AUDIT_ENABLED` (true), `AGENTHUB_AUDIT_RETENTION` (4320h),
  `AGENTHUB_AUDIT_QUEUE` (8192) and `AGENTHUB_AUDIT_BATCH` (64).
- **Encryption & database hardening**: `AGENTHUB_ENCRYPTION_KEY` (≥ 32 bytes in
  production, enforced by `config.Validate`; missing → session-key fallback with a warning)
  isolates static encryption at rest and encrypts backup archives. `AGENTHUB_PUSH_SECRET`
  (≥ 16 bytes when set) enables HMAC-signed A2A push callbacks. The connection pool is
  tunable via `AGENTHUB_DB_MAX_OPEN_CONNS` (25) / `AGENTHUB_DB_MAX_IDLE_CONNS` (10) /
  `AGENTHUB_DB_CONN_MAX_LIFETIME` (30m); run with a least-privilege role from
  `scripts/provision-db-roles.sql`.
- **Logging**: `slog` JSON; no message bodies, keys or vectors; DSNs are redacted by
  `store.RedactDSN` before they are logged.

---

## 9. Tests & Acceptance

- **`go vet ./...` clean**: `go test -race ./...` green across a2a, config, registry,
  adapter, hub, model, store, handlers and httputil.
- **Pure-logic cases need no external service**: without injected repositories, registry /
  TaskStore / Broker / MockNotifier fall back to in-memory semantics, so the suite is
  green with no database.
- **Database-gated integration cases**: `tests/integration_test.go` covers idempotent
  migrations, resource CRUD with jsonb round trips, the full task lifecycle with cascade
  deletes, event replay, push record persistence and the retention cap, and reading a
  complete A2A run back from the database; **they skip when `DATABASE_URL` is unset and
  never fabricate results**.
- **Governance cases**: the store-backed branches of `registry` are driven by
  in-package fakes (`store_mode_test.go`), so the dedup key, the approval state machine
  and the persistence error mapping are covered with no database at all;
  `internal/store/registry_governance_test.go` and
  `tests/registry_governance_integration_test.go` cover what genuinely needs PostgreSQL —
  the governance columns and the per-kind block surviving a jsonb round trip, the unique
  index rejecting a repeat, namespace CRUD and the sync bookkeeping. Both gate on
  `DATABASE_URL`.
- **Coverage**: `make test-cover` runs `-coverprofile` and prints
  `go tool cover -func`; it refuses to measure without `DATABASE_URL`, because with
  the variable unset every DB-backed case skips and the number would describe the
  offline subset while looking like the whole suite. `backup` 98.2% is the
  long-standing exception, and two readings depend on the host, not on the
  product: `internal/netutil` is **100%** when its reserved-address SSRF probe
  runs and 97.6% behind a transparent outbound proxy; `cmd/agenthub-server` (the
  assembly only a whole process walks) reads 96.1% on a host with a container
  runtime and 95.8% without one, because the `builtinSandboxProviders`
  docker/podman probe cannot run there.

  The five statements the v11 evaluation found uncovered (§7-N6 — the two
  refusals behind the tool listing, the invoker's `MCPCall` copy, and both
  credential checks in `validateMCP`) now have cases. Offline
  (`make test-cover-offline`, which labels itself a subset) `internal/adapter`,
  `internal/hub`, `internal/registry` and `internal/handlers` read **100%**:
  the `/healthz` database probe has a stub SQL connector for both the reachable
  and unreachable answers without PostgreSQL, and a broken entropy source pins
  `prepareModelCredential`'s internal-error arm. The DB-gated integration case
  still proves the same probe against a real database. The
  skill-manual route now shares the same `resourceConnector` seam, so its three
  defensive branches are covered too and the figure tracks the tree again
  (v13-N1). The
  "every other package is 100%" sentence this section used to carry described a
  tree that no longer existed and is retired.
- **Branches only a fault can reach**: eleven new `*_edges_test.go` files
  (75 cases) cover the arms a healthy host never walks — a filesystem step that
  fails mid-`Put`, a store outage behind a grant lookup, the limiter sweeping an
  expired window, a `.env` key the OS refuses, a session whose pipes are already
  taken, a remote node that never claims its job. A second pass then took
  `adapter` and `hub` to 100% (`adapter_coverage_test.go`, 32 cases,
  plus `hub/coverage2_test.go`, 42, whose repository failures run through the
  in-package fake store). Three rules kept that from becoming cosmetic:
  - **Impossible by construction is deleted, not tested around**:
    `aes.NewCipher` over a fixed 32 byte key and `cipher.NewGCM` over an AES
    block cannot fail; `authz.Load` already returns on a nil store; the
    `default` arms after `NormalizeNetwork` / `NormalizeArgsPolicy` are dead
    because both functions are total; so are `json.Marshal` over the fixed
    adapter payloads, the multipart writes into a `bytes.Buffer`, the
    `NewRequest` that `ValidateURL` has already screened, and the mock fallback
    after a provider chain has run out.
  - **Impossible on this host but real elsewhere becomes a pure function**
    that a case can call directly: `normalizeExitCode` ("killed by a signal is
    1, not -1", which a Windows host never produces), `dockerRefusalReason`
    (the empty-stderr fallback a `-cover` build decorates),
    `namesNoDirectory` (the `C:` volume root the Unix absolute-path check
    pre-empts).
  - **Real but needs an injected fault gets exactly one seam**, each commented
    "production never reassigns it": `files.fsOps` for the eleven `ErrStore`
    branches of `Put`/`Open`/`Delete`/`Probe`, `sandbox.commandContext` and
    `sessionFrameTimeout` for pipe wiring and the two minute backstop,
    `sandbox.remoteJobGrace`, `config.getwd`, `channels.deliverClient` (the
    shipped client refuses loopback on purpose, so a test could otherwise only
    ever see a delivery fail), `io.ReadFull(rand.Reader, …)` in place of
    `rand.Read` so a broken entropy source is reachable — the same trick
    `secure`'s existing cases already use — and, in the second pass,
    `adapter.randRead` (a message id is correlation, not a secret),
    `adapter.hostOS` (the `file://` drive-letter rule only a Windows host
    reaches) and `hub.nonceRand` (the signature nonce is freshness, not a
    secret).
  No `t.Skip`, no coverage exclusion, no sleep-as-assertion: the timing cases
  shrink a package-level interval instead of waiting out the shipped one.
- **Isolation & audit cases**: `internal/identity` covers the four shapes of "no
  identity"; `internal/audit` covers chain continuation across a restart, a failed
  insert that is counted rather than fatal, a full queue that drops instead of
  blocking, `Verify` locating the break, and the retention branches;
  `internal/handlers` drives every audit filter, the 400s for a bad cursor, limit or
  window, the 503 when no store is wired, and asserts that reading the trail does not
  escalate to the system identity. `model_test.go` pins all 46 table names against the
  migrations (the audit chain anchor included), and `auth-store.spec.js` reads
  `authz.AllPermissions` out of the Go source so the console vocabulary cannot drift.
- **End-to-end cases**: `tests/e2e_test.go` drives real HTTP through httptest in twelve
  cases — discovery and the health check, one send per kind, the task lifecycle with
  cancel, suspend/resume through `input-required`, streaming including its error frame,
  flow branch and parallel, the v0.1 alias, push notification, the control-plane round
  trip with its bad-input arms, and the honest report when backups are disabled.
- **Frontend**: `bunx vitest run`, 559 tests passing across 31 files (languages /
  copy-fallback / enums-copy / api / api-endpoints / audit / auth-store / format /
  errors / error-codes-contract / backup-api / docs-content / playground / store / user-form / use-copy /
  use-dismiss / style guard, plus the sandbox, router, files, paging, distribution and
  setup surfaces). `bun run test:coverage` (v8) over `src/lib/**` is the source of
  truth for the current per-file statement, branch and function figures; the notes do
  not freeze a percentage that a new helper can invalidate before the next edit.
- **The suite runs as the production role too**: a second CI job provisions
  `agenthub_migrator` / `agenthub_app` from `scripts/provision-db-roles.sql`, migrates as the
  migrator and then runs the whole `go test ./...` as `agenthub_app` — DML only, no
  `BYPASSRLS`, no DDL. Cases that need to create tables go through `internal/testdb`:
  `TempSchema` builds an `it_<random>` schema and points `search_path` at it, and `RequireDDL`
  turns "this role cannot create tables" into a skip that names the reason
  (`production role: no DDL, use a migrator DSN`) instead of a failure. Without that, the
  first production-shaped run would have reported a permission error as a defect.
- **The assembled product runs in CI too**: a sixth job builds the console and the binary
  (`make build`), then runs the route-coverage guard, the API suite and the nine Playwright
  journeys against a real Postgres and the real process — the parts are unit-tested, this is
  the product. The API suite's pass/skip split is not a contract, so it is not quoted as one
  host's totals: every case runs, and a case skips only when this instance cannot answer it —
  `AGENTHUB_FILES_STORE` unset (the `files_disabled` file cases), no container runtime (the
  sandbox event-stream and sandbox-execution cases), a module switched off
  (`AGENTHUB_ROUTER_ENABLED=false`, sandboxes, computers, speech), an unset `AGENTHUB_E2E_*`
  group (the real-agent cards), a credential it would need (OAuth, webhook, S3, push), or a
  prerequisite case that itself skipped, whose state reads cascade. The project's own CI runs
  yet another configuration — a container runtime with `AGENTHUB_FILES_STORE=local` and
  `AGENTHUB_E2E_SANDBOX_EXEC=1` — so a host's totals are a reading, not the suite's shape. The
  UI suite runs 17 cases over nine files and covers all ten screens. The thread
  section used to skip itself out of existence because it read the create response's `ID`
  as `id`; with that fixed, eight cases execute that never had. The guard goes first
  because it needs no server: a route added to `docs/` without a case fails the job, not a
  review. Chromium and the sandbox default image are installed up front (a first lease
  spent on a pull fails on a timeout, which reads like a defect), and on failure the
  reports, the Playwright HTML report and the server log are archived together.
- **The deployment itself is tested too**: `make e2e-compose` starts the standalone stack
  the README documents — a scratch copy of `.env.example` (the deployment's own `.env` is
  never read or written), `docker compose`, and the same two suites against the container —
  in its own project, container names, volumes, image tag and host ports, so it can run
  beside a developer's stack. It waits for `/healthz` to report `database=up` at this
  checkout's commit before either suite starts, then tears everything down (volumes
  included) unless the operator asked to keep it. A broken Dockerfile, compose file or
  env-file contract therefore fails as its own signal instead of hiding behind a host-built
  binary. Because the catalogue starts empty (`AGENTHUB_SEED_DEMO=false`) and the container
  reaches the server from the docker gateway rather than loopback, the journeys register an
  offline mock model when nothing runnable exists and keep the forwarded hop on the identity
  calls, so the described deployment is exercised as shipped.
- **Catalogue paging and batch reads**: `internal/handlers/api_paging_test.go` pins the window
  (echoed `limit` / `offset`, accurate `total`, an offset past the end as an empty page, 400s
  for `abc`, `-1`, `201` and a negative offset), the kind-agnostic counts, the batch read
  (request order, deduplication, `missing` for both absent and not-visible ids at the cap of
  100, 400 for empty / blank / 101 ids) and that a refused record never leaks through either
  path. `e2e/api/cases/02-resources.js` re-pins the same contract over real HTTP.
- **Skill manual**: `internal/handlers/api_skill_manual_test.go` pins the served body (title,
  byte count, SHA-256 and no server-side endpoint in the response), the 404 for a record
  with nothing behind it or an unknown id, `invalid_kind`, the 413 and the 502, and the pair
  that shows a restricted record opening for its grantee while a stranger still reads a 404.
  `internal/adapter/skill_test.go` covers the strict reader over `file://` and http, a
  pre-cancelled context and the size cap on both transports. `e2e/api/cases/02-resources.js`
  declares the route — the 404, 400 and 502 answers plus a verbatim case that recomputes
  `bytes` and `sha256` from the served text, and SKIPs with a reason when no SKILL.md is
  deployed — which is what takes the coverage guard to 151/151.
- **MCP tool surface**: `internal/adapter/mcp_readwrite_test.go` pins the transport headers
  (Bearer only from a complete `auth_scheme` + `credential_env` pair, JSON `Accept`), an
  explicit tool with its arguments, the refusal of a tool outside `tool_allowlist` *before*
  `tools/call` is sent (HTTP and stdio alike), the legacy argument shape when no tool is
  named, and every listing refusal; `internal/handlers/mcp_tools_test.go` drives
  `GET /api/resources/{id}/mcp/tools` (advertised tools, 404, `invalid_kind`,
  `invalid_transport`, `resource_unreachable`) and asserts the caller's metadata reaches the
  connector. `e2e/api/cases/18-mcp.js` re-pins the wire against a Streamable HTTP stub: the
  listing carries the record's Bearer and no `tools/call`, `mcpTool` + `mcpArgs` land on the
  server and in the artefact, an unlisted tool is refused with `sandbox_policy_denied`
  without the server being called, a record whose credential is unset answers 500
  `resource_unreachable`, a 100 KiB SSE `data:` line within the 2 MiB budget still lists its
  tools, and a reply over that budget answers 500 `resource_unreachable` rather than a
  truncated JSON body.
- **A2A & control-plane smoke**: send (once per kind), stream (no `[DONE]`, terminal frame
  last), `input-required` → `tasks/resume`, `tasks/get` history trimming, v0.1 aliases,
  flow branch and parallel, error-code paths, and the register → invoke → delete round
  trip.
- **API key coverage**: `internal/handlers/api_apikeys_test.go` exercises listing (own vs
  all), creation scope-clamping, manage guards (403 / 404 / 400), update + revoke and
  bearer-key authentication against an in-memory key store; `tests/apikey_integration_test.go`
  gates the PostgreSQL path (migration, token-hash lookup, scopes round trip, revoke +
  audit row) on `DATABASE_URL`.
- **Guards beyond the happy path**: the tests now pin the failure modes that used to be
  silent. `internal/httputil/httputil_test.go` asserts the status of **every** declared
  error code and parses `json.go` with `go/parser`, so a code added without a pinned status
  fails the suite instead of degrading to 500; `internal/handlers/wrap_test.go` pins the
  panic → JSON error path plus the HSTS / security headers; `internal/auth/apikey_test.go`
  covers token minting, the active window, scope clamping, principal precedence over the
  session and the secure-cookie warning; `internal/handlers/api_admin_lists_test.go` covers
  the admin list endpoints and the grant resource filter;
  `internal/router/bus_test.go` + `internal/router/service_test.go` drive the scheduler
  facade (inject / run / cancel / hand back / bind / policies / stream + replay) and the
  event bus (subject filtering, slow subscribers, close, nil safety);
  `internal/netutil/ssrf_test.go` pins the SSRF guards (loopback, trusted private hosts,
  redirect refusal); `internal/handlers/speech_test.go` separates an empty clip (400) from
  an oversized one (413).
- **Scripted API test**: `scripts/test-api.sh` is now a shim onto the `e2e/` suite, so the
  old references keep working while the cases live in one place. Its governance section
  creates a namespace, watches a record go `draft → pending → approved` (and proves that
  `draft → approved` is refused and a draft stays out of the discoverable list), checks
  the dedup key, and syncs a fixture source twice (imported on the first run, refreshed on
  the second). Against a running instance every case the host can answer passes; the skips are
  the capability and switch groups listed under the API suite above, so the split moves with
  the host instead of being a fixed total.
- **Example loader**: `example/load.sh` registers all 43 example payloads
  against a running instance — 43 created on the first run, 43 updated on the next two,
  every record `approved` and `healthy`, read back through
  `GET /api/resources?namespace=…`.

---

## 10. Example Catalogue

`example/` ships a catalogue that can be loaded into a running instance straight from the
repository: 43 complete `registry.Entry` payloads plus a re-runnable loader, so a fresh
deployment is not limited to the five `demo-*` seeds. The directory holds 50 files: the 43
payloads, `load.sh`, four deploy scripts (`deploy-agent.sh`, `deploy-cli.sh`,
`deploy-mcp.sh`, `deploy-skill.sh`) and two READMEs. Per platform `load.sh` registers 20
`*-<platform>.json` records plus one `*-streamable-http-<platform>.opt.json`, 21 in all.

```bash
cp .env.example .env     # then set AGENTHUB_EXAMPLE_ENABLED=true and
                         # AGENTHUB_EXAMPLE_MODEL_ID / EMAIL / PASSWORD
./example/load.sh        # picks the platform from uname -s
./example/load.sh --all  # both platforms
```

Loading is opt-in: the loader refuses to run until `AGENTHUB_EXAMPLE_ENABLED=true`, and every
example setting carries the `AGENTHUB_EXAMPLE_` prefix so it cannot collide with the server's own
configuration.

| Kind | What it registers |
| --- | --- |
| model | an OpenAI-compatible gateway; `kind_config.model.api_key_env` names an environment variable, so the credential reaches neither the JSON nor the database |
| agent | Google ADK, LangGraph, CrewAI, Pi and DeepSeek Harness |
| mcp | the official filesystem server plus GitHub, Google Drive, Google Docs, Gmail, Slack, Stripe, WeChat, DingTalk and Feishu |
| skill | `anthropics/skills` and [skills.sh](https://www.skills.sh) |
| cli | `gh`, `hf` (HuggingFace) and `modelscope` |

- **Two namespaces**: `example-ubuntu` and `example-windows`, because the dedup key is
  `(namespace, name, version)`; the model record is shared in `example`.
- **Idempotent loader**: POST first (201) and fall back to PUT when the answer is
  `resource_already_exists` — `PUT /api/resources/{id}` is not an upsert and answers 404
  for an unknown id.
- **Credential discipline**: the gateway key stays in the server process environment
  (`AGENTHUB_EXAMPLE_API_KEY`); a CLI command only runs once it is listed in
  `AGENTHUB_CLI_ALLOWLIST`, which matches whole strings case-insensitively.
- **Intent, not execution**: the sample payloads describe a configuration. Whether a
  record then performs a live call depends on what the host can reach: a model endpoint,
  an Agent Card, a `file://` skill directory, a schema with `x-agenthub-dispatch`, or a
  sandbox for MCP/CLI. Without one, the connector answers from its deterministic mock.

`example/README.md` carries the payload contract (the 21 accepted keys, the `kind` /
`transport` / `health` / `status` enums, and the per-kind `kind_config` with its
validation) plus the upstream install and start commands for each platform.

---

## 11. Persona, Agent Capabilities, Channels, Connectors & Speech (M2)

On top of M1's registry and A2A orchestration, agenthub now ships the collaboration
surface that agentbuddy consumes: a resource **Persona**, external **Channels**, a
policy-gated **Connectors** gateway, and **Speech** (offline STT/TTS). All new endpoints
reuse the existing `resources:read` / `tasks:read` / `tasks:write` permissions — no new
roles or groups.

- **Persona (F10)**: `Entry.Persona` (`DisplayName` / `Title` / `Tagline` / `AvatarURL`)
  is normalised by `normalizePersona` — every text field is trimmed and capped at 256
  chars, `AvatarURL` is restricted to http(s) and dropped otherwise, and the whole struct
  coalesces to nil when empty — and stored in `resources.persona` as JSONB (migration
  `013_persona.sql`).
- **Channels**: Slack / Teams / Telegram / SMS surfaces bound to a thread. Inbound runs
  through a signed, public webhook (`POST /api/channels/{id}/webhook`, secret held only as
  an env-var name) that forwards into the thread; outbound runs through an SSRF-safe
  `Deliver` (`POST /api/channels/{id}/deliver`, `netutil.ValidateURL` + `SafeClient`, echoes
  the provider's raw response ≤512B, never retries) to `config.target_url`. Stored in
  `channels` + `channel_messages` (migration `014_channels.sql`).
- **Connectors**: a policy gateway over `kind=mcp` resources — `GET /api/connectors` lists,
  `PUT /api/connectors/{id}/policy` sets `off` / `ask_first` / `allowed`; `ask_first` parks
  an `input-required` task via `Hub.ParkConnector` for human approval. `GET/POST
  /api/connectors/{id}/actions` invoke an action.
- **Speech**: `POST /api/threads/{id}/audio` uploads a clip; the server transcribes it (STT
  mock), delegates it into the thread as an `origin=voice` message, and attaches the agent's
  reply as a TTS audio artifact. Gated by `AGENTHUB_SPEECH_MODE` / `AGENTHUB_AUDIO_MAX_BYTES`;
  migration `015_thread_origin.sql` adds the `origin` column to `thread_messages`.
  A clip over the cap answers **413 `audio_too_large`** rather than `400 audio_unsupported`,
  so the console can tell "record something shorter" from "that format will never work";
  the cap is enforced both while the multipart reader fills its buffer and while the file
  part is read, which is where `http.MaxBytesReader` actually trips.
- **Agent capability endpoints (F10–F16 scaffold)**: beyond Persona, agenthub now ships the
  first slice of the agent-capability surface — agent sandboxes, proactive schedules and
  mock RAG. All are deterministic scaffolds: the deep behaviours (real browser / shell /
  screen control, a real scheduler engine, vector retrieval) are marked `TODO(real)` and
  deferred to a later milestone. No new roles or permission codes were introduced; the
  endpoints reuse `resources:*` and `tasks:*`.
  - **Computers (F11)**: per-agent sandboxes of kind `browser` / `shell` / `screen` an agent
    may drive. `GET/POST /api/computers` and `GET /api/computers/{id}` create and list
    sandboxes and read one back. The first release records the session the console may
    attach to (`session_ref` / `status` / `last_action`); a real sandboxed driver is
    `TODO(real)`. Backed by `computers` (migration `017_computers.sql`).
  - **Schedules (F13)**: proactive goals the hub works on, on a cron or an external trigger.
    `GET/POST /api/schedules`, `GET/PUT/DELETE /api/schedules/{id}` manage goals; the first
    release stores the intent (`goal` / `trigger` / `cron_expr` / `enabled` / `next_run`)
    and the mock scheduler reuses `Hub` to create a task when invoked — registering the
    expression with a real scheduler is `TODO(real)`. Backed by `schedules` (migration
    `018_schedules.sql`).
  - **Knowledge (F14)**: mock RAG over stored chunks. `GET /api/knowledge?agentId=…` lists the
    `chunk_text` / `source_ref` stored for an agent and is now paged: `limit` (0 = the whole
    list, a page holds at most 200) and `offset` window the newest-first corpus, and the
    answer is `{ chunks, total, limit, offset }` with `total` counting the whole filtered set
    — an offset past the end is an empty page, an impossible window is 400 `bad_request`, and
    the bare `Knowledge[]` array this endpoint used to return is now the `chunks` key. Real
    embedding and similarity ranking are `TODO(real)`. Backed by `knowledge` (migration
    `019_knowledge.sql`).
  - **Permissions & errors**: Computers hang off `resources:read` / `resources:write`;
    Schedules off `tasks:read` / `tasks:write`; Knowledge off `resources:read`. An unknown
    id returns `computer_not_found` / `schedule_not_found` (404), a goal-less schedule
    returns `schedule_invalid` (400), and when a store is not wired in the endpoint answers
    `feature_unavailable` (503) rather than 404 — so a deployment that does not provision
    these tables degrades cleanly.
- **Docs**: the `/docs` console now documents every new endpoint in its Collaboration group,
  in 13 languages, including the agent-capability, channel, connector and speech endpoints
  (see `web/src/lib/docs-content.js` + `web/src/lib/copy/docs-copy.js`).

## 12. Kubernetes Operator

For Kubernetes-native deployment, `agenthub-operator` reconciles the `AgentHub`
CRD (`agenthub.ai/v1alpha1`) and provisions the full workload for each instance:
a ConfigMap (`<instance>-config`), a Secret (`<instance>-secrets`), a
ServiceAccount, a least-privilege Role + RoleBinding for the app, a Deployment,
a Service, and an optional PersistentVolumeClaim (when persistence is enabled).
Children carry an owner reference so they are garbage-collected with the CR, and
the controller watches every owned kind.

- **Values vs. external secrets**: inline CR fields (database URL, bootstrap
  admin password/email, encryption key, push secret, OAuth client secrets) are
  written into the managed `<instance>-secrets`. A field may instead set
  `ExistingSecret` — the operator then renders a `SecretKeyRef` to that
  externally-provided Secret rather than managing its value, so the deployment
  references a Secret you own.
- **Helm install**: `helm install agenthub-operator operator/deploy/agenthub-operator
  -n agenthub-operator --create-namespace` lays down the Deployment, the
  operator's own Role/RoleBinding/ServiceAccount, and the CRD.
- **Reconcile strategy**: `upsert` creates owned objects and patches them with a
  merge patch (not a full `Update`) so a concurrent status write from the app
  cannot trip the optimistic-concurrency conflict.

---

## 13. Security Hardening

agenthub now ships the safeguards it needs to sit on a public network: security response
headers, per-IP rate limiting, CSRF defence, account lockout, SSRF-guarded outbound calls,
signed A2A push callbacks, encryption at rest and least-privilege database roles. No new
production dependency was introduced — every behaviour is the standard library plus GORM.
The design mirrors `ariacompute/serve`'s five-domain hardening, adapted to agenthub's single
Go-binary, DB-backed-session architecture (full spec in `requirements-security.md`,
implementation log in `task-security.md`).

### Transport & edge

- **Security headers** (`internal/middleware`): `X-Content-Type-Options`, `Referrer-Policy`,
  `Cross-Origin-Opener-Policy`, `Cross-Origin-Resource-Policy` and a grace-period
  `Content-Security-Policy-Report-Only`. HSTS is emitted only when `AGENTHUB_ENV=prod` or the
  request is already TLS-terminated (`r.TLS` / `X-Forwarded-Proto: https`). The binary does
  not terminate TLS — front it with a TLS-terminating reverse proxy (Caddy / nginx) in
  production.

### Authentication & rate limiting

- **Account lockout** (`migrations/011_login_protection.sql`): **five** consecutive failed
  logins lock an account for **15 minutes**; a successful login clears the counter and the
  lock. Unknown accounts return the same error, so they cannot be enumerated; the new
  `account_locked` (429) code is returned while locked.
- **Per-IP rate limiting**: auth endpoints are capped at **10 req/min/IP**; everything under
  `/api` and `/a2a` shares **200 req/min/IP** (`429` + `Retry-After`). Static, `/healthz`
  and discovery paths are unlimited.
- **CSRF**: state-changing requests must carry a same-origin `Origin`; `GET/HEAD/OPTIONS`,
  requests without an `Origin`, and non-browser clients (such as scripts) are exempt —
  the same-origin console fetch is unaffected.
- **Audit hygiene**: logs record only IP and user id — never passwords, tokens or PII.
- Sessions are DB-stored random tokens (no JWT / JTI), so revocation is immediate and a
  revoked session cannot be replayed.

### A2A callbacks & upstream sync (SSRF)

- **Real push notifications**: `HTTPNotifier` replaces the record-only mock and POSTs to the
  caller-supplied `URL`. The destination is https-only and never resolves to a loopback /
  private / link-local / multicast address (`internal/netutil.SafeClient`); when
  `AGENTHUB_PUSH_SECRET` is set the payload is HMAC-SHA256 signed (timestamp + nonce + body)
  so the receiver can verify authenticity, freshness (±5 min) and replay; `(taskId, state)`
  is de-duplicated for one hour. A failed delivery only warns and never back-pressures the
  task.
- **Guarded sync client**: the upstream registry sync client uses the same `SafeClient` and
  validates the URL before fetching.

### Secrets, data & database

- **Encryption at rest**: `AGENTHUB_ENCRYPTION_KEY` (**≥ 32 bytes in production**, else the
  server refuses to start) isolates any future static encryption; a missing key falls back to
  the session key with a startup warning and supports key rotation with old-key fallback.
- API keys are stored hashed (`token_hash`); OAuth client secrets are environment-variable
  references, never rows. An injection audit confirmed every SQL statement is parameterised.
- **Database**: run with a least-privilege role that is **not** the table owner and has no
  `BYPASSRLS` — either would skip the row-level policies in §15.
  `scripts/provision-db-roles.sql` provisions `agenthub_migrator` (schema owner, runs DDL),
  `agenthub_app` (DML only) and `agenthub_readonly`. The connection pool is tunable via
  `AGENTHUB_DB_MAX_OPEN_CONNS` (25) / `AGENTHUB_DB_MAX_IDLE_CONNS` (10) /
  `AGENTHUB_DB_CONN_MAX_LIFETIME` (30m). Whether the DB connection uses TLS is left to the
  DSN (`sslmode=…`).
- **Backup encryption**: when `AGENTHUB_ENCRYPTION_KEY` is set, checkpoint archives are
  encrypted at rest (AES-256-GCM) to `<file>.tar.gz.enc` with a `<file>.enc.sha256` manifest;
  verify recoverability with `scripts/backup-restore-drill.sh`.

---

## 14. Execution Sandboxes

The brain and the hands are now separate. `internal/sandbox` is a control plane that leases an
execution environment per `(owner, resource, scope)`; nothing the platform does on behalf of an
agent runs as the host process any more.

### Kernel

- **Catalogue, not branches**: `sandbox.Registry` maps a name to a `Provider` plus a `Descriptor`
  (layer, isolation strength, required binaries, source). Availability is probed, cached for 30s
  and single-flighted — never spawned on a request path.
- **One writer**: `Manager` resolves a key, reuses or creates, executes, records the audit row and
  reclaims on TTL. `Service` is the facade and owns the only goroutine (a single-flight sweep with a
  merge-one kick), the same shape `internal/router` already uses.
- **Four layers plus platform**: container (`docker`, `podman`), user-space kernel (`runsc`),
  microVM (`kata`), process (`bwrap`, plus declarative `nsjail` / `isolate` / `systemd-run` /
  `local`), and hosted runtimes (`e2b`, `microsandbox`, `daytona`, `cubesandbox`, `openhands`) as
  configuration templates. `mock` is deterministic and offline; `off` refuses everything.
- **Three extension paths**: compile-time provider, declarative argv template, node protocol. Adding
  a backend changes no Go code above the registry.
- **Capabilities are declared, then enforced**: each `Descriptor` now names only what that backend
  can actually do. `local` advertises `platform` alone (a bare child process has no network
  namespace); `bwrap` dropped `bridge`, because `--share-net` is the host namespace, not a NAT
  interface; `docker` advertises `none|bridge|platform` and `createArgs` matches it, passing the
  daemon's own default for `platform` instead of the literal `bridge`; remote nodes, hosted shims
  and undeclared templates advertise **`delegated`**, because this process constrains nothing and
  the node does. `Descriptor` also gained `EnvKeys` (environment-variable names a shim needs),
  `Limits` (which quota knobs the backend really applies: `cpu` / `memory` / `pids` for a
  container runtime, nothing for `bwrap` or `local`, `delegated` for remote nodes and hosted
  shims) and the new `SourcePlatform`, so a shim compiled into the binary no longer pretends to
  be a declarative template with a binary in `Requires`. `Limits` is **informational on
  purpose**: the default profile always carries cpu and memory, so gating on it the way network
  modes are gated would make bubblewrap unusable entirely.
- **Admission is fail-closed**: `Manager.Acquire` describes the resolved provider and refuses a
  profile whose network mode the backend never declared — `sandbox_capability_unavailable`, with
  the backend never called. Asking bubblewrap for `bridge` used to receive the host's network
  namespace; now it is an answer.

### Guarantees

- **Docker by default, refusal by design**: `AGENTHUB_SANDBOX_PROVIDER=docker`. An unreachable
  socket yields `sandbox_unsupported` with the reason shown in the catalogue and `/healthz`; there
  is no fallback to host execution.
- **Leases outlive tasks**: cancelling a task does not destroy its environment, and a vanished
  environment does not fail a task — the next call rebuilds one transparently.
- **Ticket-scoped reuse**: the scope resolves `metadata.ticket` → `metadata.contextId` → `default`,
  so the steps of one router ticket share an environment. `Hub.SendAs` carries the owner through
  so those leases are attributed instead of being treated as anonymous.
- **Concurrency is coordinated**: `SANDBOX_MAX_TOTAL ≥ ROUTER_MAX_TICKETS` is checked at startup,
  and a refused lease is a retryable `sandbox_limit_reached` for the scheduler's back-off.
- **Credentials stay out of the model**: remote agent calls inject `credential_env` server-side;
  task metadata and artifacts keep only the variable name.

### Host filesystem gate

- **Where a sandbox may touch the host is operator policy, not resource policy**: a resource names
  a directory, the instance decides whether that directory is reachable at all.
  `sandbox.HostPolicy` + `ValidateHostPolicy` refuse a `work_dir` that is not absolute, carries a
  `..` element, a control character / NUL, or a comma (which `--mount` reads as an option
  separator), that is a volume root, or that lives under a system tree (`/etc`, `/proc`, `/sys`, …).
  `AGENTHUB_SANDBOX_WORKDIR_ROOTS` (absolute, comma-separated) turns that into an allowlist —
  matched per path segment, so `/srv/work` is not the parent of `/srv/workshop`, and an unusable
  prefix is **skipped instead of relaxed**.
- **A writable root needs the operator's key**: `AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT` defaults to
  **false**, because a resource that can widen its own filesystem view is exactly the one that
  should not decide it. `readonly_root: false` without the switch is `sandbox_policy_denied` at
  save time and again at lease time. This is a deliberate tightening: a record that relied on it
  needs the switch turned on.
- **Both backends mean the same thing by it**: docker mounts with
  `--mount type=bind,src=…,dst=/work[,readonly]` instead of `-v` — a missing source now fails
  instead of being silently created on the host, which used to turn a typo into an empty
  host-owned share — and sets `HOME` / `TMPDIR` to the tmpfs, so a CLI that writes to `$HOME`
  fails for its own reasons instead of reporting a permission error from the read-only image.
  `bwrap` now reads `Profile.Readonly()` on **both** sides it used to hard-code: the root (always
  `--ro-bind /`, even when the profile asked for a writable one) and the work directory (always a
  writable `--bind`). One policy therefore produces one sandbox on both backends.

### Quotas

- **Three numbers, one ceiling**: `sandbox.Limits{CPU, MemoryMB, PidsLimit}` with a `Clamp` that
  only ever lowers a profile and an `Exceeds` used at registration. `AGENTHUB_SANDBOX_CPU` (1) /
  `_MEMORY_MB` (1024) / `_PIDS_LIMIT` (128) are what a resource inherits;
  `AGENTHUB_SANDBOX_MAX_CPU` (4) / `_MAX_MEMORY_MB` (4096) / `_MAX_PIDS_LIMIT` (512) are what it
  may never exceed. Both sets are validated only when the sandbox is switched on, so an instance
  that never enables it stays exactly as valid as it was.
- **Oversize is refused where it is written**: registration goes through
  `Registry.WithSandboxPolicy`, wired from the same `AGENTHUB_SANDBOX_*` values the manager uses,
  so a rejected profile never reaches a lease. The gate is reached from the registration endpoint
  (`Register` → `Upsert`); an upstream sync also lands on `Upsert` but its records never carry a
  `sandbox` block, and the demo seed writes rows directly with no sandbox block at all — both are
  pinned by tests rather than assumed. The registry still does not import the control plane.
- **Oversize in a stored record is clamped, not failed**: `Manager.Acquire` clamps to the ceiling,
  logs it (lease and resource ids plus both numbers, never the command) and carries
  `limitsClamped` on the lease event, so "the resource asked for 64 CPUs and got 4" is visible. A
  live lease that now sits above a lowered ceiling is reclaimed and rebuilt rather than left
  enjoying the older budget.
- **Swap cannot buy back the memory ceiling**: docker passes `--memory-swap` equal to `--memory`,
  the documented way to forbid swap for one container; `--memory` alone leaves swap unlimited and
  makes the ceiling advisory.

### Closed execution surfaces

- CLI no longer derives a command from the prompt's first word: the command must equal the
  registered one, arguments are checked against `args_policy`, and a prompt can at most become
  stdin. The receipt is real (`exitCode`, `durationMs`, `truncated`, `provider`).
- MCP stdio starts inside the lease, so the tool allow list is enforced where the process runs.
- Computers resolve to real leases (`provider` / `lease_id` / `node_id` / `expires_at`) and can be
  probed once from the console.
- Remote agents egress through the server, with an allow list.

### Persistence, API and console

- `021_sandboxes.sql` adds `sandbox_leases` / `sandbox_execs` / `sandbox_nodes` / `sandbox_jobs` /
  `sandbox_events` plus the new `computers` columns; the audit table stores digests, never output.
- `/api/sandboxes`, `/{id}`, `/stats`, `/events` (SSE with `since`), `/api/sandbox-providers` (grouped
  by layer, with reasons) and `/api/sandbox-nodes` (enroll, heartbeat, long-poll, report).
- An instance without the control plane answers `503 feature_unavailable`; a wired instance whose
  backend cannot run answers `sandbox_unsupported`. The two are deliberately different, because one
  is "configure it" and the other is "install it".

### Tests

- `internal/sandbox/sandbox_test.go`: reuse, scope isolation, anonymous non-reuse, owner ceiling,
  audit rows, terminate, renewal ceiling, sweep, catalogue reasons, duplicate registration, stats,
  event replay, and the job queue (single claim, capability match, unknown completion).
- `tests/sandbox_e2e_test.go`: the console endpoints over real HTTP, an empty command refused, an
  unknown lease 404, another owner's lease invisible, `503` when not wired, node enroll → claim →
  report (and a second node refused), and the SSE replay.
- `internal/sandbox/policy_test.go` and `manager_test.go`: the host-path gate (relative path, `..`,
  system tree, volume root, comma, allowlist hit and miss, an unusable prefix that is skipped), the
  writable-root switch from both sides, `Limits.Clamp` / `Exceeds`, the clamp carried on the lease
  event, and a live lease above a lowered ceiling being rebuilt.
- `e2e/api/cases/11-sandboxes.js`: the default profile must not opt out of the read-only root, a
  system-tree or relative `work_dir` is refused with a machine code, and a writable root without
  the instance switch is refused — a permissive instance is skipped with that reason rather than
  failed.
- agenthub web: `docs-content.spec.js` pins the sandbox docs group across all 13 languages, and the
  monochrome guard still runs over the new copy.

---

## 15. Data Isolation & Audit Trail (M3)

Two gaps a review left open: isolation lived in the application layer, so forgetting one
filter made a task, its artifacts and its events everybody's; and "who called what" existed
only as log text — unverifiable, and trimmable by anyone with a `DELETE`.

### Row level security

- **Ownership columns**: `tasks` and its children (`task_artifacts`, `task_spans`,
  `task_pending`, `task_push`), plus `events`, `knowledge`, `schedules`, `channels`, `computers`,
  and — since this round — `threads`, `thread_messages`, `channel_messages` and `shared_files`,
  all carry `owner_id TEXT NOT NULL DEFAULT ''`; `''` means the row was produced by the process
  itself. Pre-existing task rows are **not** backfilled — nobody guesses the owner of history —
  but where the owner is *knowable* it is copied rather than invented: a thread message inherits
  its thread's owner, a delivery inherits its channel's, and each of `029` / `030` does that in
  the same transaction that turns `FORCE` on.
- **Policies** (`026_rls_policies.sql`, `028_rls_policies_owned_surfaces.sql`, `029`, `030`,
  `031` — **fifteen tables**): those tables and `audit_log` are `ENABLE` +
  `FORCE ROW LEVEL SECURITY` (`FORCE` binds the table owner too), and
  `agenthub_row_visible(owner_id)` reads three per-transaction settings — `app.owner_id`
  (the signed-in user), `app.bypass` (administrator) and `app.system` (in-process paths:
  the task state machine, the broker, seed, migrations, backups, the audit writer). An
  unset setting reads as NULL, so a request that forgets to scope itself sees **nothing**:
  the failure mode is closed, not open.
- **Short transactions**: `internal/store.scoped` opens one transaction per repository
  call and injects the identity with `set_config(..., true)`. A request never holds a
  connection — the SSE paths would otherwise starve the 25-connection pool.
- **Separated roles**: `scripts/provision-db-roles.sql` provisions `agenthub_migrator`
  (schema owner, runs DDL), `agenthub_app` (DML only, not the table owner, no
  `BYPASSRLS`) and `agenthub_readonly`, and aborts while any guarded table lacks
  `FORCE` RLS. DDL goes through `AGENTHUB_MIGRATE_DATABASE_URL`.
- **`AGENTHUB_RLS=off`** appends `options=-c app.system=on` to the DSN so every policy
  passes. That is for local work and tests: `AGENTHUB_ENV=prod` refuses it without
  `AGENTHUB_RLS_ACK=1`, and either way the startup log says the boundary is relaxed.

### Resource visibility is explicit (breaking)

- `resources.visibility` is `restricted` or `public`, default **`restricted`**.
  Readability is `public || a grant`; `authz` no longer treats "no grant" as "yes".
  A record that is neither published nor granted is invisible *and* uncallable —
  including to anonymous A2A peers.
- Upgrading therefore hides every resource that used to be implicitly public, and there
  is no backfill: an operator marks it `public` or grants access, as described in
  `requirements-isolation.md` §3.1. Demo records are seeded as `public`.

### Audit trail

- **One row per call**: every `/api` and `/a2a` request appends `event_id`, `ts`,
  `source`, `action`, `read_only`, `actor_*`, `ip`, `method`, a redacted `path`,
  `resource_*`, `status`, `error_code`, `latency_ms`, `user_agent` and `request_id`.
  Query *values* become `REDACTED`; no request or response body is ever stored, and the
  sensitive keys (`token` / `key` / `secret` / `password` / `authorization` / `cookie`)
  never reach the table.
- **Append-only twice over**: a trigger rejects `UPDATE` / `DELETE` / `TRUNCATE` for
  every role including the owner (retention deletes run under `app.retention`), and the
  runtime role holds only `INSERT` / `SELECT` on the table.
- **Hash chain**: `hash = sha256(prev_hash ‖ canonical(event))`, with the canonical form
  a fixed field order that excludes the hash itself. Startup continues from the last
  row, so a restart does not fork the chain. A single writer serialises it behind a
  bounded queue with batched inserts (8192 / 64 / 500 ms by default); a full queue drops
  frames and counts them, and never blocks a request.
- **Endpoints**: `GET /api/audit` (filters `from`, `to`, `actor`, `action`, `resource`,
  `source`, `outcome`, `q`, `before`, `limit`), `GET /api/audit/{id}` and
  `GET /api/audit/verify?from=&to=` → `{ ok, checked, brokenAt }`, where `brokenAt` is
  the first row whose hash does not link. All three need the new `audit:read`
  permission, granted to the admin role by `027_audit_permission.sql`.
- **Console**: a tenth screen — range and filters, water-level counters, the row table
  and a forensics drawer that shows `prev_hash` and `hash` side by side.

### A2A authorization and parameter compatibility

- `message/send|stream` must resolve a concrete `resourceId` (from
  `metadata.resourceId`, or inferred from the selection) before anything runs; if it
  cannot, the call is refused with `resource_not_found`.
- `tasks/get|cancel|resume` and `tasks/pushNotification/set|get` require the caller to
  own the task or be an administrator. Somebody else's task answers `task_not_found`
  rather than 403, so ids cannot be enumerated; an anonymous caller that needs one of
  those methods gets `-32009 unauthenticated`.
- `pushNotification/set` used `taskId` while `get` used `id`. Both are accepted now, the
  canonical field wins when they disagree, and every task-scoped method shares one
  resolver — so one client implementation works across all of them.

---

## 16. Shared Files & Connector Approvals (M4)

Two capabilities that existed only as an idea: a file a person can hand to an agent, and a
`ask_first` decision somebody can actually answer.

### Shared files

The bytes live outside the database; only their metadata does.

- **Switch**: `AGENTHUB_FILES_STORE=off|local|s3`, default **off**. With it off every
  `/api/files*` route answers `503 files_disabled`, and the console says so rather than
  showing an empty list.
- **Endpoints**: `GET /api/files` (`{ files, maxBytes, backend }`), `POST /api/files`
  (multipart, first file part), `GET /api/files/{id}`,
  `GET /api/files/{id}/content` (attachment download through `http.ServeContent`, so `Range`
  works and a large upload can be resumed) and `DELETE /api/files/{id}`. Permissions reuse
  `tasks:read` / `tasks:write`; no new permission code.
- **Limits and integrity**: `AGENTHUB_FILES_MAX_BYTES` (32 MiB) is enforced *while* the bytes
  stream to a temporary file, so an oversized upload never reaches the store (`413
  file_too_large`). Every row carries the sha256 and the sniffed MIME type; the claimed type is
  kept only when sniffing cannot do better. A name is reduced to its base name, and an empty one
  falls back to `upload.bin`.
- **Local backend**: written to a temporary file and moved into place with `rename` (never a
  partial file under the final key), mode `0600`, sharded by the first two hex digits of the
  digest. A key that is not `<2 hex>/<64 hex>` — including anything with `..` — is refused
  before it touches the filesystem.
- **S3-compatible backend** (RustFS, MinIO, AWS): SigV4 written against the standard library, so
  the module adds **no dependency**. Path-style addressing is required (RustFS/MinIO), a single
  `PUT` carries `x-amz-content-sha256` (no multipart, no chunked signing — a file already has a
  size cap), and the credentials are read from the environment variables *named* by
  `_ACCESS_KEY_ENV` / `_SECRET_KEY_ENV`. Logs carry the backend, the object key prefix and the
  byte count — never the signature, the key or an endpoint with userinfo.
- **Ownership**: `shared_files.owner_id` plus `FORCE` row-level security, so a second account
  cannot list, read or delete somebody else's file even with the id. A row that is not yours
  answers `404 file_not_found`, not `403`.
- **Tests**: `internal/files` (limits, hashing, name handling, backend failure, key traversal,
  cancellation) at **100%** of statements — the storage faults are injected through the
  `fsOps` seam, so a failing `sync` / `close` / `chmod` / `rename` / `stat` / `seek` and a
  spool that cannot be created are all pinned — plus `s3_test.go` against an `httptest`
  server (signature headers, escaping, no redirect following, transport failure, size
  mismatch, the virtual-host URL shape and the unknown-size ceiling) and
  `internal/handlers/files_test.go` for the HTTP surface — upload → list → metadata → download
  with `Range` → delete, plus 413 / 415 / 404 / 502 / 503.

### Connector approvals

`ask_first` already parked a task; it now parks everything a person needs to decide, and the
queue is derived from those tasks, so there is **no approval table**.

- **What is parked**: `Hub.ParkConnector` writes `metadata.connectorApproval =
  { action, args, requestedBy, resourceId }` onto the `input-required` task. The console can
  therefore show the connector, the action name and the arguments instead of a task id.
- **Queue**: `GET /api/connectors/approvals` (`tasks:read`) reads the parked tasks directly.
  `hub.TaskStateLister` is an **optional port** — the GORM repository filters by state (index +
  row-level security) and the in-memory store filters a slice; the existing `TaskRepository`
  interface is untouched, so no test double broke.
- **Decide**: `POST /api/connectors/approvals/{id}/approve` resumes the task with the parked
  arguments, so the connector runs **exactly once**; `POST .../reject` cancels it and nothing
  runs. A task that is not parked, already decided, or somebody else's answers `404
  connector_approval_not_found`; deciding twice answers `409 connector_approval_closed`.
- **Tests**: `handlers/connectors_approval_test.go` covers the derived queue, approve-runs-once,
  the duplicate-approval conflict, reject-then-approve conflict, unknown and unrelated tasks, and
  the `503` when the hub is not wired; `hub/orchestrator_park_test.go` pins the parked metadata.

---

## 17. Delete Semantics (M5)

A delete used to answer `204` whether or not a row was there. It now answers the way a
read does, which is what the isolation chapter always claimed:

- **404 for anything you cannot see.** `DELETE /api/schedules/{id}` and
  `DELETE /api/channels/{id}` report `schedule_not_found` / `channel_not_found` for an id
  that is gone *or* belongs to somebody else — one answer for both, so a delete cannot be
  used to ask whether the row exists. `computers`, `files` and every management surface
  already behaved this way; these two were the stragglers.
- **Decided by the statement, not by a pre-read.** `channels.Store.Delete` and
  `schedules.Store.Delete` report `(bool, error)` from `RowsAffected`, so the status
  describes the `DELETE` that actually ran. Reading the row first and then deleting would
  answer from a snapshot that can change in between — and cost a second round trip.
- **Idempotent retries moved to the client.** The workbench treats a `*_not_found` on a
  delete as "already gone": it reloads the list instead of reporting a refusal that never
  happened, so a retried or cross-device delete still reads as success.
- **Nothing new to register.** Both machine codes and their 13 locales already existed; the
  in-console documentation gained `204 | 404 …` on those two rows, and the HTTP chapter's
  introduction now states the rule itself, in all 13 languages.
---

## 18. Outbound A2A: Following the Peer's Task (M6)

Delegating to a remote agent used to end at the first answer: a remote
`input-required` parked the local task, but resuming it re-sent the prompt as a
new turn, leaving the peer's task parked forever — and on a sandboxed peer a
parked task keeps its container and its pool slot. The client side now follows
the task it created.

- **Parked means parked on the peer.** A remote `input-required` parks the local
  task with the peer's own question as the prompt (the synthetic
  `approval_required:<id>` is only a fallback) and records the address —
  `{resourceId, endpoint, taskId, contextId}` — in `task_pending.peer`
  (migration `034`).
- **Resume answers that task.** `tasks/resume` is called *before* the local state
  moves: a peer that refuses the answer (`-32602`, e.g. free text where it wanted
  a decision) leaves the task `input-required` with the history untouched, so it
  can be answered again; a peer that no longer has the task
  (`task_not_found` / `task_not_resumable` / `method_not_found` /
  `resource_not_found`) is cancelled best-effort and the old re-run path takes
  over; any other failure records the answer and fails the task rather than
  asking for it twice. When the peer wants an approval, the second attempt
  carries `metadata.decision` (`allow` / `deny`, read from the answer).
- **Cancel reaches the peer.** `tasks/cancel` runs before the local task is
  flipped (10 s budget), because "not running here" is true either way but a
  remote task nobody will resume is not.
- **Conversations continue.** A thread message now carries the thread id as its
  `contextId`, and the hub remembers the `contextId` a peer assigned per
  `(owner, resource, scope)` in `a2a_peer_contexts` (migration `035`, forced RLS,
  90-day lazy sweep). The next turn of the same thread continues the same remote
  session instead of paying a container spawn plus an initialise handshake. The
  anonymous `default` scope is never cached — that would hand one caller another
  person's history. A peer that answers `-32005` (another task still owns the
  context) gets one retry in a fresh context, and the returned id repairs the
  mapping.
- **Refusals are named.** Peer errors are mapped from their JSON-RPC numbers and
  HTTP status instead of collapsing into `resource_unreachable`:
  `a2a_remote_error` (502) and `a2a_insufficient_scope` (403) say the peer
  answered, and a resource that answered is not marked as down.
- **Timeouts are timeouts.** A poll or stream that runs out of budget reports
  `adapter_timeout`; the default per-turn budget is now 300 s
  (`AGENTHUB_AGENT_TIMEOUT`), overridable per record through
  `kind_config.agent.timeout_ms` (30-minute cap).

The console localises the two new codes in all 13 languages, and the in-console
documentation gained the 403/502 rows and the adapter code list.

---

## 19. MCP Tools over A2A (M7)

An MCP record used to be invoked prompt-first: the connector called `tools/list`,
picked the first tool the allowlist permitted and left it to the prompt to fit
that choice. A caller that already knew which tool it wanted — a runtime that had
fetched the schemas, or a model choosing from a real `inputSchema` — had no way to
say so. Both halves of the surface are now addressable by name.

- **The caller may name the tool.** `message/send` (and `message/stream`) accept
  `metadata.mcpTool` (the tool name) and `metadata.mcpArgs` (its arguments
  object); the stdio and Streamable HTTP paths then call exactly that tool
  with those arguments. A blank or non-string `mcpTool` is ignored: the call falls
  back to the prompt-shaped pick, and the metadata can never redirect a task away
  from the resource the hub resolved and authorised.
- **The allowlist is still the boundary.** A named tool is checked against
  `kind_config.mcp.tool_allowlist` *before* `tools/call` leaves the process; an
  unlisted or blank name answers `sandbox_policy_denied` and the MCP server never
  sees the frame. The stdio and HTTP paths share `toolAllowed`, so neither can
  grow a looser rule of its own.
- **Schemas come from the server.** `GET /api/resources/{id}/mcp/tools`
  (`resources:read`, visibility-checked like every other read) returns
  `{ id, tools: [{ name, description, inputSchema }] }` — the server's own
  `tools/list`, so a runtime registers real schemas instead of guessing arguments
  for a generic tool.
- **Credentials are the record's.** The listing and an invocation carry a Bearer
  token only when `kind_config.mcp.auth_scheme` is `bearer` and `credential_env`
  names a variable that is actually set; the value is read from the process
  environment at call time and never stored, logged or copied into an artefact. An
  incomplete pair (scheme without a name, name without a value) sends no
  `Authorization` header at all.
- **Unsupported shapes are named, not guessed.** The listing route answers
  `invalid_kind` for a non-MCP record, `invalid_transport` for `stdio` and legacy
  SSE (enumerating those needs a separate lease) and `resource_unreachable` when
  `tools/list` cannot be answered — never an empty list, because "cannot
  enumerate" and "has no tools" are different facts.
- **The artefact says which tool ran.** `mcp.call` carries `tool` in its metadata
  and `{ tool, arguments, result }` in its data part (the data part also repeats
  the advertised list), so the task trace names the call rather than the prompt.

The listing route took the documented table to 150 endpoints (the skill manual
above is the 151st); the console's self-documentation and `docs/api.md` describe
it with the rest, and the e2e suite covers it in `e2e/api/cases/18-mcp.js`.

## 20. v11 Follow-up: Audit Attribution, Both MCP Media Types, Documentation

The v11 evaluation found one real access-control gap in the audit trail, one
caller-facing field nobody had documented, and a transport choice that
contradicted the MCP specification. All three are closed here, together with the
three documentation debts v10 left behind.

- **The audit row no longer trusts a caller-declared task id.** `message/send`
  and `message/stream` stamped `message.taskId` on the row *before* the hub ran,
  so a peer that named somebody else's task and then failed before a task existed
  filed its call on that task's row — and that number is the key the operations
  service joins an agent's session events on. The row now carries only the
  number the hub resolved; `Send` and `Stream` hand the task back on the failure
  path too, so a refused call is still filed under the task it created. The
  task-scoped methods keep their early stamp: their params name the task outright
  and those paths require a session.
- **The MCP client speaks both media types.** `Accept` is
  `application/json, text/event-stream` — the pair the Streamable HTTP
  specification requires of a client — and the reader accepts either answer: a
  plain JSON-RPC body, or the same message as an SSE `data:` frame. It stops at
  the first response frame — skipping notifications the stream may carry first —
  rather than waiting for an EOF, because a compliant server may hold the stream
  open for notifications afterwards. A stream that never carries a frame stays
  `resource_unreachable`, never an empty tool list. The same parses both
  `tools/list` and `tools/call`.

## 21. v13 Follow-up: Closing the Open Findings

The v13 assessment left twelve findings open. Six are closed here: the three
v12 carry-overs and the three P3 findings the manual endpoint introduced.

- **Both MCP reply media types share one body budget (v12-N1).** The JSON arm of
  `mcpReadFrame` capped a reply at `2<<20` while the SSE decoder capped the whole
  stream at `1<<20`. Both now use `mcpFrameLimit`, so a server cannot get a larger
  answer through by answering with `text/event-stream` instead of
  `application/json`. The default-budget test was scaled to the shared figure and
  a test pins the two constants together.
- **The console states the audit attribution rule in every language (v12-N2).**
  The audit group's documentation note now says an audit row records only the task
  id the hub resolved and a caller's `message.taskId` is not trusted. It is wired
  through `groupAuditNote` in all 13 locales, so the Vue screen and the generated
  `docs/docs.md` / `docs/docs_cn.md` say the same thing.
- **`message.taskId` is documented as fully inert (v12-N3).** On `message/send`
  and `message/stream` the field has no effect at all: it is neither read for
  routing nor filed on the audit row. Only the hub-resolved task id is recorded.
  The task-scoped methods still name their task in their params and take its id
  from there; that is a separate path.
- **The manual endpoint's defensive arms are covered (v13-N1).** The route now
  calls the existing `resourceConnector` seam like the tool listing does, with
  cases for a connector that cannot be built, one that is not a
  `SkillManualReader`, and a reader fault outside the mapped codes. Offline
  `internal/handlers` coverage now reads 100%: `handleHealthz`'s database arm
  has a deterministic stub-connector case for the up and down answers, and the
  model-credential seal failure has a broken-entropy case. The §9 coverage
  paragraph is kept in line with the tree.
- **The SKILL.md trust boundary is written down (v13-N2).** `docs/api.md`,
  `requirements.md`, `requirements-security.md` and both READMEs now state it
  plainly: anyone who can write a resource can make the service read any
  SKILL.md on the host. A `file://` endpoint has no controlled root and only the
  file name is constrained, so the readable set is chosen by whoever holds
  `resources:write` (the operator role has it). It is not arbitrary file read,
  but deployers must judge that boundary themselves and narrow the service
  account's filesystem access; closing it would take an explicit skills-root
  setting, not an implied convention.
- **The 200 path of the manual endpoint really runs in e2e (v13-N3).** The API
  case used to SKIP on an instance with no deployed skill while the static route
  guard still reported 151/151. The fixture now writes a SKILL.md under
  `e2e/.skills/`, registers a `file://` skill for it and removes both afterwards;
  the compose scenario bind-mounts that directory into the container at
  `AGENTHUB_E2E_SKILL_ROOT`. The case asserts the text verbatim, the byte count
  and the digest, and passes on seeded and empty instances alike.
- **`metadata.mcpTool` / `mcpArgs` are documented where integrators look.**
  `docs/api.md` now describes both fields, the `tool_allowlist` boundary and the
  fact that a published MCP record exposes its whole allowlist — write tools
  included — to anonymous A2A peers. The console's documentation screen carries
  the same note in all 13 languages plus an "MCP call" shape whose keys are the
  wire names, so `docs/docs.md` and `docs/docs_cn.md` (rendered from it) agree
  with the API reference. `requirements.md` §4.1 states the constraint.
- **`AGENTMEM_MCP_TOKEN` left `.env.example`.** That file is now the compose and
  CI environment baseline, so it keeps the variable name and the explanation and
  carries no credential-shaped value; the raw token belongs in a deployment's own
  `.env` or secret store.
- **The v10 documentation debts are paid.** "Every migration uses
  `IF NOT EXISTS`" became "every migration is idempotent" — five files achieve
  that with `ON CONFLICT DO NOTHING`, `DROP … IF EXISTS`, a repeatable `ALTER` or
  a guarded `UPDATE` instead. The migration pointer moved from
  `035_a2a_peer_contexts.sql` to `037_audit_log_task_id.sql`. §3.3 now lists
  `shared_files` and `audit_chain_anchor`, two tables the specification had never
  named, and says where the eight `router_*` tables are listed.
- **The e2e suite covers the event-stream answer.** `e2e/lib/mcp-stub.js` can
  answer as SSE, and `18-mcp.js` registers such a server twice: once to list its
  tools and once to call a named tool through `message/send`, both asserting on
  the frames the stub actually received.

## 22. v14 Follow-up: Closing the Three New Findings

The v14 assessment's three findings in §7 are closed here.

- **Both MCP reply media types fail the same way (v14-N1).** The JSON arm of
  `mcpReadFrame` now reads `mcpFrameLimit+1` bytes through `readBounded` and
  reports `errStreamTooLarge` instead of silently truncating into HTTP 200 with
  `"tools": null`. The SSE arm returns the same error, so both map to
  `500 resource_unreachable` through `ListTools`. The SSE decoder owns the same
  2 MiB budget with a fixed 4 KiB read buffer and admits a single long `data:`
  line while it fits that budget. The transport cap is set one byte above the
  budget as a backstop, not as the detector. Handler tests pin the JSON-over-budget
  500, the SSE-over-budget 500 and a 100 KiB single-line 200; adapter integration
  tests drive the same paths through the real SafeClient.
- **Streaming budgets match their non-streaming counterparts (v14-N2).** The MCP
  frame budget and the generic SSE stream budget are now separate constants:
  `mcpFrameLimit` (2 MiB) is used only by the MCP SSE arm, while
  `streamDefaultLimit = DefaultModelMaxBytes` (1 MiB) serves the model and agent
  connectors. Raising the MCP budget no longer doubles their streaming limit.
  Tests pin both budgets and restore the model stream case to 1 MiB.
- **`netutil` maxBytes now bounds response bodies (v14-N3).** `SafeClient` and
  `SafeClientWithAllowlist` wrap their transport in `bodyLimitTransport`, which
  applies `http.MaxBytesReader(nil, resp.Body, maxBytes)` and surfaces a
  response-specific `ResponseTooLargeError` instead of the misleading request-body
  wording. `ReadLimited` reads one byte past the semantic budget and rejects the
  byte, while each client's `maxBytes` is configured at budget+1 as a backstop.
  Custom and speech connectors now return `resource_unreachable` on an oversized
  reply, registry sync returns `upstream_unreachable`, and the SSE decoder enforces
  its own budget rather than normalizing a transport error.


## 23. v16 Follow-up: Closing the New Findings

The v16 assessment's three new findings and three remaining cross-round debts are
closed here.

- **The frontend coverage wording no longer embeds a stale number (v16-N1).**
  The two model-credential helpers now cover their nullish fallbacks and
  environment-mode branches, and the one unreachable default arm in
  `resource-required.js` is gone; `bun run test:coverage` measures 100% of
  statements, branches and functions over `src/lib/**`. The release-note sentence
  now points at that command as the source of truth instead of repeating a figure
  that a new helper can invalidate before the next edit.
- **Credential mode is explicit on the API (v16-N2).** `kind_config.model.api_key_mode`
  accepts `env` or `direct`. `direct` requires a submitted `api_key` or an already
  stored key on update; a missing key, a coexisting `api_key_env`, a mock provider or
  `clear_api_key` in direct mode all answer `400 invalid_kind_config`. Explicit `env`
  clears a stored direct key, unknown modes are refused by field name, and omitting
  the field keeps the legacy client semantics. The console sends the mode on every
  save, and the release helper switches a pending clear to `env` so the UI never asks
  for a keyless direct model.
- **Only a model record owns a model credential (v16-N3).** `TakeModelAPIKey` now
  strips the write-only fields first and refuses `api_key` / `clear_api_key` on any
  `kind != model`, even when its `kind_config` carries a model block; no ciphertext
  is stored and the derived `api_key_configured` is only reported for model records.
- **Forwarded headers require an explicit trusted proxy (v5-N4).** A shared
  `internal/clientip` resolver replaces the unconditional leftmost-hop read. It
  ignores `X-Forwarded-For` unless the direct peer matches `AGENTHUB_TRUSTED_PROXIES`
  (comma-separated IPs/CIDRs, empty by default), and with a trusted peer it walks the
  header from the right and takes the first untrusted hop. Rate limiting, the CSRF
  loopback exemption, audit `sourceIPAddress` and session records all use it, so a
  directly exposed instance can neither rotate buckets nor claim `127.0.0.1`. The
  e2e compose fixture declares the bridge subnet only for its scratch server.
- **Screenshots and release tag (v6-N5, v9-N5).** The console screenshots are
  recaptured against the current build (no longer showing v1.19.0). The `v1.23.0`
  tag for this round **has been published** (`v1.23.0`, followed by `v1.23.1` and
  `v1.23.2`); confirm the tag exists before upgrading by tag.

## 24. dsh sandbox reclaim scheduling and v17 follow-up

This follow-up makes dsh sandbox reclaim periodic from agenthub, aligns the
backup client with the PostgreSQL 16 server, and closes the remaining A2A,
streaming, console and completeness findings.

- **A periodic admin trigger, off by default** — `AGENTHUB_DSH_RECLAIM_TARGETS`
  is a comma-separated list of agent-cloud base URLs; the scheduler is enabled
  only while it is non-empty and `AGENTHUB_DSH_RECLAIM_INTERVAL_SEC` (default
  `60`) is greater than zero; zero is the off switch and a negative value is
  refused at boot instead of silently disabling the scheduler. Every tick it calls
  `POST /v1/admin/dsh-sandboxes/reclaim` on each target in order with
  `Authorization: Bearer <token>` and `Accept: application/json`. The bearer
  token is read once at startup from `AGENTHUB_DSH_RECLAIM_TOKEN_FILE`; the file
  is required while enabled, must be non-empty and single-line, and the token
  itself never goes into the environment. Target URLs must be absolute `http(s)`
  base URLs without embedded credentials, query or fragment; non-loopback targets
  must use `https://` so the admin bearer never crosses the network in plaintext
  (plain `http://` is only allowed on loopback hosts). Trailing `/` is trimmed and
  duplicate targets are dropped. `docker-compose.yml` passes all four reclaim
  settings and mounts the token directory read-only: the server's `TOKEN_FILE` is
  the container path (default `/run/secrets/agent-admin-key`), and
  `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` selects the host directory (default
  `./secrets`) bound at `/run/secrets`. **Breaking change:** the earlier
  `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_FILE` variable was removed; deployments still
  setting it must switch to `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` and place the
  token file inside that directory.
  The agent-side reclaim endpoint requires an admin key.
- **Single-flight passes with per-target isolation** — at most one pass runs at
  a time; a tick that fires while the previous pass is still running is skipped
  with a warning. Each target gets its own `AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC`
  (default `30`) deadline, so one slow or failing instance blocks the next only
  up to its own timeout; transport, non-2xx, read and decode failures log the
  target, status and error, then retry on the next tick. A 2xx body is read up
  to 64 KiB and decoded as `{idle_sessions, containers_removed,
  volumes_removed, failures}`, which the success log reports; the built-in HTTP
  client does not follow redirects. Cancellation stops the ticker, and server
  shutdown waits for the scheduler loop to exit.
- **The scheduler triggers, the owning agent decides** — agenthub itself never
  inspects containers: only an agent instance knows which of its local dsh
  sessions still have a turn in flight, so list every agent instance in
  `AGENTHUB_DSH_RECLAIM_TARGETS`. While enabled, an invalid target, a missing,
  unreadable, empty or multi-line token file, or a non-positive timeout fails
  boot; a negative interval fails boot even when no targets are configured.
- **Backup client pinned to PostgreSQL 16** — the runtime image installs
  `postgresql16-client` (build arg `POSTGRES_CLIENT_VERSION=16`), matching this
  stack's PostgreSQL 16 server. A newer `pg_restore` emitted the PG17-only
  `SET transaction_timeout = 0` that PG16 rejects, so the client major version
  stays aligned with the server. Restore failures now wrap their underlying
  errors with `%w`, keeping both `ErrRestoreFailed` and the original cause in
  the error chain for diagnosis.
- **A2A send results no longer duplicate the answer** — when a `message/send`
  result repeated the artifact answer in `status.message`, both used to be
  appended and the caller received the same text twice. The status message is
  now only a fallback when there is no artifact text, or appended when it does
  not overlap the artifact text (a different status note such as "done" stays);
  a status message that repeats the answer with a suffix such as "(done)" or a
  trailing line is no longer appended, so the answer is emitted once.
- **Reasoning content stays out of streamed model replies** — streamed
  OpenAI-compatible chunks carrying `reasoning_content` / `reasoning` are no
  longer treated as answer text. Visible `content` streams and forms the reply;
  reasoning deltas are buffered out of band and used only as a fallback if the
  stream ends with no visible content at all, matching the non-streamed path.
  Unit tests and a model stub plus API/UI end-to-end cases cover the reasoning
  stream.
- **Streamed artifacts fold and SSE frames survive escaped newlines** — the
  console playground reducer now merges append chunks sharing one `artifactId`
  into a single artifact, while a non-append update replaces an existing
  artifact with the same id, so multi-chunk answers no longer render as
  fragmented artifacts. The console SSE parser now parses the `data:` line as
  JSON without first rewriting `\n` escapes, so frames whose text contains
  escaped newlines are no longer dropped and terminal `task_status_update`
  frames no longer leave Playground runs stuck on "working".
- **v17 completeness follow-up** — the shared client-IP resolver guards a nil
  receiver and is built once at startup and shared by the audit/CSRF/rate
  middleware and session/audit address logging instead of being re-parsed per
  request. Console views use a request-sequence guard so a stale response for an
  older filter or page cannot overwrite newer audit, backup, task-trace,
  topology or registry state; tests cover the guard and the previously
  uncovered statements.
- **Tests for the reclaim scheduler** — config tests cover defaults,
  environment parsing, whitespace/duplicate handling, disabled-by-empty/zero
  and invalid targets/token files; scheduler tests cover overlapping-pass
  skipping, per-target timeouts, cancelled contexts, transport/response/decode
  errors, redirect suppression and graceful shutdown; boot tests drive `run()`
  with stub agents and refuse an invalid target, a negative interval and a
  multi-line token file; `tests/dsh_reclaim_e2e_test.go`
  wires real HTTP calls to two loopback agents (one returning 503 once and
  recovered on the next tick) and asserts method, path, bearer token, `Accept`,
  target normalization and context cancellation.

## 25. Web rendering audit (impeccable)

- **Pinned rendering gate** — the console now checks design anti-patterns with
  `impeccable`, pinned to `4.9.1` in `web/package.json` and locked in `web/bun.lock`.
  `make web-audit` and the CI `web` job run the source-level scan; the browser-based
  `bun run audit:live` covers element rules such as contrast, tiny text and line
  length on signed-in screens. Shared config lives in `web/.impeccable/config.json`
  with telemetry disabled.
- **Readability fixes from the live scan** — tertiary text now stays above WCAG AA
  on both themes (`--text-3` dark `0.44 → 0.55`, light `0.52 → 0.6`), input
  placeholders use `--text-2` instead of the browser's 3.9:1 default, docs notes
  are capped at 75ch with `text-wrap: pretty`, and long machine-code cells wrap
  at 66ch. The task-trace detail column no longer nests cards inside cards, and
  the unhealthy status dot uses a solid grey fill instead of repeating stripes.
  The monochrome invariant is unchanged.

## 26. v20 follow-up: consistency gates, dedupe semantics and deployment fixes

- **A2A status notes keep information without repeating the answer** — when
  `status.message` wraps a short artifact answer (`yes` plus `yes, 3 files
  uploaded`), only the non-overlapping remainder is appended, so the result is
  `yes, 3 files uploaded` instead of `yesyes, 3 files uploaded`. Decoration
  detection works on the shape of the remainder (tokens, not a closed set of
  whole strings), so `(done)`, `all done`, `finished successfully`, `已完成`,
  `已结束`, punctuation-only remainders and a bare repetition of the answer
  are dropped while content words keep the note. Requirements §18.1 updated.
- **Web audit gate covers `.vue` and the 12px floor covers global CSS** —
  `web/.impeccable/config.json` registers `{ "ext": ".vue", "engine": "html" }`
  under `detector.extensions`, so tiny-text and other element-level rules run
  on `.vue` files in `bun run audit` and CI. The 17 sub-12px declarations in
  `.vue` and the 14 in `web/src/style.css` (including `.sidebar-build-note` at
  10px) are raised to 12px, and `web/tests/style.spec.js` pins the 12px floor
  across `.vue` and `.css` so the global stylesheet can no longer drift unseen.
- **Compose reclaim token mount validated in CI** — the `e2e-compose` job now
  renders `docker compose config --format json` and asserts a read-only bind
  mount plus the resolved container `TOKEN_FILE` for both the default and an
  overridden host directory. The bind mounts the host directory
  `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` (default `./secrets`) at
  `/run/secrets` instead of binding the token file itself, so compose creates
  the directory and never a directory named `agent-admin-key` blocking the
  token file; the container path defaults to `/run/secrets/agent-admin-key`.
  Config and scheduler validation report a directory token path with a clear
  `is a directory` message and tell the operator to prepare the host file.
- **Docs counts follow the generated sources** — the RLS table count is
  **seventeen tables** (with `audit_log`, `audit_chain_anchor`,
  `a2a_peer_contexts` and migrations `033` / `035` named), and the documented
  HTTP route count in the READMEs and AGENTS is corrected from 150 to 151 to
  match `httpEndpoints` and `docs/docs.md`.
- **e2e router dedupe is repeatable** — the dedupe case uses
  `uniqueName('e2e-dedupe')` for its `sourceId`, so rerunning the API suite
  against the same instance no longer treats the first delivery as a duplicate.
- **Reasoning fallback matches across streaming and non-streaming** — the
  streamed path reads `reasoning_content` and `reasoning` into separate
  buffers and prefers `reasoning_content` when both appear, exactly like the
  non-streamed path, and keeps alternative choices apart instead of splicing
  them into the fallback answer.
- **Console task poll is single-flight** — the 5s task refresh calls
  `store.pollTasks()`, which skips a tick while the previous poll is still in
  flight, so the request-sequence guard can no longer discard every slow poll
  and leave the task list frozen.

## 27. v22 follow-up: streamed choice fallback, poll watchdog and release-note parity

- **Streamed completions use Generate's choice rule** — both paths answer with
  the first choice in upstream array order that carries a visible field. The
  streamed path assigns each choice an ordinal the first time it appears, so
  alternative choices stay apart and a gateway that numbers them out of order
  (e.g. `index: 1` before `index: 0`) still agrees with `Generate`. When the
  first choice is empty the first later choice with content or reasoning is
  the answer, so a gateway that returns `n>1` with an empty prefix completes on
  `message/stream` the same way it does on `message/send`, instead of failing
  with `model_provider_malformed`.
- **Hung task polls recover** — console `fetch` calls time out after 20s
  (`AbortSignal.timeout`), long-running send/resume/probe/sync/backup calls
  opt out, and `pollTasks` releases its single-flight lock after three skipped
  beats, recording `internal_error` so the task list does not freeze silently
  until a reload.
- **Backup downloads time out and map cleanly** — `downloadBackup` now uses an
  `AbortSignal.timeout` so a stalled checkpoint download fails instead of
  hanging, and a failure body without a machine-readable code falls back to
  `internal_error` (pinned by `web/tests/api-branches.spec.js`).
- **The 12px floor sees through shorthands and variables** — the guard also
  parses `font:` shorthand and resolves `var()` / `calc()` length terms, so a
  size hidden behind a variable or expression is checked against the 12px floor
  too.
- **The 12px floor covers rem, em and pt** — `web/tests/style.spec.js`
  converts those units (16px root, 96/72 for pt) before comparing, so
  `0.7rem` can no longer slip past a px-only matcher.
- **Emoji release notes catch up** — `releasenotes_emoji.md` now records the
  rendering gate, the v20/v21 follow-up and this round, and the dsh reclaim
  section names `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR` instead of the removed
  host-file variable.

## 28. Phone browsers and frontend dependency refresh

- **Phone navigation drawer** — below 768px the fixed sidebar and its collapse
  control are hidden; a 44px hamburger in the topbar toggles a teleported drawer
  that reuses the same permission-filtered, 13-language navigation items. It
  closes on backdrop click, Escape (through the shared `useEscape` overlay
  stack), or route change, locks body scroll while open, and moves focus to the
  close button. RTL mirrors the drawer to the inline-end edge. A module-level
  `web/src/lib/use-mobile-nav.js` is the single source of truth shared by
  `Topbar.vue` and `Sidebar.vue`; no new Pinia store was introduced.
- **Responsive shell and controls** — `web/src/style.css` declares the
  desktop / tablet / phone breakpoints (`>=1024` / `768–1023` / `<768`) and
  keeps new phone rules under `max-width: 767px`. Heights use `dvh` with `vh`
  fallbacks for `.shell`, `.drawer` and `.task-list`; notched devices get
  `safe-area-inset` padding, and phone controls have a 44px minimum touch
  target without lowering the 12px type floor. The topbar hides status chips
  and collapses the account/logout controls to icons; login, registry,
  playground, trace, admin, docs and audit screens receive phone layouts. The
  3D topology canvas now observes its wrapper with `ResizeObserver`, so a
  sidebar collapse (which does not fire a window resize) re-measures the
  renderer instead of stretching it.
- **Dependency refresh** — Vue 3.5.48, vue-router 5.7.6, Pinia 4.1.1, Vite
  8.4.4, `@vitejs/plugin-vue` 6.1.2, Vitest 5.1.2 and `@vitest/coverage-v8`
  5.1.2; `vite.config.js` imports `defineConfig` from `vitest/config`. The
  deprecated `lucide-vue-next` is replaced by `@lucide/vue@1.94.0` across 19
  components; Lucide 1.x dropped brand icons, so the GitHub OAuth entry uses
  `GitBranch`. `@vue/devtools-api` is added for Pinia 4's non-optional peer,
  while `impeccable` stays pinned at `4.9.1` per project rule.
- **Phone E2E** — `e2e/playwright.config.js` adds a `mobile-chromium` project
  (Pixel 7) with `testMatch` for `mobile-*.spec.js`; the desktop project uses
  `testIgnore` so phone journeys never run at desktop width. The new
  `e2e/ui/journeys/mobile-shell.spec.js` checks login/register overflow,
  drawer open-navigate-close, backdrop/Esc dismissal and the 44px toggle;
  `web/tests/mobile-nav.spec.js` pins the shared drawer state. All 13 shell
  copy blocks gain `navMenuOpen` / `navMenuClose`.
- **Verification** — `make build` and `bun run audit` pass; 33 Vitest files /
  602 tests pass; `make e2e-compose` reports API 252 passed / 0 failed /
  21 skipped and UI 24 passed (including the four phone journeys). No PWA or
  offline cache was added, and the git tag / build version were not changed.

## 29. v24 follow-up: drawer lifecycle, 12px blind spots and API table gate

- **Phone drawer resets on teardown and at the desktop breakpoint** — the
  drawer's module-level state is now closed by an unmount hook (so logging out
  cannot leak an open drawer into the next login) and by a `matchMedia`
  listener that closes it when the viewport enters desktop width, where the
  hamburger is hidden. `web/tests/mobile-nav.spec.js` pins the unmount–remount
  path and the breakpoint transitions.
- **12px guard closes its three new blind spots** — declarations without a
  trailing semicolon are parsed, a variable's every declared value is checked
  (including `@media` rewrites, taking the smallest), and an undefined `var()`
  is treated as unable to prove compliance rather than skipped. `AGENTS.md`
  and `requirements.md` describe the new boundary; `env()` remains a known
  blind spot.
- **Release notes catch up on their own** — the three copies now record the
  v23 `downloadBackup` timeout and the 12px guard extension, and the stale
  "583 tests" count is corrected to the measured 602.
- **Hand-written API endpoint table gets a gate** — `TestApiSummaryMatchesRoutes`
  compares `docs/api.md` §1 against the router in both directions and checks
  the permission column; §9.1 now requires syncing the summary table.
- **Verification** — 33 Vitest files / 602 tests pass; the Go documentation
  gates (`TestApiSummaryMatchesRoutes`, `TestEveryRouteIsDocumented`,
  `TestNoDocumentedRouteIsDead`, `TestEveryErrorCodeIsDocumented`) pass.

## 30. v26 follow-up: runtime version visibility, freshness, multi-target and decoupled switches

- **Runtime version polling** — when `AGENTHUB_DSH_RECLAIM_TARGETS` is configured and
  `AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC` is positive, agenthub polls each agent-cloud's
  `GET /v1/admin/runtime-version` with the shared admin token from boot, one pass at a time,
  with per-target timeout, no redirect following, a 64 KiB response cap and no token in logs.
  `/healthz` keeps `agentVersion` / `dshVersion`, adds top-level `updatedAt` / `stale` /
  `mixed` mirrors, and a `runtimeVersions` object with `updatedAt`, `stale`, `mixed` and a
  per-target `targets` map.
- **Switches are decoupled** — `AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC` (default 60, `0` off,
  negative refused) now only controls the poller; it shares targets, token file and timeout
  with dsh reclaim but not its interval. `reclaim=0` with runtime polling enabled keeps
  polling versions without sending reclaim POSTs; `runtime=0` keeps reclaim running. When
  either feature is enabled, shared target/token/timeout validation applies.
- **Multi-target results are deterministic and complete** — the top-level summary picks the
  lexicographically first answered target URL instead of the first target in `TARGETS` order,
  so reordering configuration no longer changes the answer. `mixed=true` signals that
  successful targets disagree, and `runtimeVersions.targets` carries every target's last good
  agent/dsh versions and freshness.
- **Freshness is explicit** — `updatedAt` is the last successful poll time (RFC3339); after two
  missed intervals the value is marked `stale=true` while still retaining the last good
  answer. Per-target values carry their own `stale` flag. The sidebar appends `mixed` when
  successful targets disagree, appends `stale` when the cache is stale, and dims a stale
  line with a strike-through.
- **Sidebar versions are visible at default geometry** — the companion versions moved off the
  `version@commit` line onto their own wrapping line, and `buildNote` stays on its own line, so
  the 236px rail no longer ellipsizes `agent ... · dsh ...` down to a broken fragment. The
  `@media (max-width: 1023px)` hide rule is scoped to the desktop `.sidebar`, so the phone
  drawer keeps showing the full label and lets it wrap; the tooltip still carries the full
  text.
- **Docs and release notes synced** — `requirements.md` §4.3 lists `agentVersion`,
  `dshVersion` and `runtimeVersions`, §18/§19 document the shared variable and the polling
  contract, and all three release-note copies record this round.

## 31. v29 follow-up: documentation drift, display-name distinguishability, skills root, TLS and style guard

- **Query-field documentation is now gated (v29-N1).** `GET /api/resources?q=...` searches
  `display_name` as well as `id`, `name`, `description`, `endpoint` and `tags`. The `q` row in
  `docs/api.md` §5.4.1 lists all six fields, and `TestApiResourceQueryFieldsMatchCode` derives
  the searched fields from `internal/registry/registry.go` `matches()` and compares both
  directions against that row; §9.1 records the maintenance rule. All three release-note copies
  and `requirements.md` now describe display-name search and the unified display-name surfaces.
- **Display name no longer hides the unique key (v29-N2).** `display_name` is free text with no
  uniqueness constraint, so two records can share a title. Registry cards keep the raw `name`/`id`
  as a secondary mono line plus `title` and `data-resource-key`; topology nodes and the detail
  chip carry `data-raw-name` (and the node list a raw key line), and approval-queue rows show the
  raw key alongside the display name. `nameOf` remains the single canonical title, so the six
  display-name surfaces are unchanged. A new UI journey creates two same-display-name records
  and asserts they stay distinguishable.
- **Configurable skills root (v13-N2).** `AGENTHUB_SKILL_ROOT` bounds `file://` skill endpoints
  to an existing directory (including `..` and symlink checks; out-of-root returns `400
  invalid_entry`). With a root configured, ordinary signed-in users may submit a `file://` skill
  from inside it with its status forced to `pending` for curator approval, without holding
  global `resources:write`. Without a root the previous host-wide trust boundary is preserved.
  `docs/api.md`, `README.md` / `README_cn.md`, `requirements.md`, `requirements-security.md` and
  `.env.example` document the new boundary.
- **Reclaim and version targets require TLS off loopback (v19-N3).** `ValidateTarget` now refuses
  `http://` for non-loopback hosts so the shared admin bearer cannot cross the network in
  plaintext; loopback hosts (`localhost`, `127.0.0.0/8`, `::1`) still permit `http://` for local
  stubs and dev bridges. `.env.example` uses `https://agent-cloud:8080`.
- **Release-note and migration corrections (v18-N1, v22-N3).** §23 correctly states `v1.23.0`
  was published (followed by `v1.23.1` / `v1.23.2`) instead of claiming it was pending. §24 now
  matches `docker-compose.yml` / `.env.example` (`AGENTHUB_DSH_RECLAIM_TOKEN_HOST_DIR`) and
  explicitly documents the removal of `AGENTHUB_DSH_RECLAIM_TOKEN_HOST_FILE`;
  `TestRemovedReclaimEnvVarIsDocumentedAsRemoved` prevents the old name from returning as a live
  setting.
- **12px style guard blind spots and calc false positives (v25-N1, v25-N2).** `web/tests/style.spec.js`
  now strips comments / `!important` / inline-style quotes, resolves `var()` inside `calc()` and
  parses `clamp()` / `min()` / `max()` / `env()` fallbacks, while treating percentages and
  viewport units as unprovable relative lengths instead of false positives. `AGENTS.md` and
  `requirements.md` record the tightened rules.

## 32. Source-scoped registry cleanup (`POST /api/registry-sources/{id}/prune`)

- **Explicit, source-scoped prune.** `sync` remains additive/refresh-only so a broken upstream
  can never wipe the catalogue. A new `POST /api/registry-sources/{id}/prune` (`sources:manage`)
  re-reads the source's upstream payload and deletes only records owned by that `source_id`
  whose `(namespace, name, version)` key is absent from the payload. Hand-written records and
  records from other sources are untouched; `last_sync_count` is not rewritten. The response is
  `{ deleted, deleted_ids, at }`.
- **Fail-closed guards.** An empty payload, a payload over `MaxSyncRecords`, a nil or blank-name
  entry, a disabled source, an in-flight sync/prune, an unknown source, or an unreachable upstream
  returns `400` / `404` / `409` / `502` without deleting anything. `registry.Filter.SourceID` and
  `resource_store.List` gained source scoping so cleanup is limited to the exact source.
- **Documented and guarded.** `docs/api.md` §5.6.6, `docs/docs.md` / `docs/docs_cn.md`, the
  console `/docs` screen (13 locales), `requirements.md`, both READMEs and `AGENTS.md` carry the
  new route (152 total). `internal/registry/sync_prune_test.go`,
  `internal/handlers/api_sync_prune_test.go`, the governance permission probes, the docs-content
  spec and the e2e coverage case table all pin the behaviour and route.

## 33. Full-chain file attachments, prune safeguards and cross-round debt closure

- **A2A file attachments are documented (v31-N3).** `docs/api.md` §4.12 specifies the three
  local shared-file URI forms, inline base64 bytes, wire/inline/upload caps (1 MiB `/a2a` body with
  `413 file_too_large`, 700 KiB decoded inline, 32 MiB upload), 256 KiB per-part truncation, the
  exact 1 MiB total prompt/model budget shared by text, binary and `image/*` data URLs,
  `[Attachment: …]` / `[Further attachments omitted]` markers, error codes (`file_unsupported` /
  `file_not_found` / `file_too_large` / `files_disabled`), cross-user semantics and `tasks/resume`
  support. §5.15.2, `requirements.md` §11.1 and `tests/docs_endpoints_test.go` cross-reference and
  guard the contract.
- **Multimodal budget is now exact (v31-N1).** `modelContent` charges image `data:` URLs against
  the same 1 MiB budget as text and binary attachments, estimates encoded size before allocating
  so a 32 MiB shared image is never turned into a ~42.7 MB outbound string, and uses a
  `remaining`-based check so `used` can never overshoot the budget. Oversized parts are omitted
  with `[Further attachments omitted]`.
- **Inline size guard is reachable and honest (v31-N2).** `inlineAttachmentLimit` is aligned to
  700 KiB decoded bytes (reachable under the 1 MiB base64 wire cap), and an `/a2a` body above the
  wire cap returns `413 file_too_large` with `data.code` instead of `400 parse_error`.
- **Resume attachments in the console (v31-N4).** Both `resumeTask` call sites now pass built
  attachment parts, and both the single-call and chat resume areas render an `AttachmentPicker`.
- **Prune safeguards and console entry (v30-N2 / v30-N3).** `POST /api/registry-sources/{id}/prune`
  gained `dry_run` (preview candidate ids without deleting) and `confirm_all` (explicit opt-in for
  a 100%-churn payload; otherwise `409 prune_confirm_required`). Candidate lookup is scoped by
  `source_id` only, so records stranded by a namespace change are retired too. The Sources screen
  now offers Prune and Dry run actions with a preview-and-confirm flow.
- **Skills root symlink and runtime version fixes (v30-N1 / v27-N1 / v27-N2).** `SKILL.md`
  symlinks are resolved and checked against `AGENTHUB_SKILL_ROOT` so a manual cannot escape the
  root even when its directory is inside it. `/healthz` `runtimeVersions.targets` now lists every
  configured target (empty versions for targets that have not answered), `mixed` ignores stale
  values, and repeated unreachable-target warnings are deduplicated. The sidebar companion version
  line drops stacked opacity and uses `--text-2` / `--text-3` (≥ 4.5:1 fresh and stale in both
  themes), guarded by `web/tests/style.spec.js`.
- **Release notes synced (v30-N4).** `releasenotes_emoji.md` records both §32 (prune) and this
  section; all three release-note copies now match `docs/api.md` and `requirements.md`.
