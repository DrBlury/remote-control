package service

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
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

type blockingExecutor struct {
	mu       sync.Mutex
	calls    int
	started  chan struct{}
	startedN sync.Once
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

func (b *blockingExecutor) Execute(ctx context.Context, _ *pb.CommandSpec, _ func(stream string, payload []byte)) executor.Result {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()

	b.startedN.Do(func() {
		close(b.started)
	})

	<-ctx.Done()
	return executor.Result{
		Status:      pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED,
		ExitCode:    -1,
		ErrorReason: "cancelled",
	}
}

func (b *blockingExecutor) CallCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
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

func TestDuplicateWhileRunningDoesNotStartSecondExecution(t *testing.T) {
	tempDir := t.TempDir()
	checkpoint, err := NewCheckpointStore(filepath.Join(tempDir, "checkpoint.json"))
	if err != nil {
		t.Fatalf("new checkpoint store: %v", err)
	}

	exec := &blockingExecutor{started: make(chan struct{})}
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

	run := &pb.RunJob{
		JobId:           "job-running-1",
		CommandTargetId: "job-running-1",
		Spec:            &pb.CommandSpec{Executable: "/bin/sleep", Args: []string{"5"}},
	}

	controller.HandleRunJob(context.Background(), send, run)
	firstAck := waitForAck(t, messages)
	if !firstAck.Accepted {
		t.Fatalf("expected first ack accepted, got %+v", firstAck)
	}

	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for executor start")
	}

	controller.HandleRunJob(context.Background(), send, run)
	secondAck := waitForAck(t, messages)
	if !secondAck.Accepted {
		t.Fatalf("expected duplicate ack accepted, got %+v", secondAck)
	}
	if secondAck.Reason != "already running" {
		t.Fatalf("expected already running reason, got %q", secondAck.Reason)
	}

	controller.HandleCancel("job-running-1")
	status := waitForStatus(t, messages)
	if status.Status != pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED {
		t.Fatalf("expected cancelled status, got %s", status.Status.String())
	}

	if got := exec.CallCount(); got != 1 {
		t.Fatalf("expected one execution, got %d", got)
	}
}

func TestReconcileRunningCancelsUnknownJobs(t *testing.T) {
	tempDir := t.TempDir()
	checkpoint, err := NewCheckpointStore(filepath.Join(tempDir, "checkpoint.json"))
	if err != nil {
		t.Fatalf("new checkpoint store: %v", err)
	}

	exec := &blockingExecutor{started: make(chan struct{})}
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

	controller.HandleRunJob(context.Background(), send, &pb.RunJob{
		JobId:           "job-reconcile-a",
		CommandTargetId: "job-reconcile-a",
		Spec:            &pb.CommandSpec{Executable: "/bin/sleep", Args: []string{"5"}},
	})
	_ = waitForAck(t, messages)
	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for executor start")
	}

	cancelled := controller.ReconcileRunning([]string{"other-job"})
	sort.Strings(cancelled)
	if len(cancelled) != 1 || cancelled[0] != "job-reconcile-a" {
		t.Fatalf("unexpected cancelled jobs: %v", cancelled)
	}

	status := waitForStatus(t, messages)
	if status.Status != pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED {
		t.Fatalf("expected cancelled status after reconcile, got %s", status.Status.String())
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

func waitForAck(t *testing.T, messages <-chan observed) *pb.JobAck {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for ack")
		case msg := <-messages:
			if msg.ack != nil {
				return msg.ack
			}
		}
	}
}
