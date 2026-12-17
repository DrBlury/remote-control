package grpcserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/api"
	"github.com/drblury/remote-controller/control-plane/internal/audit"
	"github.com/drblury/remote-controller/control-plane/internal/auth"
	"github.com/drblury/remote-controller/control-plane/internal/dispatch"
	"github.com/drblury/remote-controller/control-plane/internal/events"
	"github.com/drblury/remote-controller/control-plane/internal/presence"
	"github.com/drblury/remote-controller/control-plane/internal/rbac"
	"github.com/drblury/remote-controller/control-plane/internal/sessions"
	"github.com/drblury/remote-controller/control-plane/internal/store"
	"github.com/drblury/remote-controller/control-plane/internal/telemetry"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type Server struct {
	pb.UnimplementedAgentChannelServer
	pb.UnimplementedControlAPIServer

	store         *store.Store
	registry      *presence.Registry
	dispatcher    *dispatch.Dispatcher
	authenticator *auth.Authenticator
	auditor       *audit.Recorder
	events        *events.Broker
	sessions      *sessions.Broker
	logger        *slog.Logger
}

func New(st *store.Store, devToken string, logger *slog.Logger) *Server {
	return NewWithAuthenticator(st, auth.New(devToken, st), logger)
}

func NewWithAuthenticator(st *store.Store, authenticator *auth.Authenticator, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if authenticator == nil {
		authenticator = auth.New("", st)
	}
	registry := presence.NewRegistry()
	broker := events.NewBroker()
	return &Server{
		store:         st,
		registry:      registry,
		dispatcher:    dispatch.NewWithPublisher(st, registry, broker, logger),
		authenticator: authenticator,
		auditor:       audit.NewRecorder(st),
		events:        broker,
		sessions:      sessions.NewBroker(registry, sessions.Options{}),
		logger:        logger,
	}
}

// Sessions returns the broker for interactive sessions and file requests.
func (s *Server) Sessions() *sessions.Broker {
	return s.sessions
}

// SessionStream carries one interactive session opened by the agent after an
// OpenSession instruction. Only the agent the session was opened on, as
// identified by its bound client certificate, may attach to it.
func (s *Server) SessionStream(stream pb.AgentChannel_SessionStreamServer) error {
	fingerprint, _, err := peerFingerprintAndAddress(stream.Context())
	if err != nil {
		return err
	}
	return s.sessions.Attach(stream, func(agentID string) error {
		record, err := s.store.GetAgent(stream.Context(), agentID)
		if err != nil {
			return status.Error(codes.PermissionDenied, "unknown agent")
		}
		if !strings.EqualFold(record.Fingerprint, fingerprint) {
			s.logger.Warn("rejected session attach from another certificate", "agent_id", agentID)
			return status.Error(codes.PermissionDenied, "session belongs to another agent")
		}
		return nil
	})
}

func (s *Server) Registry() *presence.Registry {
	return s.registry
}

// Events returns the broker carrying live state changes for web clients.
func (s *Server) Events() *events.Broker {
	return s.events
}

// Authenticator returns the operator authenticator shared with the HTTP API.
func (s *Server) Authenticator() *auth.Authenticator {
	return s.authenticator
}

func (s *Server) ControlStream(stream pb.AgentChannel_ControlStreamServer) error {
	ctx := stream.Context()

	fingerprint, remoteAddr, err := peerFingerprintAndAddress(ctx)
	if err != nil {
		return err
	}

	firstEnvelope, err := stream.Recv()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return status.Errorf(codes.InvalidArgument, "expected hello message: %v", err)
	}

	hello := firstEnvelope.GetHello()
	if hello == nil || hello.Identity == nil {
		return status.Error(codes.InvalidArgument, "expected hello as first envelope")
	}

	agentID := hello.Identity.AgentId
	if agentID == "" {
		return status.Error(codes.InvalidArgument, "agent_id is required")
	}

	if hello.Identity.Fingerprint != "" && !strings.EqualFold(hello.Identity.Fingerprint, fingerprint) {
		return status.Error(codes.PermissionDenied, "certificate fingerprint mismatch")
	}

	if err := s.store.UpsertAgent(ctx, store.AgentRecord{
		ID:           agentID,
		Fingerprint:  fingerprint,
		Hostname:     hello.Identity.Hostname,
		OS:           hello.Identity.Os,
		Arch:         hello.Identity.Arch,
		AgentVersion: hello.Identity.AgentVersion,
		Labels:       hello.Identity.Labels,
	}); err != nil {
		if errors.Is(err, store.ErrFingerprintMismatch) {
			s.logger.Warn("rejected agent with mismatched certificate binding", "agent_id", agentID, "fingerprint", fingerprint, "remote_addr", remoteAddr)
			return status.Error(codes.PermissionDenied, "agent id is bound to a different client certificate; an administrator must reset the binding")
		}
		return status.Errorf(codes.Internal, "persist agent hello: %v", err)
	}

	session, err := s.store.CreateSession(ctx, agentID, remoteAddr)
	if err != nil {
		return status.Errorf(codes.Internal, "create agent session: %v", err)
	}

	conn := s.registry.Register(agentID, session.ID)
	s.registry.SetCapabilities(agentID, session.ID, hello.Identity.Capabilities)
	disconnectReason := "stream closed"
	defer func() {
		s.registry.Unregister(agentID, session.ID)
		endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.store.EndSession(endCtx, session.ID, disconnectReason); err != nil {
			s.logger.Error("end session failed", "session_id", session.ID, "error", err)
		}
		s.events.Publish(events.Event{Type: events.TypeAgent, AgentID: agentID, Status: "disconnected"})
		s.logger.Info("agent disconnected", "agent_id", agentID, "session_id", session.ID, "reason", disconnectReason)
	}()
	s.events.Publish(events.Event{Type: events.TypeAgent, AgentID: agentID, Status: store.AgentStatusOnline})

	helloAck := &pb.ServerEnvelope{
		Payload: &pb.ServerEnvelope_HelloAck{
			HelloAck: &pb.ServerHelloAck{
				SessionId:  session.ID,
				ServerTime: timestamppb.Now(),
			},
		},
	}
	if err := stream.Send(helloAck); err != nil {
		return status.Errorf(codes.Unavailable, "send hello ack: %v", err)
	}

	sendErr := make(chan error, 1)
	go func() {
		for envelope := range conn.SendCh {
			if err := stream.Send(envelope); err != nil {
				sendErr <- err
				return
			}
		}
	}()

	if err := s.dispatcher.DispatchPendingForAgent(ctx, agentID); err != nil {
		s.logger.Warn("dispatch on connect failed", "agent_id", agentID, "error", err)
	}

	s.logger.Info("agent connected", "agent_id", agentID, "session_id", session.ID)

	for {
		select {
		case err := <-sendErr:
			disconnectReason = "send failed"
			return status.Errorf(codes.Unavailable, "send loop failed: %v", err)
		default:
		}

		in, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				disconnectReason = "agent closed stream"
				return nil
			}
			if ctx.Err() != nil {
				disconnectReason = "connection lost"
			} else {
				disconnectReason = "receive failed"
			}
			return err
		}

		switch payload := in.Payload.(type) {
		case *pb.AgentEnvelope_Heartbeat:
			changed, err := s.store.Heartbeat(ctx, agentID)
			if err != nil {
				s.logger.Error("heartbeat persist failed", "agent_id", agentID, "error", err)
			} else if changed {
				s.events.Publish(events.Event{Type: events.TypeAgent, AgentID: agentID, Status: store.AgentStatusOnline})
			}
			if err := s.dispatcher.DispatchPendingForAgent(ctx, agentID); err != nil {
				s.logger.Warn("dispatch on heartbeat failed", "agent_id", agentID, "error", err)
			}
		case *pb.AgentEnvelope_JobAck:
			if err := s.dispatcher.HandleJobAck(ctx, agentID, payload.JobAck); err != nil {
				s.logger.Error("job ack handling failed", "error", err)
			}
		case *pb.AgentEnvelope_JobOutput:
			if payload.JobOutput == nil {
				continue
			}
			owned, err := s.targetOwnedByAgent(ctx, payload.JobOutput.CommandTargetId, agentID)
			if err != nil {
				s.logger.Error("job output ownership check failed", "agent_id", agentID, "target_id", payload.JobOutput.CommandTargetId, "error", err)
				continue
			}
			if !owned {
				s.logger.Warn("ignoring job output for target owned by another agent", "agent_id", agentID, "target_id", payload.JobOutput.CommandTargetId)
				continue
			}
			inserted, err := s.store.AppendOutputChunk(ctx, payload.JobOutput.CommandTargetId, payload.JobOutput.Seq, payload.JobOutput.Stream, payload.JobOutput.Payload)
			if err != nil {
				s.logger.Error("persist output chunk failed", "target_id", payload.JobOutput.CommandTargetId, "error", err)
				continue
			}
			if inserted {
				s.events.Publish(events.Event{
					Type:     events.TypeOutput,
					AgentID:  agentID,
					TargetID: payload.JobOutput.CommandTargetId,
					Chunk: &events.OutputChunk{
						Seq:       payload.JobOutput.Seq,
						Stream:    payload.JobOutput.Stream,
						Data:      payload.JobOutput.Payload,
						CreatedAt: time.Now().UTC(),
					},
				})
			}
		case *pb.AgentEnvelope_FileResponse:
			s.sessions.DeliverFileResponse(agentID, payload.FileResponse)
		case *pb.AgentEnvelope_JobStatus:
			if err := s.dispatcher.HandleJobStatus(ctx, agentID, payload.JobStatus); err != nil {
				s.logger.Error("job status handling failed", "error", err)
			}
		case *pb.AgentEnvelope_ReconcileState:
			for _, completed := range payload.ReconcileState.CompletedJobs {
				if completed == nil || completed.JobId == "" {
					continue
				}
				statusEnvelope := &pb.JobStatus{
					JobId:           completed.JobId,
					CommandTargetId: completed.JobId,
					Status:          completed.Status,
					ExitCode:        completed.ExitCode,
					ErrorReason:     completed.ErrorReason,
					Deduplicated:    true,
				}
				if err := s.dispatcher.HandleJobStatus(ctx, agentID, statusEnvelope); err != nil {
					s.logger.Warn("failed to reconcile completed job", "agent_id", agentID, "job_id", completed.JobId, "error", err)
				}
			}
			for _, inflightJobID := range payload.ReconcileState.InflightJobIds {
				if strings.TrimSpace(inflightJobID) == "" {
					continue
				}
				owned, err := s.targetOwnedByAgent(ctx, inflightJobID, agentID)
				if err != nil {
					s.logger.Warn("failed inflight ownership check", "agent_id", agentID, "target_id", inflightJobID, "error", err)
					continue
				}
				if !owned {
					s.logger.Warn("ignoring inflight target not owned by agent", "agent_id", agentID, "target_id", inflightJobID)
					continue
				}
				changed, err := s.store.MarkTargetRunning(ctx, inflightJobID)
				if err != nil {
					s.logger.Warn("failed to mark inflight target running", "agent_id", agentID, "target_id", inflightJobID, "error", err)
				} else if changed {
					s.events.Publish(events.Event{Type: events.TypeCommand, AgentID: agentID, TargetID: inflightJobID, Status: store.TargetStatusRunning})
				}
			}
			// Include assigned targets: a job dispatched on connect may already
			// be starting on the agent and must not be cancelled as unknown.
			serverRunningIDs, err := s.store.ListActiveTargetIDsForAgent(ctx, agentID)
			if err != nil {
				s.logger.Warn("failed to list running targets for reconcile", "agent_id", agentID, "error", err)
			} else if err := s.registry.Send(agentID, &pb.ServerEnvelope{
				Payload: &pb.ServerEnvelope_ResumeInstruction{
					ResumeInstruction: &pb.ResumeInstruction{
						KnownRunningJobIds: serverRunningIDs,
					},
				},
			}); err != nil {
				s.logger.Warn("failed to send resume instruction", "agent_id", agentID, "error", err)
			}
			if err := s.dispatcher.DispatchPendingForAgent(ctx, agentID); err != nil {
				s.logger.Warn("dispatch after reconcile failed", "agent_id", agentID, "error", err)
			}
			s.logger.Info("agent reconcile update", "agent_id", agentID, "completed_jobs", len(payload.ReconcileState.CompletedJobs), "inflight_jobs", len(payload.ReconcileState.InflightJobIds), "correlation_id", telemetry.CorrelationID(ctx))
		default:
			s.logger.Warn("unknown agent payload received", "agent_id", agentID)
		}
	}
}

func (s *Server) ListAgents(ctx context.Context, req *pb.ListAgentsRequest) (*pb.ListAgentsResponse, error) {
	if _, err := s.authorize(ctx, "viewer", "operator", "admin"); err != nil {
		return nil, err
	}
	records, err := s.store.ListAgents(ctx, req.PageSize, req.Page)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list agents: %v", err)
	}

	resp := &pb.ListAgentsResponse{Agents: make([]*pb.Agent, 0, len(records))}
	for _, record := range records {
		resp.Agents = append(resp.Agents, api.AgentFromRecord(record))
	}
	return resp, nil
}

func (s *Server) GetAgent(ctx context.Context, req *pb.GetAgentRequest) (*pb.GetAgentResponse, error) {
	if _, err := s.authorize(ctx, "viewer", "operator", "admin"); err != nil {
		return nil, err
	}
	record, err := s.store.GetAgent(ctx, req.AgentId)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "agent not found")
		}
		return nil, status.Errorf(codes.Internal, "get agent: %v", err)
	}
	return &pb.GetAgentResponse{Agent: api.AgentFromRecord(record)}, nil
}

func (s *Server) CreateCommand(ctx context.Context, req *pb.CreateCommandRequest) (*pb.CreateCommandResponse, error) {
	op, err := s.authorize(ctx, "operator", "admin")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return nil, status.Error(codes.InvalidArgument, "idempotency_key is required")
	}
	if req.Spec == nil {
		return nil, status.Error(codes.InvalidArgument, "spec is required")
	}
	if err := validateSpec(req.Spec); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	agentIDs := normalizeAgentIDs(req.AgentIds)
	if len(agentIDs) == 0 {
		return nil, status.Error(codes.InvalidArgument, "agent_ids is required")
	}
	if len(agentIDs) > maxTargetsPerCommand {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d target agents are allowed per command", maxTargetsPerCommand)
	}
	known, err := s.store.ExistingAgentIDs(ctx, agentIDs)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "validate agent ids: %v", err)
	}
	unknown := make([]string, 0)
	for _, agentID := range agentIDs {
		if !known[agentID] {
			unknown = append(unknown, agentID)
		}
	}
	if len(unknown) > 0 {
		return nil, status.Errorf(codes.InvalidArgument, "unknown agent ids: %s", strings.Join(unknown, ", "))
	}

	specJSON, err := json.Marshal(req.Spec)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid command spec: %v", err)
	}

	commandRecord, deduplicated, err := s.store.CreateCommand(ctx, req.IdempotencyKey, op.ID, specJSON)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create command: %v", err)
	}

	if deduplicated {
		var existingSpec pb.CommandSpec
		if err := json.Unmarshal(commandRecord.SpecJSON, &existingSpec); err != nil {
			return nil, status.Errorf(codes.Internal, "decode existing deduplicated spec: %v", err)
		}
		if !proto.Equal(&existingSpec, req.Spec) {
			return nil, status.Error(codes.AlreadyExists, "idempotency key already exists with a different command payload")
		}
		existingTargets, err := s.store.GetCommandTargets(ctx, commandRecord.ID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "load deduplicated command targets: %v", err)
		}
		if !sameAgentTargetSet(existingTargets, agentIDs) {
			return nil, status.Error(codes.AlreadyExists, "idempotency key already exists with a different agent target set")
		}
	}

	if !deduplicated {
		if _, err := s.store.CreateCommandTargets(ctx, commandRecord.ID, agentIDs); err != nil {
			return nil, status.Errorf(codes.Internal, "create command targets: %v", err)
		}
		s.events.Publish(events.Event{Type: events.TypeCommand, CommandID: commandRecord.ID, Status: store.CommandStatusPending})
		for _, agentID := range agentIDs {
			if err := s.dispatcher.DispatchPendingForAgent(ctx, agentID); err != nil {
				s.logger.Warn("dispatch after create failed", "agent_id", agentID, "error", err)
			}
		}
	}

	targets, err := s.store.GetCommandTargets(ctx, commandRecord.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "load command targets: %v", err)
	}

	pbCommand, err := api.CommandFromRecord(commandRecord, targets)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "build command response: %v", err)
	}

	if err := s.auditor.Record(ctx, "operator", op.ID, "command.create", "command", commandRecord.ID, map[string]any{
		"idempotency_key": req.IdempotencyKey,
		"deduplicated":    deduplicated,
		"agent_count":     len(agentIDs),
		"agent_ids":       agentIDs,
		"shell_mode":      req.Spec.Shell,
		"command":         commandSummary(req.Spec),
	}); err != nil {
		s.logger.Error("audit create command failed", "command_id", commandRecord.ID, "error", err)
	}

	return &pb.CreateCommandResponse{Command: pbCommand, Deduplicated: deduplicated}, nil
}

func (s *Server) GetCommand(ctx context.Context, req *pb.GetCommandRequest) (*pb.GetCommandResponse, error) {
	if _, err := s.authorize(ctx, "viewer", "operator", "admin"); err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(req.CommandId); err != nil {
		return nil, status.Error(codes.NotFound, "command not found")
	}

	commandRecord, err := s.store.GetCommand(ctx, req.CommandId)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "command not found")
		}
		return nil, status.Errorf(codes.Internal, "get command: %v", err)
	}
	targets, err := s.store.GetCommandTargets(ctx, commandRecord.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "load command targets: %v", err)
	}

	pbCommand, err := api.CommandFromRecord(commandRecord, targets)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "build command response: %v", err)
	}

	return &pb.GetCommandResponse{Command: pbCommand}, nil
}

func (s *Server) ListCommands(ctx context.Context, req *pb.ListCommandsRequest) (*pb.ListCommandsResponse, error) {
	if _, err := s.authorize(ctx, "viewer", "operator", "admin"); err != nil {
		return nil, err
	}

	records, err := s.store.ListCommands(ctx, req.PageSize, req.Page)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list commands: %v", err)
	}

	resp := &pb.ListCommandsResponse{Commands: make([]*pb.Command, 0, len(records))}
	for _, record := range records {
		targets, err := s.store.GetCommandTargets(ctx, record.ID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "load command targets: %v", err)
		}
		pbCommand, err := api.CommandFromRecord(record, targets)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "build command response: %v", err)
		}
		resp.Commands = append(resp.Commands, pbCommand)
	}
	return resp, nil
}

func (s *Server) StreamCommandOutput(req *pb.StreamCommandOutputRequest, stream pb.ControlAPI_StreamCommandOutputServer) error {
	if _, err := s.authorize(stream.Context(), "viewer", "operator", "admin"); err != nil {
		return err
	}

	nextSeq := req.FromSeq
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		chunks, err := s.store.ListOutputChunks(stream.Context(), req.CommandTargetId, nextSeq, 500)
		if err != nil {
			return status.Errorf(codes.Internal, "list output chunks: %v", err)
		}
		for _, chunk := range chunks {
			if err := stream.Send(api.OutputChunkFromRecord(chunk)); err != nil {
				return err
			}
			nextSeq = chunk.Seq + 1
		}

		target, err := s.store.GetTarget(stream.Context(), req.CommandTargetId)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return status.Error(codes.NotFound, "command target not found")
			}
			return status.Errorf(codes.Internal, "get command target: %v", err)
		}
		if isTerminalTargetStatus(target.Status) && len(chunks) == 0 {
			return nil
		}

		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-ticker.C:
		}
	}
}

func (s *Server) ListAuditEvents(ctx context.Context, req *pb.ListAuditEventsRequest) (*pb.ListAuditEventsResponse, error) {
	op, err := s.authorize(ctx, "admin")
	if err != nil {
		return nil, err
	}

	events, err := s.store.ListAuditEvents(ctx, req.PageSize, req.Page)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list audit events: %v", err)
	}

	resp := &pb.ListAuditEventsResponse{Events: make([]*pb.AuditEvent, 0, len(events))}
	for _, event := range events {
		resp.Events = append(resp.Events, api.AuditEventFromRecord(event))
	}
	if err := s.auditor.Record(ctx, "operator", op.ID, "audit.list", "audit_events", "all", map[string]any{
		"page":      req.Page,
		"page_size": req.PageSize,
	}); err != nil {
		s.logger.Error("audit list events failed", "operator_id", op.ID, "error", err)
	}
	return resp, nil
}

func (s *Server) CancelCommand(ctx context.Context, req *pb.CancelCommandRequest) (*pb.CancelCommandResponse, error) {
	op, err := s.authorize(ctx, "operator", "admin")
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(req.CommandId) == "" {
		return nil, status.Error(codes.InvalidArgument, "command_id is required")
	}
	if _, err := uuid.Parse(req.CommandId); err != nil {
		return nil, status.Error(codes.NotFound, "command not found")
	}
	if _, err := s.store.GetCommand(ctx, req.CommandId); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "command not found")
		}
		return nil, status.Errorf(codes.Internal, "get command: %v", err)
	}

	// Assigned targets may already be executing on the agent (delivered but
	// not yet acknowledged), so they receive a cancel as well.
	activeTargets, err := s.store.ListActiveTargetsForCommand(ctx, req.CommandId)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list active command targets: %v", err)
	}

	cancelled, err := s.store.CancelCommand(ctx, req.CommandId, req.Reason)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "cancel command: %v", err)
	}

	if cancelled {
		s.events.Publish(events.Event{Type: events.TypeCommand, CommandID: req.CommandId, Status: store.CommandStatusCancelled})
		for _, target := range activeTargets {
			if err := s.registry.Send(target.AgentID, &pb.ServerEnvelope{
				Payload: &pb.ServerEnvelope_CancelJob{
					CancelJob: &pb.CancelJob{
						JobId:  target.ID,
						Reason: req.Reason,
					},
				},
			}); err != nil {
				s.logger.Warn("failed to forward cancel to agent", "command_id", req.CommandId, "target_id", target.ID, "agent_id", target.AgentID, "error", err, "correlation_id", telemetry.CorrelationID(ctx))
			}
		}

		if err := s.auditor.Record(ctx, "operator", op.ID, "command.cancel", "command", req.CommandId, map[string]any{"reason": req.Reason}); err != nil {
			s.logger.Error("audit cancel command failed", "command_id", req.CommandId, "error", err)
		}
	}

	return &pb.CancelCommandResponse{Cancelled: cancelled}, nil
}

func (s *Server) authorize(ctx context.Context, allowedRoles ...string) (auth.Operator, error) {
	op, err := s.authenticator.RequireOperator(ctx)
	if err != nil {
		return auth.Operator{}, err
	}
	if err := rbac.RequireAnyRole(op, allowedRoles...); err != nil {
		return auth.Operator{}, err
	}
	return op, nil
}

const maxTargetsPerCommand = 1000

func validateSpec(spec *pb.CommandSpec) error {
	if spec.Shell {
		if strings.TrimSpace(spec.ShellCommand) == "" {
			return errors.New("spec.shell_command is required when shell mode is enabled")
		}
	} else if strings.TrimSpace(spec.Executable) == "" {
		return errors.New("spec.executable is required when shell mode is disabled")
	}
	if spec.TimeoutSeconds > 7*24*3600 {
		return errors.New("spec.timeout_seconds must be at most 7 days")
	}
	for key := range spec.Environment {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			return fmt.Errorf("invalid environment variable name %q", key)
		}
	}
	return nil
}

func normalizeAgentIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	return result
}

func commandSummary(spec *pb.CommandSpec) string {
	summary := spec.ShellCommand
	if !spec.Shell {
		summary = strings.TrimSpace(spec.Executable + " " + strings.Join(spec.Args, " "))
	}
	if len(summary) > 200 {
		summary = summary[:200] + "…"
	}
	return summary
}

func isTerminalTargetStatus(status string) bool {
	switch status {
	case store.TargetStatusSucceeded, store.TargetStatusFailed, store.TargetStatusTimedOut, store.TargetStatusCancelled:
		return true
	default:
		return false
	}
}

func sameAgentTargetSet(targets []store.CommandTargetRecord, requestedAgentIDs []string) bool {
	if len(targets) != len(requestedAgentIDs) {
		return false
	}
	counts := make(map[string]int, len(targets))
	for _, target := range targets {
		counts[target.AgentID]++
	}
	for _, agentID := range requestedAgentIDs {
		counts[agentID]--
	}
	for _, value := range counts {
		if value != 0 {
			return false
		}
	}
	return true
}

func (s *Server) targetOwnedByAgent(ctx context.Context, targetID, agentID string) (bool, error) {
	if strings.TrimSpace(targetID) == "" {
		return false, nil
	}
	target, err := s.store.GetTarget(ctx, targetID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return target.AgentID == agentID, nil
}

func peerFingerprintAndAddress(ctx context.Context) (fingerprint, remoteAddr string, err error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", "", status.Error(codes.Unauthenticated, "missing peer info")
	}
	remoteAddr = ""
	if p.Addr != nil {
		remoteAddr = p.Addr.String()
	}

	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return "", remoteAddr, status.Error(codes.Unauthenticated, "missing TLS auth info")
	}
	if len(tlsInfo.State.PeerCertificates) == 0 {
		return "", remoteAddr, status.Error(codes.Unauthenticated, "client certificate is required")
	}

	sum := sha256.Sum256(tlsInfo.State.PeerCertificates[0].Raw)
	fingerprint = hex.EncodeToString(sum[:])
	return fingerprint, remoteAddr, nil
}
