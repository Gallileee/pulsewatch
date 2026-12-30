package main

import (
	"os/exec"
	"syscall"
)

// canBeStopped gives the process a group of its own, so that the test doesn't stop itself as well.
func canBeStopped(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// terminate presses Ctrl+Break: Windows has no SIGTERM.
func terminate(cmd *exec.Cmd) error {
	ok, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent").Call(syscall.CTRL_BREAK_EVENT, uintptr(cmd.Process.Pid))
	if ok == 0 {
		return err
	}
	return nil
}
