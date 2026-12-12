package handlers

// The channel paths that need an actual thread behind them: the webhook write
// into the bound thread, and the three branches of delegateThread (a routing
// failure, a participant the registry does not know, a hub that refused to run).
// Plus the retry endpoint's disabled-channel refusal.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"agenthub/internal/channels"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
	"agenthub/internal/threads"
)

func TestChannelWebhookForwardsIntoTheBoundThread(t *testing.T) {
	t.Setenv("TEST_THREAD_SECRET", "shh")
	fake := newFakeChannels()
	d, _ := newDeps(t)
	d.Channels = fake
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Title: "t"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	d.Threads = mt
	srv := httptest.NewServer(Register(d))
	defer srv.Close()

	id := "chan-thread"
	if _, err := fake.Create(context.Background(), &channels.Channel{
		ID:            id,
		Kind:          channels.KindSlack,
		Name:          "sl",
		Enabled:       true,
		SigningKeyEnv: "TEST_THREAD_SECRET",
		ThreadID:      th.ID,
	}); err != nil {
		t.Fatal(err)
	}

	payload := `{"text":"hello team","event_id":"evt-th-1"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	if code := postSlackWebhook(t, srv, id, payload, slackSig("shh", ts, []byte(payload)), ts); code != http.StatusOK {
		t.Fatalf("webhook = %d", code)
	}
	msgs, err := mt.ListMessages(context.Background(), th.ID, 0)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Body != "hello team" || msgs[0].Origin != string(channels.KindSlack) {
		t.Fatalf("messages = %+v", msgs)
	}
}

func TestDelegateThreadBranches(t *testing.T) {
	// The scheduler is on but its store refuses the trigger: the message is
	// logged and dropped, never turned into a delivery failure.
	store := newFailingRouterStore()
	d := routerDepsWithStore(t, store)
	mt := newMemThreads()
	th, err := mt.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Participants: []string{"a1"}})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	d.Threads = mt
	store.appendErr = errStoreDown
	d.delegateThread(httptest.NewRequest(http.MethodPost, "/api/channels/chan/webhook", nil), th.ID, "hello", "msg-1")
	store.appendErr = nil

	// No scheduler: a participant the registry does not know is skipped, and a
	// hub that is draining refuses the run instead of failing the webhook.
	a1 := &registry.Entry{Kind: registry.KindAgent, Name: "a1"}
	d2 := testDeps(t, openConfig(""), a1)
	mt2 := newMemThreads()
	th2, err := mt2.CreateThread(context.Background(), &threads.Thread{OwnerID: "dev", Participants: []string{"ghost", a1.ID}})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	d2.Threads = mt2
	if err := d2.Hub.Drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	d2.delegateThread(httptest.NewRequest(http.MethodPost, "/api/channels/chan/webhook", nil), th2.ID, "hello", "msg-1")
	d2.Hub.Allow()
}

func TestChannelRetryRefusesADisabledChannel(t *testing.T) {
	fake := newFakeChannels()
	d, _ := newDeps(t)
	d.Channels = fake
	srv := httptest.NewServer(Register(d))
	defer srv.Close()

	if _, err := fake.Create(context.Background(), &channels.Channel{
		ID: "chan-off", Kind: channels.KindSlack, Enabled: false, SigningKeyEnv: "X", OwnerID: "dev",
	}); err != nil {
		t.Fatal(err)
	}
	code, raw := doReq(t, srv, http.MethodPost, "/api/channels/chan-off/deliveries/del-1/retry", `{}`)
	if code != http.StatusForbidden {
		t.Fatalf("retry = %d (%s)", code, raw)
	}
	if code := httputil.AsError(decodeErr(raw)).Code; code != httputil.CodeChannelDisabled {
		t.Fatalf("code = %q", code)
	}

	// Somebody else's channel is reported as absent, never as "forbidden": the
	// retry must not become an existence probe.
	code, raw = doReq(t, srv, http.MethodPost, "/api/channels/chan-missing/deliveries/del-1/retry", `{}`)
	if code != http.StatusNotFound {
		t.Fatalf("unknown channel retry = %d (%s)", code, raw)
	}
	if code := httputil.AsError(decodeErr(raw)).Code; code != httputil.CodeChannelNotFound {
		t.Fatalf("code = %q", code)
	}
}
