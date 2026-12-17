//go:build linux

package main

import (
	"bytes"
	"io"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// outputPipes is a stdio with one output: what the process writes to is
// process, and what the host reads from is host.
func outputPipes(t *testing.T) (s *stdio, process, host *os.File) {
	t.Helper()
	src, process, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, f := range []*os.File{src, process, host, port} {
			f.Close()
		}
	})
	s = &stdio{}
	s.output(port, src)
	return s, process, host
}

// TestOutputWaitSlow checks that a process's output is waited for past the
// limit for as long as the host takes it, however slowly.
func TestOutputWaitSlow(t *testing.T) {
	s, process, host := outputPipes(t)
	const total = 512 << 10
	written := make(chan struct{})
	go func() {
		process.Write(bytes.Repeat([]byte("x"), total))
		process.Close()
		close(written)
	}()
	var got atomic.Int64
	read := make(chan struct{})
	go func() {
		defer close(read)
		for buf := make([]byte, 8<<10); got.Load() < total; {
			n, err := host.Read(buf)
			got.Add(int64(n))
			if err != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	<-written
	s.wait(time.Millisecond)
	// The host has all but what the port, a pipe here, holds, and a read
	// not counted yet.
	if n := got.Load(); n < total-72<<10 {
		t.Errorf("the wait ended with the host having taken %d of %d bytes", n, total)
	}
	<-read
	if n := got.Load(); n != total {
		t.Errorf("the host got %d of %d bytes", n, total)
	}
}

// TestOutputWaitOpen checks that an output that a process left behind keeps
// open is waited for no longer than the limit, and that what was written to
// it before is passed on all the same, however long the host takes nothing.
func TestOutputWaitOpen(t *testing.T) {
	s, process, host := outputPipes(t)
	if _, err := io.WriteString(process, "the last words"); err != nil {
		t.Fatal(err)
	}
	begun := time.Now()
	if s.wait(50 * time.Millisecond) {
		t.Error("an output still open is reported as ended")
	}
	if took := time.Since(begun); took < 50*time.Millisecond || took > 5*time.Second {
		t.Errorf("waited %v", took)
	}
	buf := make([]byte, 64)
	if n, err := host.Read(buf); err != nil || string(buf[:n]) != "the last words" {
		t.Errorf("the host got %q, %v", buf[:n], err)
	}

	go process.Write(bytes.Repeat([]byte("y"), 1<<20))
	waited := make(chan bool)
	go func() {
		time.Sleep(50 * time.Millisecond) // the pipes are full
		waited <- s.wait(10 * time.Millisecond)
	}()
	select {
	case <-waited:
		t.Fatal("did not wait for a host that took nothing")
	case <-time.After(300 * time.Millisecond):
	}
	go io.Copy(io.Discard, host)
	select {
	case ended := <-waited:
		if ended {
			t.Error("the second wait: an output still open is reported as ended")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("what was owed has been passed on, and is still waited for")
	}
}

// TestOutputDropped checks that a port that fails loses the output, but
// holds up neither the process nor the wait.
func TestOutputDropped(t *testing.T) {
	s, process, host := outputPipes(t)
	host.Close()
	if _, err := process.Write(bytes.Repeat([]byte("z"), 1<<20)); err != nil {
		t.Fatal(err)
	}
	process.Close()
	if !s.wait(5 * time.Second) {
		t.Error("the output did not end")
	}
}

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
	s, err := newStdio(&guestspec.Spec{TTY: true}, map[string]*os.File{guestspec.PortStdout: port}, uint32(os.Getuid()))
	if err != nil {
		t.Skipf("no terminal here: %v", err)
	}
	s.started(nil)
	for _, line := range []string{"one", "two", "three"} {
		f, err := os.OpenFile(s.child[1].Name(), os.O_WRONLY|syscall.O_NOCTTY, 0)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, line)
		f.Close()
		time.Sleep(20 * time.Millisecond)
	}
	if !s.wait(5 * time.Second) {
		t.Error("the output did not end once the process had")
	}
	port.Close()
	if got, _ := io.ReadAll(host); string(got) != "onetwothree" {
		t.Errorf("the host got %q", got)
	}
}
