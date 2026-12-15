package registry

import (
	"context"
	"strings"
	"testing"

	"agenthub/internal/httputil"
)

func modelCredentialEntry(cfg *ModelConfig) *Entry {
	return &Entry{
		Kind:       KindModel,
		Name:       "direct",
		KindConfig: &KindConfig{Model: cfg},
	}
}

func TestTakeModelAPIKey(t *testing.T) {
	base := func() *ModelConfig {
		return &ModelConfig{
			ProviderMode: ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
		}
	}

	cfg := base()
	cfg.APIKey = "  sk-secret  "
	e := modelCredentialEntry(cfg)
	intent, err := TakeModelAPIKey(e, ProviderModeMock)
	if err != nil {
		t.Fatalf("take key: %v", err)
	}
	if intent.APIKey != "sk-secret" || intent.Clear {
		t.Fatalf("intent = %+v", intent)
	}
	if cfg.APIKey != "" || cfg.ClearAPIKey || cfg.APIKeyConfigured {
		t.Fatalf("write-only fields were not stripped: %+v", cfg)
	}

	clearCfg := base()
	clearCfg.ClearAPIKey = true
	intent, err = TakeModelAPIKey(modelCredentialEntry(clearCfg), ProviderModeMock)
	if err != nil || !intent.Clear || intent.APIKey != "" {
		t.Fatalf("clear intent = %+v, %v", intent, err)
	}

	cases := []struct {
		name string
		cfg  *ModelConfig
		mode string
	}{
		{"key and env", func() *ModelConfig { c := base(); c.APIKey = "sk"; c.APIKeyEnv = "OPENAI_API_KEY"; return c }(), ProviderModeMock},
		{"key and clear", func() *ModelConfig { c := base(); c.APIKey = "sk"; c.ClearAPIKey = true; return c }(), ProviderModeMock},
		{"key in mock mode", func() *ModelConfig { c := base(); c.ProviderMode = ProviderModeMock; c.APIKey = "sk"; return c }(), ProviderModeMock},
		{"key above limit", func() *ModelConfig {
			c := base()
			c.APIKey = strings.Repeat("a", MaxModelAPIKeyLen+1)
			return c
		}(), ProviderModeMock},
	}
	for _, tc := range cases {
		e := modelCredentialEntry(tc.cfg)
		_, err := TakeModelAPIKey(e, tc.mode)
		if code := httputil.AsError(err).Code; code != CodeInvalidKindConfig {
			t.Fatalf("%s: code = %q, want invalid_kind_config", tc.name, code)
		}
		if tc.cfg.APIKey != "" {
			t.Fatalf("%s: plaintext key survived the rejected request", tc.name)
		}
	}
}

func TestRegistryModelCredentialPreserveReplaceClear(t *testing.T) {
	reg := New()
	cfg := &ModelConfig{
		ProviderMode: ProviderModeOpenAICompatible,
		Endpoint:     "https://model.test/v1",
		ModelID:      "gpt",
	}
	e := modelCredentialEntry(cfg)
	e.Visibility = VisibilityPublic
	first := &ModelCredentialChange{Set: true, Ciphertext: "cipher-1"}
	stored, err := reg.UpsertWithModelCredential(e, first)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if stored.KindConfig.Model.APIKeyConfigured != true {
		t.Fatal("created resource must report configured")
	}
	cipher, err := reg.ModelAPIKeyCiphertext(context.Background(), stored.ID)
	if err != nil || cipher != "cipher-1" {
		t.Fatalf("cipher = %q, %v", cipher, err)
	}

	// An update with no credential intent keeps the stored ciphertext.
	updatedCfg := *stored.KindConfig.Model
	updatedCfg.ModelID = "gpt-2"
	updated := &Entry{ID: stored.ID, Kind: KindModel, Name: "direct", Visibility: VisibilityPublic, KindConfig: &KindConfig{Model: &updatedCfg}}
	stored, err = reg.UpsertWithModelCredential(updated, nil)
	if err != nil {
		t.Fatalf("preserve: %v", err)
	}
	if !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("preserve: configured flag dropped")
	}
	if cipher, _ := reg.ModelAPIKeyCiphertext(context.Background(), stored.ID); cipher != "cipher-1" {
		t.Fatalf("preserve: cipher = %q", cipher)
	}

	// A clear removes both the ciphertext and the derived flag.
	stored, err = reg.UpsertWithModelCredential(updated, &ModelCredentialChange{Set: true, Ciphertext: ""})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("clear: configured flag still true")
	}
	if cipher, _ := reg.ModelAPIKeyCiphertext(context.Background(), stored.ID); cipher != "" {
		t.Fatalf("clear: cipher = %q", cipher)
	}
}

func TestKindConfigSummaryDoesNotLeakStoredKey(t *testing.T) {
	summary := KindConfigSummary(&KindConfig{Model: &ModelConfig{APIKeyConfigured: true}})
	if !strings.Contains(summary, "key=true") || strings.Contains(summary, "sk-") {
		t.Fatalf("summary = %q", summary)
	}
}
