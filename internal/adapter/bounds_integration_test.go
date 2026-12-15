package adapter

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agenthub/internal/httputil"
	"agenthub/internal/netutil"
	"agenthub/internal/registry"
)

func localSafeClient(maxBytes int64) *http.Client {
	return netutil.SafeClientWithAllowlist(5*time.Second, maxBytes, []string{"127.0.0.1"})
}

func TestReadBoundedSurfacesANonLimitReadError(t *testing.T) {
	if _, err := readBounded(failingBody{}, 64); err == nil {
		t.Fatal("a broken upstream read must not look like an empty body")
	}
}

func TestMCPJSONArmRefusesAnOversizedReplyThroughSafeClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("x"), mcpFrameLimit+1))
	}))
	defer srv.Close()

	_, err := mcpPostHeaders(context.Background(), localSafeClient(mcpClientLimit), srv.URL, `{"id":1}`, nil)
	if !errors.Is(err, errStreamTooLarge) {
		t.Fatalf("err = %v, want errStreamTooLarge", err)
	}
}

func TestMCPSSEArmRefusesOversizedStreamsThroughSafeClient(t *testing.T) {
	t.Run("many frames", func(t *testing.T) {
		frame := "data: " + strings.Repeat("x", 32<<10) + "\n\n"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(strings.Repeat(frame, 70)))
		}))
		defer srv.Close()

		_, err := mcpPostHeaders(context.Background(), localSafeClient(mcpClientLimit), srv.URL, `{"id":1}`, nil)
		if !errors.Is(err, errStreamTooLarge) {
			t.Fatalf("err = %v, want errStreamTooLarge", err)
		}
	})

	t.Run("one long line", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + strings.Repeat("x", mcpFrameLimit) + "\n\n"))
		}))
		defer srv.Close()

		_, err := mcpPostHeaders(context.Background(), localSafeClient(mcpClientLimit), srv.URL, `{"id":1}`, nil)
		if !errors.Is(err, errStreamTooLarge) {
			t.Fatalf("err = %v, want errStreamTooLarge", err)
		}
	})

	t.Run("one long line within budget", func(t *testing.T) {
		reply := `{"jsonrpc":"2.0","id":1,"result":{"pad":"` + strings.Repeat("x", 100<<10) + `"}}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + reply + "\n\n"))
		}))
		defer srv.Close()

		frame, err := mcpPostHeaders(context.Background(), localSafeClient(mcpClientLimit), srv.URL, `{"id":1}`, nil)
		if err != nil {
			t.Fatalf("under-budget line: %v", err)
		}
		if string(frame) != reply {
			t.Fatalf("frame length = %d, want %d", len(frame), len(reply))
		}
	})
}

func TestCustomConnectorRefusesAnOversizedResponseThroughSafeClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), DefaultModelMaxBytes+1))
	}))
	defer srv.Close()

	e := customEntry(srv.URL, `{"x-agenthub-dispatch":{"path":"run"}}`)
	conn := &customConnector{client: localSafeClient(DefaultModelMaxBytes + 1)}
	_, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: e, Prompt: "go"})
	if code := httputil.AsError(err).Code; code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want %q", code, CodeResourceUnreachable)
	}
}

func TestSpeechRefusesOversizedResponsesThroughSafeClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 65))
	}))
	defer srv.Close()

	s := NewSpeech(SpeechOptions{
		Mode:     registry.ProviderModeOpenAICompatible,
		Endpoint: srv.URL,
		MaxBytes: 64,
		Egress:   []string{"127.0.0.1"},
	})
	if _, err := s.Transcribe(context.Background(), []byte("clip")); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("Transcribe code = %q, want %q", httputil.AsError(err).Code, CodeResourceUnreachable)
	}
	if _, err := s.Synthesize(context.Background(), "hello"); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("Synthesize code = %q, want %q", httputil.AsError(err).Code, CodeResourceUnreachable)
	}
}
