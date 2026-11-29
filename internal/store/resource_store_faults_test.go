package store

import (
	"context"
	"testing"

	"agenthub/internal/registry"
)

// The resource store's reads walk a jsonb column per field, so a single row can
// fail at seven different places. The cases below poison one column at a time:
// the row stays valid JSON, only its shape stops matching the field it feeds.

func newFaultEntry(namespace string) *registry.Entry {
	return &registry.Entry{
		ID:        uniqueID("res"),
		Kind:      registry.KindMCP,
		Name:      uniqueName("fault"),
		Version:   "1.0.0",
		Namespace: namespace,
		Health:    registry.HealthHealthy,
		Endpoint:  "https://example.test/mcp",
	}
}

func TestResourceStoreUpsertStatementFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("duplicate probe", func(t *testing.T) {
		db := openGovernanceDB(t)
		expectStatementFault(t, db, "query", 1, func() error {
			_, err := NewResourceStore(db).Upsert(ctx, newFaultEntry(uniqueName("ns")))
			return err
		})
	})

	t.Run("insert", func(t *testing.T) {
		db := openGovernanceDB(t)
		ns := uniqueName("ns")
		expectStatementFault(t, db, "create", 1, func() error {
			_, err := NewResourceStore(db).Upsert(ctx, newFaultEntry(ns))
			return err
		})
	})
}

func TestResourceStoreStatementFailures(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		family string
		n      int
		run    func(store registry.ResourceStore, id string) error
	}{
		{"get", "query", 1, func(s registry.ResourceStore, id string) error {
			_, err := s.Get(ctx, id)
			return err
		}},
		{"list", "query", 1, func(s registry.ResourceStore, id string) error {
			_, err := s.List(ctx, registry.Filter{})
			return err
		}},
		{"get many", "query", 1, func(s registry.ResourceStore, id string) error {
			_, err := s.GetMany(ctx, []string{id})
			return err
		}},
		{"delete", "delete", 1, func(s registry.ResourceStore, id string) error {
			return s.Delete(ctx, id)
		}},
		{"set health", "update", 1, func(s registry.ResourceStore, id string) error {
			return s.SetHealth(ctx, id, registry.HealthDegraded)
		}},
		{"counts by kind", "row", 1, func(s registry.ResourceStore, id string) error {
			_, _, err := s.Counts(ctx)
			return err
		}},
		{"counts by health", "row", 2, func(s registry.ResourceStore, id string) error {
			_, _, err := s.Counts(ctx)
			return err
		}},
		{"size", "query", 1, func(s registry.ResourceStore, id string) error {
			_, err := s.Size(ctx)
			return err
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openGovernanceDB(t)
			expectStatementFault(t, db, tc.family, tc.n, func() error {
				return tc.run(NewResourceStore(db), uniqueID("res"))
			})
		})
	}
}

func TestResourceStoreRefusesUndecodableColumns(t *testing.T) {
	// Each case breaks exactly one column; the columns the mapper decodes
	// before it keep their valid (empty) value.
	//
	// The row is poisoned in a schema of this case's own. resources carries no
	// owner column, so every List in every package sees every row: breaking one
	// on the deployed table makes a concurrent tests/integration_test.go listing
	// fail with "cannot unmarshal object into Go value of type []string", which
	// names neither this case nor the column it poisoned (measured: 15 of 30
	// runs while both were in flight). A private schema ends it at the source.
	db := freshSchemaDB(t)
	cases := []struct {
		column string
		value  string
		reads  []string
	}{
		{"tags", "'{}'::jsonb", []string{"get", "list", "many"}},
		{"capabilities", "'{}'::jsonb", []string{"get", "list", "many"}},
		{"auth_schemes", "'{}'::jsonb", []string{"get", "list", "many"}},
		{"env", "'[]'::jsonb", []string{"get", "list", "many"}},
		{"metadata", "'[]'::jsonb", []string{"get", "list", "many"}},
		{"kind_config", "'[]'::jsonb", []string{"get", "list", "many"}},
		{"persona", "'[]'::jsonb", []string{"get", "list", "many"}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.column, func(t *testing.T) {
			ctx := context.Background()
			store := NewResourceStore(db)
			entry := newFaultEntry(uniqueName("ns"))
			if _, err := store.Upsert(ctx, entry); err != nil {
				t.Fatalf("seed entry: %v", err)
			}
			t.Cleanup(func() { _ = db.Exec(`DELETE FROM resources WHERE id = ?`, entry.ID).Error })
			execSQL(t, db, `UPDATE resources SET `+tc.column+` = `+tc.value+` WHERE id = ?`, entry.ID)

			for _, read := range tc.reads {
				var err error
				switch read {
				case "get":
					_, err = store.Get(ctx, entry.ID)
				case "list":
					_, err = store.List(ctx, registry.Filter{Namespace: entry.Namespace})
				case "many":
					_, err = store.GetMany(ctx, []string{entry.ID})
				}
				if err == nil {
					t.Fatalf("%s decoded %s from a column the field cannot hold", read, tc.column)
				}
			}
		})
	}
}
