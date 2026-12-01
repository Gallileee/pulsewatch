//go:build unix

package main

import (
	"syscall"
	"testing"
	"time"
)

// A real SIGHUP reaches the reload channel (and doesn't end the test process, which is what
// SIGHUP does when nobody is listening).
func TestReloadSignalGetsSIGHUP(t *testing.T) {
	reloads, stop := reloadSignal()
	defer stop()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case sig := <-reloads:
		if sig != syscall.SIGHUP {
			t.Errorf("got %v", sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no SIGHUP on the reload channel")
	}
}
