package service

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/drblury/remote-controller/agent/internal/executor"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

type fakeExecutor struct {
	mu    sync.Mutex
	calls int
}

type observed struct {
	ack    *pb.JobAck
	status *pb.JobStatus
}

func (f *fakeExecutor) Execute(ctx context.Context, spec *pb.CommandSpec, onOutput func(stream string, payload []byte)) executor.Result {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()

	onOutput("stdout", []byte("hello"))
	return executor.Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED, ExitCode: 0}
}

func (f *fakeExecutor) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestRedeliveryDoesNotExecuteTwice(t *testing.T) {
	tempDir := t.TempDir()
	checkpointPath := filepath.Join(tempDir, "checkpoint.json")
	checkpoint, err := NewCheckpointStore(checkpointPath)
	if err != nil {
		t.Fatalf("new checkpoint store: %v", err)
	}

	exec := &fakeExecutor{}
	controller := NewJobController(exec, checkpoint, slog.Default())

	messages := make(chan observed, 20)

	send := func(envelope *pb.AgentEnvelope) error {
		switch payload := envelope.Payload.(type) {
		case *pb.AgentEnvelope_JobAck:
			messages <- observed{ack: payload.JobAck}
		case *pb.AgentEnvelope_JobStatus:
			messages <- observed{status: payload.JobStatus}
		}
		return nil
	}

	run := &pb.RunJob{JobId: "job-1", CommandTargetId: "target-1", Spec: &pb.CommandSpec{Executable: "/bin/echo", Args: []string{"hi"}}}
	controller.HandleRunJob(context.Background(), send, run)
	firstStatus := waitForStatus(t, messages)
	if firstStatus.Deduplicated {
		t.Fatalf("first status should not be deduplicated")
	}

	controller.HandleRunJob(context.Background(), send, run)
	secondStatus := waitForStatus(t, messages)
	if !secondStatus.Deduplicated {
		t.Fatalf("second status should be deduplicated")
	}

	if got := exec.CallCount(); got != 1 {
		t.Fatalf("expected executor to run once, got %d", got)
	}

	contents, err := os.ReadFile(checkpointPath)
	if err != nil {
		t.Fatalf("read checkpoint: %v", err)
	}
	if len(contents) == 0 {
		t.Fatalf("checkpoint should be persisted")
	}
}

func waitForStatus(t *testing.T, messages <-chan observed) *pb.JobStatus {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for status")
		case msg := <-messages:
			if msg.status != nil {
				return msg.status
			}
		}
	}
}
