package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"agenthub/internal/files"
)

// The files store keeps the metadata row of an uploaded blob; the bytes live
// behind files.Backend. Every method is owner scoped twice — the policy and the
// explicit predicate — so a lookup can never turn into a read of somebody
// else's upload.

func newTestFile(owner, prefix string) *files.File {
	return &files.File{
		ID:        uniqueID("file"),
		OwnerID:   owner,
		Name:      uniqueName(prefix),
		MIME:      "text/plain",
		Size:      12,
		SHA256:    "abc123",
		Backend:   "disk",
		ObjectKey: "objects/abc",
	}
}

func TestFilesStoreRoundTrip(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewFilesStore(db)
	owner := uniqueName("file-owner")
	file := newTestFile(owner, "file")
	created := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	file.CreatedAt = created.Format(time.RFC3339)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM shared_files WHERE owner_id = ?`, owner).Error })

	got, err := store.Create(ctx, file)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID != file.ID || got.Name != file.Name || got.Size != 12 || got.Backend != "disk" {
		t.Fatalf("Create = %+v", got)
	}
	// The client supplied created_at is honoured, so a re-import keeps its order.
	if got.CreatedAt != file.CreatedAt {
		t.Fatalf("createdAt = %q, want %q", got.CreatedAt, file.CreatedAt)
	}

	fetched, err := store.Get(ctx, file.ID, owner)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if fetched == nil || fetched.ID != file.ID || fetched.ObjectKey != "objects/abc" {
		t.Fatalf("Get = %+v", fetched)
	}
	if fetched, err := store.Get(ctx, file.ID, uniqueName("stranger")); err != nil || fetched != nil {
		t.Fatalf("Get as a stranger = %+v, %v", fetched, err)
	}
	if fetched, err := store.Get(ctx, uniqueID("file-missing"), owner); err != nil || fetched != nil {
		t.Fatalf("Get(missing) = %+v, %v", fetched, err)
	}

	list, err := store.List(ctx, owner)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != file.ID {
		t.Fatalf("List = %+v", list)
	}
	if other, err := store.List(ctx, uniqueName("stranger")); err != nil || len(other) != 0 {
		t.Fatalf("List as a stranger = %+v, %v", other, err)
	}

	// A file without a created_at falls back to now.
	second := newTestFile(owner, "file-now")
	if _, err := store.Create(ctx, second); err != nil {
		t.Fatalf("Create(now): %v", err)
	}
	if second.CreatedAt != "" {
		t.Fatalf("Create mutated the input createdAt: %q", second.CreatedAt)
	}

	removed, err := store.Delete(ctx, file.ID, owner)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !removed {
		t.Fatal("Delete reported no row")
	}
	if removed, err := store.Delete(ctx, file.ID, owner); err != nil || removed {
		t.Fatalf("Delete(again) = %v, %v", removed, err)
	}
}

func TestFilesStoreRejectsIncompleteFiles(t *testing.T) {
	db := openGovernanceDB(t)
	store := NewFilesStore(db)
	ctx := context.Background()
	for _, f := range []*files.File{nil, {}, {ID: "f"}, {OwnerID: "u"}} {
		if _, err := store.Create(ctx, f); !errors.Is(err, files.ErrForbidden) {
			t.Fatalf("Create(%+v) = %v, want ErrForbidden", f, err)
		}
	}
}

func TestFilesStoreReportsDeadPool(t *testing.T) {
	broken := NewFilesStore(closedDB(t))
	ctx := context.Background()
	if _, err := broken.Create(ctx, newTestFile("o", "dead")); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if _, err := broken.Get(ctx, "f", "o"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := broken.List(ctx, "o"); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := broken.Delete(ctx, "f", "o"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
}
