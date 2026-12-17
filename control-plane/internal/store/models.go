package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

const (
	AgentStatusOffline = "offline"
	AgentStatusOnline  = "online"
	AgentStatusStale   = "stale"
)

const (
	CommandStatusPending   = "pending"
	CommandStatusRunning   = "running"
	CommandStatusSucceeded = "succeeded"
	CommandStatusFailed    = "failed"
	CommandStatusTimedOut  = "timed_out"
	CommandStatusCancelled = "cancelled"
)

const (
	TargetStatusPending   = "pending"
	TargetStatusAssigned  = "assigned"
	TargetStatusRunning   = "running"
	TargetStatusSucceeded = "succeeded"
	TargetStatusFailed    = "failed"
	TargetStatusTimedOut  = "timed_out"
	TargetStatusCancelled = "cancelled"
)

type AgentRecord struct {
	ID           string
	Fingerprint  string
	Hostname     string
	OS           string
	Arch         string
	AgentVersion string
	Labels       map[string]string
	Status       string
	LastSeenAt   sql.NullTime
	CreatedAt    time.Time
}

type SessionRecord struct {
	ID               string
	AgentID          string
	RemoteAddr       string
	ConnectedAt      time.Time
	DisconnectedAt   sql.NullTime
	DisconnectReason sql.NullString
}

// AgentTargetRecord is a command target joined with its command, used for an
// agent's execution history.
type AgentTargetRecord struct {
	CommandTargetRecord
	CommandSpecJSON json.RawMessage
	CommandStatus   string
	CreatedBy       string
	CreatedAt       time.Time
}

// CommandFilter narrows command listings.
type CommandFilter struct {
	Status   string
	AgentID  string
	PageSize uint32
	Page     uint32
}

type CommandRecord struct {
	ID             string
	IdempotencyKey string
	CreatedBy      string
	SpecJSON       json.RawMessage
	Status         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type CommandTargetRecord struct {
	ID          string
	CommandID   string
	AgentID     string
	Status      string
	ExitCode    sql.NullInt32
	ErrorReason sql.NullString
	StartedAt   sql.NullTime
	FinishedAt  sql.NullTime
}

type DispatchTarget struct {
	CommandTargetRecord
	SpecJSON json.RawMessage
}

type OutputChunkRecord struct {
	CommandTargetID string
	Seq             uint64
	Stream          string
	Payload         []byte
	CreatedAt       time.Time
}

type AuditEventRecord struct {
	ID          uint64
	ActorType   string
	ActorID     string
	Action      string
	SubjectType string
	SubjectID   string
	Metadata    json.RawMessage
	CreatedAt   time.Time
}
