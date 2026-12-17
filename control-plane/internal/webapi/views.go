package webapi

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

// JSON views returned by the web API. Field names are snake_case and statuses
// are the lowercase store values ("online", "running", "succeeded", ...).

type agentView struct {
	ID            string            `json:"id"`
	Hostname      string            `json:"hostname"`
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	Version       string            `json:"version"`
	Status        string            `json:"status"`
	Connected     bool              `json:"connected"`
	Labels        map[string]string `json:"labels"`
	Fingerprint   string            `json:"fingerprint"`
	IdentityBound bool              `json:"identity_bound"`
	Capabilities  []string          `json:"capabilities"`
	LastSeenAt    *time.Time        `json:"last_seen_at"`
	CreatedAt     time.Time         `json:"created_at"`
}

type specView struct {
	Shell          bool              `json:"shell"`
	ShellCommand   string            `json:"shell_command"`
	Executable     string            `json:"executable"`
	Args           []string          `json:"args"`
	TimeoutSeconds uint32            `json:"timeout_seconds"`
	WorkingDir     string            `json:"working_dir"`
	Environment    map[string]string `json:"environment"`
}

type targetView struct {
	ID         string     `json:"id"`
	CommandID  string     `json:"command_id"`
	AgentID    string     `json:"agent_id"`
	Status     string     `json:"status"`
	ExitCode   *int32     `json:"exit_code"`
	Error      string     `json:"error"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

type commandView struct {
	ID             string           `json:"id"`
	IdempotencyKey string           `json:"idempotency_key"`
	CreatedBy      string           `json:"created_by"`
	Status         string           `json:"status"`
	Summary        string           `json:"summary"`
	Spec           specView         `json:"spec"`
	Targets        []targetView     `json:"targets"`
	TargetCounts   map[string]int64 `json:"target_counts"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
}

type agentTargetView struct {
	targetView
	CommandStatus string    `json:"command_status"`
	Summary       string    `json:"summary"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
}

type sessionView struct {
	ID               string     `json:"id"`
	RemoteAddr       string     `json:"remote_addr"`
	ConnectedAt      time.Time  `json:"connected_at"`
	DisconnectedAt   *time.Time `json:"disconnected_at"`
	DisconnectReason string     `json:"disconnect_reason"`
}

type outputChunkView struct {
	Seq       uint64    `json:"seq"`
	Stream    string    `json:"stream"`
	Data      string    `json:"data"`
	CreatedAt time.Time `json:"created_at"`
}

type auditEventView struct {
	ID          uint64          `json:"id"`
	ActorType   string          `json:"actor_type"`
	ActorID     string          `json:"actor_id"`
	Action      string          `json:"action"`
	SubjectType string          `json:"subject_type"`
	SubjectID   string          `json:"subject_id"`
	Metadata    json.RawMessage `json:"metadata"`
	CreatedAt   time.Time       `json:"created_at"`
}

func agentFromRecord(record store.AgentRecord, connected bool, capabilities []string) agentView {
	if capabilities == nil {
		capabilities = []string{}
	}
	labels := record.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	bound := !strings.HasPrefix(record.Fingerprint, "unbound:")
	fingerprint := record.Fingerprint
	if !bound {
		fingerprint = ""
	}
	return agentView{
		ID:            record.ID,
		Hostname:      record.Hostname,
		OS:            record.OS,
		Arch:          record.Arch,
		Version:       record.AgentVersion,
		Status:        record.Status,
		Connected:     connected,
		Labels:        labels,
		Fingerprint:   fingerprint,
		IdentityBound: bound,
		Capabilities:  capabilities,
		LastSeenAt:    nullTime(record.LastSeenAt),
		CreatedAt:     record.CreatedAt,
	}
}

func specFromJSON(raw json.RawMessage) specView {
	var spec pb.CommandSpec
	_ = json.Unmarshal(raw, &spec)
	view := specView{
		Shell:          spec.Shell,
		ShellCommand:   spec.ShellCommand,
		Executable:     spec.Executable,
		Args:           spec.Args,
		TimeoutSeconds: spec.TimeoutSeconds,
		WorkingDir:     spec.WorkingDir,
		Environment:    spec.Environment,
	}
	if view.Args == nil {
		view.Args = []string{}
	}
	if view.Environment == nil {
		view.Environment = map[string]string{}
	}
	return view
}

func summarize(spec specView) string {
	if spec.Shell {
		return spec.ShellCommand
	}
	parts := append([]string{spec.Executable}, spec.Args...)
	for i, part := range parts {
		if part == "" || strings.ContainsAny(part, " \t\"'") {
			parts[i] = `"` + strings.ReplaceAll(part, `"`, `\"`) + `"`
		}
	}
	return strings.Join(parts, " ")
}

func targetFromRecord(record store.CommandTargetRecord) targetView {
	view := targetView{
		ID:         record.ID,
		CommandID:  record.CommandID,
		AgentID:    record.AgentID,
		Status:     record.Status,
		StartedAt:  nullTime(record.StartedAt),
		FinishedAt: nullTime(record.FinishedAt),
	}
	if record.ExitCode.Valid {
		code := record.ExitCode.Int32
		view.ExitCode = &code
	}
	if record.ErrorReason.Valid {
		view.Error = record.ErrorReason.String
	}
	return view
}

func commandFromRecord(record store.CommandRecord, targets []store.CommandTargetRecord) commandView {
	spec := specFromJSON(record.SpecJSON)
	view := commandView{
		ID:             record.ID,
		IdempotencyKey: record.IdempotencyKey,
		CreatedBy:      record.CreatedBy,
		Status:         record.Status,
		Summary:        summarize(spec),
		Spec:           spec,
		Targets:        make([]targetView, 0, len(targets)),
		TargetCounts:   map[string]int64{},
		CreatedAt:      record.CreatedAt,
		UpdatedAt:      record.UpdatedAt,
	}
	for _, target := range targets {
		view.Targets = append(view.Targets, targetFromRecord(target))
		view.TargetCounts[target.Status]++
	}
	return view
}

func sessionFromRecord(record store.SessionRecord) sessionView {
	view := sessionView{
		ID:             record.ID,
		RemoteAddr:     record.RemoteAddr,
		ConnectedAt:    record.ConnectedAt,
		DisconnectedAt: nullTime(record.DisconnectedAt),
	}
	if record.DisconnectReason.Valid {
		view.DisconnectReason = record.DisconnectReason.String
	}
	return view
}

func chunkFromRecord(record store.OutputChunkRecord) outputChunkView {
	return outputChunkView{
		Seq:       record.Seq,
		Stream:    record.Stream,
		Data:      string(record.Payload),
		CreatedAt: record.CreatedAt,
	}
}

func auditFromRecord(record store.AuditEventRecord) auditEventView {
	metadata := record.Metadata
	if len(metadata) == 0 || !json.Valid(metadata) {
		metadata = json.RawMessage("{}")
	}
	return auditEventView{
		ID:          record.ID,
		ActorType:   record.ActorType,
		ActorID:     record.ActorID,
		Action:      record.Action,
		SubjectType: record.SubjectType,
		SubjectID:   record.SubjectID,
		Metadata:    metadata,
		CreatedAt:   record.CreatedAt,
	}
}

func nullTime(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time
	return &t
}
