//go:build linux

package main

import (
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// TestOutputTerminalReopened checks that a terminal's output goes on while
// the process has no slave open, as systemd keeps none between the lines it
// writes to /dev/console, and ends once the process has.
func TestOutputTerminalReopened(t *testing.T) {
	defer func(r string) { root = r }(root)
	root = "/"
	host, port, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	defer port.Close()
	s, err := guestproc.NewStdio(&guestspec.Spec{TTY: true}, map[string]*os.File{guestspec.PortStdout: port}, uint32(os.Getuid()), terminals())
	if err != nil {
		t.Skipf("no terminal here: %v", err)
	}
	s.Started(nil)
	for _, line := range []string{"one", "two", "three"} {
		f, err := os.OpenFile(s.Slave(), os.O_WRONLY|syscall.O_NOCTTY, 0)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, line)
		f.Close()
		time.Sleep(20 * time.Millisecond)
	}
	if !s.Wait(5 * time.Second) {
		t.Error("the output did not end once the process had")
	}
	port.Close()
	if got, _ := io.ReadAll(host); string(got) != "onetwothree" {
		t.Errorf("the host got %q", got)
	}
}
