package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type Sender interface {
	Send(agentID string, envelope *pb.ServerEnvelope) error
}

type Dispatcher struct {
	store  *store.Store
	sender Sender
	logger *slog.Logger
}

func New(st *store.Store, sender Sender, logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &Dispatcher{
		store:  st,
		sender: sender,
		logger: logger,
	}
}

func (d *Dispatcher) DispatchPendingForAgent(ctx context.Context, agentID string) error {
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

		if err := d.sender.Send(agentID, envelope); err != nil {
			d.logger.Warn("dispatch send failed", "agent_id", agentID, "target_id", target.ID, "error", err)
			continue
		}
	}
	return nil
}

func (d *Dispatcher) HandleJobAck(ctx context.Context, ack *pb.JobAck) error {
	if ack == nil {
		return nil
	}
	if ack.Accepted {
		_, err := d.store.MarkTargetRunning(ctx, ack.CommandTargetId)
		if err != nil {
			return fmt.Errorf("mark target running: %w", err)
		}
		return nil
	}

	_, err := d.store.CompleteTarget(ctx, ack.CommandTargetId, store.TargetStatusFailed, nil, ack.Reason)
	if err != nil {
		return fmt.Errorf("mark rejected target failed: %w", err)
	}
	return nil
}

func (d *Dispatcher) HandleJobStatus(ctx context.Context, status *pb.JobStatus) error {
	if status == nil {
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
	}
	return nil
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
