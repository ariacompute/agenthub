package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agenthub/internal/registry"
)

func TestResourceStorePersistsModelCredentialSeparately(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	rs := NewResourceStore(db)
	entry := &registry.Entry{
		ID:        uniqueID("model-cred"),
		Kind:      registry.KindModel,
		Name:      uniqueName("cred"),
		Version:   "1.0.0",
		Namespace: "default",
		Health:    registry.HealthHealthy,
		KindConfig: &registry.KindConfig{Model: &registry.ModelConfig{
			ProviderMode: registry.ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
		}},
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM resources WHERE id = ?`, entry.ID).Error
	})

	stored, err := rs.UpsertWithModelCredential(ctx, entry, &registry.ModelCredentialChange{Set: true, Ciphertext: "encrypted-blob-1"})
	if err != nil {
		t.Fatalf("create with credential: %v", err)
	}
	if !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("created row must report configured")
	}
	if cipher, err := rs.ModelAPIKeyCiphertext(ctx, entry.ID); err != nil || cipher != "encrypted-blob-1" {
		t.Fatalf("cipher = %q, %v", cipher, err)
	}
	var kindConfig string
	if err := db.Raw(`SELECT kind_config::text FROM resources WHERE id = ?`, entry.ID).Scan(&kindConfig).Error; err != nil {
		t.Fatalf("read kind_config: %v", err)
	}
	if strings.Contains(kindConfig, "encrypted-blob-1") || strings.Contains(kindConfig, "api_key") {
		t.Fatalf("kind_config carried credential material: %s", kindConfig)
	}

	// A normal upsert refreshes configuration but never overwrites the
	// credential column, and still derives the configured flag from it.
	entry.KindConfig.Model.ModelID = "gpt-2"
	stored, err = rs.Upsert(ctx, entry)
	if err != nil {
		t.Fatalf("plain upsert: %v", err)
	}
	if !stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("plain upsert dropped the configured flag")
	}
	if cipher, _ := rs.ModelAPIKeyCiphertext(ctx, entry.ID); cipher != "encrypted-blob-1" {
		t.Fatalf("plain upsert changed ciphertext: %q", cipher)
	}

	// Get and List derive the same flag without exposing the ciphertext.
	got, err := rs.Get(ctx, entry.ID)
	if err != nil || !got.KindConfig.Model.APIKeyConfigured {
		t.Fatalf("get = %+v, %v", got, err)
	}
	rows, err := rs.List(ctx, registry.Filter{Namespace: "default"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.ID == entry.ID {
			found = true
			if !row.KindConfig.Model.APIKeyConfigured {
				t.Fatal("list: configured flag missing")
			}
		}
	}
	if !found {
		t.Fatal("list did not return the seeded resource")
	}

	// An explicit clear empties the column and the flag.
	stored, err = rs.UpsertWithModelCredential(ctx, entry, &registry.ModelCredentialChange{Set: true, Ciphertext: ""})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if stored.KindConfig.Model.APIKeyConfigured {
		t.Fatal("clear: configured flag still true")
	}
	if cipher, _ := rs.ModelAPIKeyCiphertext(ctx, entry.ID); cipher != "" {
		t.Fatalf("clear left ciphertext: %q", cipher)
	}
}

func TestResourceStoreModelCredentialRollsBackAndReportsErrors(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	rs := NewResourceStore(db)
	entry := &registry.Entry{
		ID:        uniqueID("model-cred"),
		Kind:      registry.KindModel,
		Name:      uniqueName("cred-rollback"),
		Version:   "1.0.0",
		Namespace: "default",
		Health:    registry.HealthHealthy,
		KindConfig: &registry.KindConfig{Model: &registry.ModelConfig{
			ProviderMode: registry.ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
		}},
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM resources WHERE id = ?`, entry.ID).Error
	})
	if _, err := rs.UpsertWithModelCredential(ctx, entry, &registry.ModelCredentialChange{Set: true, Ciphertext: "encrypted-blob-1"}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// The credential update is a separate statement inside the transaction. A
	// failure there must roll the resource update back as well, otherwise a
	// saved name and a saved key could disagree about which record was written.
	updated := *entry
	updated.Name = uniqueName("cred-rollback-updated")
	failNthStatement(t, db, "update", 1)
	_, err := rs.UpsertWithModelCredential(ctx, &updated, &registry.ModelCredentialChange{Set: true, Ciphertext: "encrypted-blob-2"})
	if !errors.Is(err, errStatementFault) {
		t.Fatalf("failed credential update = %v, want injected update failure", err)
	}
	got, err := rs.Get(ctx, entry.ID)
	if err != nil {
		t.Fatalf("get after rollback: %v", err)
	}
	if got.Name != entry.Name || got.KindConfig == nil || got.KindConfig.Model == nil || got.KindConfig.Model.ModelID != "gpt" {
		t.Fatalf("resource update was not rolled back: %+v", got)
	}
	if cipher, err := rs.ModelAPIKeyCiphertext(ctx, entry.ID); err != nil || cipher != "encrypted-blob-1" {
		t.Fatalf("cipher after rollback = %q, %v", cipher, err)
	}

	if _, err := rs.ModelAPIKeyCiphertext(ctx, uniqueID("missing")); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("missing resource ciphertext = %v, want ErrNotFound", err)
	}
	if _, err := NewResourceStore(closedDB(t)).ModelAPIKeyCiphertext(ctx, entry.ID); err == nil {
		t.Fatal("closed database must report a ciphertext read error")
	}
}

func TestResourceStoreModelCredentialUpsertDelegatesAndReportsReadFailures(t *testing.T) {
	db := openGovernanceDB(t)
	ctx := context.Background()
	rs := NewResourceStore(db)
	entry := &registry.Entry{
		ID:        uniqueID("model-cred"),
		Kind:      registry.KindModel,
		Name:      uniqueName("cred-delegate"),
		Version:   "1.0.0",
		Namespace: "default",
		Health:    registry.HealthHealthy,
		KindConfig: &registry.KindConfig{Model: &registry.ModelConfig{
			ProviderMode: registry.ProviderModeOpenAICompatible,
			Endpoint:     "https://model.test/v1",
			ModelID:      "gpt",
		}},
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM resources WHERE id = ?`, entry.ID).Error
	})

	// No credential change is the plain upsert path, not a transaction with an
	// empty update: the entry must still be saved and readable.
	stored, err := rs.UpsertWithModelCredential(ctx, entry, nil)
	if err != nil {
		t.Fatalf("nil-change upsert: %v", err)
	}
	if stored.ID != entry.ID || stored.Name != entry.Name {
		t.Fatalf("nil-change upsert stored = %+v", stored)
	}
	if cipher, err := rs.ModelAPIKeyCiphertext(ctx, entry.ID); err != nil || cipher != "" {
		t.Fatalf("nil-change ciphertext = %q, %v", cipher, err)
	}

	// The final re-read is what derives the configured flag. A failure there
	// must be reported instead of returning a half-populated entry.
	entry.Name = uniqueName("cred-delegate-read")
	failNthStatement(t, db, "query", 2)
	if _, err := rs.Upsert(ctx, entry); !errors.Is(err, errStatementFault) {
		t.Fatalf("re-read failure = %v, want the injected query failure", err)
	}
}
