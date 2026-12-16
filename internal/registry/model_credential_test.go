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
	intent, err := TakeModelAPIKey(e, ProviderModeMock, false)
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
	intent, err = TakeModelAPIKey(modelCredentialEntry(clearCfg), ProviderModeMock, false)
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
		_, err := TakeModelAPIKey(e, tc.mode, false)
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

	if intent, err := TakeModelAPIKey(nil, ProviderModeMock, false); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("nil entry = %+v, %v", intent, err)
	}
	if intent, err := TakeModelAPIKey(&Entry{Kind: KindAgent}, ProviderModeMock, false); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("non-model entry = %+v, %v", intent, err)
	}
	noCred := base()
	noCred.APIKeyConfigured = true
	intent, err := TakeModelAPIKey(modelCredentialEntry(noCred), ProviderModeMock, false)
	if err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("no credential input = %+v, %v", intent, err)
	}
	if noCred.APIKeyConfigured {
		t.Fatal("derived configured flag must always be stripped from input")
	}

	whitespace := base()
	whitespace.APIKey = "   "
	if intent, err := TakeModelAPIKey(modelCredentialEntry(whitespace), ProviderModeMock, false); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("whitespace key = %+v, %v", intent, err)
	}

	maxKey := base()
	maxKey.APIKey = "  " + strings.Repeat("a", MaxModelAPIKeyLen) + "  "
	intent, err = TakeModelAPIKey(modelCredentialEntry(maxKey), ProviderModeMock, false)
	if err != nil || len(intent.APIKey) != MaxModelAPIKeyLen {
		t.Fatalf("max length key: len=%d err=%v", len(intent.APIKey), err)
	}

	clearEnv := base()
	clearEnv.ClearAPIKey = true
	clearEnv.APIKeyEnv = "OPENAI_API_KEY"
	intent, err = TakeModelAPIKey(modelCredentialEntry(clearEnv), ProviderModeMock, false)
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

func TestTakeModelAPIKeyExplicitModes(t *testing.T) {
	base := func() *ModelConfig {
		return &ModelConfig{
			ProviderMode: ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
			APIKeyMode:   ModelAPIKeyModeDirect,
		}
	}

	// Direct mode without a key is rejected on create and on updates whose
	// record has no stored key.
	for _, hasStored := range []bool{false} {
		cfg := base()
		e := modelCredentialEntry(cfg)
		_, err := TakeModelAPIKey(e, ProviderModeMock, hasStored)
		if code := httputil.AsError(err).Code; code != CodeInvalidKindConfig {
			t.Fatalf("direct without key: code = %q, want invalid_kind_config", code)
		}
		if FieldOf(err) != "api_key" {
			t.Fatalf("direct without key: field = %q, want api_key", FieldOf(err))
		}
	}

	// Passing the stored-key flag lets a blank edit preserve the existing key.
	preserveCfg := base()
	preserveCfg.APIKey = "  "
	intent, err := TakeModelAPIKey(modelCredentialEntry(preserveCfg), ProviderModeMock, true)
	if err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("preserve direct = %+v, %v", intent, err)
	}

	// Direct mode rejects a coexisting environment variable and clearing.
	withEnv := base()
	withEnv.APIKey = "sk"
	withEnv.APIKeyEnv = "OPENAI_API_KEY"
	if _, err := TakeModelAPIKey(modelCredentialEntry(withEnv), ProviderModeMock, false); httputil.AsError(err).Code != CodeInvalidKindConfig {
		t.Fatalf("direct with env = %v, want invalid_kind_config", err)
	}
	clearDirect := base()
	clearDirect.ClearAPIKey = true
	if _, err := TakeModelAPIKey(modelCredentialEntry(clearDirect), ProviderModeMock, true); httputil.AsError(err).Code != CodeInvalidKindConfig {
		t.Fatalf("direct with clear = %v, want invalid_kind_config", err)
	}
	mockDirect := base()
	mockDirect.ProviderMode = ProviderModeMock
	if _, err := TakeModelAPIKey(modelCredentialEntry(mockDirect), ProviderModeMock, true); httputil.AsError(err).Code != CodeInvalidKindConfig {
		t.Fatalf("direct in mock mode = %v, want invalid_kind_config", err)
	}

	// A key submitted in direct mode is accepted and the mode is retained.
	keyCfg := base()
	keyCfg.APIKey = "sk-direct"
	intent, err = TakeModelAPIKey(modelCredentialEntry(keyCfg), ProviderModeMock, false)
	if err != nil || intent.APIKey != "sk-direct" || keyCfg.APIKeyMode != ModelAPIKeyModeDirect {
		t.Fatalf("direct key = %+v, mode=%q, %v", intent, keyCfg.APIKeyMode, err)
	}

	// Explicit env mode rejects a direct key.
	envCfg := base()
	envCfg.APIKeyMode = ModelAPIKeyModeEnv
	envCfg.APIKey = "sk-direct"
	if _, err := TakeModelAPIKey(modelCredentialEntry(envCfg), ProviderModeMock, false); httputil.AsError(err).Code != CodeInvalidKindConfig {
		t.Fatalf("env mode with key = %v, want invalid_kind_config", err)
	}
	envCfg.APIKey = ""
	if _, err := TakeModelAPIKey(modelCredentialEntry(envCfg), ProviderModeMock, false); err != nil {
		t.Fatalf("env mode without key = %v", err)
	}

	// Unknown modes are rejected by name.
	badMode := base()
	badMode.APIKeyMode = "robot"
	_, err = TakeModelAPIKey(modelCredentialEntry(badMode), ProviderModeMock, true)
	if httputil.AsError(err).Code != CodeInvalidKindConfig || FieldOf(err) != "api_key_mode" {
		t.Fatalf("unknown mode = %v, field %q", err, FieldOf(err))
	}
}

// The explicit-direct arm of TakeModelAPIKey has its own key-length check, and
// validateModel has three more credential branches that the legacy/implicit
// paths never reach: direct+env, direct on a non-openai provider, and an
// unknown mode. Each is a distinct "invalid_kind_config" arm.
func TestCredentialEdgeBranchesAreReachable(t *testing.T) {
	base := func() *ModelConfig {
		return &ModelConfig{
			ProviderMode: ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
			APIKeyMode:   ModelAPIKeyModeDirect,
		}
	}

	// Explicit direct mode with a key beyond the length ceiling.
	longKey := base()
	longKey.APIKey = strings.Repeat("a", MaxModelAPIKeyLen+1)
	intent, err := TakeModelAPIKey(modelCredentialEntry(longKey), ProviderModeMock, false)
	if httputil.AsError(err).Code != CodeInvalidKindConfig || intent.APIKey != "" {
		t.Fatalf("explicit direct long key = %+v, %v", intent, err)
	}

	// validateModel: direct + api_key_env is a conflict.
	withEnv := base()
	withEnv.APIKeyEnv = "OPENAI_API_KEY"
	if err := validateModel(withEnv, modelCredentialEntry(withEnv), ProviderModeMock); httputil.AsError(err).Code != CodeInvalidKindConfig {
		t.Fatalf("direct+env validation = %v", err)
	}

	// validateModel: direct mode is only valid for an openai-compatible model.
	m := base()
	m.ProviderMode = ProviderModeMock
	if err := validateModel(m, modelCredentialEntry(m), ProviderModeMock); httputil.AsError(err).Code != CodeInvalidKindConfig {
		t.Fatalf("direct in mock mode validation = %v", err)
	}

	// validateModel: an unrecognised mode is rejected by name.
	bad := base()
	bad.APIKeyMode = "robot"
	if err := validateModel(bad, modelCredentialEntry(bad), ProviderModeMock); httputil.AsError(err).Code != CodeInvalidKindConfig || FieldOf(err) != "api_key_mode" {
		t.Fatalf("unknown mode validation = %v, field=%q", err, FieldOf(err))
	}
}

// A stray model block on a non-model record must never carry the derived
// credential flag, even when a caller submits one set. The upsert path strips
// it before the record is stored.
func TestNonModelUpsertClearsDerivedCredentialFlag(t *testing.T) {
	entry := sampleEntry(KindMCP, "hr-mcp")
	entry.KindConfig = &KindConfig{Model: &ModelConfig{APIKeyConfigured: true}}
	stored, err := New().Upsert(entry)
	if err != nil {
		t.Fatalf("upsert non-model with model block: %v", err)
	}
	if stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("non-model record must not report a configured model credential")
	}
}

func TestTakeModelAPIKeyRejectsNonModelRecordWithCredential(t *testing.T) {
	entry := &Entry{
		Kind: KindMCP,
		Name: "not-a-model",
		KindConfig: &KindConfig{
			MCP: &MCPConfig{Transport: string(TransportStreamableHTTP), URL: "https://mcp.test"},
			Model: &ModelConfig{
				ProviderMode: ProviderModeOpenAICompatible,
				Endpoint:     "https://model.test/v1",
				ModelID:      "gpt",
				APIKey:       "sk-hidden",
			},
		},
	}
	_, err := TakeModelAPIKey(entry, ProviderModeMock, false)
	if code := httputil.AsError(err).Code; code != CodeInvalidKindConfig {
		t.Fatalf("code = %q, want invalid_kind_config", code)
	}
	if entry.KindConfig.Model.APIKey != "" {
		t.Fatal("rejected write left the plaintext key on the entry")
	}
	// A non-model record with a benign model block is not a credential write and
	// must continue to pass through untouched.
	benign := &Entry{
		Kind: KindMCP,
		Name: "mcp",
		KindConfig: &KindConfig{
			MCP:   &MCPConfig{Transport: string(TransportStreamableHTTP), URL: "https://mcp.test"},
			Model: &ModelConfig{ProviderMode: ProviderModeMock},
		},
	}
	if intent, err := TakeModelAPIKey(benign, ProviderModeMock, false); err != nil || intent != (ModelCredentialIntent{}) {
		t.Fatalf("benign non-model = %+v, %v", intent, err)
	}
}

func TestRegistryModelProviderModeReportsTheEffectiveMode(t *testing.T) {
	reg := New()
	reg.modelProviderMode = ProviderModeMock
	if got := reg.ModelProviderMode(); got != ProviderModeMock {
		t.Fatalf("mode = %q, want %q", got, ProviderModeMock)
	}
}
