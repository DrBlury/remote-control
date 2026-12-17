package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/events"
	"github.com/drblury/remote-controller/control-plane/internal/presence"
	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type Sender interface {
	Send(agentID string, envelope *pb.ServerEnvelope) error
	IsOnline(agentID string) bool
}

type Dispatcher struct {
	store     *store.Store
	sender    Sender
	publisher events.Publisher
	logger    *slog.Logger
}

func New(st *store.Store, sender Sender, logger *slog.Logger) *Dispatcher {
	return NewWithPublisher(st, sender, nil, logger)
}

// NewWithPublisher creates a dispatcher that also publishes target/command
// state changes to the given publisher (may be nil).
func NewWithPublisher(st *store.Store, sender Sender, publisher events.Publisher, logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &Dispatcher{
		store:     st,
		sender:    sender,
		publisher: publisher,
		logger:    logger,
	}
}

// DispatchPendingForAgent delivers queued targets to a connected agent. Targets
// for offline agents stay pending so the command does not appear to be running.
func (d *Dispatcher) DispatchPendingForAgent(ctx context.Context, agentID string) error {
	if !d.sender.IsOnline(agentID) {
		return nil
	}
	targets, err := d.store.ListDispatchableTargetsForAgent(ctx, agentID)
	if err != nil {
		return fmt.Errorf("list dispatchable targets: %w", err)
	}

	for _, target := range targets {
		assigned, err := d.store.MarkTargetAssigned(ctx, target.ID)
		if err != nil {
			return fmt.Errorf("mark assigned: %w", err)
		}
		if !assigned && target.Status != store.TargetStatusAssigned {
			continue
		}
		if assigned {
			d.publishTarget(target.CommandID, target.ID, agentID, store.TargetStatusAssigned)
		}

		var spec pb.CommandSpec
		if err := json.Unmarshal(target.SpecJSON, &spec); err != nil {
			return fmt.Errorf("unmarshal command spec: %w", err)
		}

		envelope := &pb.ServerEnvelope{
			Payload: &pb.ServerEnvelope_RunJob{
				RunJob: &pb.RunJob{
					JobId:           target.ID,
					CommandTargetId: target.ID,
					Spec:            &spec,
					IssuedAt:        timestamppb.Now(),
				},
			},
		}

		if err := d.sendWithRetry(ctx, agentID, envelope); err != nil {
			d.logger.Warn("dispatch send failed", "agent_id", agentID, "target_id", target.ID, "command_id", target.CommandID, "error", err)
			// Not delivered: return to the queue so the command is not shown as
			// running and the target is redispatched on the next connect.
			if reverted, revertErr := d.store.RevertTargetToPending(ctx, target.ID); revertErr != nil {
				d.logger.Warn("revert undelivered target failed", "target_id", target.ID, "error", revertErr)
			} else if reverted {
				d.publishTarget(target.CommandID, target.ID, agentID, store.TargetStatusPending)
			}
			continue
		}
	}
	return nil
}

func (d *Dispatcher) HandleJobAck(ctx context.Context, agentID string, ack *pb.JobAck) error {
	if ack == nil {
		return nil
	}

	target, owned, err := d.loadOwnedTarget(ctx, agentID, ack.CommandTargetId)
	if err != nil {
		return err
	}
	if !owned {
		return nil
	}

	if ack.Accepted {
		changed, err := d.store.MarkTargetRunning(ctx, ack.CommandTargetId)
		if err != nil {
			return fmt.Errorf("mark target running: %w", err)
		}
		if changed {
			d.publishTarget(target.CommandID, target.ID, agentID, store.TargetStatusRunning)
			return nil
		}
		if target.Status == store.TargetStatusCancelled {
			// The command was cancelled after the job was delivered but before
			// the agent acknowledged it: stop the job on the agent.
			if err := d.sender.Send(agentID, &pb.ServerEnvelope{
				Payload: &pb.ServerEnvelope_CancelJob{CancelJob: &pb.CancelJob{
					JobId:  ack.CommandTargetId,
					Reason: "command cancelled before start",
				}},
			}); err != nil {
				d.logger.Warn("failed to cancel job acknowledged after cancellation", "agent_id", agentID, "target_id", ack.CommandTargetId, "error", err)
			}
		}
		return nil
	}

	if isBusyAck(ack.Reason) {
		// Busy rejections are transient; keep dispatchable targets in queue and
		// ignore stale duplicates for already-running targets.
		if target.Status == store.TargetStatusRunning || target.Status == store.TargetStatusAssigned || target.Status == store.TargetStatusPending {
			d.logger.Info("ignoring busy reject", "target_id", ack.CommandTargetId, "status", target.Status, "reason", ack.Reason)
			return nil
		}
	}

	changed, err := d.store.CompleteTarget(ctx, ack.CommandTargetId, store.TargetStatusFailed, nil, ack.Reason)
	if err != nil {
		return fmt.Errorf("mark rejected target failed: %w", err)
	}
	if changed {
		d.publishTarget(target.CommandID, target.ID, agentID, store.TargetStatusFailed)
	}
	return nil
}

func (d *Dispatcher) HandleJobStatus(ctx context.Context, agentID string, status *pb.JobStatus) error {
	if status == nil {
		return nil
	}

	target, owned, err := d.loadOwnedTarget(ctx, agentID, status.CommandTargetId)
	if err != nil {
		return err
	}
	if !owned {
		return nil
	}

	if !isTerminalStatus(status.Status) {
		switch status.Status {
		case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_RUNNING:
			changed, err := d.store.MarkTargetRunning(ctx, status.CommandTargetId)
			if err != nil {
				return fmt.Errorf("mark target running from status: %w", err)
			}
			if changed {
				d.publishTarget(target.CommandID, target.ID, agentID, store.TargetStatusRunning)
			}
		case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_ASSIGNED:
			changed, err := d.store.MarkTargetAssigned(ctx, status.CommandTargetId)
			if err != nil {
				return fmt.Errorf("mark target assigned from status: %w", err)
			}
			if changed {
				d.publishTarget(target.CommandID, target.ID, agentID, store.TargetStatusAssigned)
			}
		default:
			d.logger.Info("ignoring non-terminal job status", "target_id", status.CommandTargetId, "status", status.Status.String())
		}
		return nil
	}

	storeStatus := mapTargetStatus(status.Status)
	var exitCode *int32
	if status.Status == pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED ||
		status.Status == pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED ||
		status.Status == pb.CommandTargetStatus_COMMAND_TARGET_STATUS_TIMED_OUT {
		exitCode = &status.ExitCode
	}

	changed, err := d.store.CompleteTarget(ctx, status.CommandTargetId, storeStatus, exitCode, status.ErrorReason)
	if err != nil {
		return fmt.Errorf("complete target: %w", err)
	}
	if !changed {
		d.logger.Info("ignoring duplicate terminal status", "target_id", status.CommandTargetId)
	} else {
		d.publishTarget(target.CommandID, target.ID, agentID, storeStatus)
	}

	if target.AgentID != "" {
		if err := d.DispatchPendingForAgent(ctx, target.AgentID); err != nil {
			d.logger.Warn("dispatch after terminal status failed", "agent_id", target.AgentID, "target_id", status.CommandTargetId, "error", err)
		}
	}
	return nil
}

func (d *Dispatcher) loadOwnedTarget(ctx context.Context, agentID, targetID string) (store.CommandTargetRecord, bool, error) {
	if strings.TrimSpace(targetID) == "" {
		d.logger.Warn("ignoring target update with empty target id", "agent_id", agentID)
		return store.CommandTargetRecord{}, false, nil
	}

	target, err := d.store.GetTarget(ctx, targetID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			d.logger.Warn("ignoring update for unknown target", "agent_id", agentID, "target_id", targetID)
			return store.CommandTargetRecord{}, false, nil
		}
		return store.CommandTargetRecord{}, false, fmt.Errorf("get target: %w", err)
	}
	if target.AgentID != agentID {
		d.logger.Warn("ignoring target update from different agent", "agent_id", agentID, "target_id", targetID, "target_agent_id", target.AgentID)
		return store.CommandTargetRecord{}, false, nil
	}
	return target, true, nil
}

func (d *Dispatcher) sendWithRetry(ctx context.Context, agentID string, envelope *pb.ServerEnvelope) error {
	backoffs := []time.Duration{0, 75 * time.Millisecond, 250 * time.Millisecond}
	var lastErr error

	for attempt, delay := range backoffs {
		if attempt > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}

		if err := d.sender.Send(agentID, envelope); err != nil {
			lastErr = err
			if isTransientSendError(err) {
				continue
			}
			return err
		}
		return nil
	}
	return lastErr
}

func (d *Dispatcher) publishTarget(commandID, targetID, agentID, status string) {
	if d.publisher == nil {
		return
	}
	d.publisher.Publish(events.Event{
		Type:      events.TypeCommand,
		CommandID: commandID,
		TargetID:  targetID,
		AgentID:   agentID,
		Status:    status,
	})
}

func isBusyAck(reason string) bool {
	value := strings.ToLower(strings.TrimSpace(reason))
	return strings.Contains(value, "busy")
}

func isTransientSendError(err error) bool {
	return errors.Is(err, presence.ErrAgentOffline) || errors.Is(err, presence.ErrSendQueueFull)
}

func isTerminalStatus(status pb.CommandTargetStatus) bool {
	switch status {
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED,
		pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED,
		pb.CommandTargetStatus_COMMAND_TARGET_STATUS_TIMED_OUT,
		pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED:
		return true
	default:
		return false
	}
}

func mapTargetStatus(status pb.CommandTargetStatus) string {
	switch status {
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED:
		return store.TargetStatusSucceeded
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED:
		return store.TargetStatusFailed
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_TIMED_OUT:
		return store.TargetStatusTimedOut
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED:
		return store.TargetStatusCancelled
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_RUNNING:
		return store.TargetStatusRunning
	case pb.CommandTargetStatus_COMMAND_TARGET_STATUS_ASSIGNED:
		return store.TargetStatusAssigned
	default:
		return store.TargetStatusFailed
	}
}
