package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agenthub/internal/credentials"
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
