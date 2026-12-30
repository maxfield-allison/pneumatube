//go:build !unix

package upstream

import "os/exec"

func stdioOwnProcessGroup(*exec.Cmd) {}

func stdioKillProcessGroup(command *exec.Cmd) {
	if command.Process != nil {
		_ = command.Process.Kill()
	}
}
