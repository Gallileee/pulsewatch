//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

func canBeStopped(*exec.Cmd) {}

// terminate is what systemd and Docker do to stop a process.
func terminate(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGTERM) }
