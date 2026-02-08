package service

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"github.com/drblury/remote-controller/agent/internal/config"
	"github.com/drblury/remote-controller/agent/internal/executor"
	"github.com/drblury/remote-controller/agent/internal/grpcclient"
	"github.com/drblury/remote-controller/agent/internal/identity"
	"github.com/drblury/remote-controller/agent/internal/reconnect"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type AgentService struct {
	cfg           config.Config
	logger        *slog.Logger
	backoffPolicy *reconnect.Policy
	checkpoint    *CheckpointStore
	jobController *JobController
}

type Options struct {
	Executor CommandExecutor
}

func New(cfg config.Config, logger *slog.Logger) (*AgentService, error) {
	return NewWithOptions(cfg, logger, Options{})
}

func NewWithOptions(cfg config.Config, logger *slog.Logger, options Options) (*AgentService, error) {
	if logger == nil {
		logger = slog.Default()
	}

	checkpoint, err := NewCheckpointStore(cfg.CheckpointPath)
	if err != nil {
		return nil, fmt.Errorf("init checkpoint store: %w", err)
	}

	var exec CommandExecutor = options.Executor
	if exec == nil {
		exec = executor.NewRunner(16 * 1024)
	}
	jobController := NewJobController(exec, checkpoint, logger)
	policy := reconnect.NewPolicy(cfg.BackoffBase, cfg.BackoffMax, cfg.BackoffJitter, rand.New(rand.NewSource(time.Now().UnixNano())))

	return &AgentService{
		cfg:           cfg,
		logger:        logger,
		backoffPolicy: policy,
		checkpoint:    checkpoint,
		jobController: jobController,
	}, nil
}

func (s *AgentService) Run(ctx context.Context) error {
	attempt := 0
	for {
		if ctx.Err() != nil {
			return nil
		}

		conn, err := grpcclient.Dial(ctx, s.cfg)
		if err != nil {
			s.logger.Warn("agent dial failed", "attempt", attempt, "error", err)
			if err := s.waitForNextAttempt(ctx, attempt); err != nil {
				return err
			}
			attempt++
			continue
		}

		client := pb.NewAgentChannelClient(conn)
		stream, err := client.ControlStream(ctx)
		if err != nil {
			_ = conn.Close()
			s.logger.Warn("open control stream failed", "attempt", attempt, "error", err)
			if err := s.waitForNextAttempt(ctx, attempt); err != nil {
				return err
			}
			attempt++
			continue
		}

		attempt = 0
		if err := s.handleStream(ctx, stream); err != nil && ctx.Err() == nil {
			s.logger.Warn("control stream ended", "error", err)
		}
		_ = conn.Close()

		if err := s.waitForNextAttempt(ctx, attempt); err != nil {
			return err
		}
		attempt++
	}
}

func (s *AgentService) handleStream(ctx context.Context, stream pb.AgentChannel_ControlStreamClient) error {
	fingerprint, err := identity.CertificateFingerprint(s.cfg.ClientCertFile)
	if err != nil {
		return fmt.Errorf("read certificate fingerprint: %w", err)
	}

	hostInfo := identity.CurrentHostInfo()
	var sendMu sync.Mutex
	send := func(envelope *pb.AgentEnvelope) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return stream.Send(envelope)
	}

	hello := &pb.AgentEnvelope{
		Payload: &pb.AgentEnvelope_Hello{
			Hello: &pb.AgentHello{
				Identity: &pb.AgentIdentity{
					AgentId:      s.cfg.AgentID,
					Fingerprint:  fingerprint,
					Hostname:     hostInfo.Hostname,
					Os:           hostInfo.OS,
					Arch:         hostInfo.Arch,
					AgentVersion: s.cfg.AgentVersion,
					ApiVersion:   s.cfg.APIVersion,
				},
			},
		},
	}
	if err := send(hello); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}

	ack, err := stream.Recv()
	if err != nil {
		return fmt.Errorf("recv hello ack: %w", err)
	}
	if ack.GetHelloAck() == nil {
		return fmt.Errorf("expected hello ack from server")
	}

	if err := send(&pb.AgentEnvelope{Payload: &pb.AgentEnvelope_ReconcileState{ReconcileState: &pb.ReconcileState{
		CompletedJobs:  s.checkpoint.CompletedJobs(),
		InflightJobIds: s.jobController.InflightIDs(),
	}}}); err != nil {
		s.logger.Warn("failed to send reconcile state", "error", err)
	}

	heartbeatCtx, cancelHeartbeat := context.WithCancel(ctx)
	defer cancelHeartbeat()
	go s.heartbeatLoop(heartbeatCtx, send)

	for {
		in, err := stream.Recv()
		if err != nil {
			return err
		}

		switch payload := in.Payload.(type) {
		case *pb.ServerEnvelope_RunJob:
			s.jobController.HandleRunJob(ctx, send, payload.RunJob)
		case *pb.ServerEnvelope_CancelJob:
			if payload.CancelJob.JobId != "" {
				s.jobController.HandleCancel(payload.CancelJob.JobId)
			}
		case *pb.ServerEnvelope_ResumeInstruction:
			cancelled := s.jobController.ReconcileRunning(payload.ResumeInstruction.KnownRunningJobIds)
			s.logger.Info(
				"processed resume instruction",
				"known_running_jobs", len(payload.ResumeInstruction.KnownRunningJobIds),
				"cancelled_jobs", len(cancelled),
			)
		case *pb.ServerEnvelope_HelloAck:
			// ignore duplicate hello ack
		default:
			s.logger.Warn("received unknown server message")
		}
	}
}

func (s *AgentService) heartbeatLoop(ctx context.Context, send func(*pb.AgentEnvelope) error) {
	ticker := time.NewTicker(s.cfg.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := send(&pb.AgentEnvelope{Payload: &pb.AgentEnvelope_Heartbeat{Heartbeat: &pb.AgentHeartbeat{SentAt: timestamppb.Now()}}})
			if err != nil {
				s.logger.Warn("failed to send heartbeat", "error", err)
			}
		}
	}
}

func (s *AgentService) waitForNextAttempt(ctx context.Context, attempt int) error {
	delay := s.backoffPolicy.Duration(attempt)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
