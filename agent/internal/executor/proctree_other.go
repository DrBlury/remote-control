//go:build !linux && !darwin && !windows

package executor

import "os/exec"

func applyProcessConfig(cmd *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
