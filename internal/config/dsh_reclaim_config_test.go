package config

import (
	"os"
	"path/filepath"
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
	cfg.DshReclaimTargets = []string{"http://agent-a:3000"}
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
	cfg.DshReclaimTargets = []string{"http://agent-a:3000", "https://agent-b.internal"}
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
