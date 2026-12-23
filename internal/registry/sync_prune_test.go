package registry

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"agenthub/internal/httputil"
)

func TestPruneRetiresOnlyStaleSourceOwnedRecords(t *testing.T) {
	// First upstream catalogue: two versions of one skill plus a retired skill.
	old := []*Entry{
		{Name: "fault-scoping", Version: "1.2.0", Endpoint: "file:///m/fault-scoping"},
		{Name: "fault-scoping", Version: "1.3.0", Endpoint: "file:///m/fault-scoping"},
		{Name: "retired-skill", Version: "1.0.0", Endpoint: "file:///m/retired-skill"},
	}
	withUpstreamClient(t, cannedClient{records: old})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")

	if _, err := svc.Sync(context.Background(), src.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	// A hand-written record and a record from another source must survive prune.
	reg := svc.reg
	for _, e := range []*Entry{
		{Kind: KindMCP, Name: "hand-written", Version: "1.0.0", Endpoint: "https://manual.test"},
	} {
		if _, err := reg.Upsert(e); err != nil {
			t.Fatalf("upsert hand-written: %v", err)
		}
	}
	other := syncSource(t, svc, "other")
	withUpstreamClient(t, cannedClient{records: []*Entry{
		{Name: "other-skill", Version: "1.0.0", Endpoint: "https://other.test"},
	}})
	if _, err := svc.Sync(context.Background(), other.ID); err != nil {
		t.Fatalf("other sync: %v", err)
	}

	// Upstream now publishes only 1.3.0 of fault-scoping.
	withUpstreamClient(t, cannedClient{records: []*Entry{
		{Name: "fault-scoping", Version: "1.3.0", Endpoint: "file:///m/fault-scoping"},
	}})
	res, err := svc.Prune(context.Background(), src.ID)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if res.Deleted != 2 || len(res.DeletedIDs) != 2 {
		t.Fatalf("prune result = %+v, want 2 deleted", res)
	}
	if res.Status != "" || res.Error != "" {
		t.Fatalf("successful prune must not carry failure fields: %+v", res)
	}
	remaining := reg.ListFiltered(Filter{})
	if len(remaining) != 3 {
		t.Fatalf("remaining = %d, want 3 (1.3.0, hand-written, other-skill)", len(remaining))
	}
	for _, e := range remaining {
		if e.Name == "fault-scoping" && e.Version != "1.3.0" {
			t.Fatalf("wrong version survived: %s@%s", e.Name, e.Version)
		}
	}
	// Prune does not rewrite last_sync_count: it only removes stale records.
	stored, _ := svc.GetSource(src.ID)
	if stored.LastSyncCount != 3 {
		t.Fatalf("last_sync_count = %d, want 3", stored.LastSyncCount)
	}
}

func TestPruneIsIdempotentAndRespectsTheDedupKey(t *testing.T) {
	withUpstreamClient(t, cannedClient{records: []*Entry{
		{Name: "Skill", Version: " 1.0.0 ", Endpoint: "https://s.test"},
	}})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	if _, err := svc.Sync(context.Background(), src.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	// Case-insensitive name and trimmed version compare equal to sameKey.
	res, err := svc.Prune(context.Background(), src.ID)
	if err != nil || res.Deleted != 0 {
		t.Fatalf("matching upstream must not be deleted: res=%+v err=%v", res, err)
	}
}

func TestPruneRefusesEmptyTruncatedOrMalformedUpstream(t *testing.T) {
	cases := []struct {
		name    string
		records []*Entry
	}{
		{"empty", nil},
		{"truncated", make([]*Entry, MaxSyncRecords+1)},
		{"blank name", []*Entry{{Name: "   ", Version: "1.0.0"}}},
		{"nil record", []*Entry{nil}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withUpstreamClient(t, cannedClient{records: tc.records})
			svc := NewSourceService(New(), nil)
			src := syncSource(t, svc, "upstream")
			// Seed a source-owned stale record to prove it is not touched.
			withUpstreamClient(t, cannedClient{records: []*Entry{
				{Name: "seed", Version: "1.0.0", Endpoint: "https://s.test"},
			}})
			if _, err := svc.Sync(context.Background(), src.ID); err != nil {
				t.Fatalf("seed sync: %v", err)
			}
			withUpstreamClient(t, cannedClient{records: tc.records})
			res, err := svc.Prune(context.Background(), src.ID)
			if httputil.AsError(err).Code != httputil.CodeBadRequest {
				t.Fatalf("code = %q, want %q", httputil.AsError(err).Code, httputil.CodeBadRequest)
			}
			if res.Deleted != 0 || len(svc.reg.ListFiltered(Filter{})) != 1 {
				t.Fatalf("a refused prune must not delete anything: %+v", res)
			}
		})
	}
}

func TestPruneRefusesUnknownDisabledInFlightAndUpstreamFailure(t *testing.T) {
	if _, err := NewSourceService(New(), nil).Prune(context.Background(), "missing"); httputil.AsError(err).Code != CodeNotFound {
		t.Fatalf("unknown source code = %q, want %q", httputil.AsError(err).Code, CodeNotFound)
	}

	withUpstreamClient(t, cannedClient{records: []*Entry{
		{Name: "seed", Version: "1.0.0", Endpoint: "https://s.test"},
	}})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "upstream")
	src.Enabled = false
	if _, err := svc.UpsertSource(src); err != nil {
		t.Fatalf("disable source: %v", err)
	}
	res, err := svc.Prune(context.Background(), src.ID)
	if httputil.AsError(err).Code != CodeInvalidSource || res.Status != SyncStatusFailed || res.Error != "source_disabled" {
		t.Fatalf("disabled source = (%+v, %v), want failed/source_disabled + %q", res, err, CodeInvalidSource)
	}
	src.Enabled = true
	if _, err := svc.UpsertSource(src); err != nil {
		t.Fatalf("enable source: %v", err)
	}

	if !svc.begin(src.ID) {
		t.Fatal("claim")
	}
	defer svc.end(src.ID)
	if _, err := svc.Prune(context.Background(), src.ID); httputil.AsError(err).Code != CodeSyncInFlight {
		t.Fatalf("in-flight code = %q, want %q", httputil.AsError(err).Code, CodeSyncInFlight)
	}
	svc.end(src.ID)
	if !svc.begin(src.ID) {
		t.Fatal("reclaim")
	}
	svc.end(src.ID)
	if _, err := svc.Sync(context.Background(), src.ID); err != nil {
		t.Fatalf("seed sync: %v", err)
	}

	withUpstreamClient(t, cannedClient{err: errors.New("socket closed")})
	failRes, err := svc.Prune(context.Background(), src.ID)
	if err == nil || failRes.Status != SyncStatusFailed || failRes.Error != string(httputil.CodeInternal) {
		t.Fatalf("upstream failure = %+v, %v; want failed result with machine code", failRes, err)
	}
	if len(svc.reg.ListFiltered(Filter{})) != 1 {
		t.Fatal("an upstream failure must never delete records")
	}
}

func TestFilterSourceIDNarrowsBothStoreAndMemory(t *testing.T) {
	// Exercise the Filter field directly so the store SQL and in-memory path
	// cannot drift apart silently.
	withUpstreamClient(t, cannedClient{records: []*Entry{
		{Name: "a", Version: "1.0.0", Endpoint: "https://a.test"},
	}})
	svc := NewSourceService(New(), nil)
	src := syncSource(t, svc, "owner")
	if _, err := svc.Sync(context.Background(), src.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := len(svc.reg.ListFiltered(Filter{SourceID: src.ID})); got != 1 {
		t.Fatalf("owned = %d, want 1", got)
	}
	if got := len(svc.reg.ListFiltered(Filter{SourceID: "someone-else"})); got != 0 {
		t.Fatalf("other = %d, want 0", got)
	}
	if got := len(svc.reg.ListFiltered(Filter{Namespace: fmt.Sprintf("%s", DefaultNamespace), SourceID: src.ID})); got != 1 {
		t.Fatalf("namespaced owned = %d, want 1", got)
	}
}
