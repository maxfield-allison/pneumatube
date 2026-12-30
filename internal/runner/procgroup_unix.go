//go:build unix

package runner

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

// ownProcessGroup makes the child the leader of a new process group so the whole group can be
// killed at once.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup sends SIGKILL to every process in the child's group. The error is ignored on
// purpose: the group may already be gone, which is the state the caller wants.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// describeExit says in plain words how the runner process ended.
func describeExit(waitErr error) string {
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		return "runner exited"
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return fmt.Sprintf("runner was ended by a signal (%s)", status.Signal())
	}
	return fmt.Sprintf("runner exited with status %d", exitErr.ExitCode())
}
