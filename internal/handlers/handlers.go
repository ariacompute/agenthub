// Package handlers is the single route registry of agenthub: the A2A data
// plane, the /api control plane used by the console, /healthz and the static
// console itself.
package handlers

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/audit"
	"agenthub/internal/auth"
	"agenthub/internal/authz"
	"agenthub/internal/backup"
	"agenthub/internal/channels"
	"agenthub/internal/clientip"
	"agenthub/internal/computers"
	"agenthub/internal/config"
	"agenthub/internal/credentials"
	"agenthub/internal/files"
	"agenthub/internal/httputil"
	"agenthub/internal/hub"
	"agenthub/internal/knowledge"
	"agenthub/internal/registry"
	"agenthub/internal/router"
	"agenthub/internal/runtimeversions"
	"agenthub/internal/sandbox"
	"agenthub/internal/schedules"
	"agenthub/internal/store"
	"agenthub/internal/threads"

	"gorm.io/gorm"
)

// Deps is everything the HTTP layer needs.
type Deps struct {
	Cfg *config.Config
	Hub *hub.Hub
	Reg *registry.Registry
	Log *slog.Logger
	// DB is the optional PostgreSQL handle: it only feeds the readiness state
	// reported by /healthz. It stays nil in unit tests.
	DB *gorm.DB
	// Auth resolves sessions into identities and Authz turns an identity into
	// permissions. Both stay nil in unit tests, which keeps the open,
	// pre-identity behaviour: every caller is the dev principal.
	Auth  *auth.Service
	Authz *authz.Service
	// Backups is the checkpoint service. Without one the /api/backups/*
	// endpoints report the feature as disabled rather than failing: an
	// instance with no backup volume is a supported configuration.
	Backups *backup.Service
	// Sources is the upstream registry synchronisation service. It stays nil
	// when the instance does not federate any external catalogue, which is the
	// default and must keep working.
	Sources *registry.SourceService
	// Threads persists agentbuddy's collaboration threads. It is nil when the
	// instance has no database, in which case the /api/threads endpoints report
	// the feature as unavailable rather than panicking.
	Threads threads.Store
	// Channels persists the external messaging surfaces (Slack / Teams / Telegram
	// / SMS) bound to threads. It is nil when channels are disabled.
	Channels channels.Store
	// Speech transcribes audio to text (STT) and synthesises text to audio (TTS)
	// for the voice endpoint. It is nil only in unit tests; main injects
	// adapter.DefaultSpeech so the handler never depends on a package global.
	Speech adapter.Speech
	// Credentials seals console-entered model API keys and resolves stored keys
	// for probes. Nil in unit tests that only use environment-variable auth.
	Credentials *credentials.Service
	// Computers persists agent sandboxes (browser / shell / screen). Nil when the
	// feature is disabled, in which case the endpoints report it as unavailable.
	Computers computers.Store
	// Schedules persists proactive goals. Nil when disabled.
	Schedules schedules.Store
	// Knowledge persists RAG chunks (mock). Nil when disabled.
	Knowledge knowledge.Store
	// Files is the shared-file store: metadata plus a byte backend (local disk or
	// S3-compatible). It is always non-nil, because "no backend configured" is a
	// supported state the endpoints must report (files_disabled) rather than a
	// nil pointer to guard everywhere.
	Files *files.Service
	// Router is the scheduler: the single writer that turns triggers into
	// tickets and launches them as tasks. Nil when the feature is off, in which
	// case its endpoints answer 503 rather than 404 and the thread / channel
	// ingress keeps its previous direct-to-hub behaviour.
	Router *router.Service
	// Sandboxes is the execution-environment control plane: leases, the provider
	// catalogue and the node queue. Nil when the feature is off, in which case
	// its endpoints answer 503 feature_unavailable and the adapters fall back to
	// their pre-sandbox behaviour.
	//
	// The distinction matters to an operator: 503 here means "not wired in",
	// while sandbox_unsupported means "wired in, but this host cannot run the
	// configured provider".
	Sandboxes *sandbox.Service
	// Audit is the API audit trail: the middleware feeds it and /api/audit reads
	// it back. Nil disables both, which is what unit tests want.
	Audit *audit.Recorder
	// ClientIPResolver resolves trusted proxies for session addresses. main
	// builds it once and shares the very same instance with WrapWithAuditResolver,
	// so the login/OAuth hot path never re-parses the proxy list per request.
	// Nil keeps the previous behaviour (build from Cfg on demand) for unit tests
	// that construct Deps by hand.
	ClientIPResolver *clientip.Resolver
	// RuntimeVersions is the cached view of the versions actually running on
	// agent-cloud instances. Nil when polling is not configured, in which case
	// /healthz reports empty values and the console hides them.
	RuntimeVersions runtimeversions.Source
}

// sseKeepAlive is how often an open task/thread stream sends a comment frame.
// It is a variable only so a test can drive the keep-alive arm without waiting
// the shipping interval; the default is unchanged.
var sseKeepAlive = 15 * time.Second

// Register builds the router.
func Register(d Deps) http.Handler {
	mux := http.NewServeMux()

	// A2A data plane. Discovery stays public — an agent that has never logged
	// in must be able to find the hub — but it is answered for the caller's
	// identity when there is one, so a granted-only resource is not advertised
	// to the world.
	mux.HandleFunc("GET /.well-known/agent.json", d.identify(d.handleAgentCard))
	mux.HandleFunc("GET /a2a/agent-card", d.identify(d.handleAgentCard))
	mux.HandleFunc("POST /a2a", d.identify(d.handleJSONRPC))
	mux.HandleFunc("GET /a2a/stream", d.requirePermission(authz.PermTasksRead, d.handleA2AStream))

	// Audit trail. Reading what everybody did is its own permission, and the
	// verifier is listed before the wildcard so the literal wins.
	mux.HandleFunc("GET /api/audit", d.requirePermission(authz.PermAuditRead, d.handleListAudit))
	mux.HandleFunc("GET /api/audit/verify", d.requirePermission(authz.PermAuditRead, d.handleVerifyAudit))
	mux.HandleFunc("GET /api/audit/{id}", d.requirePermission(authz.PermAuditRead, d.handleGetAudit))

	// Identity. These are the only control plane routes an anonymous caller may
	// reach: without them nobody could obtain a session in the first place.
	mux.HandleFunc("GET /api/auth/config", d.handleAuthConfig)
	mux.HandleFunc("POST /api/auth/register", d.handleRegister)
	mux.HandleFunc("POST /api/auth/login", d.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", d.requireAuth(d.handleLogout))
	mux.HandleFunc("GET /api/auth/me", d.requireAuth(d.handleMe))
	mux.HandleFunc("GET /api/auth/sessions", d.requireAuth(d.handleListSessions))
	mux.HandleFunc("DELETE /api/auth/sessions/{id}", d.requireAuth(d.handleRevokeOwnSession))
	mux.HandleFunc("GET /api/auth/oauth/{provider}", d.handleOAuthStart)
	mux.HandleFunc("GET /api/auth/oauth/{provider}/callback", d.handleOAuthCallback)

	// Control plane (console): one permission per route instead of one shared
	// administrator token.
	mux.HandleFunc("GET /api/resources", d.requirePermission(authz.PermResourcesRead, d.handleListResources))
	mux.HandleFunc("POST /api/resources", d.requireResourceWriteOrSkillManual(d.handleCreateResource))
	// Batch read: the ids a page referenced, in one round trip. A literal segment
	// and a wildcard do not collide in Go's router, and "batch" is reserved rather
	// than an id nobody may use — an id that happens to be "batch" is still
	// reachable through the resources it lives in.
	mux.HandleFunc("POST /api/resources/batch", d.requirePermission(authz.PermResourcesRead, d.handleBatchGetResources))
	mux.HandleFunc("GET /api/resources/{id}", d.requirePermission(authz.PermResourcesRead, d.handleGetResource))
	// A skill's manual body lives at its endpoint, not in the record: an agent
	// runtime pulls the SKILL.md here instead of reading this container's disk.
	mux.HandleFunc("GET /api/resources/{id}/manual", d.requirePermission(authz.PermResourcesRead, d.handleResourceManual))
	mux.HandleFunc("PUT /api/resources/{id}", d.requirePermission(authz.PermResourcesWrite, d.handleUpdateResource))
	mux.HandleFunc("DELETE /api/resources/{id}", d.requirePermission(authz.PermResourcesWrite, d.handleDeleteResource))
	mux.HandleFunc("POST /api/resources/{id}/health", d.requirePermission(authz.PermResourcesWrite, d.handleResourceHealth))
	mux.HandleFunc("POST /api/resources/{id}/probe", d.requirePermission(authz.PermResourcesWrite, d.handleResourceProbe))
	// MCP tool discovery: an agent runtime reads this before registering the
	// server's tools with its model, so schemas stay accurate.
	mux.HandleFunc("GET /api/resources/{id}/mcp/tools", d.requirePermission(authz.PermResourcesRead, d.handleResourceMCPTools))
	// Curation: submitting, approving, rejecting or deprecating one record is a
	// decision about what everybody may find, so it is not resources:write.
	mux.HandleFunc("POST /api/resources/{id}/status", d.requirePermission(authz.PermRegistryCurate, d.handleSetResourceStatus))
	// Ability distribution for kind=agent records: GET is what an agent pulls,
	// POST is the operator pushing the same package as a task. Reading is enough
	// to pull, but delivering work to somebody's agent is a write.
	mux.HandleFunc("GET /api/resources/{id}/distribution", d.requirePermission(authz.PermResourcesRead, d.handleGetResourceDistribution))
	mux.HandleFunc("POST /api/resources/{id}/distribution", d.requirePermission(authz.PermResourcesWrite, d.handlePushResourceDistribution))

	// Registry namespaces and the curator's queue.
	mux.HandleFunc("GET /api/registries", d.requirePermission(authz.PermRegistriesManage, d.handleListNamespaces))
	mux.HandleFunc("POST /api/registries", d.requirePermission(authz.PermRegistriesManage, d.handleCreateNamespace))
	mux.HandleFunc("PUT /api/registries/{id}", d.requirePermission(authz.PermRegistriesManage, d.handleUpdateNamespace))
	mux.HandleFunc("DELETE /api/registries/{id}", d.requirePermission(authz.PermRegistriesManage, d.handleDeleteNamespace))
	mux.HandleFunc("GET /api/registries/approvals", d.requirePermission(authz.PermRegistryCurate, d.handleListApprovals))

	// Upstream registries and their synchronisation.
	mux.HandleFunc("GET /api/registry-sources", d.requirePermission(authz.PermSourcesManage, d.handleListSources))
	mux.HandleFunc("POST /api/registry-sources", d.requirePermission(authz.PermSourcesManage, d.handleCreateSource))
	mux.HandleFunc("PUT /api/registry-sources/{id}", d.requirePermission(authz.PermSourcesManage, d.handleUpdateSource))
	mux.HandleFunc("DELETE /api/registry-sources/{id}", d.requirePermission(authz.PermSourcesManage, d.handleDeleteSource))
	mux.HandleFunc("POST /api/registry-sources/{id}/sync", d.requirePermission(authz.PermSourcesManage, d.handleSyncSource))
	mux.HandleFunc("POST /api/registry-sources/{id}/prune", d.requirePermission(authz.PermSourcesManage, d.handlePruneSource))

	mux.HandleFunc("GET /api/tasks", d.requirePermission(authz.PermTasksRead, d.handleListTasks))
	mux.HandleFunc("GET /api/tasks/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetTask))
	mux.HandleFunc("GET /api/tasks/{id}/spans", d.requirePermission(authz.PermTasksRead, d.handleTaskSpans))
	mux.HandleFunc("GET /api/tasks/{id}/events", d.requirePermission(authz.PermTasksRead, d.handleTaskEventStream))
	mux.HandleFunc("POST /api/tasks/{id}/cancel", d.requirePermission(authz.PermTasksWrite, d.handleCancelTask))
	mux.HandleFunc("POST /api/tasks/{id}/resume", d.requirePermission(authz.PermTasksWrite, d.handleResumeTask))
	// Clearing history, not running anything: it deletes the finished records of
	// the caller and keeps the live runs (see handleClearTasks).
	mux.HandleFunc("DELETE /api/tasks", d.requirePermission(authz.PermTasksWrite, d.handleClearTasks))

	mux.HandleFunc("GET /api/export/mcp", d.requirePermission(authz.PermResourcesRead, d.handleExportMCP))
	mux.HandleFunc("GET /api/export/agent-card", d.requirePermission(authz.PermResourcesRead, d.handleExportAgentCard))

	// agentbuddy: the unified workspace and multi-agent collaboration threads.
	// Read routes hang off resources/tasks permissions so an operator does not
	// grant anything new to let the desktop client in.
	mux.HandleFunc("GET /api/workspace", d.requirePermission(authz.PermResourcesRead, d.handleWorkspace))
	mux.HandleFunc("GET /api/threads", d.requirePermission(authz.PermTasksRead, d.handleListThreads))
	mux.HandleFunc("POST /api/threads", d.requirePermission(authz.PermTasksWrite, d.handleCreateThread))
	mux.HandleFunc("GET /api/threads/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetThread))
	mux.HandleFunc("DELETE /api/threads/{id}", d.requirePermission(authz.PermTasksWrite, d.handleDeleteThread))
	mux.HandleFunc("POST /api/threads/{id}/messages", d.requirePermission(authz.PermTasksWrite, d.handlePostThreadMessage))
	mux.HandleFunc("DELETE /api/threads/{id}/messages", d.requirePermission(authz.PermTasksWrite, d.handleClearThreadMessages))
	mux.HandleFunc("GET /api/threads/{id}/events", d.requirePermission(authz.PermTasksRead, d.handleThreadEventStream))

	// Channels: external messaging surfaces (Slack / Teams / Telegram / SMS) bound
	// to a thread.
	mux.HandleFunc("GET /api/channels", d.requirePermission(authz.PermTasksRead, d.handleListChannels))
	mux.HandleFunc("POST /api/channels", d.requirePermission(authz.PermTasksWrite, d.handleCreateChannel))
	mux.HandleFunc("GET /api/channels/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetChannel))
	mux.HandleFunc("PUT /api/channels/{id}", d.requirePermission(authz.PermTasksWrite, d.handleUpdateChannel))
	mux.HandleFunc("DELETE /api/channels/{id}", d.requirePermission(authz.PermTasksWrite, d.handleDeleteChannel))
	mux.HandleFunc("GET /api/channels/{id}/deliveries", d.requirePermission(authz.PermTasksRead, d.handleListDeliveries))
	// Public inbound webhook. No session: the platform signs with the channel's
	// secret, verified against the env var named in signing_key_env.
	mux.HandleFunc("POST /api/channels/{id}/webhook", d.handleChannelWebhook)
	mux.HandleFunc("POST /api/channels/{id}/deliver", d.requirePermission(authz.PermTasksWrite, d.handleDeliverChannel))
	// Retry re-sends one outbound receipt that never left, updating it in place
	// so the console keeps a single line per message (F6.2).
	mux.HandleFunc("POST /api/channels/{id}/deliveries/{did}/retry", d.requirePermission(authz.PermTasksWrite, d.handleRetryDelivery))

	// Connectors: external applications invoking a kind=mcp resource, with a
	// per-resource policy that may require a human approval (HITL).
	mux.HandleFunc("GET /api/connectors", d.requirePermission(authz.PermResourcesRead, d.handleListConnectors))
	mux.HandleFunc("PUT /api/connectors/{id}/policy", d.requirePermission(authz.PermResourcesWrite, d.handlePutConnectorPolicy))
	mux.HandleFunc("GET /api/connectors/{id}/actions", d.requirePermission(authz.PermResourcesRead, d.handleListConnectorActions))
	mux.HandleFunc("POST /api/connectors/{id}/actions", d.requirePermission(authz.PermResourcesWrite, d.handleConnectorAction))
	// The "ask first" queue. It is derived from the parked tasks rather than
	// stored separately, so an approval cannot exist as a row without a task
	// behind it. Read and write hang off tasks permissions: approving is running
	// work, the same act as sending a message.
	mux.HandleFunc("GET /api/connectors/approvals", d.requirePermission(authz.PermTasksRead, d.handleListConnectorApprovals))
	mux.HandleFunc("POST /api/connectors/approvals/{id}/approve", d.requirePermission(authz.PermTasksWrite, d.handleApproveConnectorAction))
	mux.HandleFunc("POST /api/connectors/approvals/{id}/reject", d.requirePermission(authz.PermTasksWrite, d.handleRejectConnectorAction))

	// F11: Agent computers — per-agent sandboxes (browser / shell / screen) the
	// console may attach to. Read/write hang off resources permissions.
	mux.HandleFunc("GET /api/computers", d.requirePermission(authz.PermResourcesRead, d.handleListComputers))
	mux.HandleFunc("POST /api/computers", d.requirePermission(authz.PermResourcesWrite, d.handleCreateComputer))
	mux.HandleFunc("GET /api/computers/{id}", d.requirePermission(authz.PermResourcesRead, d.handleGetComputer))
	// Deleting a computer terminates the lease behind it first: the row is the
	// console's card, the lease is the environment, and the environment is what
	// must not be left running.
	mux.HandleFunc("DELETE /api/computers/{id}", d.requirePermission(authz.PermResourcesWrite, d.handleDeleteComputer))

	// F13: proactive goals / schedules. Read/write hang off tasks permissions.
	mux.HandleFunc("GET /api/schedules", d.requirePermission(authz.PermTasksRead, d.handleListSchedules))
	mux.HandleFunc("POST /api/schedules", d.requirePermission(authz.PermTasksWrite, d.handleCreateSchedule))
	mux.HandleFunc("GET /api/schedules/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetSchedule))
	mux.HandleFunc("PUT /api/schedules/{id}", d.requirePermission(authz.PermTasksWrite, d.handleUpdateSchedule))
	mux.HandleFunc("DELETE /api/schedules/{id}", d.requirePermission(authz.PermTasksWrite, d.handleDeleteSchedule))
	// Running a goal now goes through the router, so the manual firing and the
	// cron firing produce the same trigger, ticket and trace.
	mux.HandleFunc("POST /api/schedules/{id}/run", d.requirePermission(authz.PermTasksWrite, d.handleRunSchedule))

	// The scheduler: triggers in, tickets out, and the water level in between.
	// Read hangs off tasks:read and write off tasks:write, the same pair the
	// schedule endpoints use: scheduling is a way of running tasks.
	mux.HandleFunc("GET /api/router/stats", d.requirePermission(authz.PermTasksRead, d.handleRouterStats))
	mux.HandleFunc("GET /api/router/triggers", d.requirePermission(authz.PermTasksRead, d.handleListRouterTriggers))
	mux.HandleFunc("POST /api/router/triggers", d.requirePermission(authz.PermTasksWrite, d.handleCreateRouterTrigger))
	mux.HandleFunc("GET /api/router/triggers/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetRouterTrigger))
	mux.HandleFunc("GET /api/router/tickets", d.requirePermission(authz.PermTasksRead, d.handleListRouterTickets))
	mux.HandleFunc("GET /api/router/tickets/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetRouterTicket))
	mux.HandleFunc("POST /api/router/tickets/{id}/cancel", d.requirePermission(authz.PermTasksWrite, d.handleCancelRouterTicket))
	mux.HandleFunc("POST /api/router/tickets/{id}/handback", d.requirePermission(authz.PermTasksWrite, d.handleHandbackRouterTrigger))
	mux.HandleFunc("DELETE /api/router/threads/{id}/subscription", d.requirePermission(authz.PermTasksWrite, d.handleDropRouterSubscription))
	mux.HandleFunc("GET /api/router/policies", d.requirePermission(authz.PermTasksRead, d.handleListRouterPolicies))
	mux.HandleFunc("PUT /api/router/policies/{source}", d.requirePermission(authz.PermTasksWrite, d.handleSaveRouterPolicy))
	mux.HandleFunc("POST /api/router/passes", d.requirePermission(authz.PermTasksWrite, d.handleKickRouterPass))
	mux.HandleFunc("GET /api/router/events", d.requirePermission(authz.PermTasksRead, d.handleRouterEvents))

	// Execution environments (sandboxes). A lease is the unit an operator looks
	// at: which environment exists, who owns it, when it expires and what ran
	// inside it. Read/write hang off resources permissions, the same pair the
	// computers surface uses, because a sandbox is where a resource runs.
	mux.HandleFunc("GET /api/sandboxes", d.requirePermission(authz.PermResourcesRead, d.handleListSandboxes))
	mux.HandleFunc("GET /api/sandboxes/stats", d.requirePermission(authz.PermResourcesRead, d.handleSandboxStats))
	mux.HandleFunc("GET /api/sandboxes/events", d.requirePermission(authz.PermResourcesRead, d.handleSandboxEvents))
	mux.HandleFunc("GET /api/sandboxes/{id}", d.requirePermission(authz.PermResourcesRead, d.handleGetSandbox))
	// The try-it path is a direct execution, not a routed task: opening a ticket
	// for a manual probe would pollute the scheduler's statistics.
	mux.HandleFunc("POST /api/sandboxes/{id}/exec", d.requirePermission(authz.PermResourcesWrite, d.handleExecSandbox))
	mux.HandleFunc("POST /api/sandboxes/{id}/renew", d.requirePermission(authz.PermResourcesWrite, d.handleRenewSandbox))
	mux.HandleFunc("DELETE /api/sandboxes/{id}", d.requirePermission(authz.PermResourcesWrite, d.handleTerminateSandbox))

	// The provider catalogue: which isolation layers this instance knows about,
	// and which of them can actually run here.
	mux.HandleFunc("GET /api/sandbox-providers", d.requirePermission(authz.PermResourcesRead, d.handleListSandboxProviders))
	mux.HandleFunc("POST /api/sandbox-providers/refresh", d.requirePermission(authz.PermResourcesWrite, d.handleRefreshSandboxProviders))

	// Execution nodes: a desktop (agentbuddy) that runs commands on its own
	// machine on this instance's behalf. Enrollment and revocation are an
	// operator act (resources:write). The node protocol itself — heartbeat,
	// long poll, result report — authenticates with the node's own API key and
	// needs tasks:write, the same permission that lets it run work; there is no
	// separate node credential to issue or rotate.
	mux.HandleFunc("GET /api/sandbox-nodes", d.requirePermission(authz.PermResourcesRead, d.handleListSandboxNodes))
	mux.HandleFunc("POST /api/sandbox-nodes", d.requirePermission(authz.PermResourcesWrite, d.handleRegisterSandboxNode))
	mux.HandleFunc("DELETE /api/sandbox-nodes/{id}", d.requirePermission(authz.PermResourcesWrite, d.handleRemoveSandboxNode))
	mux.HandleFunc("POST /api/sandbox-nodes/{id}/heartbeat", d.requirePermission(authz.PermTasksWrite, d.handleNodeHeartbeat))
	// The long poll and the result report are the node protocol itself: one
	// parked GET, one POST per job, no session state on either side.
	mux.HandleFunc("GET /api/sandbox-nodes/{id}/jobs", d.requirePermission(authz.PermTasksWrite, d.handleClaimNodeJob))
	mux.HandleFunc("POST /api/sandbox-nodes/{id}/jobs/{job}", d.requirePermission(authz.PermTasksWrite, d.handleReportNodeJob))

	// F14: knowledge — mock RAG retrieval over stored chunks, plus the ingestion
	// surface each persona's knowledge_ref reads from.
	mux.HandleFunc("GET /api/knowledge", d.requirePermission(authz.PermResourcesRead, d.handleListKnowledge))
	mux.HandleFunc("POST /api/knowledge", d.requirePermission(authz.PermResourcesWrite, d.handleCreateKnowledge))
	mux.HandleFunc("DELETE /api/knowledge/{id}", d.requirePermission(authz.PermResourcesWrite, d.handleDeleteKnowledge))

	// Voice: a recorded clip is transcribed server side and forwarded into the thread.
	mux.HandleFunc("POST /api/threads/{id}/audio", d.requirePermission(authz.PermTasksWrite, d.handleThreadAudio))

	// Shared files: bytes a person uploads and can hand to an agent later. The
	// bytes live behind a backend (local disk by default, S3-compatible on
	// request); this surface is the same either way. Read/write hang off tasks
	// permissions, the pair the thread and channel surfaces use, because a shared
	// file is context for a task.
	mux.HandleFunc("GET /api/files", d.requirePermission(authz.PermTasksRead, d.handleListFiles))
	mux.HandleFunc("POST /api/files", d.requirePermission(authz.PermTasksWrite, d.handleUploadFile))
	mux.HandleFunc("GET /api/files/{id}", d.requirePermission(authz.PermTasksRead, d.handleGetFile))
	// The download route serves bytes, not JSON: no Accept negotiation, no
	// envelope, and Range support so a large upload can be resumed.
	mux.HandleFunc("GET /api/files/{id}/content", d.requirePermission(authz.PermTasksRead, d.handleDownloadFile))
	mux.HandleFunc("DELETE /api/files/{id}", d.requirePermission(authz.PermTasksWrite, d.handleDeleteFile))

	// Administration: users, groups, roles, permissions and resource grants.
	mux.HandleFunc("GET /api/users", d.requirePermission(authz.PermUsersManage, d.handleListUsers))
	mux.HandleFunc("POST /api/users", d.requirePermission(authz.PermUsersManage, d.handleCreateUser))
	mux.HandleFunc("GET /api/users/{id}", d.requirePermission(authz.PermUsersManage, d.handleGetUser))
	mux.HandleFunc("PUT /api/users/{id}", d.requirePermission(authz.PermUsersManage, d.handleUpdateUser))
	mux.HandleFunc("DELETE /api/users/{id}", d.requirePermission(authz.PermUsersManage, d.handleDeleteUser))
	mux.HandleFunc("DELETE /api/users/{id}/sessions", d.requirePermission(authz.PermSessionsManage, d.handleRevokeUserSessions))

	mux.HandleFunc("GET /api/permissions", d.requirePermission(authz.PermRolesManage, d.handleListPermissions))
	mux.HandleFunc("GET /api/roles", d.requirePermission(authz.PermRolesManage, d.handleListRoles))
	mux.HandleFunc("POST /api/roles", d.requirePermission(authz.PermRolesManage, d.handleCreateRole))
	mux.HandleFunc("PUT /api/roles/{id}", d.requirePermission(authz.PermRolesManage, d.handleUpdateRole))
	mux.HandleFunc("DELETE /api/roles/{id}", d.requirePermission(authz.PermRolesManage, d.handleDeleteRole))

	mux.HandleFunc("GET /api/groups", d.requirePermission(authz.PermRolesManage, d.handleListGroups))
	mux.HandleFunc("POST /api/groups", d.requirePermission(authz.PermRolesManage, d.handleCreateGroup))
	mux.HandleFunc("PUT /api/groups/{id}", d.requirePermission(authz.PermRolesManage, d.handleUpdateGroup))
	mux.HandleFunc("DELETE /api/groups/{id}", d.requirePermission(authz.PermRolesManage, d.handleDeleteGroup))

	mux.HandleFunc("GET /api/grants", d.requirePermission(authz.PermGrantsManage, d.handleListGrants))
	mux.HandleFunc("POST /api/grants", d.requirePermission(authz.PermGrantsManage, d.handleCreateGrant))
	mux.HandleFunc("DELETE /api/grants/{id}", d.requirePermission(authz.PermGrantsManage, d.handleDeleteGrant))

	// Database checkpoints. One permission covers all of them: taking a
	// checkpoint, downloading one, deleting one and restoring the database are
	// the same level of trust in the same operator.
	mux.HandleFunc("GET /api/backups", d.requirePermission(authz.PermBackupsManage, d.handleListBackups))
	mux.HandleFunc("POST /api/backups", d.requirePermission(authz.PermBackupsManage, d.handleCreateBackup))
	mux.HandleFunc("GET /api/backups/schedule", d.requirePermission(authz.PermBackupsManage, d.handleGetBackupSchedule))
	mux.HandleFunc("PUT /api/backups/schedule", d.requirePermission(authz.PermBackupsManage, d.handleSaveBackupSchedule))
	mux.HandleFunc("GET /api/backups/{id}", d.requirePermission(authz.PermBackupsManage, d.handleGetBackup))
	mux.HandleFunc("DELETE /api/backups/{id}", d.requirePermission(authz.PermBackupsManage, d.handleDeleteBackup))
	mux.HandleFunc("GET /api/backups/{id}/download", d.requirePermission(authz.PermBackupsManage, d.handleDownloadBackup))
	mux.HandleFunc("POST /api/backups/{id}/restore", d.requirePermission(authz.PermBackupsManage, d.handleRestoreBackup))

	// API keys. Any signed-in user may manage their own keys; apikeys:manage may
	// list and act on everyone's. The list/create routes branch on that inside the
	// handler (own vs all is the same endpoint with a different scope), so the
	// permission is not on the route itself.
	mux.HandleFunc("GET /api/api-keys", d.requireAuth(d.handleListAPIKeys))
	mux.HandleFunc("POST /api/api-keys", d.requireAuth(d.handleCreateAPIKey))
	mux.HandleFunc("GET /api/api-keys/{id}", d.requireAuth(d.handleGetAPIKey))
	mux.HandleFunc("PUT /api/api-keys/{id}", d.requireAuth(d.handleUpdateAPIKey))
	mux.HandleFunc("DELETE /api/api-keys/{id}", d.requireAuth(d.handleRevokeAPIKey))

	// Operations.
	mux.HandleFunc("GET /healthz", d.identify(d.handleHealthz))

	// Console (built by `make web-build`), served last so it never shadows API routes.
	mux.Handle("/", d.staticOrIndex())

	return mux
}

// baseURL reconstructs the public origin used inside the Agent Card.
func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// staticOrIndex serves the console bundle, falling back to index.html so the
// Vue router can own client side paths.
func (d Deps) staticOrIndex() http.Handler {
	dir := d.Cfg.StaticDir
	if dir == "" {
		dir = "./backend/static"
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httputil.WriteError(w, http.StatusNotFound, httputil.CodeNotFound)
		})
	}
	fs := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			fs.ServeHTTP(w, r)
			return
		}
		clean := strings.TrimPrefix(filepath.Clean(r.URL.Path), "/")
		if clean == "" || strings.HasPrefix(clean, "..") {
			fs.ServeHTTP(w, r)
			return
		}
		if _, err := os.Stat(filepath.Join(dir, clean)); err == nil {
			fs.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
}

// healthRuntimeVersion is one cached agent-cloud runtime version answer.
type healthRuntimeVersion struct {
	AgentVersion string `json:"agentVersion"`
	DshVersion   string `json:"dshVersion"`
	UpdatedAt    string `json:"updatedAt"`
	Stale        bool   `json:"stale"`
}

// healthRuntimeVersions carries freshness, disagreement and per-target values
// so callers can tell a fresh single answer from a stale or mixed fleet.
type healthRuntimeVersions struct {
	UpdatedAt string                          `json:"updatedAt"`
	Stale     bool                            `json:"stale"`
	Mixed     bool                            `json:"mixed"`
	Targets   map[string]healthRuntimeVersion `json:"targets"`
}

// healthResponse is the /healthz payload: fields and enums only, never prose.
type healthResponse struct {
	Status          string                `json:"status"`
	Version         string                `json:"version"`
	Commit          string                `json:"commit"`
	BuildNote       string                `json:"buildNote"`
	AgentVersion    string                `json:"agentVersion"`
	DshVersion      string                `json:"dshVersion"`
	UpdatedAt       string                `json:"updatedAt"`
	Stale           bool                  `json:"stale"`
	Mixed           bool                  `json:"mixed"`
	RuntimeVersions healthRuntimeVersions `json:"runtimeVersions"`
	ProtocolVersion string                `json:"protocolVersion"`
	Env             string                `json:"env"`
	Mode            string                `json:"mode"`
	Resources       map[string]int        `json:"resources"`
	Health          map[string]int        `json:"health"`
	Tasks           int                   `json:"tasks"`
	Methods         []string              `json:"methods"`
	LegacyMethods   bool                  `json:"legacyMethods"`
	PushEnabled     bool                  `json:"pushEnabled"`
	Auth            string                `json:"auth"`
	Database        string                `json:"database"`
}

// Database state enum reported by /healthz.
const (
	dbStateUp      = "up"
	dbStateDown    = "down"
	dbStateUnknown = "unknown"
)

func formatRuntimeVersionTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (d Deps) handleHealthz(w http.ResponseWriter, r *http.Request) {
	// session | anonymous | disabled: whether this caller is logged in, and
	// whether identities are configured at all.
	auth := "anonymous"
	if d.Auth == nil {
		auth = "disabled"
	} else if p := PrincipalFrom(r); p != nil && !p.Anonymous() {
		auth = "session"
	}
	status := http.StatusOK
	db := dbStateUnknown
	if d.DB != nil {
		if err := store.Ping(d.DB); err == nil {
			db = dbStateUp
		} else {
			db = dbStateDown
			status = http.StatusServiceUnavailable
			slog.Warn("healthz: database ping failed", "error", err)
		}
	}
	versions := runtimeversions.Snapshot{}
	targetVersions := map[string]runtimeversions.Snapshot{}
	if d.RuntimeVersions != nil {
		versions = d.RuntimeVersions.Snapshot()
		if sources, ok := d.RuntimeVersions.(runtimeversions.TargetSource); ok {
			targetVersions = sources.TargetSnapshots()
		}
	}
	healthVersions := healthRuntimeVersions{
		UpdatedAt: formatRuntimeVersionTime(versions.UpdatedAt),
		Stale:     versions.Stale,
		Mixed:     versions.Mixed,
		Targets:   make(map[string]healthRuntimeVersion, len(targetVersions)),
	}
	for target, snap := range targetVersions {
		healthVersions.Targets[target] = healthRuntimeVersion{
			AgentVersion: snap.AgentVersion,
			DshVersion:   snap.DshVersion,
			UpdatedAt:    formatRuntimeVersionTime(snap.UpdatedAt),
			Stale:        snap.Stale,
		}
	}
	httputil.WriteJSON(w, status, healthResponse{
		Status:          "ok",
		Version:         config.Version,
		Commit:          config.Commit,
		BuildNote:       config.BuildNote(),
		AgentVersion:    versions.AgentVersion,
		DshVersion:      versions.DshVersion,
		UpdatedAt:       healthVersions.UpdatedAt,
		Stale:           healthVersions.Stale,
		Mixed:           healthVersions.Mixed,
		RuntimeVersions: healthVersions,
		ProtocolVersion: config.ProtocolVersion,
		Env:             d.Cfg.Env,
		Mode:            "mock",
		Resources:       d.Reg.CountsByKind(),
		Health:          d.Reg.HealthCounts(),
		Tasks:           len(d.Hub.Store().List(r.Context())),
		Methods:         a2a.Methods,
		LegacyMethods:   d.Cfg.LegacyMethods,
		PushEnabled:     d.Cfg.PushEnabled,
		Auth:            auth,
		Database:        db,
	})
}
