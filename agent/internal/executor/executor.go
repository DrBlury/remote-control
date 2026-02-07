package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
)

const defaultChunkSize = 16 * 1024

type Result struct {
	Status      pb.CommandTargetStatus
	ExitCode    int32
	ErrorReason string
}

type Runner struct {
	ChunkSize int
}

func NewRunner(chunkSize int) *Runner {
	if chunkSize <= 0 {
		chunkSize = defaultChunkSize
	}
	return &Runner{ChunkSize: chunkSize}
}

func (r *Runner) Execute(ctx context.Context, spec *pb.CommandSpec, onOutput func(stream string, payload []byte)) Result {
	if spec == nil {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED, ExitCode: -1, ErrorReason: "missing command spec"}
	}

	execCtx := ctx
	var cancel context.CancelFunc
	if spec.TimeoutSeconds > 0 {
		execCtx, cancel = context.WithTimeout(ctx, time.Duration(spec.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	cmd, err := commandFromSpec(execCtx, spec)
	if err != nil {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED, ExitCode: -1, ErrorReason: err.Error()}
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED, ExitCode: -1, ErrorReason: fmt.Sprintf("stdout pipe: %v", err)}
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED, ExitCode: -1, ErrorReason: fmt.Sprintf("stderr pipe: %v", err)}
	}

	if err := cmd.Start(); err != nil {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED, ExitCode: -1, ErrorReason: fmt.Sprintf("start command: %v", err)}
	}
	stopKill := make(chan struct{})
	go func() {
		select {
		case <-stopKill:
			return
		case <-execCtx.Done():
			_ = killProcessTree(cmd)
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		streamReader(stdoutPipe, "stdout", r.ChunkSize, onOutput)
	}()
	go func() {
		defer wg.Done()
		streamReader(stderrPipe, "stderr", r.ChunkSize, onOutput)
	}()

	waitErr := cmd.Wait()
	close(stopKill)
	wg.Wait()

	if waitErr == nil {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED, ExitCode: 0}
	}

	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_TIMED_OUT, ExitCode: -1, ErrorReason: "command timed out"}
	}
	if errors.Is(execCtx.Err(), context.Canceled) {
		return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED, ExitCode: -1, ErrorReason: "command cancelled"}
	}

	exitCode := int32(-1)
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		exitCode = int32(exitErr.ExitCode())
	}
	return Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_FAILED, ExitCode: exitCode, ErrorReason: waitErr.Error()}
}

func commandFromSpec(ctx context.Context, spec *pb.CommandSpec) (*exec.Cmd, error) {
	if spec.Shell {
		if spec.ShellCommand == "" {
			return nil, fmt.Errorf("shell command is required when shell mode is enabled")
		}
		if runtime.GOOS == "windows" {
			cmd := exec.CommandContext(ctx, "cmd.exe", "/C", spec.ShellCommand)
			applyProcessConfig(cmd)
			applyCommandConfig(cmd, spec)
			return cmd, nil
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", spec.ShellCommand)
		applyProcessConfig(cmd)
		applyCommandConfig(cmd, spec)
		return cmd, nil
	}

	if spec.Executable == "" {
		return nil, fmt.Errorf("executable is required")
	}
	cmd := exec.CommandContext(ctx, spec.Executable, spec.Args...)
	applyProcessConfig(cmd)
	applyCommandConfig(cmd, spec)
	return cmd, nil
}

func applyCommandConfig(cmd *exec.Cmd, spec *pb.CommandSpec) {
	if spec.WorkingDir != "" {
		cmd.Dir = spec.WorkingDir
	}
	if len(spec.Environment) > 0 {
		env := os.Environ()
		for key, value := range spec.Environment {
			env = append(env, key+"="+value)
		}
		cmd.Env = env
	}
}

func streamReader(reader io.Reader, streamName string, chunkSize int, onOutput func(stream string, payload []byte)) {
	if onOutput == nil {
		onOutput = func(string, []byte) {}
	}
	buf := make([]byte, chunkSize)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			payload := make([]byte, n)
			copy(payload, buf[:n])
			onOutput(streamName, payload)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			return
		}
	}
}
