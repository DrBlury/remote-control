package grpcserver

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestBusyAckForRunningTargetIsIgnored(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:busy-user")
	commandID, targetID := mustCreateRunningTarget(t, srv, ctx, "busy-user", "agent-busy-1")
	if commandID == "" {
		t.Fatal("expected command id")
	}

	if err := srv.dispatcher.HandleJobAck(context.Background(), "agent-busy-1", &pb.JobAck{
		CommandTargetId: targetID,
		Accepted:        false,
		Reason:          "agent busy",
	}); err != nil {
		t.Fatalf("handle busy job ack: %v", err)
	}

	target, err := srv.store.GetTarget(context.Background(), targetID)
	if err != nil {
		t.Fatalf("load target after busy ack: %v", err)
	}
	if target.Status != store.TargetStatusRunning {
		t.Fatalf("expected target to remain running, got %s", target.Status)
	}
}

func TestJobStatusRunningDoesNotFinalizeTarget(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:running-status-user")
	_, targetID := mustCreatePendingTarget(t, srv, ctx, "running-status-user", "agent-running-status-1")

	if err := srv.dispatcher.HandleJobStatus(context.Background(), "agent-running-status-1", &pb.JobStatus{
		CommandTargetId: targetID,
		Status:          pb.CommandTargetStatus_COMMAND_TARGET_STATUS_RUNNING,
	}); err != nil {
		t.Fatalf("handle running job status: %v", err)
	}

	target, err := srv.store.GetTarget(context.Background(), targetID)
	if err != nil {
		t.Fatalf("load target after running status: %v", err)
	}
	if target.Status != store.TargetStatusRunning {
		t.Fatalf("expected target running status, got %s", target.Status)
	}
	if target.FinishedAt.Valid {
		t.Fatalf("expected running status to keep finished_at unset, got %v", target.FinishedAt.Time)
	}
}

func TestJobAckFromDifferentAgentIsIgnored(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:wrong-ack-user")
	_, targetID := mustCreatePendingTarget(t, srv, ctx, "wrong-ack-user", "agent-owner-ack")

	if err := srv.dispatcher.HandleJobAck(context.Background(), "agent-attacker", &pb.JobAck{
		CommandTargetId: targetID,
		Accepted:        true,
	}); err != nil {
		t.Fatalf("handle wrong-agent ack: %v", err)
	}

	target, err := srv.store.GetTarget(context.Background(), targetID)
	if err != nil {
		t.Fatalf("load target after wrong-agent ack: %v", err)
	}
	if target.Status != store.TargetStatusPending {
		t.Fatalf("expected status to remain pending, got %s", target.Status)
	}
}

func TestJobStatusFromDifferentAgentIsIgnored(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:wrong-status-user")
	_, targetID := mustCreateRunningTarget(t, srv, ctx, "wrong-status-user", "agent-owner-status")

	if err := srv.dispatcher.HandleJobStatus(context.Background(), "agent-attacker", &pb.JobStatus{
		CommandTargetId: targetID,
		Status:          pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED,
		ExitCode:        0,
	}); err != nil {
		t.Fatalf("handle wrong-agent status: %v", err)
	}

	target, err := srv.store.GetTarget(context.Background(), targetID)
	if err != nil {
		t.Fatalf("load target after wrong-agent status: %v", err)
	}
	if target.Status != store.TargetStatusRunning {
		t.Fatalf("expected status to remain running, got %s", target.Status)
	}
}

func TestCancelCommandSendsCancelEnvelopeToOnlineRunningAgent(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:cancel-user")
	commandID, targetID := mustCreateRunningTarget(t, srv, ctx, "cancel-user", "agent-cancel-1")

	conn := srv.registry.Register("agent-cancel-1", "session-cancel-test")
	defer srv.registry.Unregister("agent-cancel-1", "session-cancel-test")

	resp, err := srv.CancelCommand(ctx, &pb.CancelCommandRequest{
		CommandId: commandID,
		Reason:    "operator requested cancel",
	})
	if err != nil {
		t.Fatalf("cancel command: %v", err)
	}
	if !resp.Cancelled {
		t.Fatal("expected cancel to be reported as successful")
	}

	select {
	case envelope := <-conn.SendCh:
		cancel := envelope.GetCancelJob()
		if cancel == nil {
			t.Fatalf("expected cancel job envelope, got %T", envelope.Payload)
		}
		if cancel.JobId != targetID {
			t.Fatalf("unexpected cancel target id: %s", cancel.JobId)
		}
		if cancel.Reason != "operator requested cancel" {
			t.Fatalf("unexpected cancel reason: %s", cancel.Reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancel envelope")
	}
}

func TestCreateCommandIdempotencyConflictOnPayloadMismatch(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:idem-user")
	mustEnsureOperatorAndAgent(t, srv, ctx, "idem-user", "agent-idem-conflict")

	first, err := srv.CreateCommand(ctx, &pb.CreateCommandRequest{
		IdempotencyKey: "idem-conflict-key",
		Spec: &pb.CommandSpec{
			Executable: "/bin/echo",
			Args:       []string{"first"},
		},
		AgentIds: []string{"agent-idem-conflict"},
	})
	if err != nil {
		t.Fatalf("create first command: %v", err)
	}
	if first.Command == nil || first.Command.Id == "" {
		t.Fatal("expected first command ID")
	}

	_, err = srv.CreateCommand(ctx, &pb.CreateCommandRequest{
		IdempotencyKey: "idem-conflict-key",
		Spec: &pb.CommandSpec{
			Executable: "/bin/echo",
			Args:       []string{"different"},
		},
		AgentIds: []string{"agent-idem-conflict"},
	})
	if err == nil {
		t.Fatal("expected idempotency conflict")
	}
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("expected AlreadyExists, got %v", status.Code(err))
	}
}

func mustCreateRunningTarget(t *testing.T, srv *Server, ctx context.Context, operatorID, agentID string) (string, string) {
	t.Helper()
	commandID, targetID := mustCreatePendingTarget(t, srv, ctx, operatorID, agentID)
	if _, err := srv.store.MarkTargetRunning(context.Background(), targetID); err != nil {
		t.Fatalf("mark target running: %v", err)
	}
	return commandID, targetID
}

func mustCreatePendingTarget(t *testing.T, srv *Server, ctx context.Context, operatorID, agentID string) (string, string) {
	t.Helper()
	mustEnsureOperatorAndAgent(t, srv, ctx, operatorID, agentID)

	key := fmt.Sprintf("cmd-%s-%d", operatorID, time.Now().UnixNano())
	created, err := srv.CreateCommand(ctx, &pb.CreateCommandRequest{
		IdempotencyKey: key,
		Spec: &pb.CommandSpec{
			Executable: "/bin/sh",
			Args:       []string{"-c", "sleep 2"},
		},
		AgentIds: []string{agentID},
	})
	if err != nil {
		t.Fatalf("create command: %v", err)
	}
	if created.Command == nil || len(created.Command.Targets) != 1 {
		t.Fatalf("expected one target, got %+v", created.Command)
	}

	targetID := created.Command.Targets[0].Id
	return created.Command.Id, targetID
}

func mustEnsureOperatorAndAgent(t *testing.T, srv *Server, ctx context.Context, operatorID, agentID string) {
	t.Helper()
	if err := srv.store.EnsureOperator(ctx, operatorID, operatorID); err != nil {
		t.Fatalf("ensure operator: %v", err)
	}
	if err := srv.store.EnsureRole(ctx, "operator"); err != nil {
		t.Fatalf("ensure role: %v", err)
	}
	if err := srv.store.EnsureRoleBinding(ctx, operatorID, "operator"); err != nil {
		t.Fatalf("ensure role binding: %v", err)
	}
	if err := srv.store.UpsertAgent(ctx, store.AgentRecord{
		ID:           agentID,
		Fingerprint:  agentID + "-fp",
		Hostname:     "host-" + agentID,
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "test",
		Labels:       map[string]string{"env": "test"},
	}); err != nil {
		t.Fatalf("upsert agent: %v", err)
	}
}
