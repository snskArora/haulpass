//go:build !unix && !windows

package plugin

import "os/exec"

func own(*exec.Cmd) {}

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
