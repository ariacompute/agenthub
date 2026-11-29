package store

import (
	"context"
	"testing"

	"agenthub/internal/channels"
	"agenthub/internal/model"
)

// The channels store binds an external surface to a thread and keeps the
// delivery receipts. Ownership is never transferred: an update matches the
// caller's owner and writes the same owner back, and a receipt copies the
// channel's owner so it cannot claim one its parent does not have.

func newTestChannel(owner string, kind channels.Kind) *channels.Channel {
	return &channels.Channel{
		ID:            uniqueID("chan"),
		Kind:          kind,
		Name:          uniqueName("channel"),
		Enabled:       true,
		Config:        map[string]any{"room": "ops"},
		SigningKeyEnv: "SLACK_SIGNING_SECRET",
		ThreadID:      "thread-1",
		OwnerID:       owner,
	}
}

func TestChannelsStoreChannelLifecycle(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewChannelsStore(db)
	owner := uniqueName("chan-owner")
	ch := newTestChannel(owner, channels.KindSlack)
	t.Cleanup(func() { _ = db.Exec(`DELETE FROM channels WHERE owner_id = ?`, owner).Error })

	created, err := store.Create(ctx, ch)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID != ch.ID || created.Kind != channels.KindSlack || !created.Enabled {
		t.Fatalf("Create = %+v", created)
	}
	if created.Config["room"] != "ops" {
		t.Fatalf("config = %v", created.Config)
	}

	got, err := store.Get(ctx, ch.ID, owner)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.ID != ch.ID || got.SigningKeyEnv != "SLACK_SIGNING_SECRET" || got.ThreadID != "thread-1" {
		t.Fatalf("Get = %+v", got)
	}
	if got, err := store.Get(ctx, ch.ID, uniqueName("stranger")); err != nil || got != nil {
		t.Fatalf("Get as a stranger = %+v, %v", got, err)
	}
	if got, err := store.Get(ctx, uniqueID("chan-missing"), owner); err != nil || got != nil {
		t.Fatalf("Get(missing) = %+v, %v", got, err)
	}

	// The webhook path reads without an ownership predicate, under the process
	// identity.
	unscoped, err := store.GetUnscoped(ctx, ch.ID)
	if err != nil {
		t.Fatalf("GetUnscoped: %v", err)
	}
	if unscoped == nil || unscoped.ID != ch.ID || unscoped.SigningKeyEnv != "SLACK_SIGNING_SECRET" {
		t.Fatalf("GetUnscoped = %+v", unscoped)
	}
	if got, err := store.GetUnscoped(ctx, uniqueID("chan-missing")); err != nil || got != nil {
		t.Fatalf("GetUnscoped(missing) = %+v, %v", got, err)
	}

	list, err := store.List(ctx, owner)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != ch.ID {
		t.Fatalf("List = %+v", list)
	}
	if all, err := store.List(ctx, ""); err != nil || len(all) == 0 {
		t.Fatalf("List(every owner) = %d, %v", len(all), err)
	}

	// A channel without settings stores the empty object the column promises.
	bare, err := store.Create(ctx, &channels.Channel{
		ID: uniqueID("chan"), Kind: channels.KindTelegram, Name: uniqueName("bare"), OwnerID: owner,
	})
	if err != nil {
		t.Fatalf("Create(bare): %v", err)
	}
	if bare.Config == nil || len(bare.Config) != 0 {
		t.Fatalf("bare config = %#v", bare.Config)
	}

	update := &channels.Channel{
		ID:            ch.ID,
		Kind:          channels.KindTeams,
		Name:          uniqueName("renamed"),
		Enabled:       false,
		Config:        map[string]any{"team": "core"},
		SigningKeyEnv: "TEAMS_SECRET",
		ThreadID:      "thread-2",
		OwnerID:       owner,
	}
	updated, err := store.Update(ctx, update, owner)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated == nil || updated.Name != update.Name || updated.Enabled || updated.ThreadID != "thread-2" {
		t.Fatalf("Update = %+v", updated)
	}
	got, err = store.Get(ctx, ch.ID, owner)
	if err != nil {
		t.Fatalf("Get after Update: %v", err)
	}
	if got.Kind != channels.KindTeams || got.Config["team"] != "core" || got.OwnerID != owner {
		t.Fatalf("channel after Update = %+v", got)
	}
	// Updating a row the caller does not hold changes nothing and is not an
	// error: the owner predicate simply matches no row.
	if _, err := store.Update(ctx, update, uniqueName("stranger")); err != nil {
		t.Fatalf("Update as a stranger: %v", err)
	}

	removed, err := store.Delete(ctx, ch.ID, uniqueName("stranger"))
	if err != nil {
		t.Fatalf("Delete as a stranger: %v", err)
	}
	if removed {
		t.Fatal("Delete as a stranger removed the row")
	}
	removed, err = store.Delete(ctx, ch.ID, owner)
	if err != nil || !removed {
		t.Fatalf("Delete = %v, %v", removed, err)
	}
	removed, err = store.Delete(ctx, bare.ID, owner)
	if err != nil || !removed {
		t.Fatalf("Delete(bare) = %v, %v", removed, err)
	}
}

func TestChannelsStoreDeliveries(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	store := NewChannelsStore(db)
	owner := uniqueName("chan-delivery")
	ch := newTestChannel(owner, channels.KindSlack)
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM channels WHERE owner_id = ?`, owner).Error
		_ = db.Exec(`DELETE FROM channel_messages WHERE owner_id = ?`, owner).Error
	})
	if _, err := store.Create(ctx, ch); err != nil {
		t.Fatalf("Create channel: %v", err)
	}

	ref := uniqueName("ext")
	wrote, err := store.RecordDelivery(ctx, &channels.ChannelMessage{
		ChannelID:   ch.ID,
		ExternalRef: ref,
		ThreadID:    "thread-1",
		TaskID:      "task-1",
		Direction:   "inbound",
		Payload:     map[string]any{"text": "hello"},
		Status:      "received",
	})
	if err != nil {
		t.Fatalf("RecordDelivery: %v", err)
	}
	if !wrote {
		t.Fatal("RecordDelivery reported no row")
	}
	// A redelivery of the same external ref is swallowed, and says so.
	wrote, err = store.RecordDelivery(ctx, &channels.ChannelMessage{
		ChannelID: ch.ID, ExternalRef: ref, Direction: "inbound", Status: "received",
	})
	if err != nil {
		t.Fatalf("RecordDelivery(dup): %v", err)
	}
	if wrote {
		t.Fatal("RecordDelivery accepted a redelivery as fresh")
	}
	// A receipt without a payload stores the empty object.
	if wrote, err := store.RecordDelivery(ctx, &channels.ChannelMessage{
		ChannelID: ch.ID, ExternalRef: uniqueName("ext-empty"), Direction: "outbound",
	}); err != nil || !wrote {
		t.Fatalf("RecordDelivery(no payload) = %v, %v", wrote, err)
	}
	// A receipt for a channel that is gone is refused: its owner cannot be
	// derived.
	if _, err := store.RecordDelivery(ctx, &channels.ChannelMessage{
		ChannelID: uniqueID("chan-missing"), ExternalRef: ref, Direction: "inbound",
	}); err == nil {
		t.Fatal("RecordDelivery for a missing channel succeeded")
	}

	got, err := store.GetDelivery(ctx, ch.ID, ref, owner)
	if err != nil {
		t.Fatalf("GetDelivery: %v", err)
	}
	if got == nil || got.ExternalRef != ref || got.Payload["text"] != "hello" || got.OwnerID != owner {
		t.Fatalf("GetDelivery = %+v", got)
	}
	if got, err := store.GetDelivery(ctx, ch.ID, ref, uniqueName("stranger")); err != nil || got != nil {
		t.Fatalf("GetDelivery as a stranger = %+v, %v", got, err)
	}
	if got, err := store.GetDelivery(ctx, ch.ID, uniqueName("ext-missing"), owner); err != nil || got != nil {
		t.Fatalf("GetDelivery(missing) = %+v, %v", got, err)
	}

	updated, err := store.UpdateDelivery(ctx, &channels.ChannelMessage{
		ID: ref, ChannelID: ch.ID, Status: "delivered", Payload: map[string]any{"text": "hello", "ok": true},
	}, owner)
	if err != nil {
		t.Fatalf("UpdateDelivery: %v", err)
	}
	if !updated {
		t.Fatal("UpdateDelivery reported no row")
	}
	got, err = store.GetDelivery(ctx, ch.ID, ref, owner)
	if err != nil {
		t.Fatalf("GetDelivery after update: %v", err)
	}
	if got.Status != "delivered" || got.Payload["ok"] != true {
		t.Fatalf("receipt after update = %+v", got)
	}
	// A receipt the caller does not hold, or one that is gone, is a miss.
	if changed, err := store.UpdateDelivery(ctx, &channels.ChannelMessage{ID: uniqueName("ext-missing"), ChannelID: ch.ID}, owner); err != nil || changed {
		t.Fatalf("UpdateDelivery(missing) = %v, %v", changed, err)
	}
	if changed, err := store.UpdateDelivery(ctx, &channels.ChannelMessage{ID: ref, ChannelID: ch.ID}, uniqueName("stranger")); err != nil || changed {
		t.Fatalf("UpdateDelivery as a stranger = %v, %v", changed, err)
	}

	list, err := store.ListDeliveries(ctx, ch.ID, owner)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListDeliveries = %d rows, want 2", len(list))
	}
	// The empty payload receipt reads back as an empty map, not nil.
	for _, m := range list {
		if m.Payload == nil {
			t.Fatalf("receipt %s has a nil payload", m.ExternalRef)
		}
	}
	if other, err := store.ListDeliveries(ctx, ch.ID, uniqueName("stranger")); err != nil || len(other) != 0 {
		t.Fatalf("ListDeliveries as a stranger = %d, %v", len(other), err)
	}
}

// The two mappers fill in the empty object the jsonb columns promise, so a row
// written before the defaults existed still renders.
func TestChannelMappersFillEmptyObjects(t *testing.T) {
	ch := toDomainChannel(&model.Channel{})
	if ch.Config == nil || len(ch.Config) != 0 {
		t.Fatalf("config = %#v, want an empty map", ch.Config)
	}
	msg := toDomainMessage(&model.ChannelMessage{})
	if msg.Payload == nil || len(msg.Payload) != 0 {
		t.Fatalf("payload = %#v, want an empty map", msg.Payload)
	}
}

func TestChannelsStoreReportsDeadPool(t *testing.T) {
	broken := NewChannelsStore(closedDB(t))
	ctx := context.Background()
	ch := newTestChannel("o", channels.KindSlack)
	if _, err := broken.List(ctx, "o"); err == nil {
		t.Fatal("List on a closed pool succeeded")
	}
	if _, err := broken.Get(ctx, "c", "o"); err == nil {
		t.Fatal("Get on a closed pool succeeded")
	}
	if _, err := broken.GetUnscoped(ctx, "c"); err == nil {
		t.Fatal("GetUnscoped on a closed pool succeeded")
	}
	if _, err := broken.Create(ctx, ch); err == nil {
		t.Fatal("Create on a closed pool succeeded")
	}
	if _, err := broken.Update(ctx, ch, "o"); err == nil {
		t.Fatal("Update on a closed pool succeeded")
	}
	if _, err := broken.Delete(ctx, "c", "o"); err == nil {
		t.Fatal("Delete on a closed pool succeeded")
	}
	if _, err := broken.RecordDelivery(ctx, &channels.ChannelMessage{ChannelID: "c", ExternalRef: "e"}); err == nil {
		t.Fatal("RecordDelivery on a closed pool succeeded")
	}
	if _, err := broken.GetDelivery(ctx, "c", "e", "o"); err == nil {
		t.Fatal("GetDelivery on a closed pool succeeded")
	}
	if _, err := broken.UpdateDelivery(ctx, &channels.ChannelMessage{ID: "e", ChannelID: "c"}, "o"); err == nil {
		t.Fatal("UpdateDelivery on a closed pool succeeded")
	}
	if _, err := broken.ListDeliveries(ctx, "c", "o"); err == nil {
		t.Fatal("ListDeliveries on a closed pool succeeded")
	}
}
