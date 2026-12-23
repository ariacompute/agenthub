package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"agenthub/internal/model"
	"agenthub/internal/registry"
)

// resourceStore is the PostgreSQL backed registry.ResourceStore.
type resourceStore struct{ db *gorm.DB }

// NewResourceStore returns a resource store backed by db.
func NewResourceStore(db *gorm.DB) registry.ResourceStore {
	return &resourceStore{db: db}
}

func (s *resourceStore) Upsert(ctx context.Context, e *registry.Entry) (*registry.Entry, error) {
	return s.upsert(ctx, e, nil)
}

// UpsertWithModelCredential saves the resource and updates the encrypted model
// API key column in one transaction, so a resource never lands with half of a
// credential change.
func (s *resourceStore) UpsertWithModelCredential(ctx context.Context, e *registry.Entry, change *registry.ModelCredentialChange) (*registry.Entry, error) {
	if change == nil {
		return s.upsert(ctx, e, nil)
	}
	var stored *registry.Entry
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		got, err := s.upsertWithDB(ctx, tx, e, change)
		if err != nil {
			return err
		}
		stored = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

func (s *resourceStore) upsert(ctx context.Context, e *registry.Entry, change *registry.ModelCredentialChange) (*registry.Entry, error) {
	return s.upsertWithDB(ctx, s.db, e, change)
}

func (s *resourceStore) upsertWithDB(ctx context.Context, db *gorm.DB, e *registry.Entry, change *registry.ModelCredentialChange) (*registry.Entry, error) {
	if e == nil || e.ID == "" {
		return nil, fmt.Errorf("store: upsert resource: entry or id is empty")
	}
	row := resourceFromEntry(e)
	if change != nil && change.Set {
		row.ModelAPIKeyCiphertext = change.Ciphertext
	}
	// The dedup key is (namespace, name, version) and the database enforces it
	// with a unique index. Checking first turns the driver's constraint
	// violation into resource_already_exists, which is what the console
	// localises; the index stays the authority in case two writers race.
	var clash model.Resource
	err := db.WithContext(ctx).
		Where("namespace = ? AND name = ? AND version = ? AND id <> ?", row.Namespace, row.Name, row.Version, row.ID).
		Take(&clash).Error
	if err == nil {
		return nil, registry.ErrDuplicate
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	err = db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns(resourceUpdateColumns),
	}).Create(row).Error
	if err != nil {
		return nil, err
	}
	if change != nil && change.Set {
		// The conflict branch deliberately does not touch the credential column
		// through resourceUpdateColumns, so a specified change is applied here.
		if err := db.WithContext(ctx).Model(&model.Resource{}).
			Where("id = ?", row.ID).
			UpdateColumn("model_api_key_ciphertext", change.Ciphertext).Error; err != nil {
			return nil, err
		}
	}
	var stored model.Resource
	if err := db.WithContext(ctx).Where("id = ?", row.ID).Take(&stored).Error; err != nil {
		return nil, err
	}
	return entryFromResource(&stored)
}

// ModelAPIKeyCiphertext returns the encrypted credential for one resource. An
// absent credential is an empty string, while a missing resource is ErrNotFound.
func (s *resourceStore) ModelAPIKeyCiphertext(ctx context.Context, id string) (string, error) {
	var row model.Resource
	err := s.db.WithContext(ctx).
		Select("id", "model_api_key_ciphertext").
		Where("id = ?", id).
		Take(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", registry.ErrNotFound
		}
		return "", err
	}
	return row.ModelAPIKeyCiphertext, nil
}

// resourceUpdateColumns are the columns refreshed by an upsert; created_at is
// deliberately absent so it keeps the value of the first insert.
var resourceUpdateColumns = []string{
	"kind", "name", "description", "endpoint", "version", "repository",
	"tags", "capabilities", "auth_schemes", "env", "metadata", "kind_config",
	"transport", "health", "namespace", "status", "display_name", "source_id",
	"persona", "visibility",
	"updated_at",
}

func (s *resourceStore) Get(ctx context.Context, id string) (*registry.Entry, error) {
	var row model.Resource
	err := s.db.WithContext(ctx).Where("id = ?", id).Take(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, registry.ErrNotFound
		}
		return nil, err
	}
	return entryFromResource(&row)
}

// List applies the kind, namespace, status and source constraints of the
// filter. The free text query stays in the registry: it is a match across
// several columns and belongs next to the sorting, not in SQL.
func (s *resourceStore) List(ctx context.Context, f registry.Filter) ([]*registry.Entry, error) {
	q := s.db.WithContext(ctx).Model(&model.Resource{})
	if k := f.Kind; k != "" {
		q = q.Where("kind = ?", k)
	}
	if ns := f.Namespace; ns != "" {
		q = q.Where("namespace = ?", ns)
	}
	if st := f.Status; st != "" {
		q = q.Where("status = ?", st)
	}
	if src := strings.TrimSpace(f.SourceID); src != "" {
		q = q.Where("source_id = ?", src)
	}
	var rows []model.Resource
	if err := q.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*registry.Entry, 0, len(rows))
	for i := range rows {
		e, err := entryFromResource(&rows[i])
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// GetMany is one query for the whole batch. Fetching N ids one at a time would
// make a "batch read" endpoint a loop of round trips, which is the thing it was
// added to avoid.
func (s *resourceStore) GetMany(ctx context.Context, ids []string) (map[string]*registry.Entry, error) {
	out := make(map[string]*registry.Entry, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.Resource
	if err := s.db.WithContext(ctx).Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		e, err := entryFromResource(&rows[i])
		if err != nil {
			return nil, err
		}
		out[e.ID] = e
	}
	return out, nil
}

func (s *resourceStore) Delete(ctx context.Context, id string) error {
	res := s.db.WithContext(ctx).Where("id = ?", id).Delete(&model.Resource{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return registry.ErrNotFound
	}
	return nil
}

func (s *resourceStore) SetHealth(ctx context.Context, id string, h registry.Health) error {
	res := s.db.WithContext(ctx).Model(&model.Resource{}).
		Where("id = ?", id).
		Updates(map[string]any{"health": string(h), "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return registry.ErrNotFound
	}
	return nil
}

func (s *resourceStore) Counts(ctx context.Context) (map[string]int, map[string]int, error) {
	byKind := map[string]int{}
	for _, k := range registry.Kinds {
		byKind[string(k)] = 0
	}
	byHealth := map[string]int{}
	for _, h := range registry.Healths {
		byHealth[string(h)] = 0
	}

	var kindRows []struct {
		Kind string
		Cnt  int64
	}
	if err := s.db.WithContext(ctx).Model(&model.Resource{}).
		Select("kind, count(*) AS cnt").Group("kind").Scan(&kindRows).Error; err != nil {
		return nil, nil, err
	}
	for _, r := range kindRows {
		if _, known := byKind[r.Kind]; known {
			byKind[r.Kind] = int(r.Cnt)
		}
	}

	var healthRows []struct {
		Health string
		Cnt    int64
	}
	if err := s.db.WithContext(ctx).Model(&model.Resource{}).
		Select("health, count(*) AS cnt").Group("health").Scan(&healthRows).Error; err != nil {
		return nil, nil, err
	}
	for _, r := range healthRows {
		if _, known := byHealth[r.Health]; known {
			byHealth[r.Health] = int(r.Cnt)
		}
	}
	return byKind, byHealth, nil
}

func (s *resourceStore) Size(ctx context.Context) (int, error) {
	var n int64
	if err := s.db.WithContext(ctx).Model(&model.Resource{}).Count(&n).Error; err != nil {
		return 0, err
	}
	return int(n), nil
}

// resourceFromEntry maps a registry entry onto the row it is stored as. Every
// jsonb column here is built from strings, slices of strings or structs of
// those, all of which json always encodes, so the mapping has no failure mode
// and does not return one.
func resourceFromEntry(e *registry.Entry) *model.Resource {
	tags, _ := model.NewJSONField(e.Tags)
	caps, _ := model.NewJSONField(e.Capabilities)
	auth, _ := model.NewJSONField(e.AuthSchemes)
	env, _ := model.NewJSONField(e.Env)
	meta, _ := model.NewJSONField(e.Metadata)
	kindCfg, _ := model.NewJSONField(storedKindConfig(e.KindConfig))
	persona, _ := model.NewJSONField(e.Persona)
	now := time.Now().UTC()
	createdAt := e.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := e.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}
	health := e.Health
	if health == "" {
		health = registry.HealthUnknown
	}
	status := e.Status
	if !status.Valid() {
		// An empty or unknown state is read as approved everywhere in the
		// domain, so the row and the in-memory copy can never disagree.
		status = registry.StatusApproved
	}
	visibility := e.Visibility
	if !visibility.Valid() {
		// Fail closed: an entry without an explicit visibility is private.
		visibility = registry.VisibilityRestricted
	}
	return &model.Resource{
		ID:           e.ID,
		Kind:         string(e.Kind),
		Name:         e.Name,
		Description:  e.Description,
		Endpoint:     e.Endpoint,
		Version:      e.Version,
		Repository:   e.Repository,
		Tags:         tags,
		Capabilities: caps,
		AuthSchemes:  auth,
		Env:          env,
		Metadata:     meta,
		KindConfig:   kindCfg,
		Persona:      persona,
		Transport:    string(e.Transport),
		Health:       string(health),
		Namespace:    e.EffectiveNamespace(),
		Status:       string(status),
		Visibility:   string(visibility),
		DisplayName:  e.DisplayName,
		SourceID:     e.SourceID,
		CreatedAt:    createdAt,
		UpdatedAt:    updatedAt,
	}
}

func entryFromResource(row *model.Resource) (*registry.Entry, error) {
	e := &registry.Entry{
		ID:          row.ID,
		Kind:        registry.Kind(row.Kind),
		Name:        row.Name,
		Description: row.Description,
		Endpoint:    row.Endpoint,
		Version:     row.Version,
		Repository:  row.Repository,
		Transport:   registry.Transport(row.Transport),
		Health:      registry.Health(row.Health),
		Namespace:   row.Namespace,
		Status:      registry.Status(row.Status),
		Visibility:  registry.Visibility(row.Visibility),
		DisplayName: row.DisplayName,
		SourceID:    row.SourceID,
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,
	}
	if err := row.Tags.Decode(&e.Tags); err != nil {
		return nil, err
	}
	if err := row.Capabilities.Decode(&e.Capabilities); err != nil {
		return nil, err
	}
	if err := row.AuthSchemes.Decode(&e.AuthSchemes); err != nil {
		return nil, err
	}
	if err := row.Env.Decode(&e.Env); err != nil {
		return nil, err
	}
	if err := row.Metadata.Decode(&e.Metadata); err != nil {
		return nil, err
	}
	if err := row.KindConfig.Decode(&e.KindConfig); err != nil {
		return nil, err
	}
	if e.KindConfig != nil && e.KindConfig.Model != nil {
		m := e.KindConfig.Model
		// Defensive scrub: persisted kind_config never carries credential
		// material, and the configured flag is derived from the encrypted column
		// only for a real model record. A stray model block on another kind
		// never reports a stored model credential.
		m.APIKey = ""
		m.ClearAPIKey = false
		m.APIKeyConfigured = e.Kind == registry.KindModel && row.ModelAPIKeyCiphertext != ""
	}
	if err := row.Persona.Decode(&e.Persona); err != nil {
		return nil, err
	}
	return e, nil
}

// storedKindConfig removes write-only and derived credential fields before the
// descriptor is encoded into kind_config JSONB.
func storedKindConfig(k *registry.KindConfig) *registry.KindConfig {
	if k == nil || k.Model == nil {
		return k
	}
	cp := *k
	m := *k.Model
	m.APIKey = ""
	m.ClearAPIKey = false
	m.APIKeyConfigured = false
	cp.Model = &m
	return &cp
}
