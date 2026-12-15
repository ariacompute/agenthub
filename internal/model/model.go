// Package model defines the GORM persistence models of agenthub.
//
// The schema itself is owned by the idempotent SQL under migrations/: this
// package only describes the shape GORM reads and writes. Structured payloads
// (A2A parts, artifacts, span timelines, metadata) are stored as jsonb through
// JSONField so the relational schema stays flat instead of growing one child
// table per nested type.
package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// JSONField is a raw JSON document persisted in a jsonb column.
type JSONField []byte

// NewJSONField marshals v. Nil and JSON null both map to a SQL NULL column so
// "absent" round trips as absent instead of as the literal text "null".
func NewJSONField(v any) (JSONField, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("model: encode json field: %w", err)
	}
	if string(raw) == "null" {
		return nil, nil
	}
	return JSONField(raw), nil
}

// Decode unmarshals the document into dst; an empty column is a no-op.
func (j JSONField) Decode(dst any) error {
	if len(j) == 0 || string(j) == "null" {
		return nil
	}
	if err := json.Unmarshal(j, dst); err != nil {
		return fmt.Errorf("model: decode json field: %w", err)
	}
	return nil
}

// Value implements driver.Valuer.
func (j JSONField) Value() (driver.Value, error) {
	if len(j) == 0 {
		return nil, nil
	}
	return string(j), nil
}

// Scan implements sql.Scanner.
func (j *JSONField) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*j = nil
	case []byte:
		cp := make(JSONField, len(v))
		copy(cp, v)
		*j = cp
	case string:
		*j = JSONField(v)
	default:
		return fmt.Errorf("model: unsupported jsonb source %T", src)
	}
	return nil
}

// GormDBDataType pins the column type to jsonb.
func (JSONField) GormDBDataType(*gorm.DB, *schema.Field) string { return "jsonb" }

// Resource is one registered interconnectable asset (model / agent / mcp /
// skill / cli). The entry model follows the MCP Registry convention.
type Resource struct {
	ID           string    `gorm:"primaryKey;size:64"`
	Kind         string    `gorm:"size:32;index;not null"`
	Name         string    `gorm:"size:256;not null"`
	Description  string    `gorm:"type:text"`
	Endpoint     string    `gorm:"size:512"`
	Version      string    `gorm:"size:64"`
	Repository   string    `gorm:"size:512"`
	Tags         JSONField `gorm:"type:jsonb"`
	Capabilities JSONField `gorm:"type:jsonb"`
	AuthSchemes  JSONField `gorm:"type:jsonb"`
	Env          JSONField `gorm:"type:jsonb"`
	Metadata     JSONField `gorm:"type:jsonb"`
	// KindConfig is the resource type specific descriptor: the model router,
	// the Agent Card, the MCP server definition, the skill manual or the CLI
	// command. One jsonb column rather than a column per kind, because the
	// shapes evolve independently and a new kind must not need a migration.
	KindConfig JSONField `gorm:"type:jsonb"`
	// ModelAPIKeyCiphertext holds the encrypted provider credential a model
	// resource saved through the console. It lives outside kind_config so reads
	// and exports never carry secret material, and it is never serialized.
	ModelAPIKeyCiphertext string `gorm:"column:model_api_key_ciphertext;type:text;not null;default:''" json:"-"`
	// Persona is the optional human-facing presentation, stored as jsonb.
	Persona   JSONField `gorm:"type:jsonb"`
	Transport string    `gorm:"size:32"`
	Health    string    `gorm:"size:32;index;not null;default:unknown"`
	// Namespace is the catalogue the record belongs to.
	Namespace string `gorm:"size:64;index;not null;default:default"`
	// Status is the curation state; 'approved' keeps pre-governance rows
	// discoverable.
	Status string `gorm:"size:32;index;not null;default:approved"`
	// Visibility is 'public' or 'restricted'; the migration default is
	// restricted so a new record is private until somebody publishes it.
	Visibility string `gorm:"size:32;index;not null;default:restricted"`
	// DisplayName is the optional human facing label.
	DisplayName string `gorm:"size:256"`
	// SourceID is set when the record arrived from an upstream registry.
	SourceID  string    `gorm:"size:64;index"`
	CreatedAt time.Time `gorm:"index"`
	UpdatedAt time.Time
}

// TableName returns the resources table name.
func (Resource) TableName() string { return "resources" }

// Registry is one namespace of the catalogue. Records belong to exactly one and
// inherit its approval policy.
type Registry struct {
	ID          string `gorm:"primaryKey;size:64"`
	Name        string `gorm:"size:256;not null"`
	Description string `gorm:"type:text"`
	// AutoApprove decides whether a new record is discoverable at once or has
	// to be submitted for review first.
	//
	// The column keeps DEFAULT true for hand written SQL, but the tag must not
	// carry a default: GORM omits a zero value field that has one, so an
	// explicit false would silently be stored as true.
	AutoApprove bool      `gorm:"not null"`
	CreatedAt   time.Time `gorm:"index"`
	UpdatedAt   time.Time
}

// TableName returns the registries table name.
func (Registry) TableName() string { return "registries" }

// RegistrySource is one upstream catalogue agenthub synchronises records from.
type RegistrySource struct {
	ID           string `gorm:"primaryKey;size:64"`
	Namespace    string `gorm:"size:64;index;not null;default:default"`
	Kind         string `gorm:"size:32;index;not null"`
	Name         string `gorm:"size:256;not null"`
	URL          string `gorm:"size:512;not null"`
	AuthScheme   string `gorm:"size:32;not null;default:none"`
	AuthTokenEnv string `gorm:"size:128;not null"`
	// Fixture keeps the source on the offline, deterministic client.
	// Same reason as Registry.AutoApprove: no default in the tag, otherwise an
	// explicit false (fixture off, source disabled) is written as the default.
	Fixture        bool   `gorm:"not null"`
	Enabled        bool   `gorm:"index;not null"`
	Schedule       string `gorm:"size:128;not null"`
	LastSyncAt     *time.Time
	LastSyncStatus string    `gorm:"size:32;not null"`
	LastSyncCount  int       `gorm:"not null"`
	LastSyncError  string    `gorm:"type:text;not null"`
	CreatedAt      time.Time `gorm:"index"`
	UpdatedAt      time.Time
}

// TableName returns the registry_sources table name.
func (RegistrySource) TableName() string { return "registry_sources" }

// Task is the A2A unit of work. Artifacts, spans, the parked question and the
// push configuration live in their own tables keyed by task id.
type Task struct {
	ID         string `gorm:"primaryKey;size:64"`
	Kind       string `gorm:"size:32"`
	ContextID  string `gorm:"size:64;index"`
	SessionID  string `gorm:"size:64"`
	ResourceID string `gorm:"size:64;index"`
	// OwnerID is the user that started the run. It is empty for a task started
	// by an anonymous A2A peer or by the scheduler, which belong to the
	// instance rather than to a person.
	OwnerID         string    `gorm:"size:64;index;not null;default:''"`
	State           string    `gorm:"size:32;index;not null"`
	StatusMessage   JSONField `gorm:"type:jsonb"`
	StatusTimestamp string    `gorm:"size:40"`
	History         JSONField `gorm:"type:jsonb"`
	Metadata        JSONField `gorm:"type:jsonb"`
	CreatedAt       time.Time `gorm:"index"`
	UpdatedAt       time.Time
}

// TableName returns the tasks table name.
func (Task) TableName() string { return "tasks" }

// TaskArtifact is one named output produced while running a task. Insertion
// order is preserved by the autoincrement id.
type TaskArtifact struct {
	ID          uint      `gorm:"primaryKey;autoIncrement"`
	TaskID      string    `gorm:"size:64;index;not null"`
	ArtifactID  string    `gorm:"size:64"`
	Name        string    `gorm:"size:256"`
	Description string    `gorm:"type:text"`
	Parts       JSONField `gorm:"type:jsonb"`
	Idx         int
	Append      *bool
	LastChunk   *bool
	Metadata    JSONField `gorm:"type:jsonb"`
	CreatedAt   time.Time
}

// TableName returns the task_artifacts table name.
func (TaskArtifact) TableName() string { return "task_artifacts" }

// TaskSpan is one step of a run: the console replays these as the timeline.
type TaskSpan struct {
	ID         string `gorm:"primaryKey;size:64"`
	TaskID     string `gorm:"size:64;index;not null"`
	ResourceID string `gorm:"size:64"`
	Kind       string `gorm:"size:64"`
	Label      string `gorm:"size:256"`
	StartAt    string `gorm:"size:40"`
	EndAt      string `gorm:"size:40"`
	DurationMS int64
	Status     string    `gorm:"size:32;index"`
	Code       string    `gorm:"size:128"`
	CreatedAt  time.Time `gorm:"index"`
}

// TableName returns the task_spans table name.
func (TaskSpan) TableName() string { return "task_spans" }

// TaskPending is the question a task parked in input-required is waiting for.
//
// Peer is set when the question did not come from this instance: the run was
// delegated to a remote A2A agent and its task is the one parked. Keeping the
// address with the question is what lets a resume answer that task instead of
// sending the same prompt a second time, which leaves the remote task parked
// forever (and, in a sandboxed runtime, holds its container and pool slot).
type TaskPending struct {
	TaskID    string    `gorm:"primaryKey;size:64"`
	Prompt    string    `gorm:"type:text"`
	AskedAt   string    `gorm:"size:40"`
	Peer      JSONField `gorm:"type:jsonb"`
	UpdatedAt time.Time
}

// TableName returns the task_pending table name.
func (TaskPending) TableName() string { return "task_pending" }

// TaskPush is the push notification callback registered for a task.
type TaskPush struct {
	TaskID    string    `gorm:"primaryKey;size:64"`
	Config    JSONField `gorm:"type:jsonb"`
	UpdatedAt time.Time
}

// TableName returns the task_push table name.
func (TaskPush) TableName() string { return "task_push" }

// PushRecord is one callback captured by the mock notifier: the notification is
// recorded so a restart keeps the full callback history of a task.
type PushRecord struct {
	ID        uint      `gorm:"primaryKey;autoIncrement"`
	TaskID    string    `gorm:"size:64;index;not null"`
	URL       string    `gorm:"type:text;not null"`
	State     string    `gorm:"size:32;index;not null"`
	Config    JSONField `gorm:"type:jsonb"`
	CreatedAt time.Time `gorm:"index"`
}

// TableName returns the push_records table name.
func (PushRecord) TableName() string { return "push_records" }

// Event is one frame broadcast for a task, persisted so a client that
// reconnects with since=<seq> can replay what it missed.
type Event struct {
	Seq       uint64    `gorm:"primaryKey;autoIncrement:false"`
	TaskID    string    `gorm:"primaryKey;size:64"`
	Kind      string    `gorm:"size:32;index"`
	At        string    `gorm:"size:40"`
	Payload   JSONField `gorm:"type:jsonb"`
	CreatedAt time.Time `gorm:"index"`
}

// TableName returns the events table name.
func (Event) TableName() string { return "events" }

// SchemaMigration records which embedded migration files already ran.
type SchemaMigration struct {
	Filename  string    `gorm:"primaryKey;size:255"`
	AppliedAt time.Time `gorm:"not null;default:now()"`
}

// TableName returns the schema_migrations table name.
func (SchemaMigration) TableName() string { return "schema_migrations" }

// Channel is one external messaging surface (Slack / Teams / Telegram / SMS) the
// console binds to a thread. The signing secret never lives in the row: only the
// name of the environment variable that holds it at call time.
type Channel struct {
	ID            string    `gorm:"primaryKey;size:64"`
	Kind          string    `gorm:"size:32;index;not null"`
	Name          string    `gorm:"size:256;not null"`
	Enabled       bool      `gorm:"not null;default:false"`
	Config        JSONField `gorm:"type:jsonb"`
	SigningKeyEnv string    `gorm:"size:128;not null"`
	ThreadID      string    `gorm:"size:64;index;not null;default:''"`
	OwnerID       string    `gorm:"size:64;index;not null;default:''"`
	CreatedAt     time.Time `gorm:"index"`
	UpdatedAt     time.Time
}

// TableName returns the channels table name.
func (Channel) TableName() string { return "channels" }

// ChannelMessage is one inbound (or outbound) message routed through a channel.
// ExternalRef is the platform's idempotency key: a unique constraint dedupes
// redeliveries.
type ChannelMessage struct {
	ID          uint      `gorm:"primaryKey;autoIncrement"`
	ChannelID   string    `gorm:"size:64;index;not null"`
	ExternalRef string    `gorm:"size:256;not null;default:''"`
	ThreadID    string    `gorm:"size:64;index;not null;default:''"`
	TaskID      string    `gorm:"size:64;not null;default:''"`
	Direction   string    `gorm:"size:16;not null"`
	Payload     JSONField `gorm:"type:jsonb"`
	Status      string    `gorm:"size:32;not null;default:received"`
	Error       string    `gorm:"type:text;not null"`
	// OwnerID is the owner of the parent channel, copied at insert time. It is
	// never taken from the request: a receipt belongs to the channel it was
	// routed through, and that is the row the policy in
	// migrations/029_channel_messages_owner.sql compares against.
	OwnerID   string    `gorm:"size:64;index;not null;default:''"`
	CreatedAt time.Time `gorm:"index"`
}

// TableName returns the channel_messages table name.
func (ChannelMessage) TableName() string { return "channel_messages" }
