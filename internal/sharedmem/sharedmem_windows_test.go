//go:build windows

package sharedmem

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"golang.org/x/sys/windows"
)

const sharedChild = "RUNWHP_TEST_SHARED_CHILD"

// TestSharedMemory shares memory with another process, given a handle of
// its own as a container's runwhp is: each sees what the other writes, in
// parts the other committed too.
func TestSharedMemory(t *testing.T) {
	const size = 2 * Align
	if os.Getenv(sharedChild) != "" {
		var h [1]uint64
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 20))
		if err != nil {
			t.Fatal(err)
		}
		if h[0], err = strconv.ParseUint(string(bytes.TrimSpace(b)), 10, 64); err != nil {
			t.Fatal(err)
		}
		m, err := Open(windows.Handle(h[0]), 0, size)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		from, err := m.Bytes(0, 5)
		if err != nil || string(from) != "hello" {
			t.Fatalf("read %q, %v", from, err)
		}
		to, err := m.Bytes(size-4096, 4096)
		if err != nil {
			t.Fatal(err)
		}
		copy(to, "world")
		return
	}
	m, err := New(size)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	b, err := m.Bytes(0, 5)
	if err != nil {
		t.Fatal(err)
	}
	copy(b, "hello")

	cmd := exec.Command(os.Args[0], "-test.run=^TestSharedMemory$")
	cmd.Env = append(os.Environ(), sharedChild+"=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(p)
	theirs, err := m.Give(p)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(in, strconv.FormatUint(uint64(theirs), 10))
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the other process: %v\n%s", err, out.Bytes())
	}
	if b, err = m.Bytes(size-4096, 5); err != nil || string(b) != "world" {
		t.Errorf("read %q, %v; want what the other process wrote", b, err)
	}
	if err := m.Close(); err != nil {
		t.Error(err)
	}
	if _, err := m.Give(windows.CurrentProcess()); err != ErrClosed {
		t.Errorf("a handle to memory that was closed: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Errorf("a second Close: %v", err)
	}
}

func TestSharedMemoryBounds(t *testing.T) {
	if _, err := New(Align + 4096); err == nil {
		t.Error("a size that is not a multiple of Align was taken")
	}
	m, err := New(Align)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, c := range [][2]uint64{{Align, 1}, {0, Align + 1}, {4096, ^uint64(0)}, {^uint64(0), 1}} {
		if _, err := m.Bytes(c[0], c[1]); err == nil {
			t.Errorf("%#x bytes at %#x were given", c[1], c[0])
		}
	}
	if b, err := m.Bytes(Align, 0); err != nil || len(b) != 0 {
		t.Errorf("no bytes at the end: %v, %v", b, err)
	}
}
