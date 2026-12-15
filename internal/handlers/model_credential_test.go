package handlers

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"agenthub/internal/credentials"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
	"agenthub/internal/secure"
)

func credentialDeps(t *testing.T) Deps {
	t.Helper()
	deps := testDeps(t, openConfig(""))
	deps.Credentials = credentials.New(deps.Reg)
	return deps
}

func decodeEntry(t *testing.T, body []byte) registry.Entry {
	t.Helper()
	var e registry.Entry
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode entry %s: %v", body, err)
	}
	return e
}

func TestModelDirectAPIKeyLifecycle(t *testing.T) {
	secure.Configure("handler-test-key", "handler-test-key")
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)

	create := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-one"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", create, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-secret-one") {
		t.Fatalf("create response leaked the key: %s", w.Body.String())
	}
	created := decodeEntry(t, w.Body.Bytes())
	if created.KindConfig == nil || created.KindConfig.Model == nil {
		t.Fatalf("created = %+v", created)
	}
	if !created.KindConfig.Model.APIKeyConfigured || created.KindConfig.Model.APIKey != "" {
		t.Fatalf("created model config = %+v", created.KindConfig.Model)
	}
	cipher1, err := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID)
	if err != nil || cipher1 == "" || cipher1 == "sk-secret-one" {
		t.Fatalf("stored ciphertext = %q, %v", cipher1, err)
	}
	if key, err := deps.Credentials.ResolveModelAPIKey(context.Background(), created.ID); err != nil || key != "sk-secret-one" {
		t.Fatalf("resolved key = %q, %v", key, err)
	}

	// Reads never carry the secret, only the configured flag.
	for _, target := range []string{"/api/resources/" + created.ID, "/api/resources"} {
		w = do(t, h, http.MethodGet, target, "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("get %s: status = %d", target, w.Code)
		}
		if strings.Contains(w.Body.String(), "sk-secret-one") {
			t.Fatalf("read %s leaked the key: %s", target, w.Body.String())
		}
		if target == "/api/resources/"+created.ID {
			got := decodeEntry(t, w.Body.Bytes())
			if !got.KindConfig.Model.APIKeyConfigured {
				t.Fatal("get: configured flag missing")
			}
		}
	}

	// Blank update keeps the saved key.
	preserve := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2"}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, preserve, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("preserve: status = %d (%s)", w.Code, w.Body.String())
	}
	if got := decodeEntry(t, w.Body.Bytes()); !got.KindConfig.Model.APIKeyConfigured {
		t.Fatal("preserve: configured flag dropped")
	}
	if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher != cipher1 {
		t.Fatalf("preserve changed ciphertext: %q -> %q", cipher1, cipher)
	}

	// A new key replaces the old one.
	replace := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key":"sk-secret-two"}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, replace, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("replace: status = %d (%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-secret-two") {
		t.Fatalf("replace response leaked the key: %s", w.Body.String())
	}
	if key, _ := deps.Credentials.ResolveModelAPIKey(context.Background(), created.ID); key != "sk-secret-two" {
		t.Fatalf("resolved after replace = %q", key)
	}

	// Switching to an environment variable clears the direct key.
	env := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key_env":"OPENAI_API_KEY"}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, env, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("env switch: status = %d (%s)", w.Code, w.Body.String())
	}
	if got := decodeEntry(t, w.Body.Bytes()); got.KindConfig.Model.APIKeyConfigured {
		t.Fatal("env switch: configured flag still true")
	}
	if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher != "" {
		t.Fatalf("env switch left ciphertext: %q", cipher)
	}
}

func TestModelDirectAPIKeyRejections(t *testing.T) {
	secure.Configure("handler-test-key", "handler-test-key")
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "key and env",
			body: `{"kind":"model","name":"both","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","api_key":"sk","api_key_env":"OPENAI_API_KEY"}}}`,
		},
		{
			name: "key in mock mode",
			body: `{"kind":"model","name":"mock","kind_config":{"model":{"provider_mode":"mock","api_key":"sk"}}}`,
		},
		{
			name: "key and clear",
			body: `{"kind":"model","name":"clear","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","api_key":"sk","clear_api_key":true}}}`,
		},
	} {
		w := do(t, h, http.MethodPost, "/api/resources", tc.body, nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
			t.Fatalf("%s: status = %d (%s)", tc.name, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), `"sk"`) {
			t.Fatalf("%s: response echoed the key: %s", tc.name, w.Body.String())
		}
	}
}

func TestModelDirectAPIKeyNeedsEncryptionKey(t *testing.T) {
	secure.Configure("", "")
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)
	body := `{"kind":"model","name":"nokey","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","api_key":"sk-secret"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", body, nil)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "credential_encryption_unavailable") {
		t.Fatalf("status = %d (%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-secret") {
		t.Fatalf("error response leaked the key: %s", w.Body.String())
	}
	list := do(t, h, http.MethodGet, "/api/resources", "", nil)
	if strings.Contains(list.Body.String(), "nokey") {
		t.Fatalf("resource was saved without a key: %s", list.Body.String())
	}
}

func TestModelDirectAPIKeyUpdateNeedsEncryptionKey(t *testing.T) {
	const encryptionKey = "handler-test-key"
	secure.Configure(encryptionKey, encryptionKey)
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)
	create := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-one"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", create, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	created := decodeEntry(t, w.Body.Bytes())
	cipher1, err := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID)
	if err != nil || cipher1 == "" {
		t.Fatalf("cipher = %q, %v", cipher1, err)
	}

	// An update carrying a new direct key has to be refused before anything is
	// written when encryption is unavailable: the old record and key survive.
	secure.Configure("", "")
	update := `{"kind":"model","name":"direct changed","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key":"sk-secret-two"}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, update, nil)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "credential_encryption_unavailable") {
		t.Fatalf("update without key: status = %d (%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-secret-two") {
		t.Fatalf("error response leaked the new key: %s", w.Body.String())
	}
	got := do(t, h, http.MethodGet, "/api/resources/"+created.ID, "", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("get after refusal: status = %d", got.Code)
	}
	stored := decodeEntry(t, got.Body.Bytes())
	if stored.Name != "direct" || stored.KindConfig.Model.ModelID != "gpt" || !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatalf("failed update changed stored entry: %+v", stored)
	}
	if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher != cipher1 {
		t.Fatalf("failed update changed ciphertext: %q -> %q", cipher1, cipher)
	}

	secure.Configure(encryptionKey, encryptionKey)
	if key, err := deps.Credentials.ResolveModelAPIKey(context.Background(), created.ID); err != nil || key != "sk-secret-one" {
		t.Fatalf("saved key after refused update = %q, %v", key, err)
	}
}

func TestModelDirectAPIKeyWhitespacePreservesAndClearRemoves(t *testing.T) {
	const encryptionKey = "handler-test-key"
	secure.Configure(encryptionKey, encryptionKey)
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)
	create := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-one"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", create, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	created := decodeEntry(t, w.Body.Bytes())
	cipher1, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID)

	// Whitespace-only input is the same as a blank edit: leave the key alone.
	preserve := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key":"   "}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, preserve, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("whitespace update: status = %d (%s)", w.Code, w.Body.String())
	}
	if got := decodeEntry(t, w.Body.Bytes()); !got.KindConfig.Model.APIKeyConfigured {
		t.Fatal("whitespace update dropped the configured flag")
	}
	if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher != cipher1 {
		t.Fatalf("whitespace update changed ciphertext: %q -> %q", cipher1, cipher)
	}

	// clear_api_key removes the saved key without naming an environment variable.
	clear := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","clear_api_key":true}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, clear, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("clear update: status = %d (%s)", w.Code, w.Body.String())
	}
	cleared := decodeEntry(t, w.Body.Bytes())
	if cleared.KindConfig.Model.APIKeyConfigured || cleared.KindConfig.Model.ClearAPIKey {
		t.Fatalf("clear update = %+v", cleared.KindConfig.Model)
	}
	if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher != "" {
		t.Fatalf("clear left ciphertext: %q", cipher)
	}
}

func TestModelDirectAPIKeyUpdateRejectionsPreserveSavedKey(t *testing.T) {
	const encryptionKey = "handler-test-key"
	secure.Configure(encryptionKey, encryptionKey)
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)
	create := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-one"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", create, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	created := decodeEntry(t, w.Body.Bytes())
	cipher1, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID)

	longKey := strings.Repeat("a", registry.MaxModelAPIKeyLen+1)
	cases := []struct {
		name string
		body string
	}{
		{
			name: "key and env",
			body: `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-two","api_key_env":"OPENAI_API_KEY"}}}`,
		},
		{
			name: "key in mock mode",
			body: `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"mock","api_key":"sk-secret-two"}}}`,
		},
		{
			name: "key and clear",
			body: `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-two","clear_api_key":true}}}`,
		},
		{
			name: "key above limit",
			body: `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"` + longKey + `"}}}`,
		},
	}
	for _, tc := range cases {
		w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, tc.body, nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
			t.Fatalf("%s: status = %d (%s)", tc.name, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "sk-secret-two") {
			t.Fatalf("%s: response echoed the key: %s", tc.name, w.Body.String())
		}
		if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher != cipher1 {
			t.Fatalf("%s: rejected update changed ciphertext: %q", tc.name, cipher)
		}
	}
	if key, err := deps.Credentials.ResolveModelAPIKey(context.Background(), created.ID); err != nil || key != "sk-secret-one" {
		t.Fatalf("rejected updates changed saved key: %q, %v", key, err)
	}
}

func TestModelStoredCredentialProbeReportsUnavailable(t *testing.T) {
	secure.Configure("key-one", "key-one")
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)
	create := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-secret-one"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", create, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status = %d (%s)", w.Code, w.Body.String())
	}
	created := decodeEntry(t, w.Body.Bytes())

	// Rotating to a key that cannot decrypt the stored ciphertext must fail the
	// probe before any upstream request, and record the reason.
	secure.Configure("key-two", "key-two")
	w = do(t, h, http.MethodPost, "/api/resources/"+created.ID+"/probe", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("probe status = %d (%s)", w.Code, w.Body.String())
	}
	var probe struct {
		Health string `json:"health"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &probe); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	if probe.Health != string(registry.HealthUnhealthy) || probe.Reason != "model_provider_credential_unavailable" {
		t.Fatalf("probe = %+v", probe)
	}
	got := do(t, h, http.MethodGet, "/api/resources/"+created.ID, "", nil)
	stored := decodeEntry(t, got.Body.Bytes())
	if stored.Health != registry.HealthUnhealthy || !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatalf("stored after probe = %+v", stored)
	}
}

func TestPrepareModelCredentialWithoutModelConfig(t *testing.T) {
	deps := credentialDeps(t)
	if change, err := deps.prepareModelCredential(nil); err != nil || change != nil {
		t.Fatalf("nil entry = %+v, %v", change, err)
	}
	entry := &registry.Entry{Kind: registry.KindAgent, Name: "agent"}
	if change, err := deps.prepareModelCredential(entry); err != nil || change != nil {
		t.Fatalf("non-model entry = %+v, %v", change, err)
	}
}

// A broken entropy source is the one way sealing can fail after the
// availability check: it must surface as an internal error, never as an
// encryption-unavailable refusal or a silently stored plaintext key.
type noEntropyReader struct{}

func (noEntropyReader) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestPrepareModelCredentialSealFailureIsInternal(t *testing.T) {
	secure.Configure("handler-test-key", "handler-test-key")
	t.Cleanup(func() { secure.Configure("", "") })
	orig := rand.Reader
	rand.Reader = noEntropyReader{}
	t.Cleanup(func() { rand.Reader = orig })

	deps := credentialDeps(t)
	entry := &registry.Entry{
		Kind: registry.KindModel,
		Name: "entropy",
		KindConfig: &registry.KindConfig{Model: &registry.ModelConfig{
			ProviderMode: registry.ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
			APIKey:       "sk-secret",
		}},
	}
	change, err := deps.prepareModelCredential(entry)
	if change != nil || err == nil {
		t.Fatalf("prepareModelCredential = %+v, %v; want an internal error", change, err)
	}
	if code := httputil.AsError(err).Code; code != httputil.CodeInternal {
		t.Fatalf("code = %q, want %q", code, httputil.CodeInternal)
	}
	if entry.KindConfig.Model.APIKey != "" {
		t.Fatal("the refused key was left on the entry")
	}
}

func TestModelExplicitAPIKeyMode(t *testing.T) {
	secure.Configure("handler-test-key", "handler-test-key")
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)

	directNoKey := `{"kind":"model","name":"direct-missing","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key_mode":"direct"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", directNoKey, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
		t.Fatalf("direct without key: status = %d (%s)", w.Code, w.Body.String())
	}

	readd := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key_mode":"direct","api_key":"sk-secret-one"}}}`
	w = do(t, h, http.MethodPost, "/api/resources", readd, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("direct with key: status = %d (%s)", w.Code, w.Body.String())
	}
	created := decodeEntry(t, w.Body.Bytes())
	if created.KindConfig.Model.APIKeyMode != registry.ModelAPIKeyModeDirect || !created.KindConfig.Model.APIKeyConfigured {
		t.Fatalf("created = %+v", created.KindConfig.Model)
	}

	// Explicit direct mode with a blank key keeps the stored credential.
	preserve := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key_mode":"direct"}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, preserve, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("preserve in direct mode: status = %d (%s)", w.Code, w.Body.String())
	}
	if got := decodeEntry(t, w.Body.Bytes()); !got.KindConfig.Model.APIKeyConfigured {
		t.Fatal("preserve in direct mode dropped the configured flag")
	}

	// Clearing while staying in direct mode is refused: that would be a keyless
	// direct model. Switch to env mode to clear the stored key.
	clearDirect := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key_mode":"direct","clear_api_key":true}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, clearDirect, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
		t.Fatalf("clear in direct mode: status = %d (%s)", w.Code, w.Body.String())
	}
	if cipher, _ := deps.Reg.ModelAPIKeyCiphertext(context.Background(), created.ID); cipher == "" {
		t.Fatal("refused clear changed the stored ciphertext")
	}

	// Explicit env mode clears the stored direct key even without clear_api_key.
	envMode := `{"kind":"model","name":"direct","visibility":"public","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt-2","api_key_mode":"env","api_key_env":"OPENAI_API_KEY"}}}`
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, envMode, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("switch to env mode: status = %d (%s)", w.Code, w.Body.String())
	}
	if got := decodeEntry(t, w.Body.Bytes()); got.KindConfig.Model.APIKeyConfigured || got.KindConfig.Model.APIKeyMode != registry.ModelAPIKeyModeEnv {
		t.Fatalf("env switch = %+v", got.KindConfig.Model)
	}

	// Now that no key is stored, direct mode without a key is refused again.
	w = do(t, h, http.MethodPut, "/api/resources/"+created.ID, preserve, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
		t.Fatalf("direct after clear: status = %d (%s)", w.Code, w.Body.String())
	}

	// Unknown mode and a key in env mode are rejected.
	for _, body := range []string{
		`{"kind":"model","name":"bad-mode","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key_mode":"robot"}}}`,
		`{"kind":"model","name":"env-key","kind_config":{"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key_mode":"env","api_key":"sk-secret"}}}`,
	} {
		w = do(t, h, http.MethodPost, "/api/resources", body, nil)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
			t.Fatalf("rejected mode body: status = %d (%s)", w.Code, w.Body.String())
		}
	}
}

func TestModelCredentialRejectedOnNonModelRecord(t *testing.T) {
	secure.Configure("handler-test-key", "handler-test-key")
	t.Cleanup(func() { secure.Configure("", "") })

	deps := credentialDeps(t)
	h := Register(deps)
	body := `{"kind":"mcp","name":"mcp-with-model-key","visibility":"public","kind_config":{"mcp":{"transport":"streamable-http","url":"https://mcp.test/rpc"},"model":{"provider_mode":"openai_compatible","endpoint":"https://model.test/v1","model_id":"gpt","api_key":"sk-hidden"}}}`
	w := do(t, h, http.MethodPost, "/api/resources", body, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_kind_config") {
		t.Fatalf("non-model credential write: status = %d (%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-hidden") {
		t.Fatalf("rejected response echoed the secret: %s", w.Body.String())
	}
	list := do(t, h, http.MethodGet, "/api/resources", "", nil)
	if strings.Contains(list.Body.String(), "mcp-with-model-key") {
		t.Fatalf("non-model credential record was stored: %s", list.Body.String())
	}
}
