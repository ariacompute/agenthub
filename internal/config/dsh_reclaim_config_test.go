package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDshReclaimConfigValidation(t *testing.T) {
	cfg := validBaseConfig()
	if cfg.DshReclaimEnabled() {
		t.Fatal("reclaim must be disabled without targets")
	}

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("agent-admin-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg = validBaseConfig()
	cfg.DshReclaimInterval = time.Minute
	cfg.DshReclaimTargets = []string{"https://agent-a:3000"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("enabled reclaim without a token file must fail validation")
	}

	cfg = validBaseConfig()
	cfg.DshReclaimInterval = time.Minute
	cfg.DshReclaimTargets = []string{"agent-a:3000"}
	cfg.DshReclaimTokenFile = tokenPath
	if err := cfg.Validate(); err == nil {
		t.Fatal("a relative/non-http target must fail validation")
	}

	cfg = validBaseConfig()
	cfg.DshReclaimInterval = time.Minute
	cfg.DshReclaimTimeout = 30 * time.Second
	cfg.DshReclaimTargets = []string{"https://agent-a:3000", "https://agent-b.internal"}
	cfg.DshReclaimTokenFile = tokenPath
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid reclaim config rejected: %v", err)
	}
	if !cfg.DshReclaimEnabled() {
		t.Fatal("reclaim should be enabled")
	}

	// A zero interval disables the scheduler even when targets remain listed.
	cfg.DshReclaimInterval = 0
	if cfg.DshReclaimEnabled() {
		t.Fatal("zero interval must disable reclaim")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled reclaim should not validate targets: %v", err)
	}
}

var dshReclaimEnvKeys = []string{
	"AGENTHUB_DSH_RECLAIM_INTERVAL_SEC",
	"AGENTHUB_DSH_RECLAIM_TARGETS",
	"AGENTHUB_DSH_RECLAIM_TOKEN_FILE",
	"AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC",
	"AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC",
}

func TestDshReclaimConfigLoadsFromEnvironment(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://agenthub:agenthub@localhost:5434/agenthub")
	for _, key := range dshReclaimEnvKeys {
		t.Setenv(key, "")
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if cfg.DshReclaimInterval != 60*time.Second || cfg.DshReclaimTimeout != 30*time.Second {
		t.Fatalf("default interval/timeout = %v/%v, want 60s/30s", cfg.DshReclaimInterval, cfg.DshReclaimTimeout)
	}
	if len(cfg.DshReclaimTargets) != 0 || cfg.DshReclaimTokenFile != "" || cfg.DshReclaimEnabled() {
		t.Fatalf("default reclaim config = %+v", cfg)
	}
	if cfg.RuntimeVersionInterval != 60*time.Second || cfg.RuntimeVersionEnabled() {
		t.Fatalf("default runtime version config = %+v", cfg)
	}

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("agent-admin-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "5")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TARGETS", " https://agent-a:3000/ , https://agent-b.internal ")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", tokenPath)
	t.Setenv("AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC", "7")
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "9")

	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load overrides: %v", err)
	}
	if cfg.DshReclaimInterval != 5*time.Second || cfg.DshReclaimTimeout != 7*time.Second {
		t.Fatalf("overridden interval/timeout = %v/%v, want 5s/7s", cfg.DshReclaimInterval, cfg.DshReclaimTimeout)
	}
	if len(cfg.DshReclaimTargets) != 2 || cfg.DshReclaimTargets[0] != "https://agent-a:3000/" || cfg.DshReclaimTargets[1] != "https://agent-b.internal" {
		t.Fatalf("overridden targets = %v", cfg.DshReclaimTargets)
	}
	if cfg.DshReclaimTokenFile != tokenPath || !cfg.DshReclaimEnabled() {
		t.Fatalf("overridden token/enabled = %q/%v", cfg.DshReclaimTokenFile, cfg.DshReclaimEnabled())
	}
	if cfg.RuntimeVersionInterval != 9*time.Second || !cfg.RuntimeVersionEnabled() {
		t.Fatalf("overridden runtime version interval/enabled = %v/%v", cfg.RuntimeVersionInterval, cfg.RuntimeVersionEnabled())
	}

	// Unparsable numbers fall back to the defaults rather than failing boot.
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "soon")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TIMEOUT_SEC", "later")
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "later")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with garbage numbers: %v", err)
	}
	if cfg.DshReclaimInterval != 60*time.Second || cfg.DshReclaimTimeout != 30*time.Second || !cfg.DshReclaimEnabled() {
		t.Fatalf("garbage numbers = %v/%v enabled=%v", cfg.DshReclaimInterval, cfg.DshReclaimTimeout, cfg.DshReclaimEnabled())
	}
	if cfg.RuntimeVersionInterval != 60*time.Second || !cfg.RuntimeVersionEnabled() {
		t.Fatalf("garbage runtime version interval = %v enabled=%v", cfg.RuntimeVersionInterval, cfg.RuntimeVersionEnabled())
	}

	// Zero intervals disable both features, so unrelated target/token values
	// are ignored when neither scheduler is on.
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "0")
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "0")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TARGETS", "not-a-url")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", "")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with intervals 0: %v", err)
	}
	if cfg.DshReclaimInterval != 0 || cfg.DshReclaimEnabled() {
		t.Fatalf("interval 0 must disable reclaim, got %v enabled=%v", cfg.DshReclaimInterval, cfg.DshReclaimEnabled())
	}
	if cfg.RuntimeVersionEnabled() {
		t.Fatal("runtime version 0 must disable runtime version polling")
	}

	// The two switches are independent: reclaim can be off while runtime
	// version polling keeps its own beat with the shared targets and token.
	t.Setenv("AGENTHUB_DSH_RECLAIM_TARGETS", "https://agent-a:3000")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", tokenPath)
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "9")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with reclaim off and runtime versions on: %v", err)
	}
	if cfg.DshReclaimEnabled() {
		t.Fatal("reclaim interval 0 must keep reclaim disabled")
	}
	if !cfg.RuntimeVersionEnabled() || cfg.RuntimeVersionInterval != 9*time.Second {
		t.Fatalf("runtime versions should run independently: interval=%v enabled=%v",
			cfg.RuntimeVersionInterval, cfg.RuntimeVersionEnabled())
	}

	// A negative interval from the environment is refused rather than silently
	// disabling a fully configured scheduler.
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "-1")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TARGETS", "https://agent-a:3000")
	t.Setenv("AGENTHUB_DSH_RECLAIM_TOKEN_FILE", tokenPath)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "AGENTHUB_DSH_RECLAIM_INTERVAL_SEC") {
		t.Fatalf("Load with a negative interval: err = %v, want an INTERVAL_SEC refusal", err)
	}

	// The runtime version beat refuses a negative number the same way.
	t.Setenv("AGENTHUB_DSH_RECLAIM_INTERVAL_SEC", "60")
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "-5")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC") {
		t.Fatalf("Load with a negative runtime version interval: err = %v, want a RUNTIME_VERSION refusal", err)
	}

	// Zero turns off only the version poller; reclaim keeps its own schedule.
	t.Setenv("AGENTHUB_RUNTIME_VERSION_INTERVAL_SEC", "0")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with runtime version polling off: %v", err)
	}
	if cfg.DshReclaimInterval != 60*time.Second || !cfg.DshReclaimEnabled() {
		t.Fatalf("reclaim disabled by the runtime version beat: interval=%v enabled=%v",
			cfg.DshReclaimInterval, cfg.DshReclaimEnabled())
	}
	if cfg.RuntimeVersionInterval != 0 || cfg.RuntimeVersionEnabled() {
		t.Fatalf("runtime version polling = %v enabled=%v, want off",
			cfg.RuntimeVersionInterval, cfg.RuntimeVersionEnabled())
	}
}

func TestDshReclaimConfigRejectsDetailProblems(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenPath, []byte("agent-admin-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyPath := filepath.Join(dir, "empty")
	if err := os.WriteFile(emptyPath, []byte(" \n\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := func() *Config {
		cfg := validBaseConfig()
		cfg.DshReclaimInterval = time.Minute
		cfg.DshReclaimTimeout = 30 * time.Second
		cfg.DshReclaimTargets = []string{"https://agent-a:3000"}
		cfg.DshReclaimTokenFile = tokenPath
		return cfg
	}
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{name: "negative interval", mutate: func(c *Config) { c.DshReclaimInterval = -time.Second }, want: "INTERVAL_SEC must not be negative"},
		{name: "runtime-only missing token", mutate: func(c *Config) {
			c.DshReclaimInterval = 0
			c.RuntimeVersionInterval = time.Minute
			c.DshReclaimTokenFile = "   "
		}, want: "TOKEN_FILE is required"},
		{name: "runtime-only zero timeout", mutate: func(c *Config) {
			c.DshReclaimInterval = 0
			c.RuntimeVersionInterval = time.Minute
			c.DshReclaimTimeout = 0
		}, want: "TIMEOUT_SEC"},
		{name: "runtime-only invalid target", mutate: func(c *Config) {
			c.DshReclaimInterval = 0
			c.RuntimeVersionInterval = time.Minute
			c.DshReclaimTargets = []string{"agent-a:3000"}
		}, want: "TARGETS"},
		{name: "negative runtime version interval", mutate: func(c *Config) { c.RuntimeVersionInterval = -time.Second }, want: "RUNTIME_VERSION_INTERVAL_SEC must not be negative"},
		{name: "zero timeout", mutate: func(c *Config) { c.DshReclaimTimeout = 0 }, want: "TIMEOUT_SEC"},
		{name: "negative timeout", mutate: func(c *Config) { c.DshReclaimTimeout = -time.Second }, want: "TIMEOUT_SEC"},
		{name: "relative target", mutate: func(c *Config) { c.DshReclaimTargets = []string{"agent-a:3000"} }, want: "TARGETS"},
		{name: "target with query", mutate: func(c *Config) { c.DshReclaimTargets = []string{"https://agent-a:3000/?x=1"} }, want: "TARGETS"},
		{name: "target with fragment", mutate: func(c *Config) { c.DshReclaimTargets = []string{"https://agent-a:3000/#frag"} }, want: "TARGETS"},
		{name: "target with credentials", mutate: func(c *Config) { c.DshReclaimTargets = []string{"https://user:pass@agent-a:3000"} }, want: "TARGETS"},
		{name: "plaintext non-loopback target", mutate: func(c *Config) { c.DshReclaimTargets = []string{"http://agent-a:3000"} }, want: "https://"},
		{name: "plaintext local network target", mutate: func(c *Config) { c.DshReclaimTargets = []string{"http://192.168.1.10:3000"} }, want: "https://"},
		{name: "blank token file setting", mutate: func(c *Config) { c.DshReclaimTokenFile = "   " }, want: "TOKEN_FILE is required"},
		{name: "missing token file", mutate: func(c *Config) { c.DshReclaimTokenFile = filepath.Join(dir, "missing") }, want: "TOKEN_FILE"},
		{name: "empty token file", mutate: func(c *Config) { c.DshReclaimTokenFile = emptyPath }, want: "is empty"},
		{name: "token file is a directory", mutate: func(c *Config) { c.DshReclaimTokenFile = dir }, want: "is a directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.mutate(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("invalid reclaim config was accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}

	// An instance that only polls versions still validates the shared admin
	// plane settings.
	versionsOnly := base()
	versionsOnly.DshReclaimInterval = 0
	versionsOnly.RuntimeVersionInterval = time.Minute
	if err := versionsOnly.Validate(); err != nil {
		t.Fatalf("runtime-only config rejected: %v", err)
	}

	// Whitespace around targets and the token path is normalized at validation.
	valid := base()
	valid.DshReclaimTargets = []string{" http://127.0.0.1:3000/ ", " https://agent-b.internal/ "}
	valid.DshReclaimTokenFile = " " + tokenPath + " "
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config with whitespace rejected: %v", err)
	}
}
