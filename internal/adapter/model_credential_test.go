package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

type staticModelResolver struct {
	key   string
	err   error
	calls int
}

func (r *staticModelResolver) ResolveModelAPIKey(context.Context, string) (string, error) {
	r.calls++
	if r.err != nil {
		return "", r.err
	}
	return r.key, nil
}

func storedKeyEntry(endpoint string) registry.Entry {
	return registry.Entry{
		ID:   "model-stored",
		Kind: registry.KindModel,
		Name: "stored",
		KindConfig: &registry.KindConfig{
			Model: &registry.ModelConfig{
				ProviderMode:     registry.ProviderModeOpenAICompatible,
				Endpoint:         endpoint,
				ModelID:          "gpt",
				APIKeyConfigured: true,
			},
		},
	}
}

func TestModelUsesStoredCredentialForCallsAndStreaming(t *testing.T) {
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		auths = append(auths, r.Header.Get("Authorization"))
		if payload.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	resolver := &staticModelResolver{key: "sk-stored"}
	opts := options()
	opts.ModelCredentials = resolver
	e := storedKeyEntry(srv.URL)
	conn, err := For(&e, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: e, Prompt: "hi"}); err != nil {
		t.Fatalf("non-streaming: %v", err)
	}
	if _, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: e.ID,
		Entry:      e,
		Prompt:     "hi",
		Stream:     func(a2a.Artifact) error { return nil },
	}); err != nil {
		t.Fatalf("streaming: %v", err)
	}
	resolver.key = "sk-rotated"
	if _, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: e, Prompt: "hi"}); err != nil {
		t.Fatalf("rotated: %v", err)
	}
	want := []string{"Bearer sk-stored", "Bearer sk-stored", "Bearer sk-rotated"}
	if len(auths) != len(want) {
		t.Fatalf("auth headers = %v", auths)
	}
	for i := range want {
		if auths[i] != want[i] {
			t.Fatalf("auth[%d] = %q, want %q", i, auths[i], want[i])
		}
	}
	if resolver.calls != 3 {
		t.Fatalf("resolver calls = %d, want 3", resolver.calls)
	}
}

func TestModelStoredCredentialFailureSkipsProvider(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	resolver := &staticModelResolver{err: errors.New("decrypt failed")}
	opts := options()
	opts.ModelCredentials = resolver
	e := storedKeyEntry(srv.URL)
	conn, err := For(&e, opts)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: e, Prompt: "hi"})
	if code := httputil.AsError(err).Code; code != CodeProviderCredentialUnavailable {
		t.Fatalf("invoke code = %q, want %q", code, CodeProviderCredentialUnavailable)
	}
	_, err = conn.Health(context.Background(), &e)
	if code := httputil.AsError(err).Code; code != CodeProviderCredentialUnavailable {
		t.Fatalf("health code = %q, want %q", code, CodeProviderCredentialUnavailable)
	}
	if hits != 0 {
		t.Fatalf("provider was called %d times without a credential", hits)
	}
}

func TestModelProbeAndSemanticRouterUseStoredCredential(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	resolver := &staticModelResolver{key: "sk-probe"}
	opts := options()
	opts.ModelCredentials = resolver
	e := storedKeyEntry(srv.URL)
	conn, err := For(&e, opts)
	if err != nil {
		t.Fatal(err)
	}
	health, err := conn.Health(context.Background(), &e)
	if err != nil || health != registry.HealthHealthy {
		t.Fatalf("health = %v, %v", health, err)
	}
	if auth != "Bearer sk-probe" {
		t.Fatalf("probe auth = %q", auth)
	}

	auth = ""
	router := NewModelRouterFor(&e, registry.ProviderModeOpenAICompatible, resolver)
	if out, _, err := router.GenerateWith(context.Background(), "hi"); err != nil || out != "ok" {
		t.Fatalf("router generate = %q, %v", out, err)
	}
	if auth != "Bearer sk-probe" {
		t.Fatalf("router auth = %q", auth)
	}
}
