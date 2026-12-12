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

// List returns one page of the filtered listing plus the size of the whole
// filtered set.
//
// The window is applied in SQL, not by loading every row and slicing it: an
// instance corpus is shared by every writer and has no natural size, so a page
// that still reads everything would be pagination in name only. The order is
// created_at DESC, id DESC — the injection order and the one index 036 covers —
// so a page boundary is stable when two chunks share a timestamp.
func (s *knowledgeStore) List(ctx context.Context, q knowledge.Query) ([]*knowledge.Knowledge, int, error) {
	type page struct {
		chunks []*knowledge.Knowledge
		total  int
	}
	out, err := scoped(ctx, s.db, func(db *gorm.DB) (page, error) {
		filtered := func(base *gorm.DB) *gorm.DB {
			if q.AgentID != "" {
				base = base.Where("agent_id = ?", q.AgentID)
			}
			if q.OwnerID != "" {
				base = base.Where("owner_id = ?", q.OwnerID)
			}
			return base
		}

		var total int64
		if err := filtered(db.Model(&model.Knowledge{})).Count(&total).Error; err != nil {
			return page{}, err
		}

		query := filtered(db.Model(&model.Knowledge{})).Order("created_at DESC, id DESC")
		if q.Limit > 0 {
			query = query.Limit(q.Limit)
		}
		if q.Offset > 0 {
			query = query.Offset(q.Offset)
		}
		var rows []model.Knowledge
		if err := query.Find(&rows).Error; err != nil {
			return page{}, err
		}
		chunks := make([]*knowledge.Knowledge, 0, len(rows))
		for i := range rows {
			chunks = append(chunks, knowledgeFromRow(&rows[i]))
		}
		return page{chunks: chunks, total: int(total)}, nil
	})
	if err != nil {
		return nil, 0, err
	}
	return out.chunks, out.total, nil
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

// CorpusStats answers "how big is this corpus, and where did my chunk land"
// with two aggregates instead of the whole corpus.
//
// The ingest path used to call Corpus only to compute two integers, so every
// write paid to move every chunk text — of a corpus it shares with every other
// writer — out of the database. Both statements here are answered by the same
// (agent_id, owner_id, created_at DESC, id DESC) index the migration creates.
//
// The rank compares (created_at, id) tuples, which is exactly the order Corpus
// returns and the injector consumes. The chunk is looked up by id inside the
// same query, and the lookup carries the same agent + owner predicate as the
// rows it joins to: a chunk that belongs to another corpus must read as absent
// (Position 0), not borrow a rank from the rows it was compared against. A
// chunk deleted between the write and this read reports Position 0 for the same
// reason — it is no longer in the corpus being ranked.
func (s *knowledgeStore) CorpusStats(ctx context.Context, agentID, ownerID, chunkID string) (knowledge.CorpusStats, error) {
	sys := identity.With(ctx, identity.Identity{System: true})
	return scoped(sys, s.db, func(db *gorm.DB) (knowledge.CorpusStats, error) {
		var stats knowledge.CorpusStats
		var chunks int64
		if err := db.Model(&model.Knowledge{}).
			Where("agent_id = ? AND owner_id = ?", agentID, ownerID).
			Count(&chunks).Error; err != nil {
			return knowledge.CorpusStats{}, err
		}
		stats.Chunks = int(chunks)
		var rank struct {
			Ahead int64 `gorm:"column:ahead"`
			Found int64 `gorm:"column:found"`
		}
		if err := db.Raw(`SELECT
				count(*) FILTER (WHERE (k.created_at, k.id) > (t.created_at, t.id)) AS ahead,
				count(t.id) AS found
			FROM knowledge k
			LEFT JOIN knowledge t
				ON t.id = ? AND t.agent_id = k.agent_id AND t.owner_id = k.owner_id
			WHERE k.agent_id = ? AND k.owner_id = ?`, chunkID, agentID, ownerID).
			Scan(&rank).Error; err != nil {
			return knowledge.CorpusStats{}, err
		}
		if rank.Found > 0 {
			stats.Position = int(rank.Ahead) + 1
		}
		return stats, nil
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
