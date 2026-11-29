package handlers

// The voice endpoint's remaining refusals: a malformed multipart envelope, a
// provider that cannot transcribe, a thread store that cannot record the
// transcript, and the participant filters that decide whose agent runs.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/adapter"
	"agenthub/internal/httputil"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
	"agenthub/internal/threads"
)

// failingAddThreads records every other message but refuses to append one.
type failingAddThreads struct{ *memThreads }

func (failingAddThreads) AddMessage(context.Context, *threads.Message) (*threads.Message, error) {
	return nil, errStoreDown
}

func TestThreadAudioRejectsAMalformedContentType(t *testing.T) {
	d, _, _ := speechDeps(t, 1<<20)
	h := Register(d)

	// Starts with multipart/form-data, but the boundary parameter never closes.
	w := do(t, h, http.MethodPost, "/api/threads/thr-1/audio", "x",
		map[string]string{"Content-Type": `multipart/form-data; boundary="unterminated`})
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("malformed media type: %d, want 415", w.Code)
	}

	// A multipart type with no boundary at all.
	w = do(t, h, http.MethodPost, "/api/threads/thr-1/audio", "x",
		map[string]string{"Content-Type": "multipart/form-data"})
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("missing boundary: %d, want 415", w.Code)
	}
}

func TestThreadAudioReportsATranscriptionFailure(t *testing.T) {
	d, _, _ := speechDeps(t, 1<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "provider down", http.StatusInternalServerError)
	}))
	defer srv.Close()
	d.Cfg.SpeechMode = registry.ProviderModeOpenAICompatible
	d.Speech = adapter.NewSpeech(adapter.SpeechOptions{
		Mode:     registry.ProviderModeOpenAICompatible,
		Endpoint: srv.URL,
		Egress:   []string{"127.0.0.1"},
	})

	req, _ := audioRequest(t, "clip.wav", []byte("voice-bytes"))
	rec := httptest.NewRecorder()
	Register(d).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || decodeErrorCode(t, rec) != string(httputil.CodeAudioTranscribeFailed) {
		t.Fatalf("status = %d (%s), want 422 audio_transcribe_failed", rec.Code, rec.Body.String())
	}
}

func TestThreadAudioReportsAFailedTranscriptWrite(t *testing.T) {
	d, store, _ := speechDeps(t, 1<<20)
	d.Threads = failingAddThreads{memThreads: store}
	req, _ := audioRequest(t, "clip.wav", []byte("voice-bytes"))
	rec := httptest.NewRecorder()
	Register(d).ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}

// TestThreadAudioSkipsUnaddressedParticipants: with a mention in the transcript,
// a participant that was not named must not run.
func TestThreadAudioSkipsUnaddressedParticipants(t *testing.T) {
	d, _, agent := speechDeps(t, 1<<20)
	srv := transcriptServer("@someone-else")
	defer srv.Close()
	d.Cfg.SpeechMode = registry.ProviderModeOpenAICompatible
	d.Speech = adapter.NewSpeech(adapter.SpeechOptions{
		Mode: registry.ProviderModeOpenAICompatible, Endpoint: srv.URL, Egress: []string{"127.0.0.1"},
	})

	req, _ := audioRequest(t, "clip.wav", []byte("voice-bytes"))
	rec := httptest.NewRecorder()
	Register(d).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]any
	decodeJSON(t, rec, &out)
	if out["taskId"] != nil {
		t.Fatalf("an unaddressed agent must not be delegated to: %v", out)
	}
	_ = agent
}

// TestThreadAudioSkipsUnknownParticipants: a participant that is not in the
// catalogue is skipped rather than sending the hub an unresolvable target.
func TestThreadAudioSkipsUnknownParticipants(t *testing.T) {
	d, store, _ := speechDeps(t, 1<<20)
	store.threads["thr-1"].Participants = []string{"agent-missing"}

	req, _ := audioRequest(t, "clip.wav", []byte("voice-bytes"))
	rec := httptest.NewRecorder()
	Register(d).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]any
	decodeJSON(t, rec, &out)
	if out["taskId"] != nil {
		t.Fatalf("an unknown participant must not be delegated to: %v", out)
	}
}

func TestThreadAudioContinuesWhenDelegationFails(t *testing.T) {
	d, _, _ := speechDeps(t, 1<<20)
	if err := d.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	t.Cleanup(d.Hub.Allow)

	req, _ := audioRequest(t, "clip.wav", []byte("voice-bytes"))
	rec := httptest.NewRecorder()
	Register(d).ServeHTTP(rec, req)
	// The transcript is still recorded and returned; only the run failed.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]any
	decodeJSON(t, rec, &out)
	if out["transcript"] == "" || out["taskId"] != nil {
		t.Fatalf("out = %v", out)
	}
}

func transcriptServer(text string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/audio/transcriptions":
			_, _ = io.WriteString(w, `{"text":"`+text+`"}`)
		case "/audio/speech":
			_, _ = io.WriteString(w, "RIFF....WAVEfmt ")
		default:
			http.NotFound(w, r)
		}
	}))
}

// maxBytesErrReader yields one boundary line and then the error a capped body
// raises, which is the state NextPart sees mid-header.
type maxBytesErrReader struct{ step int }

func (r *maxBytesErrReader) Read(p []byte) (int, error) {
	if r.step == 0 {
		r.step++
		return copy(p, "--b\r\n"), nil
	}
	return 0, &http.MaxBytesError{Limit: 1}
}

// TestReadFirstFileRefusesOversizedAndBrokenParts pins the three failure modes
// of the reader directly, including the two a whole-request cap can mask.
func TestReadFirstFileRefusesOversizedAndBrokenParts(t *testing.T) {
	// 1. The request cap trips while multipart is still reading headers; the
	// reader hands back exactly the error http.MaxBytesReader produces.
	mr := multipart.NewReader(&maxBytesErrReader{}, "b")
	if _, err := readFirstFile(mr, 1<<20); !errors.Is(err, errClipTooLarge) {
		t.Fatalf("oversized envelope: err = %v, want errClipTooLarge", err)
	}

	// 2. A body that fails after the part header is a read error, not a size one.
	broken := io.MultiReader(
		strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"a.wav\"\r\n\r\n"),
		failingReader{},
	)
	mr = multipart.NewReader(broken, "b")
	if _, err := readFirstFile(mr, 1<<20); err == nil || errors.Is(err, errClipTooLarge) {
		t.Fatalf("broken part: err = %v, want a plain read error", err)
	}

	// 3. The part itself is over the cap while the envelope is not.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreateFormFile("audio", "a.wav")
	_, _ = part.Write([]byte("0123456789"))
	_ = mw.Close()
	if _, err := readFirstFile(multipart.NewReader(&buf, mw.Boundary()), 4); !errors.Is(err, errClipTooLarge) {
		t.Fatalf("oversized part: err = %v, want errClipTooLarge", err)
	}
}

// artifactFailAfter lets the task's own artifacts land and fails only the TTS
// attachment that follows them.
type artifactFailAfter struct {
	*fakeTaskRepo
	calls  int
	failOn int
}

func (a *artifactFailAfter) AddArtifact(ctx context.Context, id string, art a2a.Artifact) (*a2a.Task, error) {
	a.calls++
	if a.calls >= a.failOn {
		return nil, errStoreDown
	}
	return a.fakeTaskRepo.AddArtifact(ctx, id, art)
}

// TestThreadAudioReportsAFailedArtifactWrite: the task answered, TTS produced
// audio, and only the artifact row failed — the caller sees the error rather
// than a success that did not persist the voice reply.
func TestThreadAudioReportsAFailedArtifactWrite(t *testing.T) {
	d, _, _ := speechDeps(t, 1<<20)
	repo := &artifactFailAfter{fakeTaskRepo: newFakeTaskRepo(), failOn: 2}
	h := hub.New(d.Cfg, d.Reg, adapter.Options{
		CLITimeout: d.Cfg.CLITimeout, CLIAllowlist: d.Cfg.CLIAllowlist, MaxOutputBytes: d.Cfg.MaxOutputBytes,
	}, &hub.MockNotifier{}, hub.Persistence{Tasks: repo})
	t.Cleanup(h.Close)
	d.Hub = h

	req, _ := audioRequest(t, "clip.wav", []byte("voice-bytes"))
	rec := httptest.NewRecorder()
	Register(d).ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}
