// Command agenthub-server is the single agenthub binary: it wires PostgreSQL,
// the resource registry, the mock adapters and the A2A hub behind one HTTP
// listener that also hosts the Vue3 console.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"agenthub/internal/adapter"
	"agenthub/internal/audit"
	"agenthub/internal/auth"
	"agenthub/internal/authz"
	"agenthub/internal/backup"
	"agenthub/internal/config"
	"agenthub/internal/credentials"
	"agenthub/internal/dshreclaim"
	"agenthub/internal/files"
	"agenthub/internal/handlers"
	"agenthub/internal/hub"
	"agenthub/internal/persona"
	"agenthub/internal/registry"
	"agenthub/internal/router"
	"agenthub/internal/runtimeversions"
	"agenthub/internal/sandbox"
	"agenthub/internal/secure"
	"agenthub/internal/store"
	"agenthub/internal/threads"

	"gorm.io/gorm"
)

// notifyContext is signal.NotifyContext behind a variable only so a test can
// drive the shutdown path without signalling the test process. Production never
// replaces it.
var notifyContext = signal.NotifyContext

// main only turns run's verdict into an exit code. Everything that could fail is
// inside run, so the wiring can be driven by a test and every early exit still
// runs the deferred cleanup an os.Exit would have skipped.
func main() {
	os.Exit(run())
}

func run() int {
	config.LoadDotEnv()

	cfg, err := config.Load()
	if err != nil {
		slog.Error("config", "error", err)
		return 1
	}
	setupLogger(cfg)
	// Initialise the static-at-rest encryption module. When no dedicated key is
	// configured the module logs a warning and falls back to a dev-only key.
	secure.Configure(cfg.EncryptionKey, cfg.EncryptionKey)

	db, err := store.OpenWithOptions(cfg.DatabaseURL, store.OpenOptions{
		Debug:      cfg.Env == "dev",
		RLSEnforce: cfg.RLSEnforced(),
	})
	if err != nil {
		slog.Error("database", "error", err)
		return 1
	}
	defer func() {
		if err := store.Close(db); err != nil {
			slog.Error("database close", "error", err)
		}
	}()
	if !cfg.RLSEnforced() {
		// Loud on purpose: this is the one setting that makes every isolation
		// policy a no-op, and it must never be on in production by accident.
		slog.Warn("database: row level security is DISABLED by AGENTHUB_RLS=off",
			"effect", "every session sees every row regardless of owner",
			"hint", "unset AGENTHUB_RLS (or set it to enforce) to restore the policies")
	}
	// Migrations run on the DDL connection: a schema-owning role when one is
	// configured, otherwise the runtime DSN.
	if err := runMigrations(cfg, db); err != nil {
		slog.Error("migrate", "error", err)
		return 1
	}
	// Demo resources are opt-in (AGENTHUB_SEED_DEMO=true): a default instance
	// starts empty, which is what the README scripts switch on explicitly.
	if cfg.SeedDemo {
		if err := store.Seed(db); err != nil {
			slog.Error("seed", "error", err)
			return 1
		}
	} else {
		slog.Info("store: demo resources not seeded", "hint", "set AGENTHUB_SEED_DEMO=true to register the five demo resources")
	}

	// Identities: the authorization layer first (it resolves a user into
	// permissions), then the identity layer on top of it. Both are backed by the
	// same database as everything else.
	az := authz.New(store.NewAuthzStore(db))
	authSvc := auth.New(
		store.NewUserStore(db),
		store.NewSessionStore(db),
		store.NewOAuthStore(db),
		store.NewAPIKeyStore(db),
		az,
		auth.Options{
			CookieName: "agenthub_session",
			TTL:        cfg.SessionTTL,
			Secure:     cfg.CookieSecure,
			OAuth:      cfg.OAuth,
		},
	)
	// The administrator described by .env is upserted on every boot, so a fresh
	// instance is never unreachable and a restart never resets a password the
	// operator changed in the console.
	if err := authSvc.BootstrapAdmin(context.Background(), cfg.BootstrapAdminEmail, cfg.BootstrapAdminPassword, cfg.BootstrapAdminName); err != nil {
		slog.Error("bootstrap admin", "error", err)
		return 1
	}
	if cfg.BootstrapAdminEmail != "" {
		slog.Info("auth: bootstrap administrator ready", "email", cfg.BootstrapAdminEmail)
	} else {
		slog.Info("auth: no bootstrap administrator configured", "hint", "set AGENTHUB_BOOTSTRAP_ADMIN_EMAIL/PASSWORD, or the first registered account becomes the owner")
	}
	// Expired sessions are dead weight in a table that is read on every
	// request; sweep them once at boot and then hourly.
	//
	// The loop is joined before run() returns. Leaving it behind is a visible
	// bug, not a tidy-up: it reads the package knobs below (sessionSweepEvery)
	// and holds the pool, and a test that boots the process twice writes those
	// knobs from another goroutine — the race detector reports the write
	// against the read with no happens-before edge between them.
	sweepCtx, stopSweep := context.WithCancel(context.Background())
	var sweepDone sync.WaitGroup
	sweepDone.Add(1)
	go func() {
		defer sweepDone.Done()
		sweepSessions(sweepCtx, store.NewSessionStore(db))
	}()
	// Registered in this order so the cancel runs first: defers are last in,
	// first out, and waiting before cancelling would wait forever.
	defer sweepDone.Wait()
	defer stopSweep()

	// Periodic dsh sandbox reclaim. Off unless targets are configured; the
	// scheduler only triggers agents, which own the containers and liveness
	// checks.
	if cfg.DshReclaimEnabled() {
		reclaimSvc, err := dshreclaim.New(dshreclaim.Options{
			Interval:  cfg.DshReclaimInterval,
			Timeout:   cfg.DshReclaimTimeout,
			Targets:   cfg.DshReclaimTargets,
			TokenFile: cfg.DshReclaimTokenFile,
		})
		if err != nil {
			slog.Error("dsh reclaim", "error", err)
			return 1
		}
		slog.Info("dsh reclaim: scheduler enabled",
			"interval", cfg.DshReclaimInterval,
			"timeout", cfg.DshReclaimTimeout,
			"targets", len(reclaimSvc.Targets()),
		)
		reclaimCtx, stopReclaim := context.WithCancel(context.Background())
		var reclaimDone sync.WaitGroup
		reclaimDone.Add(1)
		go func() {
			defer reclaimDone.Done()
			reclaimSvc.Run(reclaimCtx)
		}()
		defer reclaimDone.Wait()
		defer stopReclaim()
	}

	// Runtime versions: what is actually running on each agent-cloud instance.
	// The poller shares the reclaim targets and admin token, and writes only an
	// in-memory cache that /healthz reads.
	var versionSvc *runtimeversions.Service
	if cfg.RuntimeVersionEnabled() {
		timeout := cfg.DshReclaimTimeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		versionSvc, err = runtimeversions.New(runtimeversions.Options{
			Interval:  cfg.RuntimeVersionInterval,
			Timeout:   timeout,
			Targets:   cfg.DshReclaimTargets,
			TokenFile: cfg.DshReclaimTokenFile,
		})
		if err != nil {
			slog.Error("runtime versions", "error", err)
			return 1
		}
		slog.Info("runtime versions: poller enabled",
			"interval", cfg.RuntimeVersionInterval,
			"targets", len(versionSvc.Targets()))
		versionCtx, stopVersions := context.WithCancel(context.Background())
		var versionDone sync.WaitGroup
		versionDone.Add(1)
		go func() {
			defer versionDone.Done()
			versionSvc.Run(versionCtx)
		}()
		defer versionDone.Wait()
		defer stopVersions()
	}

	// The catalogue: resources plus the namespaces they belong to. Loading the
	// namespaces once at boot is what lets "does this record need review?" be
	// answered in memory on every registration.
	reg := registry.NewWithStores(store.NewResourceStore(db), store.NewNamespaceStore(db)).
		WithModelRouterMode(cfg.ModelRouterMode)
	if err := reg.LoadNamespaces(context.Background()); err != nil {
		slog.Error("registry: load namespaces", "error", err)
		return 1
	}
	// Upstream registries. The service keeps working with a nil store, so an
	// instance that never federates anything simply has no sources.
	sources := registry.NewSourceService(reg, store.NewSourceStore(db),
		registry.WithFixturePin(cfg.RegistrySyncFixture))
	if cfg.RegistrySyncFixture {
		slog.Info("registry: upstream synchronisation is pinned to the offline client",
			"hint", "AGENTHUB_REGISTRY_SYNC_FIXTURE is on, no source will reach the network")
	}

	// Execution environments. The stack is built before the adapters because the
	// adapters are what run commands: assembling them first would mean one code
	// path where a CLI resource still executes on the host.
	sandboxSvc, err := newSandboxStack(cfg, db)
	if err != nil {
		slog.Error("sandbox", "error", err)
		return 1
	}
	if sandboxSvc != nil {
		// A resource may name an execution provider; naming one is a claim this
		// host can run it. Resolve through the catalogue (and its 30s probe cache)
		// so an unknown or unusable backend is refused while it is being written,
		// not on the first execution.
		reg.WithSandboxChecker(sandboxChecker(sandboxSvc))
		// The filesystem gate: a resource may name a work directory and may ask
		// for a writable root only inside what the instance allows. Enforced here
		// as well as on the lease so the rejection happens while the record is
		// being written.
		reg.WithSandboxPolicy(sandboxPolicy(cfg))
		sandboxCtx, stopSandbox := context.WithCancel(context.Background())
		// Registered before the router's defer, so shutdown runs it *after* the
		// router stopped: no new task can arrive while the sweep is still up,
		// and the sweep only reclaims, it never destroys a live lease.
		defer sandboxSvc.Stop()
		defer stopSandbox()
		go func() {
			if err := sandboxSvc.Run(sandboxCtx); err != nil {
				slog.Error("sandbox: sweep stopped", "error", err)
			}
		}()
	}

	// Console-entered model API keys are encrypted at rest and resolved by
	// resource id at call time. The registry is the ciphertext source because it
	// already fronts the resource store (and its in-memory test mode).
	modelCreds := credentials.New(reg)
	opts := adapter.Options{
		CLITimeout:       cfg.CLITimeout,
		CLIAllowlist:     cfg.CLIAllowlist,
		MaxOutputBytes:   cfg.MaxOutputBytes,
		ModelRouterMode:  cfg.ModelRouterMode,
		AgentTimeout:     cfg.AgentTimeout,
		Sandbox:          sandboxSvc,
		ModelCredentials: modelCreds,
	}
	pushRepo := store.NewPushRepository(db)
	pusher := hub.PushNotifier(&hub.MockNotifier{Repo: pushRepo})
	if cfg.PushSecret != "" {
		// A configured push secret enables the real, signed, SSRF-guarded
		// callback delivery instead of the recording-only mock.
		pusher = hub.NewHTTPNotifier(pushRepo, cfg.PushSecret)
	}
	h := hub.New(cfg, reg, opts, pusher, hub.Persistence{
		Tasks:       store.NewTaskRepository(db),
		Events:      store.NewEventRepository(db),
		Pushes:      pushRepo,
		PeerContext: store.NewPeerContextRepository(db),
	})
	defer h.Close()

	// Database checkpoints. The directory is the switch: without one the
	// service stays disabled and the console says so, which is what an
	// instance with no backup volume mounted should look like.
	backupSvc := newBackupService(cfg, db, h, pusher)
	if backupSvc.Enabled() {
		// The environment seeds the policy once; afterwards the row the
		// console saved is the operator's and survives every restart.
		if err := backupSvc.SeedSchedule(context.Background(), cfg.BackupSchedule(), "boot"); err != nil {
			slog.Warn("backup: could not seed the schedule", "error", err)
		}
		backupCtx, stopBackups := context.WithCancel(context.Background())
		defer stopBackups()
		go func() {
			if err := backupSvc.Run(backupCtx); err != nil {
				slog.Error("backup: scheduler stopped", "error", err)
			}
		}()
	}

	// Background synchronisation. It is off unless an operator switched it on,
	// and it stops with the same cancellation the rest of the process uses, so
	// a shutdown never leaves a pull half written.
	syncCtx, stopSync := context.WithCancel(context.Background())
	var syncDone sync.WaitGroup
	// Same ordering as the sweep loop above: the cancel is registered last so it
	// runs first, and the wait only starts once the loop has been told to stop.
	defer syncDone.Wait()
	defer stopSync()
	if cfg.RegistrySyncEnabled {
		syncDone.Add(1)
		go func() {
			defer syncDone.Done()
			syncSources(syncCtx, sources, cfg.RegistrySyncInterval)
		}()
	} else {
		slog.Info("registry: background synchronisation disabled",
			"hint", "set AGENTHUB_REGISTRY_SYNC_ENABLED=true, or trigger a source from the console")
	}

	// Collaboration threads (agentbuddy) share the same database as the rest of
	// the hub; nil when the instance runs without one, like every other store.
	threadsStore := store.NewThreadsStore(db)
	channelsStore := store.NewChannelsStore(db)
	computersStore := store.NewComputersStore(db)
	schedulesStore := store.NewSchedulesStore(db)
	knowledgeStore := store.NewKnowledgeStore(db)

	// The scheduler. Off unless an operator switched it on: it opens tasks on its
	// own, which is not a behaviour an instance should acquire by upgrading.
	// Its tickets run as ordinary hub tasks, so a scheduled run inherits the state
	// machine, spans, artifacts, events and push notifications of any other run.
	var routerSvc *router.Service
	routerCtx, stopRouter := context.WithCancel(context.Background())
	defer stopRouter()
	if cfg.RouterEnabled {
		routerSvc = router.NewService(router.ServiceOptions{
			Store:     store.NewRouterStore(db),
			Runner:    h,
			Schedules: schedulesStore,
			Generator: routerGenerator(cfg, reg, modelCreds),
			History:   threadHistory(threadsStore),
			// A worker's bound persona corpus is context for the ticket it runs,
			// added after the brief is built so the instruction stays whole.
			Context: persona.New(reg, knowledgeStore),
			ThreadLink: func(ctx context.Context, threadID, taskID, resourceID string) error {
				_, err := threadsStore.UpsertAgentMessage(ctx, threadID, taskID, resourceID, "")
				return err
			},
			Clock:       time.Now,
			Interval:    cfg.RouterInterval,
			MaxParallel: cfg.RouterMaxTickets,
			MaxAttempts: cfg.RouterMaxAttempts,
			BatchMax:    cfg.RouterBatchMax,
			Resource:    cfg.RouterResource,
			TriggerTTL:  cfg.RouterTriggerTTL,
			PruneEvery:  cfg.RouterPruneInterval,
		})
		defer routerSvc.Stop()
		go func() {
			if err := routerSvc.Run(routerCtx); err != nil {
				slog.Error("router: beat stopped", "error", err)
			}
		}()
		slog.Info("router: scheduler enabled",
			"interval", cfg.RouterInterval, "batch", cfg.RouterBatchMax,
			"maxTickets", cfg.RouterMaxTickets, "assess", cfg.RouterAssessMode,
			"resource", cfg.RouterResource)
	} else {
		slog.Info("router: scheduler disabled",
			"hint", "set AGENTHUB_ROUTER_ENABLED=true, schedules then fire on their cron expression")
	}

	// Shared files. Off unless a backend is configured, and the service is built
	// either way so "off" is a state the endpoints can report instead of a nil
	// pointer every handler has to guard.
	filesSvc, err := newFilesService(cfg, db)
	if err != nil {
		slog.Error("files", "error", err)
		return 1
	}

	// Voice: the deterministic mock stays the default. A real mode without an
	// endpoint is a deployment gap worth one startup warning, not a per-request
	// refusal — NewSpeech degrades it to the mock, which still transcribes.
	speechSvc := newSpeech(cfg)
	if cfg.SpeechMode == registry.ProviderModeOpenAICompatible {
		if strings.TrimSpace(cfg.SpeechEndpoint) == "" {
			slog.Warn("speech: openai_compatible mode without AGENTHUB_SPEECH_ENDPOINT; falling back to the offline mock")
		} else {
			slog.Info("speech: real provider configured", "stt", cfg.SpeechSTTModel, "tts", cfg.SpeechTTSModel)
		}
	}

	// One resolver for every consumer: the audit/CSRF/rate middleware and the
	// login/OAuth session addresses. Parsing TrustedProxies once at startup keeps
	// the auth hot path from rebuilding it on every request.
	clientResolver := handlers.NewClientIPResolver(cfg)
	deps := handlers.Deps{Cfg: cfg, Hub: h, Reg: reg, DB: db, Log: slog.Default(), Files: filesSvc, Auth: authSvc, Authz: az, Backups: backupSvc, Sources: sources, Threads: threadsStore, Channels: channelsStore, Computers: computersStore, Schedules: schedulesStore, Knowledge: knowledgeStore, Speech: speechSvc, Credentials: modelCreds, Router: routerSvc, Sandboxes: sandboxSvc, ClientIPResolver: clientResolver, RuntimeVersions: versionSvc}

	// The audit trail. Off only when an operator says so: a trail nobody turned
	// on is a trail nobody has when the incident happens.
	var auditRecorder *audit.Recorder
	if cfg.AuditEnabled {
		auditRecorder = audit.New(store.NewAuditStore(db), audit.Options{
			Queue:     cfg.AuditQueue,
			Batch:     cfg.AuditBatch,
			Retention: cfg.AuditRetention,
			Logger:    slog.Default(),
		})
		deps.Audit = auditRecorder
		auditCtx, stopAudit := context.WithCancel(context.Background())
		// The writer is joined by Close() itself (it waits on its own done
		// channel); the retention loop is the one that reads a package knob
		// (auditPruneEvery), so it is registered and waited on here.
		var auditDone sync.WaitGroup
		auditDone.Add(1)
		go func() {
			defer auditDone.Done()
			pruneAudit(auditCtx, auditRecorder, cfg.AuditRetention)
		}()
		go auditRecorder.Run(auditCtx)
		// Retention runs once a day; the writer is flushed last on shutdown, so
		// the process never leaves a half written batch behind.
		defer func() {
			stopAudit()
			auditDone.Wait()
			auditRecorder.Close()
		}()
		slog.Info("audit: API trail enabled",
			"retention", cfg.AuditRetention, "queue", cfg.AuditQueue, "batch", cfg.AuditBatch)
	} else {
		slog.Warn("audit: API trail DISABLED by AGENTHUB_AUDIT_ENABLED=false")
	}
	handler := handlers.Register(deps)

	srv := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           handlers.WrapWithAuditResolver(handler, cfg, clientResolver, auditRecorder),
		ReadHeaderTimeout: 30 * time.Second,
	}

	ctx, stop := notifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		attrs := []any{"port", cfg.HTTPPort, "env", cfg.Env, "build", config.Build()}
		if note := config.BuildNote(); note != "" {
			attrs = append(attrs, "note", note)
		}
		slog.Info("agenthub listening", attrs...)
		// What the single listener answers, so `docker compose logs -f agenthub`
		// (or an attached `docker compose up`) spells out the endpoints behind
		// the port. Host-side port mappings are not visible in here — compose
		// owns those, see `make ports`.
		endpoints := make([]string, 0, len(handlers.Listeners()))
		for _, l := range handlers.Listeners() {
			endpoints = append(endpoints, l.Endpoint+" - "+l.Use)
		}
		slog.Info("agenthub endpoints", "listen", ":"+cfg.HTTPPort, "endpoints", endpoints)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	code := 0
	select {
	case err := <-errCh:
		if err != nil {
			slog.Error("server", "error", err)
			// A listener that never came up is a failed boot: a supervisor has to
			// see it, and a zero exit would tell it the instance ran and stopped.
			code = 1
		}
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown", "error", err)
		code = 1
	}
	slog.Info("agenthub stopped")
	return code
}

// newSandboxStack assembles the execution-environment control plane: the provider
// catalogue, the lease manager and the facade the handlers and adapters talk to.
//
// It returns nil when the feature is switched off, which is what makes the sandbox
// endpoints answer 503 feature_unavailable and the adapters keep their pre-sandbox
// behaviour. Everything else — including a provider that cannot run on this host —
// is a started control plane that fails closed at execution time with
// sandbox_unsupported: refusing loudly beats degrading quietly.
func newSandboxStack(cfg *config.Config, db *gorm.DB) (*sandbox.Service, error) {
	if !cfg.SandboxEnabled {
		slog.Info("sandbox: disabled",
			"hint", "set AGENTHUB_SANDBOX_ENABLED=true to lease execution environments; commands then run where the resource says")
		return nil, nil
	}

	// The queue exists before the catalogue because the remote provider is built
	// on it: a node's long poll *is* the queue, so there is nothing to persist.
	queue := sandbox.NewJobQueue()
	catalogue := sandbox.NewRegistry(sandbox.RegistryOptions{
		Default: cfg.SandboxProvider,
		Clock:   time.Now,
	})
	for _, provider := range builtinSandboxProviders(cfg, queue) {
		if err := catalogue.Register(provider); err != nil {
			return nil, fmt.Errorf("register provider %q: %w", provider.Name(), err)
		}
	}
	for i, spec := range cfg.SandboxProviders {
		provider, err := sandbox.NewDeclarativeProvider(spec)
		if err != nil {
			return nil, fmt.Errorf("AGENTHUB_SANDBOX_PROVIDERS[%d] (%s): %w", i, spec.Name, err)
		}
		if err := catalogue.Register(provider); err != nil {
			// A duplicate name is refused rather than replaced: two definitions of
			// "docker" would make the catalogue lie about what will run.
			return nil, fmt.Errorf("AGENTHUB_SANDBOX_PROVIDERS[%d] (%s): %w", i, spec.Name, err)
		}
	}

	// A host allowlist with nobody to enforce it is a promise the instance cannot
	// keep, so it is said out loud at boot instead of sitting in the config
	// looking like a control. The value still reaches every profile (an operator
	// can read it back from the catalogue), and GrantsNetwork keeps reading it as
	// "no network" until a provider actually filters hosts.
	if len(cfg.SandboxEgressAllowlist) > 0 {
		slog.Warn("sandbox: AGENTHUB_SANDBOX_EGRESS_ALLOWLIST is recorded but not enforced",
			"hosts", len(cfg.SandboxEgressAllowlist),
			"effect", "no provider filters egress yet, so egress_allowlist still means no network",
			"hint", "use the docker provider with an egress sidecar, or leave the setting unset")
	}

	// Say out loud what a sandbox may touch on the host. Without this line the
	// answer to "can a resource mount / ?" lives only in the denylist source.
	hostPolicy := sandboxHostPolicy(cfg)
	if len(hostPolicy.WorkDirRoots) == 0 {
		slog.Info("sandbox: work_dir is limited by the built-in denylist only",
			"effect", "an absolute path outside the system trees (/proc /sys /dev /etc /root /usr /var/lib …) may be shared with a sandbox",
			"hint", "set AGENTHUB_SANDBOX_WORKDIR_ROOTS to a data path to turn work_dir into an allowlist")
	} else {
		slog.Info("sandbox: work_dir is allowlisted", "roots", len(hostPolicy.WorkDirRoots))
	}
	if !hostPolicy.AllowWritableRoot {
		slog.Info("sandbox: the root filesystem stays read-only",
			"hint", "set AGENTHUB_SANDBOX_ALLOW_WRITABLE_ROOT=true to let a resource ask for readonly_root=false")
	}

	sbStore := store.NewSandboxStore(db)
	bus := sandbox.NewBus(sbStore, time.Now)
	manager := sandbox.NewManager(sandbox.ManagerOptions{
		Registry: catalogue,
		Store:    sbStore,
		Defaults: sandboxDefaults(cfg),
		Policy:   sandboxHostPolicy(cfg),
		Limits:   sandboxLimits(cfg),
		IdleTTL:  cfg.SandboxIdleTTL,
		MaxTTL:   cfg.SandboxMaxTTL,
		// The ceilings are what keeps one tenant from filling the host, and the
		// router's concurrency is checked against them in config.Validate.
		MaxPerOwner: cfg.SandboxMaxPerOwner,
		MaxTotal:    cfg.SandboxMaxTotal,
		Bus:         bus,
		Clock:       time.Now,
		Log:         slog.Default(),
	})
	service := sandbox.NewService(sandbox.ServiceOptions{
		Manager:  manager,
		Registry: catalogue,
		Bus:      bus,
		Queue:    queue,
		Interval: cfg.SandboxSweepInterval,
		Clock:    time.Now,
		Log:      slog.Default(),
	})

	// Probe the default provider once at boot so the reason a host cannot execute
	// appears in the startup log rather than waiting for the first task to fail.
	info, ierr := catalogue.Info(context.Background(), cfg.SandboxProvider)
	switch {
	case ierr != nil:
		slog.Warn("sandbox: default provider is not registered",
			"provider", cfg.SandboxProvider, "error", ierr.Error())
	case !info.Available:
		slog.Warn("sandbox: default provider cannot run on this host, execution will be refused",
			"provider", cfg.SandboxProvider, "reason", info.Reason,
			"hint", "install the runtime, point AGENTHUB_SANDBOX_PROVIDER at another provider, or set it to mock for an offline instance")
	default:
		slog.Info("sandbox: control plane ready",
			"provider", cfg.SandboxProvider, "layer", info.Layer, "isolation", info.Isolation,
			"providers", len(catalogue.Names()),
			"maxTotal", cfg.SandboxMaxTotal, "idleTTL", cfg.SandboxIdleTTL,
			// The numbers a resource inherits and the ones it may never exceed,
			// plus what the default backend can actually apply: "cpu,memory,pids"
			// for a container, an empty list for a bare process.
			"default", sandboxDefaults(cfg).Profile().String(),
			"ceiling", sandboxLimits(cfg).String(),
			"enforces", info.Limits)
	}
	return service, nil
}

// builtinSandboxProviders is the shipped catalogue. It is registered in full even
// when most entries cannot run here: the console's job is to show what could be
// enabled, with the probe's reason next to each unavailable entry.
//
// gVisor and Kata are the same container backend with a different --runtime, not
// two implementations: giving them their own code would only let the three drift
// apart.
func builtinSandboxProviders(cfg *config.Config, queue *sandbox.JobQueue) []sandbox.Provider {
	host := cfg.SandboxDockerHost
	runtime := strings.TrimSpace(cfg.SandboxRuntime)
	bin := func(name string) string {
		if dir := strings.TrimSpace(cfg.SandboxBinDir); dir != "" {
			return filepath.Join(dir, name)
		}
		return name
	}
	providers := []sandbox.Provider{
		sandbox.NewDockerProvider(sandbox.ProviderDocker, bin("docker"), runtime, host),
		sandbox.NewDockerProvider("podman", bin("podman"), "", host),
		sandbox.NewDockerProvider("gvisor", bin("docker"), runtimeOrDefault(runtime, "runsc"), host),
		sandbox.NewDockerProvider("kata", bin("docker"), runtimeOrDefault(runtime, "kata"), host),
		sandbox.NewBwrapProvider(),
		sandbox.NewLocalProvider(),
		sandbox.NewMockProvider(),
		sandbox.NewRemoteProvider(queue),
	}
	// The hosted platforms are catalogue entries, not SDK integrations: each one
	// talks to an operator-run shim so no vendor code lands in this binary.
	for _, preset := range sandbox.PlatformPresets() {
		providers = append(providers, sandbox.NewHTTPProvider(preset, os.Getenv))
	}
	return providers
}

// sandboxHostPolicy is the instance's filesystem answer for sandboxes: where a
// resource's work_dir may live and whether it may opt out of the read-only root.
// The zero value is safe, so an unset environment means "read-only root, host
// directories only where the shipped denylist allows".
func sandboxHostPolicy(cfg *config.Config) sandbox.HostPolicy {
	return sandbox.HostPolicy{
		WorkDirRoots:      cfg.SandboxWorkDirRoots,
		AllowWritableRoot: cfg.SandboxAllowWritableRoot,
	}
}

// sandboxChecker refuses a resource that names an execution provider this host
// cannot run, while the record is being written rather than on its first use.
func sandboxChecker(svc *sandbox.Service) func(string) error {
	return func(name string) error {
		_, _, err := svc.Registry().RequireAvailable(context.Background(), name)
		return err
	}
}

// sandboxPolicy is the write-time gate: the work directory must sit inside what
// the instance allows, and a resource may tighten a quota but never widen it
// past the ceiling.
func sandboxPolicy(cfg *config.Config) func(*registry.SandboxConfig) error {
	policy, limits := sandboxHostPolicy(cfg), sandboxLimits(cfg)
	return func(c *registry.SandboxConfig) error {
		profile := c.Profile()
		if err := sandbox.ValidateHostPolicy(profile, policy); err != nil {
			return err
		}
		return limits.Exceeds(profile)
	}
}

// sandboxLimits is the ceiling a resource cannot talk its way past. Kept next to
// sandboxDefaults because the two are read together: the first says what a
// resource inherits, the second says how far past it the operator allows.
func sandboxLimits(cfg *config.Config) sandbox.Limits {
	return sandbox.Limits{
		CPU:       defaultIfZero(cfg.SandboxMaxCPU, 4),
		MemoryMB:  defaultIfZero(cfg.SandboxMaxMemoryMB, 4096),
		PidsLimit: defaultIfZero(cfg.SandboxMaxPidsLimit, 512),
	}
}

// defaultIfZero keeps a hand-built Config usable: an unset quota falls back to the
// shipped number instead of creating a sandbox with zero of everything.
func defaultIfZero[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

// sandboxDefaults is the instance-wide policy a resource inherits. Its whole
// purpose is that a resource which names nothing still gets a closed sandbox:
// no network, a read-only root, a capped output and no caller-supplied arguments.
func sandboxDefaults(cfg *config.Config) sandbox.Defaults {
	timeout := cfg.CLITimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return sandbox.Defaults{
		Provider:    cfg.SandboxProvider,
		Runtime:     cfg.SandboxRuntime,
		Image:       cfg.SandboxDefaultImage,
		Network:     sandbox.NetworkNone,
		EgressAllow: cfg.SandboxEgressAllowlist,
		// The quotas are operator settings rather than literals: "1 CPU and 1 GiB"
		// is a guess about the host, and a resource used to be able to overwrite
		// the guess with any number it liked. A hand-built Config that leaves them
		// zeroed still gets the shipped floor.
		CPU:            defaultIfZero(cfg.SandboxCPU, 1),
		MemoryMB:       defaultIfZero(cfg.SandboxMemoryMB, 1024),
		PidsLimit:      defaultIfZero(cfg.SandboxPidsLimit, 128),
		TimeoutMS:      int(timeout / time.Millisecond),
		MaxOutputBytes: cfg.MaxOutputBytes,
		// PATH only, plus the four variables every CLI expects to find. The
		// agenthub process's own environment (DATABASE_URL, API keys) is never
		// inherited into a sandbox.
		EnvAllow:   []string{"PATH", "HOME", "LANG", "TZ", "TERM"},
		ArgsPolicy: sandbox.ArgsNone,
		ReuseScope: "",
		IdleTTL:    cfg.SandboxIdleTTL,
	}
}

func runtimeOrDefault(runtime, fallback string) string {
	if runtime != "" {
		return runtime
	}
	return fallback
}

// newBackupService assembles the checkpoint service.
//
// It never fails the boot: an unusable backup directory is logged and the
// feature comes up disabled, because losing the console over a missing volume
// would be a worse outcome than not taking backups for one boot.
func newBackupService(cfg *config.Config, db *gorm.DB, h *hub.Hub, pusher hub.PushNotifier) *backup.Service {
	log := slog.Default()
	if !cfg.BackupEnabled() {
		log.Info("backup: disabled", "hint", "set AGENTHUB_BACKUP_DIR to enable database checkpoints")
		return backup.New(backup.Options{Log: log})
	}
	// The directory is usually a mounted volume that appears with the
	// container; creating it keeps a fresh deployment from failing on a path
	// nobody has written to yet.
	if err := os.MkdirAll(cfg.BackupDir, 0o750); err != nil {
		log.Error("backup: directory is not usable", "dir", cfg.BackupDir, "error", err)
		return backup.New(backup.Options{Log: log})
	}
	// "" means auto: pg_dump when the runtime image has the client, the
	// built-in COPY engine otherwise. The engine name travels with every
	// archive, so the two never have to agree.
	engine, err := backup.SelectEngine(cfg.DatabaseURL, "")
	if err != nil {
		log.Error("backup: no dump engine available", "error", err)
		return backup.New(backup.Options{Dir: cfg.BackupDir, Log: log})
	}
	log.Info("backup: enabled", "dir", cfg.BackupDir, "engine", engine.Name())

	// After a restore the in-memory state still describes the database that
	// was replaced. The registry and the task store read PostgreSQL on every
	// call, so only two things here do hold state: the event sequence
	// counter, and the push log the console reads back.
	reload := backupReloaders(h, pusher)
	opts := backup.Options{
		Dir:     cfg.BackupDir,
		Engine:  engine,
		Store:   store.NewBackupStore(db),
		Quiesce: h,
		Reload:  reload,
		// Applied is how a restore compares the archive's schema against this
		// build; Migrate catches the database up when the archive is older.
		Applied: backupApplied(db),
		Migrate: backupMigrate(db),
		Log:     log,
	}
	// At-rest encryption for backups: a stolen backup volume is useless without
	// the key. Left unset means plaintext archives (the previous behaviour).
	if cfg.EncryptionKey != "" {
		opts.Key = []byte(cfg.EncryptionKey)
	}
	return backup.New(opts)
}

// sessionSweepEvery and auditPruneEvery are how often the two housekeeping
// loops wake up. Variables only so a test can drive one pass without waiting an
// hour or a day; the shipping intervals are unchanged.
var (
	sessionSweepEvery = time.Hour
	auditPruneEvery   = 24 * time.Hour
)

// backupReloaders rebuilds the two things this process caches after a restore
// replaced the database underneath it: the event sequence counter and the push
// log the console reads back.
func backupReloaders(h *hub.Hub, pusher hub.PushNotifier) backup.Reloader {
	return backup.Reloaders(
		backup.ReloaderFunc(func(context.Context) error { return h.ResetEventSeq() }),
		backup.ReloaderFunc(func(context.Context) error { pusher.Reset(); return nil }),
	)
}

// backupApplied reports the schema this build can read, so a restore can refuse
// an archive written by a newer one.
func backupApplied(db *gorm.DB) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return store.Applied(db) }
}

// backupMigrate catches the database up to an archive written by an older build.
func backupMigrate(db *gorm.DB) func() error {
	return func() error { return store.Migrate(db) }
}

// sweepSessions deletes sessions that expired a while ago. Revoked sessions are
// kept for a day: they are the record of who was logged out and when.
func sweepSessions(ctx context.Context, sessions auth.SessionStore) {
	sweep := func() {
		if err := sessions.DeleteExpired(ctx, time.Now().UTC().Add(-24*time.Hour)); err != nil {
			slog.Warn("auth: sweep expired sessions", "error", err)
		}
	}
	sweep()
	ticker := time.NewTicker(sessionSweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// syncSources pulls every enabled upstream registry on a fixed interval.
//
// A failed source is logged and skipped: one unreachable registry must not
// stop the others, and the outcome is recorded on the source itself so the
// console can show it.
func syncSources(ctx context.Context, sources *registry.SourceService, interval time.Duration) {
	run := func() {
		for id, res := range sources.SyncAll(ctx, "") {
			if res.Status == registry.SyncStatusFailed {
				slog.Warn("registry: scheduled sync failed", "source", id, "code", res.Error)
				continue
			}
			slog.Info("registry: scheduled sync", "source", id,
				"imported", res.Imported, "updated", res.Updated, "skipped", res.Skipped)
		}
	}
	run()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// runMigrations applies the schema on the DDL connection.
//
// Two roles is the point: the runtime role must not own the tables, or it could
// disable the row level security policies guarding them. Falling back to the
// runtime DSN keeps a single-role deployment working, at the cost of a weaker
// boundary, so the fallback is logged rather than hidden.
func runMigrations(cfg *config.Config, db *gorm.DB) error {
	if strings.TrimSpace(cfg.MigrateDatabaseURL) == "" {
		slog.Warn("migrate: AGENTHUB_MIGRATE_DATABASE_URL is unset, running DDL on the runtime role",
			"hint", "point it at a schema owning role so the runtime role never owns a table")
		return store.Migrate(db)
	}
	migDB, err := store.OpenWithOptions(cfg.MigrateDatabaseURL, store.OpenOptions{})
	if err != nil {
		return err
	}
	defer func() {
		if cerr := store.Close(migDB); cerr != nil {
			slog.Warn("migrate: close connection", "error", cerr)
		}
	}()
	return store.Migrate(migDB)
}

// pruneAudit expires audit rows past the retention window once a day. It is the
// only path allowed to delete: the append-only trigger checks the retention
// identity, and the recorder sets it for the transaction.
func pruneAudit(ctx context.Context, rec *audit.Recorder, retention time.Duration) {
	if retention <= 0 {
		return
	}
	ticker := time.NewTicker(auditPruneEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := rec.Prune(ctx)
			if err != nil {
				slog.Warn("audit: retention pass failed", "error", err)
				continue
			}
			if n > 0 {
				slog.Info("audit: expired rows", "rows", n, "retention", retention)
			}
		}
	}
}

func setupLogger(cfg *config.Config) {
	level := slog.LevelInfo
	if cfg.Env == "dev" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
}

// routerGenerator builds the semantic layer's model backend. It returns nil — and
// so leaves the scheduler on its program rules — in three cases, each logged:
// the mode is "rule", no real provider is configured, or no kind=model resource
// exists. The mock provider deliberately does not qualify: it answers with a
// summary rather than JSON, which the assessor would reject on every beat, and a
// layer that always fails is worse than one that is honestly absent.
func routerGenerator(cfg *config.Config, reg *registry.Registry, resolvers ...adapter.ModelAPIKeyResolver) router.Generator {
	if cfg.RouterAssessMode != config.RouterAssessModel {
		return nil
	}
	if cfg.ModelRouterMode != registry.ProviderModeOpenAICompatible {
		slog.Warn("router: semantic assessment needs a real model provider",
			"hint", "set AGENTHUB_MODEL_ROUTER_MODE="+registry.ProviderModeOpenAICompatible+" and configure the model resource; running on the program rules")
		return nil
	}
	entry := pickModelEntry(reg, cfg.RouterAssessResource)
	if entry == nil {
		slog.Warn("router: no usable kind=model resource", "resource", cfg.RouterAssessResource,
			"hint", "register one, or set AGENTHUB_ROUTER_ASSESS_RESOURCE; running on the program rules")
		return nil
	}
	slog.Info("router: semantic assessment via model resource", "resource", entry.ID, "name", entry.Name)
	return adapter.NewModelRouterFor(entry, cfg.ModelRouterMode, resolvers...)
}

// pickModelEntry returns the requested model resource, or the first healthy one.
func pickModelEntry(reg *registry.Registry, id string) *registry.Entry {
	if reg == nil {
		return nil
	}
	if id != "" {
		entry, ok := reg.Get(id)
		if !ok || entry.Kind != registry.KindModel {
			return nil
		}
		return entry
	}
	for _, entry := range reg.List(string(registry.KindModel), "") {
		if entry.Health != registry.HealthUnhealthy {
			return entry
		}
	}
	return nil
}

// threadHistory feeds the tail of a conversation into the worker brief, so a
// follow-up does not force the worker to re-read the whole thread.
func threadHistory(ts threads.Store) router.HistoryProvider {
	if ts == nil {
		return nil
	}
	return func(ctx context.Context, threadID string, limit int) ([]string, error) {
		msgs, err := ts.ListMessages(ctx, threadID, 0)
		if err != nil {
			return nil, err
		}
		start := len(msgs) - limit
		if start < 0 {
			start = 0
		}
		out := make([]string, 0, len(msgs)-start)
		for _, m := range msgs[start:] {
			out = append(out, m.AuthorType+": "+m.Body)
		}
		return out, nil
	}
}

// newFilesService builds the shared-file service from the configuration.
//
// Off is the default and stays a working deployment: the service is still
// constructed, with no backend, so /api/files answers files_disabled instead of
// failing with a nil pointer. A backend that cannot be built is fatal — an
// instance that would reject every upload should say so at boot, not on the
// first attempt.
// newSpeech maps the configuration onto the adapter's voice options. Keeping it
// a function makes the three deployment shapes — mock, real, and a real mode
// without an endpoint — testable without starting the process.
func newSpeech(cfg *config.Config) adapter.Speech {
	return adapter.NewSpeech(adapter.SpeechOptions{
		Mode:      cfg.SpeechMode,
		Endpoint:  cfg.SpeechEndpoint,
		APIKeyEnv: cfg.SpeechAPIKeyEnv,
		STTModel:  cfg.SpeechSTTModel,
		TTSModel:  cfg.SpeechTTSModel,
		Timeout:   cfg.SpeechTimeout,
		MaxBytes:  int64(cfg.AudioMaxBytes),
		Egress:    cfg.SpeechEgressAllowlist,
	})
}

func newFilesService(cfg *config.Config, db *gorm.DB) (*files.Service, error) {
	if db == nil {
		return nil, nil
	}
	var backend files.Backend
	switch cfg.FilesStore {
	case config.FilesStoreLocal:
		local, err := files.NewLocalBackend(cfg.FilesDir)
		if err != nil {
			return nil, fmt.Errorf("AGENTHUB_FILES_DIR is unusable: %w", err)
		}
		backend = local
		slog.Info("files: shared files enabled", "backend", local.Name(), "dir", local.Dir(),
			"maxBytes", cfg.FilesMaxBytes)
	case config.FilesStoreS3:
		s3, err := files.NewS3Backend(files.S3Options{
			Endpoint:  cfg.FilesS3Endpoint,
			Bucket:    cfg.FilesS3Bucket,
			Region:    cfg.FilesS3Region,
			PathStyle: cfg.FilesS3PathStyle,
			// The names are configuration; the values are the environment's. A key
			// is never read from the config file and never logged.
			AccessKey: os.Getenv(cfg.FilesS3AccessKeyEnv),
			SecretKey: os.Getenv(cfg.FilesS3SecretKeyEnv),
		})
		if err != nil {
			return nil, fmt.Errorf("the S3 backend is misconfigured: %w", err)
		}
		backend = s3
		slog.Info("files: shared files enabled", "backend", s3.Name(), "bucket", s3.Bucket(),
			"pathStyle", cfg.FilesS3PathStyle, "maxBytes", cfg.FilesMaxBytes)
	default:
		slog.Info("files: shared files disabled (set AGENTHUB_FILES_STORE=local or s3)")
	}
	svc, err := files.NewService(files.Options{
		Store:    store.NewFilesStore(db),
		Backend:  backend,
		MaxBytes: cfg.FilesMaxBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("cannot build the service: %w", err)
	}
	return svc, nil
}
