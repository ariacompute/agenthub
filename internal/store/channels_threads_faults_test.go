package store

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"agenthub/internal/channels"
	"agenthub/internal/threads"
)

// The channel and thread stores copy the parent's owner into the child row
// inside the read-modify-write, so each has one "the parent read failed" branch
// and one "the write failed" branch per method.

func TestChannelsStoreStatementFailures(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		family string
		n      int
		prep   func(t *testing.T, db *gorm.DB) func() error
	}{
		{"create", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			ch := newTestChannel(uniqueName("chan"), channels.KindSlack)
			return func() error { _, err := NewChannelsStore(db).Create(ctx, ch); return err }
		}},
		{"update", "update", 1, func(t *testing.T, db *gorm.DB) func() error {
			owner := uniqueName("chan")
			ch := newTestChannel(owner, channels.KindSlack)
			store := NewChannelsStore(db)
			if _, err := store.Create(ctx, ch); err != nil {
				t.Fatalf("seed channel: %v", err)
			}
			t.Cleanup(func() { _ = db.Exec(`DELETE FROM channels WHERE id = ?`, ch.ID).Error })
			ch.Name = uniqueName("renamed")
			return func() error { _, err := store.Update(ctx, ch, owner); return err }
		}},
		{"record delivery owner", "row", 1, func(t *testing.T, db *gorm.DB) func() error {
			msg := &channels.ChannelMessage{ChannelID: uniqueID("chan"), ExternalRef: uniqueName("ref")}
			return func() error { _, err := NewChannelsStore(db).RecordDelivery(ctx, msg); return err }
		}},
		{"record delivery insert", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			owner := uniqueName("chan")
			ch := newTestChannel(owner, channels.KindSlack)
			store := NewChannelsStore(db)
			if _, err := store.Create(ctx, ch); err != nil {
				t.Fatalf("seed channel: %v", err)
			}
			t.Cleanup(func() { _ = db.Exec(`DELETE FROM channels WHERE id = ?`, ch.ID).Error })
			msg := &channels.ChannelMessage{ChannelID: ch.ID, ExternalRef: uniqueName("ref"), Payload: map[string]any{"text": "hi"}}
			return func() error { _, err := store.RecordDelivery(ctx, msg); return err }
		}},
		{"update delivery", "update", 1, func(t *testing.T, db *gorm.DB) func() error {
			msg := &channels.ChannelMessage{ID: uniqueID("msg"), ChannelID: uniqueID("chan"), Payload: map[string]any{"text": "later"}}
			return func() error { _, err := NewChannelsStore(db).UpdateDelivery(ctx, msg, uniqueName("owner")); return err }
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openGovernanceDB(t)
			run := tc.prep(t, db)
			expectStatementFault(t, db, tc.family, tc.n, run)
		})
	}
}

func TestChannelsStoreRefusesUnencodableConfig(t *testing.T) {
	// The channel config is a free-form object too; it is encoded before the
	// row is touched, on both create and update.
	db := openGovernanceDB(t)
	ctx := context.Background()
	ch := newTestChannel(uniqueName("chan"), channels.KindSlack)
	ch.Config = metaWithNaN()
	if _, err := NewChannelsStore(db).Create(ctx, ch); err == nil {
		t.Fatal("Create encoded a config json cannot represent")
	}
	if _, err := NewChannelsStore(db).Update(ctx, ch, ch.OwnerID); err == nil {
		t.Fatal("Update encoded a config json cannot represent")
	}
}

func TestChannelsStoreRefusesUnencodablePayloads(t *testing.T) {
	// The receipt body is a free-form object; a payload json cannot represent
	// must fail before the parent lookup, not after the row was half built.
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewChannelsStore(db)

	if _, err := store.RecordDelivery(ctx, &channels.ChannelMessage{ChannelID: uniqueID("chan"), Payload: metaWithNaN()}); err == nil {
		t.Fatal("RecordDelivery encoded a payload json cannot represent")
	}
	if _, err := store.UpdateDelivery(ctx, &channels.ChannelMessage{ID: uniqueID("msg"), Payload: metaWithNaN()}, uniqueName("owner")); err == nil {
		t.Fatal("UpdateDelivery encoded a payload json cannot represent")
	}
}

func TestThreadsStoreStatementFailures(t *testing.T) {
	ctx := taskOwnerCtx(uniqueName("thread-fault"))

	cases := []struct {
		name   string
		family string
		n      int
		prep   func(t *testing.T, db *gorm.DB) func() error
	}{
		{"add message parent", "row", 1, func(t *testing.T, db *gorm.DB) func() error {
			msg := &threads.Message{ThreadID: uniqueID("thread"), AuthorType: "user", Body: "hi"}
			return func() error { _, err := NewThreadsStore(db).AddMessage(ctx, msg); return err }
		}},
		{"add message insert", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			owner := uniqueName("thread")
			store := NewThreadsStore(db)
			thread, err := store.CreateThread(taskOwnerCtx(owner), &threads.Thread{Title: "t", OwnerID: owner})
			if err != nil {
				t.Fatalf("seed thread: %v", err)
			}
			t.Cleanup(func() {
				_ = db.Exec(`DELETE FROM threads WHERE id = ?`, thread.ID).Error
				_ = db.Exec(`DELETE FROM thread_messages WHERE owner_id = ?`, owner).Error
			})
			msg := &threads.Message{ThreadID: thread.ID, AuthorType: "user", Body: "hi"}
			return func() error { _, err := store.AddMessage(taskOwnerCtx(owner), msg); return err }
		}},
		{"upsert agent message body", "update", 1, func(t *testing.T, db *gorm.DB) func() error {
			owner := uniqueName("thread")
			store := NewThreadsStore(db)
			thread, err := store.CreateThread(taskOwnerCtx(owner), &threads.Thread{Title: "t", OwnerID: owner})
			if err != nil {
				t.Fatalf("seed thread: %v", err)
			}
			t.Cleanup(func() {
				_ = db.Exec(`DELETE FROM threads WHERE id = ?`, thread.ID).Error
				_ = db.Exec(`DELETE FROM thread_messages WHERE owner_id = ?`, owner).Error
			})
			taskID := uniqueName("task")
			if _, err := store.UpsertAgentMessage(taskOwnerCtx(owner), thread.ID, taskID, "res", "first"); err != nil {
				t.Fatalf("seed agent message: %v", err)
			}
			return func() error {
				_, err := store.UpsertAgentMessage(taskOwnerCtx(owner), thread.ID, taskID, "res", "second")
				return err
			}
		}},
		{"upsert agent message insert", "create", 1, func(t *testing.T, db *gorm.DB) func() error {
			owner := uniqueName("thread")
			store := NewThreadsStore(db)
			thread, err := store.CreateThread(taskOwnerCtx(owner), &threads.Thread{Title: "t", OwnerID: owner})
			if err != nil {
				t.Fatalf("seed thread: %v", err)
			}
			t.Cleanup(func() {
				_ = db.Exec(`DELETE FROM threads WHERE id = ?`, thread.ID).Error
				_ = db.Exec(`DELETE FROM thread_messages WHERE owner_id = ?`, owner).Error
			})
			return func() error {
				_, err := store.UpsertAgentMessage(taskOwnerCtx(owner), thread.ID, uniqueName("task"), "res", "body")
				return err
			}
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openGovernanceDB(t)
			run := tc.prep(t, db)
			expectStatementFault(t, db, tc.family, tc.n, run)
		})
	}
}
