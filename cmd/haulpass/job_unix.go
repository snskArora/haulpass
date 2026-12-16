//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// detach starts this same program in a session of its own, so it outlives the connection that asked for it.
// Everything it prints goes to the log file. exited is closed when it ends.
func detach(args []string, logPath string) (exited chan struct{}, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	c := exec.Command(self, args...)
	c.Stdout, c.Stderr = log, log
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return nil, err
	}
	exited = make(chan struct{})
	go func() {
		_ = c.Wait()
		close(exited)
	}()
	return exited, nil
}

func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
