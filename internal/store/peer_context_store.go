package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"agenthub/internal/hub"
	"agenthub/internal/identity"
)

// peerContextRow is one remembered remote conversation.
//
// The primary key is (owner, resource, scope) rather than a generated id: the
// lookup is always "which context does this person already have with this
// agent in this conversation", and an upsert on that key is what keeps repeated
// turns from stacking rows.
type peerContextRow struct {
	OwnerID    string    `gorm:"primaryKey;size:64;not null;default:''"`
	ResourceID string    `gorm:"primaryKey;size:64;not null"`
	Scope      string    `gorm:"primaryKey;size:128;not null"`
	ContextID  string    `gorm:"size:128;not null"`
	UpdatedAt  time.Time `gorm:"index"`
}

func (peerContextRow) TableName() string { return "a2a_peer_contexts" }

// peerContextStore implements hub.PeerContextRepository.
//
// a2a_peer_contexts is under forced row level security (migrations/035), so the
// identity on ctx becomes the policy's input and every statement also carries
// the owner predicate explicitly: the same two-enforcement-points rule the task
// and file repositories follow, which keeps the answer right when an operator
// runs with AGENTHUB_RLS=off.
type peerContextStore struct{ db *gorm.DB }

// NewPeerContextRepository returns the A2A conversation cache backed by db.
func NewPeerContextRepository(db *gorm.DB) hub.PeerContextRepository {
	return &peerContextStore{db: db}
}

func (s *peerContextStore) Get(ctx context.Context, resourceID, scope string) (string, error) {
	return scoped(ctx, s.db, func(db *gorm.DB) (string, error) {
		var row peerContextRow
		err := db.Where("owner_id = ? AND resource_id = ? AND scope = ?", identity.Owner(ctx), resourceID, scope).
			Take(&row).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return "", nil
			}
			return "", err
		}
		return row.ContextID, nil
	})
}

func (s *peerContextStore) Upsert(ctx context.Context, resourceID, scope, contextID string) error {
	return withIdentity(ctx, s.db, func(db *gorm.DB) error {
		row := peerContextRow{
			OwnerID:    identity.Owner(ctx),
			ResourceID: resourceID,
			Scope:      scope,
			ContextID:  contextID,
			UpdatedAt:  time.Now().UTC(),
		}
		return db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "owner_id"}, {Name: "resource_id"}, {Name: "scope"}},
			DoUpdates: clause.AssignmentColumns([]string{"context_id", "updated_at"}),
		}).Create(&row).Error
	})
}

func (s *peerContextStore) Delete(ctx context.Context, resourceID, scope string) error {
	return withIdentity(ctx, s.db, func(db *gorm.DB) error {
		return db.Where("owner_id = ? AND resource_id = ? AND scope = ?", identity.Owner(ctx), resourceID, scope).
			Delete(&peerContextRow{}).Error
	})
}

// Prune drops conversations nobody has used for olderThan. It is a cache sweep,
// so it runs with the system identity: one deletion covers every account, and a
// per-owner loop would turn a housekeeping query into N transactions.
func (s *peerContextStore) Prune(ctx context.Context, olderThan time.Duration) (int64, error) {
	return scoped(ctx, s.db, func(db *gorm.DB) (int64, error) {
		cutoff := time.Now().UTC().Add(-olderThan)
		res := db.Where("updated_at < ?", cutoff).Delete(&peerContextRow{})
		return res.RowsAffected, res.Error
	})
}
