// Package config loads agenthub configuration from the environment.
//
// Every knob has a documented default and the whole set is validated before the
// server starts: a broken configuration fails fast instead of silently
// degrading at runtime.
package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agenthub/internal/adapter"
	"agenthub/internal/auth"
	"agenthub/internal/backup"
	"agenthub/internal/clientip"
	"agenthub/internal/dshreclaim"
	"agenthub/internal/files"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

// RouterAssessRule and RouterAssessModel are the two semantic layer modes of the
// scheduler. "rule" is offline and deterministic; "model" adds a model resource
// that classifies the triggers the rules deliberately leave open.
const (
	RouterAssessRule  = "rule"
	RouterAssessModel = "model"
)

// auditRetentionDefault is how long an audit row survives unless
// AGENTHUB_AUDIT_RETENTION says otherwise: 180 days, the six months the AI call
// audit retention baseline requires. It is one constant because Load and
// Validate both need the default, and two copies drift.
const auditRetentionDefault = 180 * 24 * time.Hour

// The two states of AGENTHUB_RLS.
const (
	// RLSModeEnforce keeps PostgreSQL row level security binding. It is the
	// default: forgetting the variable must never widen what a session sees.
	RLSModeEnforce = "enforce"
	// RLSModeOff relaxes the policies by connecting with app.system=on. It
	// exists for a local sqlite-less box and for tests, and is refused in
	// production unless the operator also sets AGENTHUB_RLS_ACK=1.
	RLSModeOff = "off"
)

// Version is the agenthub release reported by /healthz and the Agent Card. It
// carries the git tag verbatim, prefix included ("v0.2.0").
//
// It is a var, not a const, so the build can stamp the real release from git:
//
//	go build -ldflags "-X agenthub/internal/config.Version=$(git describe --tags --abbrev=0 --always)"
//
// The fallback is a dev sentinel on purpose: an unstamped build must be obvious
// in /healthz rather than silently claiming a release number it never was.
var Version = "dev"

// Commit is the seven character git revision the binary was built from; the
// console renders it next to Version as "v0.2.0@1a2b3c4". Stamped the same way
// as Version, and likewise a var so the linker can overwrite it.
var Commit = "unknown"

// Distance is how many commits the build sits after the tag in Version: "0"
// means the build is exactly at the tag. Combined with Version and Commit it
// tells you whether a binary is a release or an unreleased point in history.
var Distance = "0"

// Dirty is "true" when the working tree had uncommitted changes at build time,
// so a binary can never be mistaken for a reproducible release.
var Dirty = "false"

// ProtocolVersion is the A2A revision implemented by internal/a2a. It tracks the
// protocol, not the build, so it is never stamped and stays a const.
const ProtocolVersion = "1.0.0"

// Build returns the "version@commit" string the console and logs show, e.g.
// "v0.2.0@1a2b3c4". It degrades to the version alone when the build carried no
// commit, so an unstamped binary never renders a misleading "…@unknown".
func Build() string {
	if Commit == "" || Commit == "unknown" {
		return Version
	}
	return Version + "@" + Commit
}

// BuildNote summarises how far a build diverges from its tag: "" when the build
// sits exactly on a clean tag, otherwise "+<n>" for the commits since the tag
// and/or "dirty", e.g. "+2 dirty". The console appends it to Build() so an
// unreleased or locally modified build is visible at a glance.
func BuildNote() string {
	parts := make([]string, 0, 2)
	if Distance != "" && Distance != "0" {
		parts = append(parts, "+"+Distance)
	}
	if Dirty == "true" {
		parts = append(parts, "dirty")
	}
	return strings.Join(parts, " ")
}

// Config is the fully validated runtime configuration.
type Config struct {
	HTTPPort  string
	Env       string
	StaticDir string
	// SkillRoot bounds file:// skill endpoints (AGENTHUB_SKILL_ROOT). Empty
	// keeps the historical host-wide trust boundary; when set, every file://
	// skill endpoint must resolve inside this directory.
	SkillRoot string
	// Identity: the bootstrap administrator is the only account that exists
	// before someone registers, and .env is how an operator seeds it.
	BootstrapAdminEmail    string
	BootstrapAdminPassword string
	BootstrapAdminName     string
	// Session lifetime and whether the session cookie may only travel over
	// https.
	SessionTTL   time.Duration
	CookieSecure bool
	// PublicBaseURL is the externally visible origin, used to build the OAuth
	// redirect URI. Empty falls back to the request host at redirect time.
	PublicBaseURL string
	// TrustedProxies lists the reverse proxy IPs/CIDRs whose X-Forwarded-For
	// header may be trusted to name the client. Empty (the default) ignores the
	// header entirely: a directly connected caller can never rotate its rate
	// limit bucket or claim the loopback exemption through a forged header.
	TrustedProxies []string
	DatabaseURL    string
	// MigrateDatabaseURL is the connection used for DDL. It should be a role
	// that owns the schema, while DatabaseURL is a DML-only role with no
	// BYPASSRLS. When empty, migrations reuse DatabaseURL (and the startup log
	// warns, because row level security is weaker that way).
	MigrateDatabaseURL string
	// RLSMode is "enforce" (default) or "off". Off appends
	// `options=-c app.system=on` to the DSN, which makes every policy pass, and
	// is refused in production unless AGENTHUB_RLS_ACK=1 says the operator
	// meant it.
	RLSMode string
	// RLSAcknowledged records AGENTHUB_RLS_ACK, the explicit opt-out that lets
	// a production instance run with RLS off.
	RLSAcknowledged bool
	// API audit trail. On by default: an audit switch that has to be found is
	// an audit trail nobody has when they need it. The queue and the batch are
	// tuned only for throughput.
	AuditEnabled   bool
	AuditRetention time.Duration
	AuditQueue     int
	AuditBatch     int
	// SeedDemo inserts the five demo resources at startup. It is off by
	// default: an instance should start with whatever the operator registers,
	// not with sample rows nobody asked for. Turn it on for a local walkthrough
	// or for the e2e suite, which prefers those resources.
	SeedDemo        bool
	LegacyMethods   bool
	MaxParallel     int
	CLITimeout      time.Duration
	CLIAllowlist    []string
	AgentTimeout    time.Duration
	MaxOutputBytes  int
	EventBuffer     int
	PushEnabled     bool
	PushRecordLimit int
	// EncryptionKey, when set, isolates static-at-rest encryption (any future
	// PII or provider secret columns) from the rest of the system. It is read
	// from the environment only and never persisted. Production requires it to be
	// at least 32 bytes; when empty a dev-only key is derived with a warning.
	EncryptionKey string
	// PushSecret, when set, enables signed A2A push callbacks: the outgoing
	// payload is HMAC-SHA256 signed and carries a timestamp + nonce so the
	// receiver can verify authenticity, freshness and replay. It is never
	// persisted and should be a strong, randomly generated value shared only
	// with the callback peer.
	PushSecret string
	// Database checkpoints. BackupDir empty means the feature is off: no
	// directory, no files, and the console says so. The rest are only the
	// initial policy — the console edits the schedule afterwards and it is
	// persisted, so a restart does not reset an operator's choice.
	BackupDir       string
	BackupMode      string
	BackupInterval  time.Duration
	BackupDailyTime string
	BackupTimezone  string
	BackupCron      string
	BackupKeepLast  int
	BackupMaxAge    int
	// Upstream registry synchronisation.
	//
	// RegistrySyncEnabled starts the background puller; the console can still
	// trigger a source by hand when it is off, which is the default posture
	// most deployments want.
	RegistrySyncEnabled bool
	// RegistrySyncInterval is how often the background puller runs. It is a
	// plain interval rather than a per-source cron: a schedule on a source is
	// honoured by the puller, and an instance with one policy is easier to
	// reason about than one timer per source.
	RegistrySyncInterval time.Duration
	// RegistrySyncFixture forces every source onto the offline client, whatever
	// the source itself says. It is the air-gapped switch: no agenthub process
	// opens a connection to an upstream registry while it is on.
	RegistrySyncFixture bool
	// ModelRouterMode is the provider mode a model resource defaults to when it
	// declares none: "mock" keeps an instance without credentials usable.
	ModelRouterMode string
	// OAuth providers. A provider without credentials is simply absent from the
	// login page, so an instance without any of them stays self contained.
	OAuth auth.OAuthConfig
	// ChannelsEnabled gates the /api/channels* endpoints. Off by default so an
	// instance that has not configured signing secrets does not expose a public
	// webhook surface.
	ChannelsEnabled bool
	// SpeechMode selects the voice backend: "mock" (offline deterministic) or
	// "openai_compatible" (a real audio endpoint). The mock stays the default
	// so an instance without credentials is fully usable.
	SpeechMode string
	// AudioMaxBytes caps the per-request audio upload for POST /api/threads/{id}/audio.
	AudioMaxBytes int
	// SpeechEndpoint is the OpenAI compatible audio base URL. Empty keeps the
	// mock even when SpeechMode asks for a real provider: a missing endpoint is
	// a degraded deployment, not a reason to reject every voice note.
	SpeechEndpoint string
	// SpeechAPIKeyEnv names the environment variable holding the provider key;
	// the secret itself is never stored in Config.
	SpeechAPIKeyEnv string
	SpeechSTTModel  string
	SpeechTTSModel  string
	SpeechTimeout   time.Duration
	// SpeechEgressAllowlist relaxes the SSRF blocklist for the declared audio
	// endpoint only (for example a loopback bridge on a trusted host).
	SpeechEgressAllowlist []string

	// Shared files. FilesStore is "off" by default and that is deliberate: an
	// instance must not begin accepting uploads merely because it was upgraded.
	// "local" writes to FilesDir; "s3" talks to an S3-compatible store (RustFS,
	// MinIO, AWS) whose credentials are named by environment variable, never
	// inlined — the same rule the model providers follow with api_key_env.
	FilesStore          string
	FilesDir            string
	FilesMaxBytes       int64
	FilesS3Endpoint     string
	FilesS3Bucket       string
	FilesS3Region       string
	FilesS3PathStyle    bool
	FilesS3AccessKeyEnv string
	FilesS3SecretKeyEnv string

	// The scheduler (router). It is off by default: an instance that has not
	// decided which worker a trigger should run on must not start opening tasks
	// by itself. Turning it on is one switch, and every other value below has a
	// working default.
	RouterEnabled bool
	// RouterInterval is the beat: how often the engine looks for due triggers.
	RouterInterval time.Duration
	// RouterBatchMax caps how many triggers one evaluation decides at once. It is
	// the batching knob: larger means fewer, bigger model calls.
	RouterBatchMax int
	// RouterMaxTickets bounds concurrent worker runs; a ticket beyond the bound
	// waits for a later beat instead of piling up a goroutine.
	RouterMaxTickets int
	// RouterMaxAttempts is the retry budget before a ticket is closed as failed.
	RouterMaxAttempts int
	// RouterAssessMode selects the semantic layer: "rule" runs on the program
	// layer alone (offline, deterministic), "model" also asks a registered model
	// resource. A model that fails falls back to the rules either way.
	RouterAssessMode string
	// RouterAssessResource names the model resource the semantic layer asks. Empty
	// means the first healthy kind=model record.
	RouterAssessResource string
	// RouterResource is the worker a ticket runs on when its policy names none.
	RouterResource string
	// RouterTriggerTTL and RouterPruneInterval control retention of the trigger
	// stream, decisions and events. Tickets are never pruned: they are the record
	// of what was done.
	RouterTriggerTTL    time.Duration
	RouterPruneInterval time.Duration

	// The execution-environment control plane (sandboxes). It is on by default
	// and its default provider is docker: execution is sandboxed unless an
	// operator explicitly says otherwise. A host where docker cannot run refuses
	// to execute rather than falling back to a bare process, which is the whole
	// point of the change — the old behaviour (host-process execution) is no
	// longer a silent default, it is an explicit AGENTHUB_SANDBOX_PROVIDER=local.
	SandboxEnabled bool
	// SandboxProvider is the provider name leases fall back to. "docker" is the
	// default; "mock" is the deterministic offline backend tests and demos set
	// explicitly; "off" refuses every execution.
	SandboxProvider string
	// SandboxProviders are operator-supplied declarative providers (nsjail,
	// isolate, an internal wrapper...). Adding a backend crate-free is the point:
	// the templates are data, validated at startup and expanded argv-by-argv.
	SandboxProviders []sandbox.DeclarativeSpec
	// SandboxProvidersJSON is the raw AGENTHUB_SANDBOX_PROVIDERS value, kept so
	// Validate and the startup log can quote what the operator actually wrote.
	SandboxProvidersJSON string
	// SandboxDefaultImage is the container image container providers run when a
	// resource names none.
	SandboxDefaultImage string
	// SandboxDockerHost is the daemon endpoint. Empty means "the CLI's own
	// default" (/var/run/docker.sock, or DOCKER_HOST); a docker-socket-proxy
	// sidecar is set here so agenthub never needs the raw host socket.
	SandboxDockerHost string
	// SandboxBinDir is where the container CLI lives. Empty means "look it up on
	// PATH". A container image that ships no CLI (agenthub's alpine runtime is
	// one) can mount the host's binary and point this at the directory; the
	// Kubernetes operator renders exactly that.
	SandboxBinDir string
	// SandboxRuntime is the container runtime ("" | runsc | kata) the default
	// container provider passes to the daemon.
	SandboxRuntime string
	// SandboxIdleTTL is how long a lease survives without an exec, and
	// SandboxMaxTTL the hard ceiling a renewal cannot pass.
	SandboxIdleTTL time.Duration
	SandboxMaxTTL  time.Duration
	// SandboxMaxPerOwner and SandboxMaxTotal are the lease ceilings. Total must be
	// at least the router's concurrent tickets, otherwise a full router could not
	// get an environment for every ticket it launched.
	SandboxMaxPerOwner int
	SandboxMaxTotal    int
	// SandboxEgressAllowlist is the host allowlist a profile may reference when it
	// asks for egress_allowlist networking. Empty means "no egress".
	//
	// It is advisory today: it is recorded on every profile, and no provider
	// filters hosts, so sandbox.GrantsNetwork reads egress_allowlist as "no
	// network". Setting it is not an access control, and the server says so in a
	// startup warning rather than letting the setting look like one.
	SandboxEgressAllowlist []string
	// SandboxWorkDirRoots is the host tree a resource's work_dir must live
	// under. Empty keeps the shipped denylist only (system trees stay refused,
	// any other absolute path is allowed), which is what existing records were
	// written against; setting it turns work_dir into an allowlist.
	SandboxWorkDirRoots []string
	// SandboxAllowWritableRoot permits a resource to opt out of the read-only
	// root (readonly_root: false). Off by default: a resource that can widen its
	// own filesystem view is the one decision an operator should have to make.
	SandboxAllowWritableRoot bool
	// SandboxCPU / SandboxMemoryMB / SandboxPidsLimit are the instance defaults a
	// resource inherits when it names nothing. They used to be literals in main;
	// a deployment with a smaller or larger host had no way to say so.
	SandboxCPU       float64
	SandboxMemoryMB  int
	SandboxPidsLimit int
	// SandboxMaxCPU / SandboxMaxMemoryMB / SandboxMaxPidsLimit are the ceiling a
	// resource cannot talk its way past. A resource may tighten a limit and never
	// widen it: above the ceiling is refused when the record is written, and a
	// lease that predates a lowered ceiling is reclaimed rather than kept.
	SandboxMaxCPU       float64
	SandboxMaxMemoryMB  int
	SandboxMaxPidsLimit int
	// SandboxNodePollTimeout bounds a node's long poll. It has to stay under the
	// idle timeout of whatever proxy sits in front of agenthub.
	SandboxNodePollTimeout time.Duration
	// SandboxSweepInterval is the reclaim beat: how often expired leases are
	// destroyed and counters refreshed.
	SandboxSweepInterval time.Duration
	// DshReclaimInterval is the beat for triggering dsh sandbox reclaim on
	// every configured agent-cloud instance. Zero disables the scheduler.
	// A zero interval with targets configured still leaves it disabled; a
	// negative value is a configuration error and is refused by Validate.
	DshReclaimInterval time.Duration
	// DshReclaimTargets are the base URLs of every agent-cloud instance. Each
	// instance must be listed because only it knows its local active turns.
	DshReclaimTargets []string
	// DshReclaimTokenFile holds the bearer token for the agent admin endpoint.
	DshReclaimTokenFile string
	// DshReclaimTimeout bounds one target's HTTP call; one failure does not
	// block the next target.
	DshReclaimTimeout time.Duration
	// RuntimeVersionInterval is the beat for polling agent-cloud's admin
	// version endpoint. Zero disables the poller. Targets, token and timeout
	// are the same ones as dsh reclaim; the beat itself is independent of the
	// reclaim interval so either feature can run without the other.
	RuntimeVersionInterval time.Duration
}

// DshReclaimEnabled reports whether periodic dsh reclaim is configured.
func (c *Config) DshReclaimEnabled() bool {
	return c.DshReclaimInterval > 0 && len(c.DshReclaimTargets) > 0
}

// RuntimeVersionEnabled reports whether runtime versions should be polled.
// It shares the targets, admin token and timeout with dsh reclaim but not its
// on/off switch: reclaim can be disabled while versions are still polled.
func (c *Config) RuntimeVersionEnabled() bool {
	return len(c.DshReclaimTargets) > 0 && c.RuntimeVersionInterval > 0
}

// BackupEnabled reports whether checkpointing is configured at all. Everything
// else about backups is gated on this one answer, so an instance without a
// directory behaves exactly as it did before the feature existed.
func (c *Config) BackupEnabled() bool { return strings.TrimSpace(c.BackupDir) != "" }

// Shared-file store modes. "off" is the default and a supported deployment:
// every /api/files route then answers files_disabled.
const (
	FilesStoreOff   = "off"
	FilesStoreLocal = "local"
	FilesStoreS3    = "s3"
)

// FilesEnabled reports whether an upload backend is configured.
func (c *Config) FilesEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(c.FilesStore)) {
	case FilesStoreLocal, FilesStoreS3:
		return true
	}
	return false
}

// RLSEnforced reports whether the database policies stay binding.
func (c *Config) RLSEnforced() bool {
	return !strings.EqualFold(strings.TrimSpace(c.RLSMode), RLSModeOff)
}

// EffectiveMigrateURL is the connection migrations run on: the dedicated DDL
// role when one is configured, otherwise the runtime DSN.
func (c *Config) EffectiveMigrateURL() string {
	if strings.TrimSpace(c.MigrateDatabaseURL) != "" {
		return c.MigrateDatabaseURL
	}
	return c.DatabaseURL
}

// BackupSchedule is the policy a fresh schedule row is seeded from. It is only
// consulted when the console has never saved one.
func (c *Config) BackupSchedule() backup.Schedule {
	s := backup.DefaultSchedule()
	s.Mode = c.BackupMode
	s.Enabled = c.BackupMode != backup.ModeOff
	s.Interval = c.BackupInterval
	s.DailyTime = c.BackupDailyTime
	s.Timezone = c.BackupTimezone
	s.CronExpr = c.BackupCron
	s.KeepLast = c.BackupKeepLast
	s.MaxAgeDays = c.BackupMaxAge
	return s
}

// Load reads the environment (after LoadDotEnv) and validates the result.
func Load() (*Config, error) {
	c := &Config{
		HTTPPort:               envStr("AGENTHUB_HTTP_PORT", "3500"),
		Env:                    envStr("AGENTHUB_ENV", "dev"),
		StaticDir:              envStr("AGENTHUB_STATIC_DIR", "./backend/static"),
		SkillRoot:              envStr("AGENTHUB_SKILL_ROOT", ""),
		BootstrapAdminEmail:    envStr("AGENTHUB_BOOTSTRAP_ADMIN_EMAIL", ""),
		BootstrapAdminPassword: envStr("AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD", ""),
		BootstrapAdminName:     envStr("AGENTHUB_BOOTSTRAP_ADMIN_NAME", ""),
		SessionTTL:             envDur("AGENTHUB_SESSION_TTL", 12*time.Hour),
		// Secure cookies by default in production; a plain http dev box can
		// turn them off.
		CookieSecure:       envBool("AGENTHUB_COOKIE_SECURE", envStr("AGENTHUB_ENV", "dev") == "prod"),
		PublicBaseURL:      envStr("AGENTHUB_PUBLIC_BASE_URL", ""),
		TrustedProxies:     envList("AGENTHUB_TRUSTED_PROXIES", nil),
		DatabaseURL:        envStr("DATABASE_URL", ""),
		MigrateDatabaseURL: envStr("AGENTHUB_MIGRATE_DATABASE_URL", ""),
		// Row level security is on unless somebody turns it off on purpose.
		RLSMode:         envStr("AGENTHUB_RLS", RLSModeEnforce),
		RLSAcknowledged: envBool("AGENTHUB_RLS_ACK", false),
		AuditEnabled:    envBool("AGENTHUB_AUDIT_ENABLED", true),
		AuditRetention:  envDur("AGENTHUB_AUDIT_RETENTION", auditRetentionDefault),
		AuditQueue:      envInt("AGENTHUB_AUDIT_QUEUE", 8192),
		AuditBatch:      envInt("AGENTHUB_AUDIT_BATCH", 64),
		SeedDemo:        envBool("AGENTHUB_SEED_DEMO", false),
		LegacyMethods:   envBool("AGENTHUB_A2A_LEGACY_METHODS", true),
		MaxParallel:     envInt("AGENTHUB_MAX_PARALLEL", 8),
		CLITimeout:      envDur("AGENTHUB_CLI_TIMEOUT", 15*time.Second),
		CLIAllowlist:    envList("AGENTHUB_CLI_ALLOWLIST", []string{"git", "ls", "cat", "echo", "date", "aria-memo"}),
		AgentTimeout:    envDur("AGENTHUB_AGENT_TIMEOUT", adapter.DefaultAgentTimeout),
		MaxOutputBytes:  envInt("AGENTHUB_MAX_OUTPUT_BYTES", 65536),
		EventBuffer:     envInt("AGENTHUB_EVENT_BUFFER", 512),
		PushEnabled:     envBool("AGENTHUB_PUSH_ENABLED", true),
		// Retention cap for the push callback audit trail, per task.
		PushRecordLimit: envInt("AGENTHUB_PUSH_RECORD_LIMIT", 100),
		PushSecret:      os.Getenv("AGENTHUB_PUSH_SECRET"),
		EncryptionKey:   os.Getenv("AGENTHUB_ENCRYPTION_KEY"),
		// Checkpoints are off until a directory is configured: a container with
		// no volume must not quietly fill its own writable layer.
		BackupDir:       envStr("AGENTHUB_BACKUP_DIR", ""),
		BackupMode:      envStr("AGENTHUB_BACKUP_MODE", backup.ModeOff),
		BackupInterval:  envDur("AGENTHUB_BACKUP_INTERVAL", 24*time.Hour),
		BackupDailyTime: envStr("AGENTHUB_BACKUP_DAILY_TIME", "03:00"),
		BackupTimezone:  envStr("AGENTHUB_BACKUP_TIMEZONE", "UTC"),
		BackupCron:      envStr("AGENTHUB_BACKUP_CRON", ""),
		BackupKeepLast:  envInt("AGENTHUB_BACKUP_KEEP_LAST", 7),
		BackupMaxAge:    envInt("AGENTHUB_BACKUP_MAX_AGE_DAYS", 30),
		// Synchronisation is off by default: an instance must not start
		// reaching out to an upstream registry until an operator configured
		// one and decided how often to pull it.
		RegistrySyncEnabled:  envBool("AGENTHUB_REGISTRY_SYNC_ENABLED", false),
		RegistrySyncInterval: envDur("AGENTHUB_REGISTRY_SYNC_INTERVAL", time.Hour),
		// On by default: turning synchronisation on must not silently turn
		// outbound traffic on with it. An operator who wants a real upstream
		// registry sets this to false explicitly.
		RegistrySyncFixture:   envBool("AGENTHUB_REGISTRY_SYNC_FIXTURE", true),
		ModelRouterMode:       envStr("AGENTHUB_MODEL_ROUTER_MODE", registry.ProviderModeMock),
		ChannelsEnabled:       envBool("AGENTHUB_CHANNELS_ENABLED", false),
		SpeechMode:            envStr("AGENTHUB_SPEECH_MODE", registry.ProviderModeMock),
		AudioMaxBytes:         envInt("AGENTHUB_AUDIO_MAX_BYTES", 16<<20),
		SpeechEndpoint:        envStr("AGENTHUB_SPEECH_ENDPOINT", ""),
		SpeechAPIKeyEnv:       envStr("AGENTHUB_SPEECH_API_KEY_ENV", "AGENTHUB_SPEECH_API_KEY"),
		SpeechSTTModel:        envStr("AGENTHUB_SPEECH_STT_MODEL", adapter.DefaultSpeechSTTModel),
		SpeechTTSModel:        envStr("AGENTHUB_SPEECH_TTS_MODEL", adapter.DefaultSpeechTTSModel),
		SpeechTimeout:         envDur("AGENTHUB_SPEECH_TIMEOUT", adapter.DefaultSpeechTimeout),
		SpeechEgressAllowlist: envList("AGENTHUB_SPEECH_EGRESS_ALLOWLIST", nil),
		// Shared files: off until an operator names a backend.
		FilesStore:          strings.ToLower(envStr("AGENTHUB_FILES_STORE", FilesStoreOff)),
		FilesDir:            envStr("AGENTHUB_FILES_DIR", ""),
		FilesMaxBytes:       int64(envInt("AGENTHUB_FILES_MAX_BYTES", 32<<20)),
		FilesS3Endpoint:     envStr("AGENTHUB_FILES_S3_ENDPOINT", ""),
		FilesS3Bucket:       envStr("AGENTHUB_FILES_S3_BUCKET", ""),
		FilesS3Region:       envStr("AGENTHUB_FILES_S3_REGION", "us-east-1"),
		FilesS3PathStyle:    envBool("AGENTHUB_FILES_S3_PATH_STYLE", true),
		FilesS3AccessKeyEnv: envStr("AGENTHUB_FILES_S3_ACCESS_KEY_ENV", "AGENTHUB_FILES_S3_ACCESS_KEY"),
		FilesS3SecretKeyEnv: envStr("AGENTHUB_FILES_S3_SECRET_KEY_ENV", "AGENTHUB_FILES_S3_SECRET_KEY"),
		// The scheduler ships switched off. The rest of its values are defaults
		// an operator only touches to tune, not to make it work.
		RouterEnabled:        envBool("AGENTHUB_ROUTER_ENABLED", false),
		RouterInterval:       envDur("AGENTHUB_ROUTER_INTERVAL", 2*time.Second),
		RouterBatchMax:       envInt("AGENTHUB_ROUTER_BATCH_MAX", 20),
		RouterMaxTickets:     envInt("AGENTHUB_ROUTER_MAX_TICKETS", 8),
		RouterMaxAttempts:    envInt("AGENTHUB_ROUTER_MAX_ATTEMPTS", 3),
		RouterAssessMode:     envStr("AGENTHUB_ROUTER_ASSESS_MODE", RouterAssessRule),
		RouterAssessResource: envStr("AGENTHUB_ROUTER_ASSESS_RESOURCE", ""),
		RouterResource:       envStr("AGENTHUB_ROUTER_RESOURCE", ""),
		RouterTriggerTTL:     envDur("AGENTHUB_ROUTER_TRIGGER_TTL", 168*time.Hour),
		RouterPruneInterval:  envDur("AGENTHUB_ROUTER_PRUNE_INTERVAL", 10*time.Minute),
		OAuth: auth.OAuthConfig{
			Enabled: envBool("AGENTHUB_OAUTH_ENABLED", true),
			Google: auth.ProviderConfig{
				ClientID:     envStr("AGENTHUB_OAUTH_GOOGLE_CLIENT_ID", ""),
				ClientSecret: envStr("AGENTHUB_OAUTH_GOOGLE_CLIENT_SECRET", ""),
				Scopes:       envList("AGENTHUB_OAUTH_GOOGLE_SCOPES", nil),
			},
			GitHub: auth.ProviderConfig{
				ClientID:     envStr("AGENTHUB_OAUTH_GITHUB_CLIENT_ID", ""),
				ClientSecret: envStr("AGENTHUB_OAUTH_GITHUB_CLIENT_SECRET", ""),
				Scopes:       envList("AGENTHUB_OAUTH_GITHUB_SCOPES", nil),
			},
			// WeChat web QR login (snsapi_login) uses an AppID/AppSecret pair that
			// maps onto the generic client id / secret slots; it is disabled unless
			// both are set, just like the other providers.
			WeChat: auth.ProviderConfig{
				ClientID:     envStr("AGENTHUB_OAUTH_WECHAT_APP_ID", ""),
				ClientSecret: envStr("AGENTHUB_OAUTH_WECHAT_APP_SECRET", ""),
			},
			OIDC: auth.ProviderConfig{
				Issuer:       envStr("AGENTHUB_OAUTH_OIDC_ISSUER", ""),
				ClientID:     envStr("AGENTHUB_OAUTH_OIDC_CLIENT_ID", ""),
				ClientSecret: envStr("AGENTHUB_OAUTH_OIDC_CLIENT_SECRET", ""),
				Scopes:       envList("AGENTHUB_OAUTH_OIDC_SCOPES", nil),
			},
		},
		// Execution environments. On by default with docker as the provider: an
		// instance that has not decided where commands run must not run them on
		// the host. mock and off are explicit settings, never fallbacks.
		SandboxEnabled:           envBool("AGENTHUB_SANDBOX_ENABLED", true),
		SandboxProvider:          envStr("AGENTHUB_SANDBOX_PROVIDER", sandbox.ProviderDocker),
		SandboxDefaultImage:      envStr("AGENTHUB_SANDBOX_DEFAULT_IMAGE", sandbox.DefaultImage),
		SandboxDockerHost:        envStr("AGENTHUB_SANDBOX_DOCKER_HOST", ""),
		SandboxBinDir:            envStr("AGENTHUB_SANDBOX_BIN_DIR", ""),
		SandboxRuntime:           envStr("AGENTHUB_SANDBOX_RUNTIME", ""),
		SandboxIdleTTL:           envDur("AGENTHUB_SANDBOX_IDLE_TTL", 30*time.Minute),
		SandboxMaxTTL:            envDur("AGENTHUB_SANDBOX_MAX_TTL", 2*time.Hour),
		SandboxMaxPerOwner:       envInt("AGENTHUB_SANDBOX_MAX_PER_OWNER", 4),
		SandboxMaxTotal:          envInt("AGENTHUB_SANDBOX_MAX_TOTAL", 16),
		SandboxEgressAllowlist:   envList("AGENTHUB_SANDBOX_EGRESS_ALLOWLIST", nil),
		SandboxWorkDirRoots:      envList("AGENTHUB_SANDBOX_WORKDIR_ROOTS", nil),
		SandboxNodePollTimeout:   envDur("AGENTHUB_SANDBOX_NODE_POLL_TIMEOUT", 25*time.Second),
		SandboxSweepInterval:     envDur("AGENTHUB_SANDBOX_SWEEP_INTERVAL", 30*time.Second),
		DshReclaimInterval:       time.Duration(envInt("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", 60)) * time.Second,
		DshReclaimTargets:        envList("AGENTHUB_DSH_RECLAIM_TARGETS", nil),
		DshReclaimTokenFile:      envStr("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", ""),
		DshReclaimTimeout:        time.Duration(envInt("AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC", 30)) * time.Second,
		RuntimeVersionInterval:   time.Duration(envInt("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", 60)) * time.Second,
		SandboxAllowWritableRoot: envBool("AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT", false),
		SandboxCPU:               envFloat("AGENTHUB_SANDBOX_CPU", 1),
		SandboxMemoryMB:          envInt("AGENTHUB_SANDBOX_MEMORY_MB", 1024),
		SandboxPidsLimit:         envInt("AGENTHUB_SANDBOX_PIDS_LIMIT", 128),
		SandboxMaxCPU:            envFloat("AGENTHUB_SANDBOX_MAX_CPU", 4),
		SandboxMaxMemoryMB:       envInt("AGENTHUB_SANDBOX_MAX_MEMORY_MB", 4096),
		SandboxMaxPidsLimit:      envInt("AGENTHUB_SANDBOX_MAX_PIDS_LIMIT", 512),
		SandboxProvidersJSON:     os.Getenv("AGENTHUB_SANDBOX_PROVIDERS"),
	}
	// Declarative providers are parsed here rather than in main so a malformed
	// template is a startup failure with the variable's name in the message.
	specs, err := ParseSandboxProviders(c.SandboxProvidersJSON)
	if err != nil {
		return nil, err
	}
	c.SandboxProviders = specs
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseSandboxProviders reads AGENTHUB_SANDBOX_PROVIDERS: a JSON array of
// declarative templates. It only checks the shape a template must have to be
// loadable; the deeper argv validation lives in sandbox.NewDeclarativeProvider,
// which main calls so the failure happens before the listener opens.
func ParseSandboxProviders(raw string) ([]sandbox.DeclarativeSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var specs []sandbox.DeclarativeSpec
	if err := json.Unmarshal([]byte(raw), &specs); err != nil {
		return nil, fmt.Errorf("AGENTHUB_SANDBOX_PROVIDERS must be a JSON array of provider templates: %w", err)
	}
	for i, spec := range specs {
		if strings.TrimSpace(spec.Name) == "" {
			return nil, fmt.Errorf("AGENTHUB_SANDBOX_PROVIDERS[%d]: name is required", i)
		}
		if !filepath.IsAbs(strings.TrimSpace(spec.Binary)) {
			return nil, fmt.Errorf("AGENTHUB_SANDBOX_PROVIDERS[%d] (%s): binary must be an absolute path, got %q",
				i, spec.Name, spec.Binary)
		}
		if len(spec.ExecArgs) == 0 || len(spec.ExecArgs) > 2 {
			return nil, fmt.Errorf("AGENTHUB_SANDBOX_PROVIDERS[%d] (%s): execArgs must have one or two argv segments",
				i, spec.Name)
		}
	}
	return specs, nil
}

// Validate rejects impossible combinations instead of silently falling back.
func (c *Config) Validate() error {
	if c.HTTPPort == "" {
		return fmt.Errorf("AGENTHUB_HTTP_PORT must not be empty")
	}
	if root := strings.TrimSpace(c.SkillRoot); root != "" {
		abs, err := filepath.Abs(root)
		if err != nil {
			return fmt.Errorf("AGENTHUB_SKILL_ROOT must be a readable directory: %w", err)
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("AGENTHUB_SKILL_ROOT %q must be an existing directory", root)
		}
		c.SkillRoot = abs
	} else {
		c.SkillRoot = ""
	}
	if p, err := strconv.Atoi(c.HTTPPort); err != nil || p <= 0 || p > 65535 {
		return fmt.Errorf("AGENTHUB_HTTP_PORT must be a port number, got %q", c.HTTPPort)
	}
	switch c.Env {
	case "dev", "staging", "prod":
	default:
		return fmt.Errorf("AGENTHUB_ENV must be dev, staging or prod, got %q", c.Env)
	}
	if c.MaxParallel < 1 || c.MaxParallel > 64 {
		return fmt.Errorf("AGENTHUB_MAX_PARALLEL must be 1..64, got %d", c.MaxParallel)
	}
	if _, err := clientip.New(c.TrustedProxies); err != nil {
		return fmt.Errorf("AGENTHUB_TRUSTED_PROXIES: %w", err)
	}
	if c.CLITimeout <= 0 {
		return fmt.Errorf("AGENTHUB_CLI_TIMEOUT must be positive")
	}
	// AgentTimeout is deliberately not required: zero is a legitimate "unset" for
	// a config built by hand, and the adapter substitutes its own default.
	if c.MaxOutputBytes < 1 {
		return fmt.Errorf("AGENTHUB_MAX_OUTPUT_BYTES must be positive")
	}
	if c.EventBuffer < 1 {
		return fmt.Errorf("AGENTHUB_EVENT_BUFFER must be positive")
	}
	// Persistence is mandatory: agenthub is a database backed service and a
	// missing DATABASE_URL must fail fast instead of silently running on a
	// state that disappears with the process.
	if strings.TrimSpace(c.DatabaseURL) == "" {
		return fmt.Errorf("DATABASE_URL must be set")
	}
	switch strings.ToLower(strings.TrimSpace(c.RLSMode)) {
	case "", RLSModeEnforce:
		// An empty value is the default: enforce. A config literal built by
		// hand (tests, embedded use) must not have to repeat the default to
		// stay valid.
	case RLSModeOff:
		// Turning the policies off in production is allowed, but only when the
		// operator says so twice: a staging value copied into production must
		// not silently widen row visibility.
		if c.Env == "prod" && !c.RLSAcknowledged {
			return fmt.Errorf("AGENTHUB_RLS=off is refused with AGENTHUB_ENV=prod unless AGENTHUB_RLS_ACK=1")
		}
	default:
		return fmt.Errorf("AGENTHUB_RLS must be %q or %q, got %q", RLSModeEnforce, RLSModeOff, c.RLSMode)
	}
	// Zero means "unset" for a config literal built by hand (tests, embedded
	// use); Load always fills the defaults in, so only an explicit negative or
	// an inconsistent batch size is a real misconfiguration.
	if c.AuditRetention == 0 {
		c.AuditRetention = auditRetentionDefault
	}
	if c.AuditRetention < 0 {
		return fmt.Errorf("AGENTHUB_AUDIT_RETENTION must be positive")
	}
	if c.AuditQueue == 0 {
		c.AuditQueue = 8192
	}
	if c.AuditQueue < 1 {
		return fmt.Errorf("AGENTHUB_AUDIT_QUEUE must be positive, got %d", c.AuditQueue)
	}
	if c.AuditBatch == 0 {
		c.AuditBatch = 64
	}
	if c.AuditBatch < 1 || c.AuditBatch > c.AuditQueue {
		return fmt.Errorf("AGENTHUB_AUDIT_BATCH must be 1..AGENTHUB_AUDIT_QUEUE, got %d", c.AuditBatch)
	}
	if c.PushRecordLimit < 1 {
		return fmt.Errorf("AGENTHUB_PUSH_RECORD_LIMIT must be positive, got %d", c.PushRecordLimit)
	}
	if c.SessionTTL <= 0 {
		return fmt.Errorf("AGENTHUB_SESSION_TTL must be positive")
	}
	// Zero is the documented way to switch reclaim off. A negative interval is
	// not an off switch: DshReclaimEnabled would treat it as "unconfigured" and
	// boot silently with none of the configured targets ever called. Treat it
	// like the other invalid reclaim settings and refuse to start.
	if c.DshReclaimInterval < 0 {
		return fmt.Errorf("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC must not be negative (use 0 to disable dsh reclaim)")
	}
	if c.RuntimeVersionInterval < 0 {
		return fmt.Errorf("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC must not be negative (use 0 to disable runtime version polling)")
	}
	// Both the reclaim scheduler and the runtime version poller talk to the
	// same agent-cloud admin plane, so one set of target/token checks covers
	// either feature being enabled.
	if c.DshReclaimEnabled() || c.RuntimeVersionEnabled() {
		if c.DshReclaimTimeout <= 0 {
			return fmt.Errorf("AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC must be positive")
		}
		for _, target := range c.DshReclaimTargets {
			if err := dshreclaim.ValidateTarget(strings.TrimRight(strings.TrimSpace(target), "/")); err != nil {
				return fmt.Errorf("AGENTHUB_DSH_RECLAIM_TARGETS: %w", err)
			}
		}
		tokenFile := strings.TrimSpace(c.DshReclaimTokenFile)
		if tokenFile == "" {
			return fmt.Errorf("AGENTHUB_DSH_RECLAIM_TOKEN_FILE is required when dsh reclaim or runtime version polling is enabled")
		}
		token, err := readDshReclaimTokenFile(tokenFile)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(token)) == "" {
			return fmt.Errorf("AGENTHUB_DSH_RECLAIM_TOKEN_FILE is empty")
		}
	}
	// The single shared admin token is gone: identities live in the database, so
	// a production deployment must arrive with an administrator it can log in as.
	if c.Env == "prod" && strings.TrimSpace(c.BootstrapAdminEmail) == "" {
		return fmt.Errorf("AGENTHUB_ENV=prod requires AGENTHUB_BOOTSTRAP_ADMIN_EMAIL (the shared AGENTHUB_ADMIN_TOKEN was removed)")
	}
	if c.BootstrapAdminEmail != "" && !auth.ValidEmail(auth.NormalizeEmail(c.BootstrapAdminEmail)) {
		return fmt.Errorf("AGENTHUB_BOOTSTRAP_ADMIN_EMAIL is not a valid address: %q", c.BootstrapAdminEmail)
	}
	// Demo resources in production would be indistinguishable from real ones.
	if c.Env == "prod" && c.SeedDemo {
		return fmt.Errorf("AGENTHUB_SEED_DEMO must stay off when AGENTHUB_ENV=prod")
	}
	// Static-at-rest encryption key: required and strong in production. The key
	// protects any encrypted column and a weak or missing value would undermine
	// the encryption domain entirely.
	if c.Env == "prod" && len(c.EncryptionKey) < 32 {
		return fmt.Errorf("AGENTHUB_ENCRYPTION_KEY must be at least 32 bytes in production")
	}
	// A push secret, when configured, must be strong enough to be a real HMAC key.
	if c.PushSecret != "" && len(c.PushSecret) < 16 {
		return fmt.Errorf("AGENTHUB_PUSH_SECRET must be at least 16 bytes")
	}
	// Backup settings are only checked when checkpointing is switched on: an
	// instance without a directory stays valid exactly as it was, and one with
	// a directory must never start with a policy that silently does nothing.
	if c.BackupEnabled() {
		if err := c.BackupSchedule().Validate(); err != nil {
			return fmt.Errorf("backup schedule is invalid: %w", err)
		}
	}
	// The interval only matters when the background puller is on; leaving it
	// unset on an instance that never synchronises is not a misconfiguration.
	if c.RegistrySyncEnabled && c.RegistrySyncInterval <= 0 {
		return fmt.Errorf("AGENTHUB_REGISTRY_SYNC_INTERVAL must be positive when AGENTHUB_REGISTRY_SYNC_ENABLED is true")
	}
	// An unset mode is the offline mock: a caller that built the struct
	// directly instead of going through Load must not be rejected for it.
	if strings.TrimSpace(c.ModelRouterMode) == "" {
		c.ModelRouterMode = registry.ProviderModeMock
	}
	switch c.ModelRouterMode {
	case registry.ProviderModeMock, registry.ProviderModeOpenAICompatible:
	default:
		return fmt.Errorf("AGENTHUB_MODEL_ROUTER_MODE must be %q or %q, got %q",
			registry.ProviderModeMock, registry.ProviderModeOpenAICompatible, c.ModelRouterMode)
	}
	// Voice backend: mock is the only shipping mode, but the value is validated so
	// a future real provider can be enabled without a code change.
	if strings.TrimSpace(c.SpeechMode) == "" {
		c.SpeechMode = registry.ProviderModeMock
	}
	switch c.SpeechMode {
	case registry.ProviderModeMock, registry.ProviderModeOpenAICompatible:
	default:
		return fmt.Errorf("AGENTHUB_SPEECH_MODE must be %q or %q, got %q",
			registry.ProviderModeMock, registry.ProviderModeOpenAICompatible, c.SpeechMode)
	}
	// An unset cap means the caller built the struct directly instead of going
	// through Load; fall back to the default rather than rejecting the instance.
	if c.AudioMaxBytes == 0 {
		c.AudioMaxBytes = 16 << 20
	}
	if c.AudioMaxBytes < 1<<20 {
		return fmt.Errorf("AGENTHUB_AUDIO_MAX_BYTES must be at least 1 MiB")
	}
	// Voice provider. A real mode without an endpoint degrades to the mock at
	// startup — main logs that once — so only a malformed endpoint is refused:
	// an operator who typed "api.openai.com" needs to hear about it.
	if strings.TrimSpace(c.SpeechSTTModel) == "" {
		c.SpeechSTTModel = adapter.DefaultSpeechSTTModel
	}
	if strings.TrimSpace(c.SpeechTTSModel) == "" {
		c.SpeechTTSModel = adapter.DefaultSpeechTTSModel
	}
	if c.SpeechTimeout <= 0 {
		c.SpeechTimeout = adapter.DefaultSpeechTimeout
	}
	if endpoint := strings.TrimSpace(c.SpeechEndpoint); endpoint != "" {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("AGENTHUB_SPEECH_ENDPOINT must be an absolute http(s) URL, got %q", endpoint)
		}
	}
	if env := strings.TrimSpace(c.SpeechAPIKeyEnv); env != "" && !isEnvName(env) {
		return fmt.Errorf("AGENTHUB_SPEECH_API_KEY_ENV must be an environment variable name, got %q", env)
	}
	// Shared files. An unknown value is refused rather than treated as "off":
	// an operator who typed "S3 " or "rustfs" needs to hear about it, not to
	// discover months later that nothing was ever stored.
	if c.FilesMaxBytes == 0 {
		c.FilesMaxBytes = files.DefaultMaxBytes
	}
	if c.FilesMaxBytes < 1<<20 {
		return fmt.Errorf("AGENTHUB_FILES_MAX_BYTES must be at least 1 MiB")
	}
	switch c.FilesStore {
	case "", FilesStoreOff:
		c.FilesStore = FilesStoreOff
	case FilesStoreLocal:
		if strings.TrimSpace(c.FilesDir) == "" {
			return fmt.Errorf("AGENTHUB_FILES_DIR is required when AGENTHUB_FILES_STORE=local")
		}
	case FilesStoreS3:
		if strings.TrimSpace(c.FilesS3Endpoint) == "" {
			return fmt.Errorf("AGENTHUB_FILES_S3_ENDPOINT is required when AGENTHUB_FILES_STORE=s3")
		}
		if strings.TrimSpace(c.FilesS3Bucket) == "" {
			return fmt.Errorf("AGENTHUB_FILES_S3_BUCKET is required when AGENTHUB_FILES_STORE=s3")
		}
		// The names are checked, and so is the presence of what they name: a
		// variable that resolves to nothing is the failure an operator hits, and
		// "the store rejected the upload" is a much worse way to learn about it.
		for _, name := range []string{c.FilesS3AccessKeyEnv, c.FilesS3SecretKeyEnv} {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("AGENTHUB_FILES_S3_ACCESS_KEY_ENV and AGENTHUB_FILES_S3_SECRET_KEY_ENV name the credential variables and must not be empty")
			}
			if os.Getenv(name) == "" {
				return fmt.Errorf("%s is named by AGENTHUB_FILES_S3_*_KEY_ENV but is not set", name)
			}
		}
	default:
		return fmt.Errorf("AGENTHUB_FILES_STORE must be off, local or s3 (got %q)", c.FilesStore)
	}
	// The scheduler's tuning is only checked when it is switched on: an instance
	// that never enables it stays valid exactly as it was.
	if c.RouterEnabled {
		if c.RouterInterval <= 0 {
			return fmt.Errorf("AGENTHUB_ROUTER_INTERVAL must be positive when AGENTHUB_ROUTER_ENABLED is true")
		}
		if c.RouterBatchMax < 1 || c.RouterBatchMax > 100 {
			return fmt.Errorf("AGENTHUB_ROUTER_BATCH_MAX must be 1..100, got %d", c.RouterBatchMax)
		}
		if c.RouterMaxTickets < 1 || c.RouterMaxTickets > 64 {
			return fmt.Errorf("AGENTHUB_ROUTER_MAX_TICKETS must be 1..64, got %d", c.RouterMaxTickets)
		}
		if c.RouterMaxAttempts < 1 || c.RouterMaxAttempts > 10 {
			return fmt.Errorf("AGENTHUB_ROUTER_MAX_ATTEMPTS must be 1..10, got %d", c.RouterMaxAttempts)
		}
		if c.RouterTriggerTTL <= 0 || c.RouterPruneInterval <= 0 {
			return fmt.Errorf("AGENTHUB_ROUTER_TRIGGER_TTL and AGENTHUB_ROUTER_PRUNE_INTERVAL must be positive")
		}
	}
	// An unset mode is the offline default: a caller that built the struct by hand
	// must not be rejected for leaving it empty.
	if strings.TrimSpace(c.RouterAssessMode) == "" {
		c.RouterAssessMode = RouterAssessRule
	}
	switch c.RouterAssessMode {
	case RouterAssessRule, RouterAssessModel:
	default:
		return fmt.Errorf("AGENTHUB_ROUTER_ASSESS_MODE must be %q or %q, got %q",
			RouterAssessRule, RouterAssessModel, c.RouterAssessMode)
	}
	// The sandbox control plane's tuning is only checked when it is switched on,
	// for the same reason: a hand-built struct that leaves the block zeroed must
	// stay valid, and an instance with the feature off must not be rejected for
	// values it never reads.
	if c.SandboxEnabled {
		if strings.TrimSpace(c.SandboxProvider) == "" {
			c.SandboxProvider = sandbox.ProviderDocker
		}
		if c.SandboxIdleTTL <= 0 || c.SandboxMaxTTL <= 0 {
			return fmt.Errorf("AGENTHUB_SANDBOX_IDLE_TTL and AGENTHUB_SANDBOX_MAX_TTL must be positive")
		}
		if c.SandboxMaxTTL < c.SandboxIdleTTL {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_TTL (%s) must be at least AGENTHUB_SANDBOX_IDLE_TTL (%s)",
				c.SandboxMaxTTL, c.SandboxIdleTTL)
		}
		if c.SandboxMaxPerOwner < 1 || c.SandboxMaxPerOwner > 64 {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_PER_OWNER must be 1..64, got %d", c.SandboxMaxPerOwner)
		}
		if c.SandboxMaxTotal < c.SandboxMaxPerOwner || c.SandboxMaxTotal > 256 {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_TOTAL must be %d..256, got %d",
				c.SandboxMaxPerOwner, c.SandboxMaxTotal)
		}
		// The cross-check the scheduler needs: a router that has launched
		// MaxTickets concurrent tickets must be able to lease an environment for
		// every one of them. Below that, the sandbox ceiling silently serialises
		// the router and every ticket past the bound looks like a retry loop.
		if c.RouterEnabled && c.SandboxMaxTotal < c.RouterMaxTickets {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_TOTAL (%d) must be at least AGENTHUB_ROUTER_MAX_TICKETS (%d) when both features are enabled",
				c.SandboxMaxTotal, c.RouterMaxTickets)
		}
		if c.SandboxNodePollTimeout <= 0 || c.SandboxNodePollTimeout > 60*time.Second {
			return fmt.Errorf("AGENTHUB_SANDBOX_NODE_POLL_TIMEOUT must be 1s..60s, got %s", c.SandboxNodePollTimeout)
		}
		if c.SandboxSweepInterval <= 0 || c.SandboxSweepInterval > 10*time.Minute {
			return fmt.Errorf("AGENTHUB_SANDBOX_SWEEP_INTERVAL must be 1s..10m, got %s", c.SandboxSweepInterval)
		}
		// Quotas: the default is what a resource inherits, the ceiling is what it
		// may never exceed. Both halves are configurable because "1 CPU and 1 GiB"
		// is a guess about the host, and a guess that a resource could widen on its
		// own was the bug this replaced.
		//
		// A wholly zeroed block is a hand-built Config (a test, an embedder), not a
		// deployment: it gets the shipped numbers, the same way an unset
		// AGENTHUB_SANDBOX_PROVIDER becomes docker just above.
		if c.SandboxCPU == 0 && c.SandboxMemoryMB == 0 && c.SandboxPidsLimit == 0 {
			c.SandboxCPU, c.SandboxMemoryMB, c.SandboxPidsLimit = 1, 1024, 128
		}
		if c.SandboxMaxCPU == 0 && c.SandboxMaxMemoryMB == 0 && c.SandboxMaxPidsLimit == 0 {
			c.SandboxMaxCPU, c.SandboxMaxMemoryMB, c.SandboxMaxPidsLimit = 4, 4096, 512
		}
		if c.SandboxCPU <= 0 || c.SandboxMemoryMB <= 0 || c.SandboxPidsLimit <= 0 {
			return fmt.Errorf("AGENTHUB_SANDBOX_CPU, AGENTHUB_SANDBOX_MEMORY_MB and AGENTHUB_SANDBOX_PIDS_LIMIT must be positive")
		}
		if c.SandboxMaxCPU <= 0 || c.SandboxMaxMemoryMB <= 0 || c.SandboxMaxPidsLimit <= 0 {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_CPU, AGENTHUB_SANDBOX_MAX_MEMORY_MB and AGENTHUB_SANDBOX_MAX_PIDS_LIMIT must be positive")
		}
		if c.SandboxMaxCPU < c.SandboxCPU || c.SandboxMaxMemoryMB < c.SandboxMemoryMB ||
			c.SandboxMaxPidsLimit < c.SandboxPidsLimit {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_* must be at least the instance default (cpu %g/%g, memory %d/%d MB, pids %d/%d)",
				c.SandboxCPU, c.SandboxMaxCPU, c.SandboxMemoryMB, c.SandboxMaxMemoryMB,
				c.SandboxPidsLimit, c.SandboxMaxPidsLimit)
		}
		if c.SandboxMaxCPU > 256 || c.SandboxMaxMemoryMB > 1<<20 || c.SandboxMaxPidsLimit > 1<<16 {
			return fmt.Errorf("AGENTHUB_SANDBOX_MAX_* is out of range (cpu ≤ 256, memory ≤ %d MB, pids ≤ %d)",
				1<<20, 1<<16)
		}
		// The CLI directory is resolved by the process, so a relative one would
		// mean a different binary before and after a restart. Absolute or PATH.
		if dir := strings.TrimSpace(c.SandboxBinDir); dir != "" &&
			!filepath.IsAbs(dir) && !strings.HasPrefix(filepath.ToSlash(dir), "/") {
			return fmt.Errorf("AGENTHUB_SANDBOX_BIN_DIR must be an absolute path, got %q", c.SandboxBinDir)
		}
		// A work-directory root is a host path the sandbox may be handed, so a
		// relative one would resolve against the server's cwd and mean something
		// else after a restart. Absolute or nothing.
		for _, root := range c.SandboxWorkDirRoots {
			trimmed := strings.TrimSpace(root)
			if trimmed == "" {
				continue
			}
			if !filepath.IsAbs(trimmed) && !strings.HasPrefix(filepath.ToSlash(trimmed), "/") {
				return fmt.Errorf("AGENTHUB_SANDBOX_WORKDIR_ROOTS entries must be absolute paths, got %q", root)
			}
		}
	}
	return nil
}

// AuthMode is the identity mode reported by /healthz. agenthub always
// authenticates against the users table now: the shared admin token is gone.
func (c *Config) AuthMode() string { return "session" }

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// envFloat reads a fractional setting such as a CPU count. An unparsable value
// falls back to the default, like every other env helper here: a typo must not
// become a zero CPU ceiling.
func envFloat(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return def
	}
	return f
}

func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envDur(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}

func envList(key string, def []string) []string {
	v := os.Getenv(key)
	if strings.TrimSpace(v) == "" {
		return def
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return def
	}
	return out
}

func readDshReclaimTokenFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("AGENTHUB_DSH_RECLAIM_TOKEN_FILE: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("AGENTHUB_DSH_RECLAIM_TOKEN_FILE: %q is a directory; it must be a regular file holding the single-line bearer token (create the host token file before enabling dsh reclaim)", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("AGENTHUB_DSH_RECLAIM_TOKEN_FILE: %w", err)
	}
	return data, nil
}

// isEnvName accepts the shape os.Getenv can use: a leading letter or underscore
// followed by letters, digits and underscores. It deliberately rejects values
// that look like a secret, so an operator who pasted the key into the *_ENV
// variable hears about it instead of shipping it in the process environment.
func isEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}
