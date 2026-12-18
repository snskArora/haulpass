//go:build unix

package plugin

import (
	"os/exec"
	"syscall"
)

// own puts the plugin in a process group of its own: Ctrl-C in the terminal then reaches haulpass only, which
// still has to tell the plugin about the files stamped so far, and a plugin that has to be killed takes what
// it started with it. What a plugin leaves running when it ends by itself is left alone.
func own(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
}
