package service

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/drblury/remote-controller/agent/internal/executor"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

type CommandExecutor interface {
	Execute(ctx context.Context, spec *pb.CommandSpec, onOutput func(stream string, payload []byte)) executor.Result
}

type JobController struct {
	executor   CommandExecutor
	checkpoint *CheckpointStore
	logger     *slog.Logger

	mu      sync.Mutex
	running map[string]context.CancelFunc
	slot    chan struct{}
}

func NewJobController(exec CommandExecutor, checkpoint *CheckpointStore, logger *slog.Logger) *JobController {
	if logger == nil {
		logger = slog.Default()
	}
	return &JobController{
		executor:   exec,
		checkpoint: checkpoint,
		logger:     logger,
		running:    make(map[string]context.CancelFunc),
		slot:       make(chan struct{}, 1),
	}
}

func (j *JobController) HandleRunJob(ctx context.Context, send func(*pb.AgentEnvelope) error, runJob *pb.RunJob) {
	if runJob == nil {
		return
	}
	jobID := runJob.JobId
	if jobID == "" {
		jobID = runJob.CommandTargetId
	}
	if jobID == "" {
		return
	}

	if completed, ok := j.checkpoint.Get(jobID); ok {
		_ = send(&pb.AgentEnvelope{
			Payload: &pb.AgentEnvelope_JobAck{JobAck: &pb.JobAck{
				JobId:           jobID,
				CommandTargetId: runJob.CommandTargetId,
				Accepted:        true,
				Reason:          "deduplicated by checkpoint",
			}},
		})
		_ = send(&pb.AgentEnvelope{
			Payload: &pb.AgentEnvelope_JobStatus{JobStatus: &pb.JobStatus{
				JobId:           jobID,
				CommandTargetId: runJob.CommandTargetId,
				Status:          completed.Status,
				ExitCode:        completed.ExitCode,
				ErrorReason:     completed.ErrorReason,
				Deduplicated:    true,
			}},
		})
		return
	}

	if j.isRunning(jobID) {
		_ = send(&pb.AgentEnvelope{
			Payload: &pb.AgentEnvelope_JobAck{JobAck: &pb.JobAck{
				JobId:           jobID,
				CommandTargetId: runJob.CommandTargetId,
				Accepted:        true,
				Reason:          "already running",
			}},
		})
		return
	}

	if !j.tryStartJob(jobID) {
		_ = send(&pb.AgentEnvelope{
			Payload: &pb.AgentEnvelope_JobAck{JobAck: &pb.JobAck{
				JobId:           jobID,
				CommandTargetId: runJob.CommandTargetId,
				Accepted:        false,
				Reason:          "agent busy",
			}},
		})
		return
	}

	jobCtx, cancel := context.WithCancel(ctx)
	j.registerCancel(jobID, cancel)

	_ = send(&pb.AgentEnvelope{
		Payload: &pb.AgentEnvelope_JobAck{JobAck: &pb.JobAck{
			JobId:           jobID,
			CommandTargetId: runJob.CommandTargetId,
			Accepted:        true,
		}},
	})

	go func() {
		defer j.finishJob(jobID)
		defer cancel()

		var seq uint64
		result := j.executor.Execute(jobCtx, runJob.Spec, func(stream string, payload []byte) {
			next := atomic.AddUint64(&seq, 1)
			if err := send(&pb.AgentEnvelope{
				Payload: &pb.AgentEnvelope_JobOutput{JobOutput: &pb.JobOutput{
					JobId:           jobID,
					CommandTargetId: runJob.CommandTargetId,
					Seq:             next,
					Stream:          stream,
					Payload:         payload,
				}},
			}); err != nil {
				j.logger.Warn("failed to send job output", "job_id", jobID, "error", err)
			}
		})

		if err := send(&pb.AgentEnvelope{
			Payload: &pb.AgentEnvelope_JobStatus{JobStatus: &pb.JobStatus{
				JobId:           jobID,
				CommandTargetId: runJob.CommandTargetId,
				Status:          result.Status,
				ExitCode:        result.ExitCode,
				ErrorReason:     result.ErrorReason,
			}},
		}); err != nil {
			j.logger.Warn("failed to send job status", "job_id", jobID, "error", err)
		}

		if isTerminal(result.Status) {
			if err := j.checkpoint.Mark(jobID, completedJob{
				Status:      result.Status,
				ExitCode:    result.ExitCode,
				ErrorReason: result.ErrorReason,
			}); err != nil {
				j.logger.Error("failed to persist checkpoint", "job_id", jobID, "error", err)
			}
		}
	}()
}

func (j *JobController) ReconcileRunning(knownRunningJobIDs []string) []string {
	known := make(map[string]struct{}, len(knownRunningJobIDs))
	for _, jobID := range knownRunningJobIDs {
		if jobID == "" {
			continue
		}
		known[jobID] = struct{}{}
	}

	cancellations := make(map[string]context.CancelFunc)

	j.mu.Lock()
	for jobID, cancel := range j.running {
		if _, exists := known[jobID]; exists {
			continue
		}
		if cancel != nil {
			cancellations[jobID] = cancel
		}
	}
	j.mu.Unlock()

	cancelledIDs := make([]string, 0, len(cancellations))
	for jobID, cancel := range cancellations {
		cancel()
		cancelledIDs = append(cancelledIDs, jobID)
	}
	return cancelledIDs
}

func (j *JobController) HandleCancel(jobID string) {
	j.mu.Lock()
	cancel := j.running[jobID]
	j.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (j *JobController) isRunning(jobID string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	_, ok := j.running[jobID]
	return ok
}

func (j *JobController) InflightIDs() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	ids := make([]string, 0, len(j.running))
	for jobID := range j.running {
		ids = append(ids, jobID)
	}
	return ids
}

func (j *JobController) tryStartJob(jobID string) bool {
	select {
	case j.slot <- struct{}{}:
		j.mu.Lock()
		j.running[jobID] = nil
		j.mu.Unlock()
		return true
	default:
		return false
	}
}

func (j *JobController) registerCancel(jobID string, cancel context.CancelFunc) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, ok := j.running[jobID]; ok {
		j.running[jobID] = cancel
	}
}

func (j *JobController) finishJob(jobID string) {
	j.mu.Lock()
	delete(j.running, jobID)
	j.mu.Unlock()
	select {
	case <-j.slot:
	default:
	}
}

func isTerminal(status pb.CommandTargetStatus) bool {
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
