package store

import (
	"context"
	"time"

	"agenthub/internal/identity"
	"agenthub/internal/knowledge"
	"agenthub/internal/model"
	"agenthub/internal/registry"

	"gorm.io/gorm"
)

// knowledgeStore implements knowledge.Store over GORM.
type knowledgeStore struct{ db *gorm.DB }

// NewKnowledgeStore returns a knowledge.Store backed by the shared GORM handle.
func NewKnowledgeStore(db *gorm.DB) knowledge.Store {
	return &knowledgeStore{db: db}
}

func (s *knowledgeStore) List(ctx context.Context, q knowledge.Query) ([]*knowledge.Knowledge, error) {
	return scoped(ctx, s.db, func(db *gorm.DB) ([]*knowledge.Knowledge, error) {
		var rows []model.Knowledge
		query := db.Order("created_at DESC")
		if q.AgentID != "" {
			query = query.Where("agent_id = ?", q.AgentID)
		}
		if q.OwnerID != "" {
			query = query.Where("owner_id = ?", q.OwnerID)
		}
		if err := query.Find(&rows).Error; err != nil {
			return nil, err
		}
		out := make([]*knowledge.Knowledge, 0, len(rows))
		for i := range rows {
			out = append(out, knowledgeFromRow(&rows[i]))
		}
		return out, nil
	})
}

func (s *knowledgeStore) Add(ctx context.Context, k *knowledge.Knowledge) (*knowledge.Knowledge, error) {
	row := model.Knowledge{
		ID:        registry.NewID("knw"),
		AgentID:   k.AgentID,
		OwnerID:   k.OwnerID,
		ChunkText: k.ChunkText,
		SourceRef: k.SourceRef,
		CreatedAt: time.Now().UTC(),
	}
	if err := withIdentity(ctx, s.db, func(db *gorm.DB) error {
		return db.Create(&row).Error
	}); err != nil {
		return nil, err
	}
	return knowledgeFromRow(&row), nil
}

// Delete removes one chunk the caller owns. Filtering on owner_id in the WHERE
// clause means another account's id answers false instead of deleting it, and
// the row's existence is never leaked to a caller that cannot see it.
func (s *knowledgeStore) Delete(ctx context.Context, id, ownerID string) (bool, error) {
	return scoped(ctx, s.db, func(db *gorm.DB) (bool, error) {
		res := db.Where("id = ? AND owner_id = ?", id, ownerID).Delete(&model.Knowledge{})
		if res.Error != nil {
			return false, res.Error
		}
		return res.RowsAffected > 0, nil
	})
}

// Corpus reads a persona corpus under the system identity, then narrows it to
// the exact agent and owner it belongs to.
//
// The two predicates are not redundant with the policy: when ownerID is empty
// the row level policy alone would treat an empty Query.OwnerID as "no filter"
// and return every account's chunks. Passing the empty owner through an equality
// check keeps an instance corpus to instance rows only.
//
// The order is the injection order: newest first, with the id as a tiebreak so a
// corpus written inside one timestamp still reads back deterministically (the
// ingest answer reports the position this order gives a chunk).
func (s *knowledgeStore) Corpus(ctx context.Context, agentID, ownerID string) ([]*knowledge.Knowledge, error) {
	sys := identity.With(ctx, identity.Identity{System: true})
	return scoped(sys, s.db, func(db *gorm.DB) ([]*knowledge.Knowledge, error) {
		var rows []model.Knowledge
		if err := db.Where("agent_id = ? AND owner_id = ?", agentID, ownerID).
			Order("created_at DESC, id DESC").Find(&rows).Error; err != nil {
			return nil, err
		}
		out := make([]*knowledge.Knowledge, 0, len(rows))
		for i := range rows {
			out = append(out, knowledgeFromRow(&rows[i]))
		}
		return out, nil
	})
}

func knowledgeFromRow(row *model.Knowledge) *knowledge.Knowledge {
	return &knowledge.Knowledge{
		ID:        row.ID,
		AgentID:   row.AgentID,
		OwnerID:   row.OwnerID,
		ChunkText: row.ChunkText,
		SourceRef: row.SourceRef,
		CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339),
	}
}
