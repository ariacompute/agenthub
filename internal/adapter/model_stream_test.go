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
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

// roundTripFunc lets a test describe the transport answer without opening a
// socket; it is the seam a "connection refused" path uses.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeProvider struct {
	name  string
	out   string
	err   error
	calls *int
}

func (f fakeProvider) Name() string { return f.name }

func (f fakeProvider) Generate(context.Context, string) (string, error) {
	if f.calls != nil {
		(*f.calls)++
	}
	return f.out, f.err
}

type fakeStreamProvider struct {
	fakeProvider
	chunk     string
	streamErr error
}

func (f fakeStreamProvider) GenerateStream(_ context.Context, _ string, sink StreamSink) (string, error) {
	if f.calls != nil {
		(*f.calls)++
	}
	if f.chunk != "" && sink != nil {
		if err := sink(streamChunk("model.stream", 0, a2a.NewTextPart(f.chunk))); err != nil {
			return "", err
		}
	}
	if f.streamErr != nil {
		return "", f.streamErr
	}
	return f.out, nil
}

var errBoom = errors.New("provider exploded")

func TestOpenAIProviderStreamsDeltas(t *testing.T) {
	t.Setenv("TEST_MODEL_KEY", "secret")
	var sawStream bool
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		var payload map[string]any
		if err := decodeJSON(r, &payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		sawStream, _ = payload["stream"].(bool)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "TEST_MODEL_KEY", time.Second, 16)
	var chunks []a2a.Artifact
	out, err := p.GenerateStream(context.Background(), "hi", func(a a2a.Artifact) error {
		chunks = append(chunks, a)
		return nil
	})
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if out != "Hello" {
		t.Fatalf("out = %q, want Hello", out)
	}
	if !sawStream {
		t.Fatal("the request must ask for stream=true")
	}
	if sawAuth != "Bearer secret" {
		t.Fatalf("Authorization = %q, want the env credential", sawAuth)
	}
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d, want 2", len(chunks))
	}
	if chunks[0].Parts[0].Text != "Hel" || chunks[1].Parts[0].Text != "lo" {
		t.Fatalf("chunk text = %q / %q", chunks[0].Parts[0].Text, chunks[1].Parts[0].Text)
	}
	if chunks[0].LastChunk == nil || *chunks[0].LastChunk {
		t.Fatal("a streamed chunk must not claim to be the last one")
	}
	if chunks[0].Append == nil || !*chunks[0].Append {
		t.Fatal("a streamed chunk must be appendable")
	}
}

func TestOpenAIProviderStreamOmitsReasoningWhenContentExists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"We need to respond to user hello.\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Simple greeting.\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello! How can I help you today?\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	var chunks []string
	out, err := p.GenerateStream(context.Background(), "hello", func(a a2a.Artifact) error {
		chunks = append(chunks, a.Parts[0].Text)
		return nil
	})
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if out != "Hello! How can I help you today?" {
		t.Fatalf("out = %q, want only the visible answer", out)
	}
	if len(chunks) != 1 || chunks[0] != "Hello! How can I help you today?" {
		t.Fatalf("chunks = %q, want only the visible answer", chunks)
	}
}

func TestOpenAIProviderStreamFallsBackToReasoningOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"the answer\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	var chunks []string
	out, err := p.GenerateStream(context.Background(), "hi", func(a a2a.Artifact) error {
		chunks = append(chunks, a.Parts[0].Text)
		return nil
	})
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if out != "the answer" {
		t.Fatalf("out = %q, want the reasoning fallback", out)
	}
	if len(chunks) != 1 || chunks[0] != "the answer" {
		t.Fatalf("chunks = %q, want the reasoning fallback", chunks)
	}
}

func TestOpenAIProviderStreamReasoningFallbackPropagatesSinkFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"the answer\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("p", srv.URL, "m", "", time.Second, 8)
	out, err := p.GenerateStream(context.Background(), "hi", func(a2a.Artifact) error { return errBoom })
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want the sink error", err)
	}
	if out != "the answer" {
		t.Fatalf("out = %q, want the buffered reasoning answer", out)
	}
}

func TestOpenAIProviderStreamMapsFailures(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		code    httputil.Code
		wantErr bool
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, code: CodeProviderUnauthorized, wantErr: true},
		{name: "upstream failure", status: http.StatusBadGateway, code: CodeResourceUnreachable, wantErr: true},
		{name: "malformed frame", status: http.StatusOK, body: "data: not-json\n\n", code: CodeProviderMalformed, wantErr: true},
		{name: "error frame", status: http.StatusOK, body: "data: {\"error\":{\"message\":\"boom\"}}\n\n", code: CodeResourceUnreachable, wantErr: true},
		{name: "empty stream", status: http.StatusOK, body: "data: [DONE]\n\n", code: CodeProviderMalformed, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			p := newOpenAIProvider("p", srv.URL, "m", "", time.Second, 8)
			_, err := p.GenerateStream(context.Background(), "hi", nil)
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := httputil.AsError(err).Code; got != tc.code {
				t.Fatalf("code = %q, want %q (err: %v)", got, tc.code, err)
			}
		})
	}
}

func TestOpenAIProviderStreamPropagatesSinkFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
	}))
	defer srv.Close()
	p := newOpenAIProvider("p", srv.URL, "m", "", time.Second, 8)
	_, err := p.GenerateStream(context.Background(), "hi", func(a2a.Artifact) error { return errBoom })
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want the sink error", err)
	}
}

func TestOpenAIProviderStreamRejectsAnEmptyEndpoint(t *testing.T) {
	p := newOpenAIProvider("p", "", "m", "", time.Second, 8)
	if _, err := p.GenerateStream(context.Background(), "hi", nil); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want resource_unreachable", httputil.AsError(err).Code)
	}
}

func TestOpenAIProviderStreamRefusesAnOversizedStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		payload := strings.Repeat("y", 2048)
		// ~2 KiB of content per frame; 600 frames cross the 1 MiB stream
		// budget, which matches the non-streaming DefaultModelMaxBytes
		// (evaluation v14-N2).
		for i := 0; i < 600; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", payload)
		}
	}))
	defer srv.Close()
	p := newOpenAIProvider("p", srv.URL, "m", "", time.Second, 8)
	_, err := p.GenerateStream(context.Background(), "hi", nil)
	if httputil.AsError(err).Code != CodeProviderMalformed {
		t.Fatalf("code = %q, want model_provider_malformed", httputil.AsError(err).Code)
	}
}

func TestModelRouterStreamsAndFallsBack(t *testing.T) {
	t.Run("streaming provider answers", func(t *testing.T) {
		var chunks int
		router := &ModelRouter{providers: []ModelProvider{fakeStreamProvider{
			fakeProvider: fakeProvider{name: "s", out: "answer"},
			chunk:        "ans",
		}}}
		out, name, err := router.GenerateStreamWith(context.Background(), "q", func(a2a.Artifact) error {
			chunks++
			return nil
		})
		if err != nil || out != "answer" || name != "s" || chunks != 1 {
			t.Fatalf("out=%q name=%q chunks=%d err=%v", out, name, chunks, err)
		}
	})

	t.Run("a provider that cannot stream still answers", func(t *testing.T) {
		var chunks int
		router := &ModelRouter{providers: []ModelProvider{fakeProvider{name: "plain", out: "plain answer"}}}
		out, name, err := router.GenerateStreamWith(context.Background(), "q", func(a2a.Artifact) error {
			chunks++
			return nil
		})
		if err != nil || out != "plain answer" || name != "plain" || chunks != 0 {
			t.Fatalf("out=%q name=%q chunks=%d err=%v", out, name, chunks, err)
		}
	})

	t.Run("falls back before emitting", func(t *testing.T) {
		calls := 0
		router := &ModelRouter{providers: []ModelProvider{
			fakeProvider{name: "bad", err: errBoom, calls: &calls},
			fakeStreamProvider{fakeProvider: fakeProvider{name: "good", out: "recovered"}, chunk: "re"},
		}}
		out, name, err := router.GenerateStreamWith(context.Background(), "q", nil)
		if err != nil || out != "recovered" || name != "good" {
			t.Fatalf("out=%q name=%q err=%v", out, name, err)
		}
	})

	t.Run("never splices two answers", func(t *testing.T) {
		second := 0
		router := &ModelRouter{providers: []ModelProvider{
			fakeStreamProvider{fakeProvider: fakeProvider{name: "partial"}, chunk: "half", streamErr: errBoom},
			fakeStreamProvider{fakeProvider: fakeProvider{name: "second", out: "never", calls: &second}, chunk: "other"},
		}}
		_, _, err := router.GenerateStreamWith(context.Background(), "q", nil)
		if !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want the first provider's error", err)
		}
		if second != 0 {
			t.Fatal("a provider that already emitted must not be replaced")
		}
	})

	t.Run("empty router", func(t *testing.T) {
		var router *ModelRouter
		if _, _, err := router.GenerateStreamWith(context.Background(), "q", nil); err == nil {
			t.Fatal("a nil router must fail")
		}
		if _, _, err := (&ModelRouter{}).GenerateStreamWith(context.Background(), "q", nil); err == nil {
			t.Fatal("an empty router must fail")
		}
	})
}

func TestModelConnectorInvokeStreams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"abc\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	e := &registry.Entry{
		ID:   "model-1",
		Kind: registry.KindModel,
		Name: "demo-model",
		KindConfig: &registry.KindConfig{Model: &registry.ModelConfig{
			ProviderMode: registry.ProviderModeOpenAICompatible,
			Endpoint:     srv.URL,
			ModelID:      "m",
		}},
	}
	conn := &modelConnector{router: NewModelRouterFor(e, registry.ProviderModeMock), defaultMode: registry.ProviderModeMock}
	var chunks []a2a.Artifact
	res, err := conn.Invoke(context.Background(), InvokeRequest{
		ResourceID: e.ID,
		Entry:      *e,
		Prompt:     "hi",
		Stream: func(a a2a.Artifact) error {
			chunks = append(chunks, a)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if res.Text != "abc" {
		t.Fatalf("text = %q", res.Text)
	}
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(chunks))
	}
	if len(res.Artifacts) == 0 {
		t.Fatal("the aggregate artifact must still be returned")
	}
}

func TestModelConnectorWithoutStreamDoesNotEmitChunks(t *testing.T) {
	e := &registry.Entry{ID: "model-1", Kind: registry.KindModel, Name: "demo"}
	conn := &modelConnector{router: NewModelRouter(), defaultMode: registry.ProviderModeMock}
	res, err := conn.Invoke(context.Background(), InvokeRequest{ResourceID: e.ID, Entry: *e, Prompt: "hi"})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if !strings.Contains(res.Text, "provider=mock") {
		t.Fatalf("text = %q", res.Text)
	}
}

func decodeJSON(r *http.Request, dst any) error {
	return json.NewDecoder(r.Body).Decode(dst)
}

func TestOpenAIProviderStreamNeedsAContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := newOpenAIProvider("p", "http://127.0.0.1:1", "m", "", time.Second, 8)
	if _, err := p.GenerateStream(ctx, "hi", nil); err == nil {
		t.Fatal("a cancelled context must stop before dialling")
	}
}

func TestOpenAIProviderStreamMapsTransportFailure(t *testing.T) {
	p := newOpenAIProvider("p", "http://example.invalid", "m", "", time.Second, 8)
	p.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errBoom
	})}
	if _, err := p.GenerateStream(context.Background(), "hi", nil); httputil.AsError(err).Code != CodeResourceUnreachable {
		t.Fatalf("code = %q, want resource_unreachable", httputil.AsError(err).Code)
	}
}

func TestOpenAIProviderNameAndDefaults(t *testing.T) {
	p := newOpenAIProvider("", "http://example.test", "", "", 0, 0)
	if p.Name() != "" {
		t.Fatalf("name = %q", p.Name())
	}
	if p.effectiveMaxTokens() != registry.DefaultModelMaxTokens {
		t.Fatalf("max tokens = %d", p.effectiveMaxTokens())
	}
	if p.client.Timeout != DefaultModelTimeout {
		t.Fatalf("timeout = %v", p.client.Timeout)
	}
}

// A reasoning-only gateway may fill both spelling fields in one non-streamed
// message and send them as separate stream chunks. The non-streamed path keeps
// reasoning_content and ignores reasoning, so the streamed fallback must do
// the same instead of concatenating both thoughts.
func TestReasoningFallbackMatchesNonStreamedAcrossFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Stream bool `json:"stream"`
		}
		_ = decodeJSON(r, &payload)
		if !payload.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"","reasoning_content":"plan the answer, then answer.","reasoning":"final check."}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"plan the answer, then answer.\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"final check.\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	plain, err := p.Generate(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var chunks []string
	streamed, err := p.GenerateStream(context.Background(), "hi", func(a a2a.Artifact) error {
		chunks = append(chunks, a.Parts[0].Text)
		return nil
	})
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if plain != "plan the answer, then answer." || streamed != plain {
		t.Fatalf("non-streamed = %q, streamed = %q; want both to keep only reasoning_content", plain, streamed)
	}
	if len(chunks) != 1 || chunks[0] != plain {
		t.Fatalf("chunks = %q, want one reasoning_content fragment", chunks)
	}
}

// Alternative choices are separate completions; the stream must not splice
// them together when the upstream labels them with distinct indexes. The
// first choice that carries any visible field wins, matching Generate.
func TestStreamedReasoningReadsOnlyThePrimaryChoice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"first alternative\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":1,\"delta\":{\"reasoning_content\":\"second alternative\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	out, err := p.GenerateStream(context.Background(), "hi", nil)
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if out != "first alternative" {
		t.Fatalf("out = %q, want only the primary choice", out)
	}
}

// When the primary choice is empty and a later alternative carries the answer,
// both the non-streamed and streamed paths must return that later choice.
// Reading only index 0 used to fail the stream with model_provider_malformed
// while Generate returned the second alternative.
func TestMultiChoiceEmptyPrimaryMatchesNonStreamed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Stream bool `json:"stream"`
		}
		_ = decodeJSON(r, &payload)
		if !payload.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"content":"   "}},{"index":1,"message":{"content":"second alternative"}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\"}},{\"index\":1,\"delta\":{\"content\":\"second alternative\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	plain, err := p.Generate(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var chunks []string
	streamed, err := p.GenerateStream(context.Background(), "hi", func(a a2a.Artifact) error {
		chunks = append(chunks, a.Parts[0].Text)
		return nil
	})
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if plain != "second alternative" || streamed != plain {
		t.Fatalf("non-streamed = %q, streamed = %q; want both to keep the first non-empty choice", plain, streamed)
	}
	if len(chunks) != 1 || chunks[0] != plain {
		t.Fatalf("chunks = %q, want the fallback choice emitted once", chunks)
	}
}

// A gateway may return n>1 choices in an order that does not match their
// explicit indexes. Both paths must pick the first choice in array order that
// carries a visible field; the streamed path must not prefer the lowest index.
func TestReversedIndexChoicesMatchNonStreamed(t *testing.T) {
	t.Run("array-first choice wins", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Stream bool `json:"stream"`
			}
			_ = decodeJSON(r, &payload)
			if !payload.Stream {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"index":1,"message":{"content":"first alternative"}},{"index":0,"message":{"content":"second alternative"}}]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":1,\"delta\":{\"content\":\"first alternative\"}},{\"index\":0,\"delta\":{\"content\":\"second alternative\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
		plain, err := p.Generate(context.Background(), "hi")
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		var chunks []string
		streamed, err := p.GenerateStream(context.Background(), "hi", func(a a2a.Artifact) error {
			chunks = append(chunks, a.Parts[0].Text)
			return nil
		})
		if err != nil {
			t.Fatalf("GenerateStream: %v", err)
		}
		if plain != "first alternative" || streamed != plain {
			t.Fatalf("non-streamed = %q, streamed = %q; want both to take the array-first choice", plain, streamed)
		}
		if len(chunks) != 1 || chunks[0] != plain {
			t.Fatalf("chunks = %q, want the array-first choice emitted once", chunks)
		}
	})

	t.Run("empty array-first choice falls through", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Stream bool `json:"stream"`
			}
			_ = decodeJSON(r, &payload)
			if !payload.Stream {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"index":1,"message":{"content":""}},{"index":0,"message":{"content":"second alternative"}}]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":1,\"delta\":{\"content\":\"\"}},{\"index\":0,\"delta\":{\"content\":\"second alternative\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
		plain, err := p.Generate(context.Background(), "hi")
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		streamed, err := p.GenerateStream(context.Background(), "hi", nil)
		if err != nil {
			t.Fatalf("GenerateStream: %v", err)
		}
		if plain != "second alternative" || streamed != plain {
			t.Fatalf("non-streamed = %q, streamed = %q; want both to fall through the empty array-first choice", plain, streamed)
		}
	})
}

// An empty primary choice in one frame and a later alternative in the next
// must still agree across paths, including when the stream omits indexes.
func TestMultiChoiceUnlabelledEmptyPrimaryMatchesNonStreamed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Stream bool `json:"stream"`
		}
		_ = decodeJSON(r, &payload)
		if !payload.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":""}},{"message":{"content":"second"}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\"}},{\"delta\":{\"content\":\"second\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	plain, err := p.Generate(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	streamed, err := p.GenerateStream(context.Background(), "hi", nil)
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if plain != "second" || streamed != plain {
		t.Fatalf("non-streamed = %q, streamed = %q; want both to fall through the empty prefix", plain, streamed)
	}
}

func TestChoiceKeyAndVisibleFallback(t *testing.T) {
	zero, one := 0, 1
	if got := choiceKey(completionChoice{Index: &one}, 0, 2); got != 1 {
		t.Fatalf("explicit index = %d", got)
	}
	if got := choiceKey(completionChoice{}, 0, 1); got != 0 {
		t.Fatalf("lone unlabelled choice = %d", got)
	}
	if got := choiceKey(completionChoice{}, 1, 2); got != 1 {
		t.Fatalf("unlabelled position = %d", got)
	}
	if got := choiceKey(completionChoice{Index: &zero}, 4, 5); got != 0 {
		t.Fatalf("explicit zero = %d", got)
	}

	if pieces, text := (*streamedChoice)(nil).visible(); pieces != nil || text != "" {
		t.Fatalf("nil choice visible = %q %v", text, pieces)
	}
	if pickStreamedChoice(nil) != nil {
		t.Fatal("an empty map has no winner")
	}
	empty := map[int]*streamedChoice{0: {}}
	if pickStreamedChoice(empty) != nil {
		t.Fatal("choices with no visible field have no winner")
	}
	if visibleChoiceText("  ", "", "", "") != "" {
		t.Fatal("whitespace-only fields are empty")
	}
	if got := visibleChoiceText("", "thought", "alt", "legacy"); got != "thought" {
		t.Fatalf("visibleChoiceText = %q", got)
	}
}

func TestStreamIgnoresReasoningAfterVisibleContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"visible\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"late thought\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	out, err := p.GenerateStream(context.Background(), "hi", nil)
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if out != "visible" {
		t.Fatalf("out = %q, want only the visible content", out)
	}
}

func TestMultiChoiceEmptyPrimaryReasoningFallbackMatches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Stream bool `json:"stream"`
		}
		_ = decodeJSON(r, &payload)
		if !payload.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"content":""}},{"index":1,"message":{"reasoning":"second thought"}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{}},{\"index\":1,\"delta\":{\"reasoning\":\"second thought\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	plain, err := p.Generate(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	streamed, err := p.GenerateStream(context.Background(), "hi", nil)
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if plain != "second thought" || streamed != plain {
		t.Fatalf("non-streamed = %q, streamed = %q; want the later choice's reasoning fallback", plain, streamed)
	}
}

func TestStreamedFallbackChoicePropagatesSinkFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{}},{\"index\":1,\"delta\":{\"content\":\"second alternative\"}}]}\n\n")
	}))
	defer srv.Close()
	p := newOpenAIProvider("p", srv.URL, "m", "", time.Second, 8)
	out, err := p.GenerateStream(context.Background(), "hi", func(a2a.Artifact) error { return errBoom })
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want the sink error", err)
	}
	if out != "second alternative" {
		t.Fatalf("out = %q, want the buffered fallback choice", out)
	}
}

// The alternate reasoning spelling alone still forms the fallback, matching
// the non-streamed path for gateways that never emit reasoning_content.
func TestStreamedReasoningFallsBackToAlternateField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"part one \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"part two\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := newOpenAIProvider("openai:test", srv.URL, "model-1", "", time.Second, 16)
	out, err := p.GenerateStream(context.Background(), "hi", nil)
	if err != nil {
		t.Fatalf("GenerateStream: %v", err)
	}
	if out != "part one part two" {
		t.Fatalf("out = %q, want the concatenated reasoning field", out)
	}
}
