package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

type completedJob struct {
	Status      pb.CommandTargetStatus `json:"status"`
	ExitCode    int32                  `json:"exit_code"`
	ErrorReason string                 `json:"error_reason"`
}

type checkpointState struct {
	Completed map[string]completedJob `json:"completed"`
}

type CheckpointStore struct {
	path  string
	mu    sync.Mutex
	state checkpointState
}

func NewCheckpointStore(path string) (*CheckpointStore, error) {
	cp := &CheckpointStore{
		path: path,
		state: checkpointState{
			Completed: make(map[string]completedJob),
		},
	}
	if err := cp.load(); err != nil {
		return nil, err
	}
	return cp, nil
}

func (c *CheckpointStore) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	payload, err := os.ReadFile(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read checkpoint file: %w", err)
	}
	if len(payload) == 0 {
		return nil
	}

	var state checkpointState
	if err := json.Unmarshal(payload, &state); err != nil {
		return fmt.Errorf("unmarshal checkpoint state: %w", err)
	}
	if state.Completed == nil {
		state.Completed = map[string]completedJob{}
	}
	c.state = state
	return nil
}

func (c *CheckpointStore) Get(jobID string) (completedJob, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	job, ok := c.state.Completed[jobID]
	return job, ok
}

func (c *CheckpointStore) Mark(jobID string, result completedJob) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Completed[jobID] = result
	return c.saveLocked()
}

func (c *CheckpointStore) CompletedIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0, len(c.state.Completed))
	for jobID := range c.state.Completed {
		ids = append(ids, jobID)
	}
	return ids
}

func (c *CheckpointStore) CompletedJobs() []*pb.ReconcileCompletedJob {
	c.mu.Lock()
	defer c.mu.Unlock()

	jobs := make([]*pb.ReconcileCompletedJob, 0, len(c.state.Completed))
	for jobID, item := range c.state.Completed {
		jobs = append(jobs, &pb.ReconcileCompletedJob{
			JobId:       jobID,
			Status:      item.Status,
			ExitCode:    item.ExitCode,
			ErrorReason: item.ErrorReason,
		})
	}
	return jobs
}

func (c *CheckpointStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return fmt.Errorf("create checkpoint directory: %w", err)
	}
	payload, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal checkpoint state: %w", err)
	}
	if err := os.WriteFile(c.path, payload, 0o600); err != nil {
		return fmt.Errorf("write checkpoint file: %w", err)
	}
	return nil
}
