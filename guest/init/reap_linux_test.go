//go:build linux

package main

import (
	"syscall"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestproc"
)

// ownChildren keeps init's reaper, which takes the exit status of any
// child, from those a test waits for itself, until the test ends.
func ownChildren(t *testing.T) {
	t.Cleanup(children.Hold())
}

func startSh(t *testing.T, script string) (int, <-chan syscall.WaitStatus) {
	t.Helper()
	pid, done, err := children.Start(func() (int, error) {
		return syscall.ForkExec("/bin/sh", []string{"sh", "-c", script}, &syscall.ProcAttr{})
	})
	if err != nil {
		t.Fatal(err)
	}
	return pid, done
}

func waitExit(t *testing.T, done <-chan syscall.WaitStatus) int {
	t.Helper()
	select {
	case ws := <-done:
		return guestproc.ExitCode(ws)
	case <-time.After(10 * time.Second):
		t.Fatal("no exit status")
		return -1
	}
}
