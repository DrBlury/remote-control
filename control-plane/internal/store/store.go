package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type Store struct {
	db *sql.DB
}

func New(dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(10 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping db: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) Close() error {
	return s.db.Close()
}

// ErrFingerprintMismatch is returned when an agent id is already bound to a
// different client certificate fingerprint.
var ErrFingerprintMismatch = errors.New("agent id is bound to a different certificate fingerprint")

// unboundFingerprintPrefix marks an agent whose certificate binding was reset by
// an administrator; the next successful hello re-binds it (trust on first use).
const unboundFingerprintPrefix = "unbound:"

// UpsertAgent registers or refreshes an agent. An existing agent id is only
// updated when the presented certificate fingerprint matches the bound one (or
// the binding was explicitly reset), preventing one certificate holder from
// taking over another agent's identity.
func (s *Store) UpsertAgent(ctx context.Context, agent AgentRecord) error {
	labels := agent.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	labelsJSON, err := json.Marshal(labels)
	if err != nil {
		return fmt.Errorf("marshal labels: %w", err)
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO agents (id, fingerprint, hostname, os, arch, agent_version, status, labels, last_seen_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, now(), now())
		ON CONFLICT (id) DO UPDATE SET
			fingerprint = EXCLUDED.fingerprint,
			hostname = EXCLUDED.hostname,
			os = EXCLUDED.os,
			arch = EXCLUDED.arch,
			agent_version = EXCLUDED.agent_version,
			status = EXCLUDED.status,
			labels = EXCLUDED.labels,
			last_seen_at = now(),
			updated_at = now()
		WHERE agents.fingerprint = EXCLUDED.fingerprint
		OR agents.fingerprint LIKE ($9::text || '%')
	`, agent.ID, agent.Fingerprint, agent.Hostname, agent.OS, agent.Arch, agent.AgentVersion, AgentStatusOnline, string(labelsJSON), unboundFingerprintPrefix)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "fingerprint") {
			return fmt.Errorf("upsert agent: certificate already bound to another agent id: %w", ErrFingerprintMismatch)
		}
		return fmt.Errorf("upsert agent: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("upsert agent rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFingerprintMismatch
	}
	return nil
}

// ResetAgentIdentity clears an agent's certificate binding so the next
// connection may present a new certificate (for example after rotation).
func (s *Store) ResetAgentIdentity(ctx context.Context, agentID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE agents
		SET fingerprint = $2::text || id, updated_at = now()
		WHERE id = $1
	`, agentID, unboundFingerprintPrefix)
	if err != nil {
		return false, fmt.Errorf("reset agent identity: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("reset agent identity rows affected: %w", err)
	}
	return rows == 1, nil
}

func (s *Store) CreateSession(ctx context.Context, agentID, remoteAddr string) (SessionRecord, error) {
	var sessionID string
	if err := s.db.QueryRowContext(ctx, `
		INSERT INTO agent_sessions (agent_id, remote_addr)
		VALUES ($1, $2)
		RETURNING id
	`, agentID, remoteAddr).Scan(&sessionID); err != nil {
		return SessionRecord{}, fmt.Errorf("create session: %w", err)
	}
	return SessionRecord{ID: sessionID, AgentID: agentID, RemoteAddr: remoteAddr}, nil
}

// Heartbeat refreshes an agent's liveness. It reports whether the agent's
// status changed as a result (for example stale -> online).
func (s *Store) Heartbeat(ctx context.Context, agentID string) (bool, error) {
	var previous string
	err := s.db.QueryRowContext(ctx, `
		UPDATE agents a
		SET status = $2, last_seen_at = now(), updated_at = now()
		FROM (SELECT id, status AS old_status FROM agents WHERE id = $1 FOR UPDATE) prev
		WHERE a.id = prev.id
		RETURNING prev.old_status
	`, agentID, AgentStatusOnline).Scan(&previous)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("heartbeat update: %w", err)
	}
	return previous != AgentStatusOnline, nil
}

func (s *Store) UpdateAgentLiveness(ctx context.Context, staleAfter, offlineAfter time.Duration) (staleCount int64, offlineCount int64, err error) {
	if staleAfter <= 0 {
		return 0, 0, fmt.Errorf("staleAfter must be > 0")
	}
	if offlineAfter <= 0 {
		return 0, 0, fmt.Errorf("offlineAfter must be > 0")
	}
	if offlineAfter <= staleAfter {
		return 0, 0, fmt.Errorf("offlineAfter must be greater than staleAfter")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("begin liveness tx: %w", err)
	}
	defer tx.Rollback()

	offlineCutoff := time.Now().Add(-offlineAfter)
	offlineRes, err := tx.ExecContext(ctx, `
		UPDATE agents
		SET status = $2, updated_at = now()
		WHERE status IN ($3, $4)
		AND (last_seen_at IS NULL OR last_seen_at < $1)
	`, offlineCutoff, AgentStatusOffline, AgentStatusOnline, AgentStatusStale)
	if err != nil {
		return 0, 0, fmt.Errorf("update offline agents: %w", err)
	}
	offlineCount, err = offlineRes.RowsAffected()
	if err != nil {
		return 0, 0, fmt.Errorf("offline rows affected: %w", err)
	}

	staleCutoff := time.Now().Add(-staleAfter)
	staleRes, err := tx.ExecContext(ctx, `
		UPDATE agents
		SET status = $2, updated_at = now()
		WHERE status = $3
		AND last_seen_at IS NOT NULL
		AND last_seen_at < $1
	`, staleCutoff, AgentStatusStale, AgentStatusOnline)
	if err != nil {
		return 0, 0, fmt.Errorf("update stale agents: %w", err)
	}
	staleCount, err = staleRes.RowsAffected()
	if err != nil {
		return 0, 0, fmt.Errorf("stale rows affected: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit liveness tx: %w", err)
	}
	return staleCount, offlineCount, nil
}

func (s *Store) EndSession(ctx context.Context, sessionID, reason string) error {
	_, err := s.db.ExecContext(ctx, `
		WITH ended AS (
			UPDATE agent_sessions
			SET disconnected_at = now(), disconnect_reason = $2
			WHERE id = $1
			RETURNING agent_id
		)
		UPDATE agents a
		SET status = $3, updated_at = now()
		WHERE a.id IN (SELECT agent_id FROM ended)
		AND NOT EXISTS (
			-- Every statement in a WITH sees the same snapshot, so the session
			-- being ended still looks open here: exclude it explicitly.
			SELECT 1
			FROM agent_sessions s
			WHERE s.agent_id = a.id
			AND s.id <> $1
			AND s.disconnected_at IS NULL
		)
	`, sessionID, reason, AgentStatusOffline)
	if err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

func (s *Store) GetAgent(ctx context.Context, agentID string) (AgentRecord, error) {
	var (
		agent      AgentRecord
		labelsJSON []byte
	)
	if err := s.db.QueryRowContext(ctx, `
		SELECT id, fingerprint, hostname, os, arch, agent_version, status, labels, last_seen_at, created_at
		FROM agents
		WHERE id = $1
	`, agentID).Scan(
		&agent.ID,
		&agent.Fingerprint,
		&agent.Hostname,
		&agent.OS,
		&agent.Arch,
		&agent.AgentVersion,
		&agent.Status,
		&labelsJSON,
		&agent.LastSeenAt,
		&agent.CreatedAt,
	); err != nil {
		return AgentRecord{}, fmt.Errorf("get agent: %w", err)
	}
	agent.Labels = map[string]string{}
	_ = json.Unmarshal(labelsJSON, &agent.Labels)
	return agent, nil
}

func (s *Store) ListAgents(ctx context.Context, pageSize, page uint32) ([]AgentRecord, error) {
	if pageSize == 0 {
		pageSize = 50
	}
	offset := int(page) * int(pageSize)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, fingerprint, hostname, os, arch, agent_version, status, labels, last_seen_at, created_at
		FROM agents
		ORDER BY CASE status WHEN 'online' THEN 0 WHEN 'stale' THEN 1 ELSE 2 END, last_seen_at DESC NULLS LAST, id ASC
		LIMIT $1 OFFSET $2
	`, pageSize, offset)
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	defer rows.Close()

	agents := make([]AgentRecord, 0)
	for rows.Next() {
		var (
			agent      AgentRecord
			labelsJSON []byte
		)
		if err := rows.Scan(
			&agent.ID,
			&agent.Fingerprint,
			&agent.Hostname,
			&agent.OS,
			&agent.Arch,
			&agent.AgentVersion,
			&agent.Status,
			&labelsJSON,
			&agent.LastSeenAt,
			&agent.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan agent: %w", err)
		}
		agent.Labels = map[string]string{}
		_ = json.Unmarshal(labelsJSON, &agent.Labels)
		agents = append(agents, agent)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agents: %w", err)
	}
	return agents, nil
}

func (s *Store) CountAgentsByStatus(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT status, COUNT(*)
		FROM agents
		GROUP BY status
	`)
	if err != nil {
		return nil, fmt.Errorf("count agents by status: %w", err)
	}
	defer rows.Close()

	counts := map[string]int64{
		AgentStatusOnline:  0,
		AgentStatusStale:   0,
		AgentStatusOffline: 0,
	}
	for rows.Next() {
		var (
			status string
			count  int64
		)
		if err := rows.Scan(&status, &count); err != nil {
			return nil, fmt.Errorf("scan agent status count: %w", err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent status counts: %w", err)
	}
	return counts, nil
}

func (s *Store) EnsureOperator(ctx context.Context, operatorID, displayName string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO operators (id, display_name)
		VALUES ($1, $2)
		ON CONFLICT (id) DO NOTHING
	`, operatorID, displayName)
	if err != nil {
		return fmt.Errorf("ensure operator: %w", err)
	}
	return nil
}

func (s *Store) EnsureRole(ctx context.Context, role string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO roles (name)
		VALUES ($1)
		ON CONFLICT (name) DO NOTHING
	`, role)
	if err != nil {
		return fmt.Errorf("ensure role: %w", err)
	}
	return nil
}

func (s *Store) EnsureRoleBinding(ctx context.Context, operatorID, role string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO role_bindings (operator_id, role_name)
		VALUES ($1, $2)
		ON CONFLICT (operator_id, role_name) DO NOTHING
	`, operatorID, role)
	if err != nil {
		return fmt.Errorf("ensure role binding: %w", err)
	}
	return nil
}

func (s *Store) ListRolesForOperator(ctx context.Context, operatorID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT role_name
		FROM role_bindings
		WHERE operator_id = $1
	`, operatorID)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	defer rows.Close()

	roles := make([]string, 0)
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, fmt.Errorf("scan role: %w", err)
		}
		roles = append(roles, role)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate roles: %w", err)
	}
	return roles, nil
}

func (s *Store) CreateCommand(ctx context.Context, idempotencyKey, createdBy string, specJSON json.RawMessage) (CommandRecord, bool, error) {
	var cmd CommandRecord
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO commands (idempotency_key, created_by, spec, status)
		VALUES ($1, $2, $3::jsonb, $4)
		ON CONFLICT (created_by, idempotency_key) DO NOTHING
		RETURNING id, idempotency_key, created_by, spec, status, created_at, updated_at
	`, idempotencyKey, createdBy, specJSON, CommandStatusPending).Scan(
		&cmd.ID,
		&cmd.IdempotencyKey,
		&cmd.CreatedBy,
		&cmd.SpecJSON,
		&cmd.Status,
		&cmd.CreatedAt,
		&cmd.UpdatedAt,
	)
	if err == nil {
		return cmd, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return CommandRecord{}, false, fmt.Errorf("insert command: %w", err)
	}

	if err := s.db.QueryRowContext(ctx, `
		SELECT id, idempotency_key, created_by, spec, status, created_at, updated_at
		FROM commands
		WHERE created_by = $1 AND idempotency_key = $2
	`, createdBy, idempotencyKey).Scan(
		&cmd.ID,
		&cmd.IdempotencyKey,
		&cmd.CreatedBy,
		&cmd.SpecJSON,
		&cmd.Status,
		&cmd.CreatedAt,
		&cmd.UpdatedAt,
	); err != nil {
		return CommandRecord{}, false, fmt.Errorf("fetch deduplicated command: %w", err)
	}
	return cmd, true, nil
}

func (s *Store) GetCommand(ctx context.Context, commandID string) (CommandRecord, error) {
	var cmd CommandRecord
	if err := s.db.QueryRowContext(ctx, `
		SELECT id, idempotency_key, created_by, spec, status, created_at, updated_at
		FROM commands
		WHERE id = $1
	`, commandID).Scan(
		&cmd.ID,
		&cmd.IdempotencyKey,
		&cmd.CreatedBy,
		&cmd.SpecJSON,
		&cmd.Status,
		&cmd.CreatedAt,
		&cmd.UpdatedAt,
	); err != nil {
		return CommandRecord{}, fmt.Errorf("get command: %w", err)
	}
	return cmd, nil
}

func (s *Store) ListCommands(ctx context.Context, pageSize, page uint32) ([]CommandRecord, error) {
	if pageSize == 0 {
		pageSize = 50
	}
	offset := int(page) * int(pageSize)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, idempotency_key, created_by, spec, status, created_at, updated_at
		FROM commands
		ORDER BY created_at DESC
		LIMIT $1 OFFSET $2
	`, pageSize, offset)
	if err != nil {
		return nil, fmt.Errorf("list commands: %w", err)
	}
	defer rows.Close()

	commands := make([]CommandRecord, 0)
	for rows.Next() {
		var cmd CommandRecord
		if err := rows.Scan(
			&cmd.ID,
			&cmd.IdempotencyKey,
			&cmd.CreatedBy,
			&cmd.SpecJSON,
			&cmd.Status,
			&cmd.CreatedAt,
			&cmd.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan command: %w", err)
		}
		commands = append(commands, cmd)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate commands: %w", err)
	}
	return commands, nil
}

func (s *Store) GetCommandTargets(ctx context.Context, commandID string) ([]CommandTargetRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, command_id, agent_id, status, exit_code, error_reason, started_at, finished_at
		FROM command_targets
		WHERE command_id = $1
		ORDER BY created_at ASC
	`, commandID)
	if err != nil {
		return nil, fmt.Errorf("query command targets: %w", err)
	}
	defer rows.Close()

	var targets []CommandTargetRecord
	for rows.Next() {
		var target CommandTargetRecord
		if err := rows.Scan(
			&target.ID,
			&target.CommandID,
			&target.AgentID,
			&target.Status,
			&target.ExitCode,
			&target.ErrorReason,
			&target.StartedAt,
			&target.FinishedAt,
		); err != nil {
			return nil, fmt.Errorf("scan command target: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate command targets: %w", err)
	}
	return targets, nil
}

// ListActiveTargetsForCommand returns targets that may currently be executing
// on an agent: assigned (delivered, not yet acknowledged) or running.
func (s *Store) ListActiveTargetsForCommand(ctx context.Context, commandID string) ([]CommandTargetRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, command_id, agent_id, status, exit_code, error_reason, started_at, finished_at
		FROM command_targets
		WHERE command_id = $1 AND status IN ($2, $3)
		ORDER BY created_at ASC
	`, commandID, TargetStatusAssigned, TargetStatusRunning)
	if err != nil {
		return nil, fmt.Errorf("query running command targets: %w", err)
	}
	defer rows.Close()

	targets := make([]CommandTargetRecord, 0)
	for rows.Next() {
		var target CommandTargetRecord
		if err := rows.Scan(
			&target.ID,
			&target.CommandID,
			&target.AgentID,
			&target.Status,
			&target.ExitCode,
			&target.ErrorReason,
			&target.StartedAt,
			&target.FinishedAt,
		); err != nil {
			return nil, fmt.Errorf("scan running command target: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate running command targets: %w", err)
	}
	return targets, nil
}

func (s *Store) CreateCommandTargets(ctx context.Context, commandID string, agentIDs []string) ([]CommandTargetRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	targets := make([]CommandTargetRecord, 0, len(agentIDs))
	for _, agentID := range agentIDs {
		var target CommandTargetRecord
		err := tx.QueryRowContext(ctx, `
			INSERT INTO command_targets (command_id, agent_id, status)
			VALUES ($1, $2, $3)
			ON CONFLICT (command_id, agent_id) DO UPDATE SET updated_at = now()
			RETURNING id, command_id, agent_id, status, exit_code, error_reason, started_at, finished_at
		`, commandID, agentID, TargetStatusPending).Scan(
			&target.ID,
			&target.CommandID,
			&target.AgentID,
			&target.Status,
			&target.ExitCode,
			&target.ErrorReason,
			&target.StartedAt,
			&target.FinishedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("insert command target: %w", err)
		}
		targets = append(targets, target)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit command targets: %w", err)
	}
	return targets, nil
}

func (s *Store) ListDispatchableTargetsForAgent(ctx context.Context, agentID string) ([]DispatchTarget, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ct.id, ct.command_id, ct.agent_id, ct.status, ct.exit_code, ct.error_reason, ct.started_at, ct.finished_at, c.spec
		FROM command_targets ct
		INNER JOIN commands c ON c.id = ct.command_id
		WHERE ct.agent_id = $1 AND ct.status IN ($2, $3)
		ORDER BY ct.created_at ASC
	`, agentID, TargetStatusPending, TargetStatusAssigned)
	if err != nil {
		return nil, fmt.Errorf("list dispatchable targets: %w", err)
	}
	defer rows.Close()

	result := make([]DispatchTarget, 0)
	for rows.Next() {
		var row DispatchTarget
		if err := rows.Scan(
			&row.ID,
			&row.CommandID,
			&row.AgentID,
			&row.Status,
			&row.ExitCode,
			&row.ErrorReason,
			&row.StartedAt,
			&row.FinishedAt,
			&row.SpecJSON,
		); err != nil {
			return nil, fmt.Errorf("scan dispatch row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dispatch rows: %w", err)
	}
	return result, nil
}

func (s *Store) CountDispatchQueueDepth(ctx context.Context) (int64, error) {
	var count int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM command_targets
		WHERE status IN ($1, $2)
	`, TargetStatusPending, TargetStatusAssigned).Scan(&count); err != nil {
		return 0, fmt.Errorf("count dispatch queue depth: %w", err)
	}
	return count, nil
}

func (s *Store) MarkTargetAssigned(ctx context.Context, targetID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE command_targets
		SET status = $2, scheduled_at = now(), updated_at = now()
		WHERE id = $1 AND status = $3
	`, targetID, TargetStatusAssigned, TargetStatusPending)
	if err != nil {
		return false, fmt.Errorf("mark target assigned: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected assigned: %w", err)
	}
	if rows == 1 {
		if _, err := s.updateCommandStatusByTarget(ctx, targetID); err != nil {
			return false, err
		}
	}
	return rows == 1, nil
}

// RevertTargetToPending moves an assigned target back to pending, used when a
// dispatch could not be delivered to the agent.
func (s *Store) RevertTargetToPending(ctx context.Context, targetID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE command_targets
		SET status = $2, scheduled_at = NULL, updated_at = now()
		WHERE id = $1 AND status = $3
	`, targetID, TargetStatusPending, TargetStatusAssigned)
	if err != nil {
		return false, fmt.Errorf("revert target to pending: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected revert: %w", err)
	}
	if rows == 1 {
		if _, err := s.updateCommandStatusByTarget(ctx, targetID); err != nil {
			return false, err
		}
	}
	return rows == 1, nil
}

func (s *Store) MarkTargetRunning(ctx context.Context, targetID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE command_targets
		SET status = $2, started_at = COALESCE(started_at, now()), updated_at = now()
		WHERE id = $1 AND status IN ($3, $4)
	`, targetID, TargetStatusRunning, TargetStatusAssigned, TargetStatusPending)
	if err != nil {
		return false, fmt.Errorf("mark target running: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected running: %w", err)
	}
	if rows == 1 {
		if _, err := s.updateCommandStatusByTarget(ctx, targetID); err != nil {
			return false, err
		}
	}
	return rows == 1, nil
}

// ListActiveTargetIDsForAgent returns target ids the server considers in
// flight on the agent (assigned or running). Used for reconnect
// reconciliation: the agent keeps these and cancels anything else.
func (s *Store) ListActiveTargetIDsForAgent(ctx context.Context, agentID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id
		FROM command_targets
		WHERE agent_id = $1 AND status IN ($2, $3)
		ORDER BY created_at ASC
	`, agentID, TargetStatusAssigned, TargetStatusRunning)
	if err != nil {
		return nil, fmt.Errorf("list running targets for agent: %w", err)
	}
	defer rows.Close()

	result := make([]string, 0)
	for rows.Next() {
		var targetID string
		if err := rows.Scan(&targetID); err != nil {
			return nil, fmt.Errorf("scan running target id: %w", err)
		}
		result = append(result, targetID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate running targets for agent: %w", err)
	}
	return result, nil
}

func (s *Store) CompleteTarget(ctx context.Context, targetID string, status string, exitCode *int32, errorReason string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin complete target tx: %w", err)
	}
	defer tx.Rollback()

	var (
		res sql.Result
	)
	if exitCode != nil {
		res, err = tx.ExecContext(ctx, `
			UPDATE command_targets
			SET status = $2, exit_code = $3, error_reason = NULLIF($4, ''), finished_at = now(), updated_at = now()
			WHERE id = $1 AND status IN ($5, $6, $7)
		`, targetID, status, *exitCode, errorReason, TargetStatusPending, TargetStatusAssigned, TargetStatusRunning)
	} else {
		res, err = tx.ExecContext(ctx, `
			UPDATE command_targets
			SET status = $2, error_reason = NULLIF($3, ''), finished_at = now(), updated_at = now()
			WHERE id = $1 AND status IN ($4, $5, $6)
		`, targetID, status, errorReason, TargetStatusPending, TargetStatusAssigned, TargetStatusRunning)
	}
	if err != nil {
		return false, fmt.Errorf("update target final status: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected complete: %w", err)
	}
	if rows == 0 {
		return false, nil
	}

	if err := refreshCommandStatusByTargetTx(ctx, tx, targetID); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit complete target tx: %w", err)
	}
	return true, nil
}

func (s *Store) CountTerminalCommandTargets(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT status, COUNT(*)
		FROM command_targets
		WHERE status IN ($1, $2, $3, $4)
		GROUP BY status
	`, TargetStatusSucceeded, TargetStatusFailed, TargetStatusTimedOut, TargetStatusCancelled)
	if err != nil {
		return nil, fmt.Errorf("count terminal command targets: %w", err)
	}
	defer rows.Close()

	counts := map[string]int64{
		TargetStatusSucceeded: 0,
		TargetStatusFailed:    0,
		TargetStatusTimedOut:  0,
		TargetStatusCancelled: 0,
	}
	for rows.Next() {
		var (
			status string
			count  int64
		)
		if err := rows.Scan(&status, &count); err != nil {
			return nil, fmt.Errorf("scan terminal target count: %w", err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate terminal target counts: %w", err)
	}
	return counts, nil
}

func (s *Store) updateCommandStatusByTarget(ctx context.Context, targetID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin status tx: %w", err)
	}
	defer tx.Rollback()
	if err := refreshCommandStatusByTargetTx(ctx, tx, targetID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit status tx: %w", err)
	}
	return true, nil
}

func refreshCommandStatusByTargetTx(ctx context.Context, tx *sql.Tx, targetID string) error {
	var commandID string
	if err := tx.QueryRowContext(ctx, `SELECT command_id FROM command_targets WHERE id = $1`, targetID).Scan(&commandID); err != nil {
		return fmt.Errorf("find command by target: %w", err)
	}
	return refreshCommandStatusTx(ctx, tx, commandID)
}

func refreshCommandStatusTx(ctx context.Context, tx *sql.Tx, commandID string) error {
	var (
		total, pending, assigned, running      int
		succeeded, failed, timedOut, cancelled int
	)
	if err := tx.QueryRowContext(ctx, `
		SELECT
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE status = $2) AS pending,
			COUNT(*) FILTER (WHERE status = $3) AS assigned,
			COUNT(*) FILTER (WHERE status = $4) AS running,
			COUNT(*) FILTER (WHERE status = $5) AS succeeded,
			COUNT(*) FILTER (WHERE status = $6) AS failed,
			COUNT(*) FILTER (WHERE status = $7) AS timed_out,
			COUNT(*) FILTER (WHERE status = $8) AS cancelled
		FROM command_targets
		WHERE command_id = $1
	`, commandID,
		TargetStatusPending,
		TargetStatusAssigned,
		TargetStatusRunning,
		TargetStatusSucceeded,
		TargetStatusFailed,
		TargetStatusTimedOut,
		TargetStatusCancelled,
	).Scan(&total, &pending, &assigned, &running, &succeeded, &failed, &timedOut, &cancelled); err != nil {
		return fmt.Errorf("aggregate command targets: %w", err)
	}

	status := CommandStatusPending
	switch {
	case total == 0:
		status = CommandStatusPending
	case running > 0 || assigned > 0:
		status = CommandStatusRunning
	case pending > 0:
		status = CommandStatusPending
	case failed > 0:
		status = CommandStatusFailed
	case timedOut > 0:
		status = CommandStatusTimedOut
	case cancelled == total:
		status = CommandStatusCancelled
	case succeeded == total:
		status = CommandStatusSucceeded
	default:
		status = CommandStatusFailed
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE commands
		SET status = $2, updated_at = now()
		WHERE id = $1
	`, commandID, status); err != nil {
		return fmt.Errorf("update command status: %w", err)
	}
	return nil
}

// AppendOutputChunk persists one output chunk. It reports whether the chunk was
// newly inserted (false for redelivered duplicates).
func (s *Store) AppendOutputChunk(ctx context.Context, targetID string, seq uint64, stream string, payload []byte) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO command_output_chunks (command_target_id, seq, stream, payload)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (command_target_id, seq, stream) DO NOTHING
	`, targetID, seq, stream, payload)
	if err != nil {
		return false, fmt.Errorf("insert output chunk: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected output chunk: %w", err)
	}
	return rows == 1, nil
}

func (s *Store) ListOutputChunks(ctx context.Context, targetID string, fromSeq uint64, limit uint32) ([]OutputChunkRecord, error) {
	if limit == 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT command_target_id, seq, stream, payload, created_at
		FROM command_output_chunks
		WHERE command_target_id = $1 AND seq >= $2
		ORDER BY seq ASC
		LIMIT $3
	`, targetID, fromSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("query output chunks: %w", err)
	}
	defer rows.Close()

	chunks := make([]OutputChunkRecord, 0)
	for rows.Next() {
		var record OutputChunkRecord
		if err := rows.Scan(&record.CommandTargetID, &record.Seq, &record.Stream, &record.Payload, &record.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan output chunk: %w", err)
		}
		chunks = append(chunks, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate output chunks: %w", err)
	}
	return chunks, nil
}

func (s *Store) PruneOutputChunksOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM command_output_chunks
		WHERE created_at < $1
	`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune output chunks: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected prune output: %w", err)
	}
	return rows, nil
}

func (s *Store) GetTarget(ctx context.Context, targetID string) (CommandTargetRecord, error) {
	var target CommandTargetRecord
	if err := s.db.QueryRowContext(ctx, `
		SELECT id, command_id, agent_id, status, exit_code, error_reason, started_at, finished_at
		FROM command_targets
		WHERE id = $1
	`, targetID).Scan(
		&target.ID,
		&target.CommandID,
		&target.AgentID,
		&target.Status,
		&target.ExitCode,
		&target.ErrorReason,
		&target.StartedAt,
		&target.FinishedAt,
	); err != nil {
		return CommandTargetRecord{}, fmt.Errorf("get target: %w", err)
	}
	return target, nil
}

func (s *Store) CancelCommand(ctx context.Context, commandID, reason string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin cancel tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		UPDATE command_targets
		SET status = $2, error_reason = NULLIF($3, ''), finished_at = now(), updated_at = now()
		WHERE command_id = $1 AND status IN ($4, $5, $6)
	`, commandID, TargetStatusCancelled, reason, TargetStatusPending, TargetStatusAssigned, TargetStatusRunning); err != nil {
		return false, fmt.Errorf("cancel targets: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE commands
		SET status = $2, updated_at = now()
		WHERE id = $1 AND status IN ($3, $4, $5)
	`, commandID, CommandStatusCancelled, CommandStatusPending, CommandStatusRunning, CommandStatusFailed)
	if err != nil {
		return false, fmt.Errorf("cancel command: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected cancel command: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit cancel tx: %w", err)
	}
	return rows > 0, nil
}

func (s *Store) InsertAuditEvent(ctx context.Context, event AuditEventRecord) error {
	metadata := event.Metadata
	if len(metadata) == 0 {
		metadata = []byte("{}")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_events (actor_type, actor_id, action, subject_type, subject_id, metadata)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
	`, event.ActorType, event.ActorID, event.Action, event.SubjectType, event.SubjectID, metadata)
	if err != nil {
		return fmt.Errorf("insert audit event: %w", err)
	}
	return nil
}

func (s *Store) ListAuditEvents(ctx context.Context, pageSize, page uint32) ([]AuditEventRecord, error) {
	if pageSize == 0 {
		pageSize = 100
	}
	offset := int(page) * int(pageSize)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, actor_type, actor_id, action, subject_type, subject_id, metadata, created_at
		FROM audit_events
		ORDER BY created_at DESC
		LIMIT $1 OFFSET $2
	`, pageSize, offset)
	if err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}
	defer rows.Close()

	result := make([]AuditEventRecord, 0)
	for rows.Next() {
		var event AuditEventRecord
		if err := rows.Scan(
			&event.ID,
			&event.ActorType,
			&event.ActorID,
			&event.Action,
			&event.SubjectType,
			&event.SubjectID,
			&event.Metadata,
			&event.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan audit event: %w", err)
		}
		result = append(result, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit events: %w", err)
	}
	return result, nil
}

func NewID() string {
	return uuid.NewString()
}
