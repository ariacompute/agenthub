package registry

import (
	"context"
	"errors"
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

func TestTakeModelAPIKeyNoopAndBoundaries(t *testing.T) {
	base := func() *ModelConfig {
		return &ModelConfig{
			ProviderMode: ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
		}
	}

	if intent, err := TakeModelAPIKey(nil, ProviderModeMock); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("nil entry = %+v, %v", intent, err)
	}
	if intent, err := TakeModelAPIKey(&Entry{Kind: KindAgent}, ProviderModeMock); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("non-model entry = %+v, %v", intent, err)
	}
	noCred := base()
	noCred.APIKeyConfigured = true
	intent, err := TakeModelAPIKey(modelCredentialEntry(noCred), ProviderModeMock)
	if err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("no credential input = %+v, %v", intent, err)
	}
	if noCred.APIKeyConfigured {
		t.Fatal("derived configured flag must always be stripped from input")
	}

	whitespace := base()
	whitespace.APIKey = "   "
	if intent, err := TakeModelAPIKey(modelCredentialEntry(whitespace), ProviderModeMock); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("whitespace key = %+v, %v", intent, err)
	}

	maxKey := base()
	maxKey.APIKey = "  " + strings.Repeat("a", MaxModelAPIKeyLen) + "  "
	intent, err = TakeModelAPIKey(modelCredentialEntry(maxKey), ProviderModeMock)
	if err != nil || len(intent.APIKey) != MaxModelAPIKeyLen {
		t.Fatalf("max length key: len=%d err=%v", len(intent.APIKey), err)
	}

	clearEnv := base()
	clearEnv.ClearAPIKey = true
	clearEnv.APIKeyEnv = "OPENAI_API_KEY"
	intent, err = TakeModelAPIKey(modelCredentialEntry(clearEnv), ProviderModeMock)
	if err != nil || !intent.Clear || intent.APIKey != "" {
		t.Fatalf("clear with env = %+v, %v", intent, err)
	}
	if clearEnv.ClearAPIKey || clearEnv.APIKeyEnv != "OPENAI_API_KEY" {
		t.Fatalf("clear must strip only write-only fields: %+v", clearEnv)
	}
}

func TestRegistryModelCredentialStorePath(t *testing.T) {
	store := newMemResourceStore()
	reg := NewWithStore(store)
	cfg := &ModelConfig{
		ProviderMode: ProviderModeOpenAICompatible,
		Endpoint:     "https://model.test/v1",
		ModelID:      "gpt",
	}
	e := modelCredentialEntry(cfg)
	e.Visibility = VisibilityPublic
	stored, err := reg.RegisterWithModelCredential(e, &ModelCredentialChange{Set: true, Ciphertext: "cipher-store-1"})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("store path create must report configured")
	}
	if cipher, err := reg.ModelAPIKeyCiphertext(context.Background(), stored.ID); err != nil || cipher != "cipher-store-1" {
		t.Fatalf("cipher = %q, %v", cipher, err)
	}

	updated := *e
	updated.ID = stored.ID
	updated.KindConfig = &KindConfig{Model: &ModelConfig{
		ProviderMode: ProviderModeOpenAICompatible,
		Endpoint:     "https://model.test/v1",
		ModelID:      "gpt-2",
	}}
	stored, err = reg.UpsertWithModelCredential(&updated, nil)
	if err != nil {
		t.Fatalf("preserve via store: %v", err)
	}
	if !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("store path preserve dropped configured flag")
	}
	if cipher, _ := reg.ModelAPIKeyCiphertext(context.Background(), stored.ID); cipher != "cipher-store-1" {
		t.Fatalf("store path preserve changed cipher: %q", cipher)
	}

	store.fail("upsert", errors.New("disk down"))
	if _, err := reg.UpsertWithModelCredential(&updated, &ModelCredentialChange{Set: true, Ciphertext: "cipher-store-2"}); httputil.AsError(err).Code != httputil.CodeInternal {
		t.Fatalf("store failure code = %q, want internal_error", httputil.AsError(err).Code)
	}
	store.fail("upsert", nil)
	if cipher, _ := reg.ModelAPIKeyCiphertext(context.Background(), stored.ID); cipher != "cipher-store-1" {
		t.Fatalf("failed store write changed cipher: %q", cipher)
	}
}

func TestModelValidationRejectsUnnormalizedCredentialWriteFields(t *testing.T) {
	entry := &Entry{Kind: KindModel}
	for _, tc := range []struct {
		name string
		cfg  *ModelConfig
	}{
		{"direct key", &ModelConfig{ProviderMode: ProviderModeMock, APIKey: "sk"}},
		{"clear flag", &ModelConfig{ProviderMode: ProviderModeMock, ClearAPIKey: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateModel(tc.cfg, entry, ProviderModeMock)
			if code := httputil.AsError(err).Code; code != CodeInvalidKindConfig {
				t.Fatalf("code = %q, want %q", code, CodeInvalidKindConfig)
			}
		})
	}
	if err := validateModel(&ModelConfig{ProviderMode: ProviderModeMock}, entry, ProviderModeMock); err != nil {
		t.Fatalf("normalized config rejected: %v", err)
	}

	sanitizeModelCredentialWriteFields(nil)
}

func TestRegistryModelProviderModeReportsTheEffectiveMode(t *testing.T) {
	reg := New()
	reg.modelProviderMode = ProviderModeMock
	if got := reg.ModelProviderMode(); got != ProviderModeMock {
		t.Fatalf("mode = %q, want %q", got, ProviderModeMock)
	}
}
