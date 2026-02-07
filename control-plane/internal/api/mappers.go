package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func AgentFromRecord(record store.AgentRecord) *pb.Agent {
	return &pb.Agent{
		Id:           record.ID,
		Hostname:     record.Hostname,
		Os:           record.OS,
		Arch:         record.Arch,
		AgentVersion: record.AgentVersion,
		Status:       mapAgentStatus(record.Status),
		LastSeenAt:   timestampOrNil(record.LastSeenAt),
	}
}

func CommandFromRecord(record store.CommandRecord, targets []store.CommandTargetRecord) (*pb.Command, error) {
	var spec pb.CommandSpec
	if err := json.Unmarshal(record.SpecJSON, &spec); err != nil {
		return nil, fmt.Errorf("unmarshal command spec: %w", err)
	}

	pbTargets := make([]*pb.CommandTarget, 0, len(targets))
	for _, target := range targets {
		pbTargets = append(pbTargets, CommandTargetFromRecord(target))
	}

	return &pb.Command{
		Id:             record.ID,
		IdempotencyKey: record.IdempotencyKey,
		CreatedBy:      record.CreatedBy,
		Spec:           &spec,
		Status:         mapCommandStatus(record.Status),
		Targets:        pbTargets,
		CreatedAt:      timestamppb.New(record.CreatedAt),
		UpdatedAt:      timestamppb.New(record.UpdatedAt),
	}, nil
}

func CommandTargetFromRecord(record store.CommandTargetRecord) *pb.CommandTarget {
	pbTarget := &pb.CommandTarget{
		Id:        record.ID,
		CommandId: record.CommandID,
		AgentId:   record.AgentID,
		Status:    mapTargetStatus(record.Status),
	}
	if record.ExitCode.Valid {
		pbTarget.ExitCode = record.ExitCode.Int32
	}
	if record.ErrorReason.Valid {
		pbTarget.ErrorReason = record.ErrorReason.String
	}
	if record.StartedAt.Valid {
		pbTarget.StartedAt = timestamppb.New(record.StartedAt.Time)
	}
	if record.FinishedAt.Valid {
		pbTarget.FinishedAt = timestamppb.New(record.FinishedAt.Time)
	}
	return pbTarget
}

func OutputChunkFromRecord(record store.OutputChunkRecord) *pb.CommandOutputChunk {
	return &pb.CommandOutputChunk{
		CommandTargetId: record.CommandTargetID,
		Seq:             record.Seq,
		Stream:          record.Stream,
		Payload:         record.Payload,
		CreatedAt:       timestamppb.New(record.CreatedAt),
	}
}

func AuditEventFromRecord(record store.AuditEventRecord) *pb.AuditEvent {
	return &pb.AuditEvent{
		Id:           record.ID,
		ActorType:    record.ActorType,
		ActorId:      record.ActorID,
		Action:       record.Action,
		SubjectType:  record.SubjectType,
		SubjectId:    record.SubjectID,
		MetadataJson: string(record.Metadata),
		CreatedAt:    timestamppb.New(record.CreatedAt),
	}
}

func mapAgentStatus(status string) pb.AgentStatus {
	switch status {
	case store.AgentStatusOnline:
		return pb.AgentStatus_AGENT_STATUS_ONLINE
	case store.AgentStatusStale:
		return pb.AgentStatus_AGENT_STATUS_STALE
	default:
		return pb.AgentStatus_AGENT_STATUS_OFFLINE
	}
}

func mapCommandStatus(status string) pb.CommandStatus {
	switch status {
	case store.CommandStatusPending:
		return pb.CommandStatus_COMMAND_STATUS_PENDING
	case store.CommandStatusRunning:
		return pb.CommandStatus_COMMAND_STATUS_RUNNING
	case store.CommandStatusSucceeded:
		return pb.CommandStatus_COMMAND_STATUS_SUCCEEDED
	case store.CommandStatusFailed:
		return pb.CommandStatus_COMMAND_STATUS_FAILED
	case store.CommandStatusTimedOut:
		return pb.CommandStatus_COMMAND_STATUS_TIMED_OUT
	case store.CommandStatusCancelled:
		return pb.CommandStatus_COMMAND_STATUS_CANCELLED
	default:
		return pb.CommandStatus_COMMAND_STATUS_UNSPECIFIED
	}
}

func mapTargetStatus(status string) pb.CommandTargetStatus {
	switch status {
	case store.TargetStatusPending:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_PENDING
	case store.TargetStatusAssigned:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_ASSIGNED
	case store.TargetStatusRunning:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_RUNNING
	case store.TargetStatusSucceeded:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED
	case store.TargetStatusFailed:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED
	case store.TargetStatusTimedOut:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_TIMED_OUT
	case store.TargetStatusCancelled:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED
	default:
		return pb.CommandTargetStatus_COMMAND_TARGET_STATUS_UNSPECIFIED
	}
}

func timestampOrNil(value sql.NullTime) *timestamppb.Timestamp {
	if !value.Valid {
		return nil
	}
	return timestamppb.New(value.Time)
}

func now() time.Time {
	return time.Now().UTC()
}
