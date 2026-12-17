package store

import (
	"context"
	"fmt"
	"strings"
)

// CountCommandsByStatus returns the number of commands per aggregate status.
func (s *Store) CountCommandsByStatus(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT status, COUNT(*)
		FROM commands
		GROUP BY status
	`)
	if err != nil {
		return nil, fmt.Errorf("count commands by status: %w", err)
	}
	defer rows.Close()

	counts := map[string]int64{
		CommandStatusPending:   0,
		CommandStatusRunning:   0,
		CommandStatusSucceeded: 0,
		CommandStatusFailed:    0,
		CommandStatusTimedOut:  0,
		CommandStatusCancelled: 0,
	}
	for rows.Next() {
		var (
			status string
			count  int64
		)
		if err := rows.Scan(&status, &count); err != nil {
			return nil, fmt.Errorf("scan command status count: %w", err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate command status counts: %w", err)
	}
	return counts, nil
}

// ExistingAgentIDs returns the subset of ids that are registered agents.
func (s *Store) ExistingAgentIDs(ctx context.Context, agentIDs []string) (map[string]bool, error) {
	result := make(map[string]bool, len(agentIDs))
	if len(agentIDs) == 0 {
		return result, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id
		FROM agents
		WHERE id = ANY($1)
	`, agentIDs)
	if err != nil {
		return nil, fmt.Errorf("query existing agents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan existing agent: %w", err)
		}
		result[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate existing agents: %w", err)
	}
	return result, nil
}

// ListSessionsForAgent returns the most recent connection sessions of an agent.
func (s *Store) ListSessionsForAgent(ctx context.Context, agentID string, limit int) ([]SessionRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, agent_id, remote_addr, connected_at, disconnected_at, disconnect_reason
		FROM agent_sessions
		WHERE agent_id = $1
		ORDER BY connected_at DESC
		LIMIT $2
	`, agentID, limit)
	if err != nil {
		return nil, fmt.Errorf("list agent sessions: %w", err)
	}
	defer rows.Close()

	sessions := make([]SessionRecord, 0)
	for rows.Next() {
		var session SessionRecord
		if err := rows.Scan(
			&session.ID,
			&session.AgentID,
			&session.RemoteAddr,
			&session.ConnectedAt,
			&session.DisconnectedAt,
			&session.DisconnectReason,
		); err != nil {
			return nil, fmt.Errorf("scan agent session: %w", err)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent sessions: %w", err)
	}
	return sessions, nil
}

// ListTargetsForAgent returns the most recent command targets executed (or
// queued) on an agent, joined with their command.
func (s *Store) ListTargetsForAgent(ctx context.Context, agentID string, limit int) ([]AgentTargetRecord, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT ct.id, ct.command_id, ct.agent_id, ct.status, ct.exit_code, ct.error_reason, ct.started_at, ct.finished_at,
			c.spec, c.status, c.created_by, ct.created_at
		FROM command_targets ct
		INNER JOIN commands c ON c.id = ct.command_id
		WHERE ct.agent_id = $1
		ORDER BY ct.created_at DESC
		LIMIT $2
	`, agentID, limit)
	if err != nil {
		return nil, fmt.Errorf("list targets for agent: %w", err)
	}
	defer rows.Close()

	result := make([]AgentTargetRecord, 0)
	for rows.Next() {
		var record AgentTargetRecord
		if err := rows.Scan(
			&record.ID,
			&record.CommandID,
			&record.AgentID,
			&record.Status,
			&record.ExitCode,
			&record.ErrorReason,
			&record.StartedAt,
			&record.FinishedAt,
			&record.CommandSpecJSON,
			&record.CommandStatus,
			&record.CreatedBy,
			&record.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan agent target: %w", err)
		}
		result = append(result, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent targets: %w", err)
	}
	return result, nil
}

// ListCommandsFiltered lists commands newest first, optionally filtered by
// aggregate status and/or target agent. It also returns the total number of
// matching commands for pagination.
func (s *Store) ListCommandsFiltered(ctx context.Context, filter CommandFilter) ([]CommandRecord, int64, error) {
	pageSize := filter.PageSize
	if pageSize == 0 {
		pageSize = 50
	}
	if pageSize > 500 {
		pageSize = 500
	}
	offset := int64(filter.Page) * int64(pageSize)

	conditions := make([]string, 0, 2)
	args := make([]any, 0, 4)
	if status := strings.TrimSpace(filter.Status); status != "" {
		args = append(args, status)
		conditions = append(conditions, fmt.Sprintf("c.status = $%d", len(args)))
	}
	if agentID := strings.TrimSpace(filter.AgentID); agentID != "" {
		args = append(args, agentID)
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM command_targets ct WHERE ct.command_id = c.id AND ct.agent_id = $%d)", len(args)))
	}
	where := ""
	if len(conditions) > 0 {
		where = "WHERE " + strings.Join(conditions, " AND ")
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM commands c "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count commands: %w", err)
	}

	args = append(args, pageSize, offset)
	query := fmt.Sprintf(`
		SELECT c.id, c.idempotency_key, c.created_by, c.spec, c.status, c.created_at, c.updated_at
		FROM commands c
		%s
		ORDER BY c.created_at DESC
		LIMIT $%d OFFSET $%d
	`, where, len(args)-1, len(args))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list commands: %w", err)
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
			return nil, 0, fmt.Errorf("scan command: %w", err)
		}
		commands = append(commands, cmd)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate commands: %w", err)
	}
	return commands, total, nil
}

// CountAuditEvents returns the total number of audit events.
func (s *Store) CountAuditEvents(ctx context.Context) (int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&total); err != nil {
		return 0, fmt.Errorf("count audit events: %w", err)
	}
	return total, nil
}
