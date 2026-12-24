//go:build windows

package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A runwhp hung once in iteration 36's matrix, in ExitProcess, with its
// container gone: no one could end it, not even TerminateProcess, so the
// test waiting on it waited for the binary's whole timeout, with nothing
// to say why. The commands the tests run most are guarded: one that has
// not ended within cmdTimeout fails its test, with what it wrote so far,
// and leaves a minidump of itself in out/e2e-hangs.

// cmdTimeout is RUNWHP_E2E_CMD_TIMEOUT, a duration, or 10 minutes.
var cmdTimeout = func() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("RUNWHP_E2E_CMD_TIMEOUT")); err == nil && d > 0 {
		return d
	}
	return 10 * time.Minute
}()

// errHung is what a guarded command returns once its test has given up on
// it.
var errHung = errors.New("still running; given up on")

// slowCommand is how long a command takes for its test to say so: a test
// that passes late leaves nothing else to tell what it waited for.
const slowCommand = 20 * time.Second

func tellSlow(t *testing.T, cmd *exec.Cmd, start time.Time) {
	t.Helper()
	if d := time.Since(start); d > slowCommand {
		said := ""
		if lb, ok := cmd.Stderr.(*lockedBuffer); ok {
			said = lb.String()
		}
		t.Logf("slow: %q took %v, from %s; errors: %q", cmd.Args[1:], d.Round(100*time.Millisecond), start.Format("15:04:05.0"), said[max(0, len(said)-2000):])
	}
}

// runGuarded runs cmd as cmd.Run does, unless it runs for longer than
// cmdTimeout: then it reports the process, fails the test and returns
// errHung, leaving the process and a goroutine waiting on it behind.
func runGuarded(t *testing.T, cmd *exec.Cmd) error {
	t.Helper()
	defer tellSlow(t, cmd, time.Now())
	err, report := guard(cmd, cmdTimeout, t.Name())
	if report != "" {
		t.Errorf("%s", report)
	}
	return err
}

// guard is runGuarded, returning its report rather than failing a test.
func guard(cmd *exec.Cmd, limit time.Duration, name string) (error, string) {
	var outs []*lockedBuffer
	for _, w := range []*io.Writer{&cmd.Stdout, &cmd.Stderr} {
		if b, ok := (*w).(*bytes.Buffer); ok {
			lb := &lockedBuffer{b: b}
			*w = lb
			outs = append(outs, lb)
		}
	}
	if err := cmd.Start(); err != nil {
		return err, ""
	}
	return waitLimited(cmd, limit, name, outs)
}

// waitGuarded waits for cmd, started already, as cmd.Wait does, unless it
// runs for longer than cmdTimeout: then it reports the process, fails the
// test and returns errHung, as runGuarded does.
func waitGuarded(t *testing.T, cmd *exec.Cmd) error {
	t.Helper()
	defer tellSlow(t, cmd, time.Now())
	err, report := waitLimited(cmd, cmdTimeout, t.Name(), nil)
	if report != "" {
		t.Errorf("%s", report)
	}
	return err
}

// waitLimited is guard's wait, with the buffers it reports.
func waitLimited(cmd *exec.Cmd, limit time.Duration, name string, outs []*lockedBuffer) (error, string) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err, ""
	case <-timer.C:
	}
	pid := cmd.Process.Pid
	var r strings.Builder
	fmt.Fprintf(&r, "%q, pid %d, still running after %v", cmd.Args, pid, limit)
	fmt.Fprintf(&r, "; %s", describeProcess(pid))
	fmt.Fprintf(&r, "; %s", dumpProcess(pid, name))
	cmd.Process.Kill()
	select {
	case <-done:
		r.WriteString("; killed")
	case <-time.After(10 * time.Second):
		r.WriteString("; could not be killed")
	}
	for i, lb := range outs {
		fmt.Fprintf(&r, "\n%s so far: %q", []string{"output", "errors"}[i], lb.String())
	}
	return errHung, r.String()
}

// lockedBuffer is a bytes.Buffer that the process's output goes to and
// a test can read meanwhile.
type lockedBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// describeProcess counts the threads and handles of process pid.
func describeProcess(pid int) string {
	var s []string
	if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)); err == nil {
		var n uint32
		if r, _, err := procGetProcessHandleCount.Call(uintptr(h), uintptr(unsafe.Pointer(&n))); r != 0 {
			s = append(s, fmt.Sprintf("%d handles", n))
		} else {
			s = append(s, fmt.Sprintf("handle count: %v", err))
		}
		var code uint32
		if windows.GetExitCodeProcess(h, &code) == nil && code != 259 { // STILL_ACTIVE
			s = append(s, fmt.Sprintf("exit code %d set", code))
		}
		windows.CloseHandle(h)
	} else {
		s = append(s, fmt.Sprintf("opening it: %v", err))
	}
	if snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0); err == nil {
		threads := 0
		te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
		for err := windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
			if te.OwnerProcessID == uint32(pid) {
				threads++
			}
		}
		windows.CloseHandle(snap)
		s = append(s, fmt.Sprintf("%d threads", threads))
	}
	return strings.Join(s, ", ")
}

// procGetProcessHandleCount is restart_windows_test.go's.
var procMiniDumpWriteDump = windows.NewLazySystemDLL("dbghelp.dll").NewProc("MiniDumpWriteDump")

const (
	miniDumpWithHandleData        = 0x4
	miniDumpWithUnloadedModules   = 0x20
	miniDumpWithProcessThreadData = 0x100
	miniDumpWithThreadInfo        = 0x1000
)

// hangDir is where dumps of hung processes go.
var hangDir = filepath.Join("..", "..", "out", "e2e-hangs")

// dumpProcess writes a minidump of process pid, its threads' stacks and
// handles but not the rest of its memory, which holds its guest's.
// MiniDumpWriteDump suspends the process's threads to read them, and may
// itself wait on what holds the process up: it is given 30 s.
func dumpProcess(pid int, name string) string {
	if err := os.MkdirAll(hangDir, 0o755); err != nil {
		return fmt.Sprintf("no dump: %v", err)
	}
	path, _ := filepath.Abs(filepath.Join(hangDir, fmt.Sprintf("%s-%d-%s.dmp",
		strings.NewReplacer("/", "_", "\\", "_").Replace(name), pid, time.Now().Format("150405"))))
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ|windows.PROCESS_DUP_HANDLE, false, uint32(pid))
	if err != nil {
		return fmt.Sprintf("no dump: opening the process: %v", err)
	}
	f, err := os.Create(path)
	if err != nil {
		windows.CloseHandle(h)
		return fmt.Sprintf("no dump: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		defer windows.CloseHandle(h)
		defer f.Close()
		r, _, err := procMiniDumpWriteDump.Call(uintptr(h), uintptr(pid), f.Fd(),
			miniDumpWithHandleData|miniDumpWithUnloadedModules|miniDumpWithProcessThreadData|miniDumpWithThreadInfo, 0, 0, 0)
		if r == 0 {
			done <- err
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Sprintf("no dump: %v", err)
		}
		return "dump " + path
	case <-time.After(30 * time.Second):
		return "dump " + path + " still being written after 30 s"
	}
}

// TestHarnessGuard has a command run past its limit, which the guard must
// report, with a dump, rather than wait for.
func TestHarnessGuard(t *testing.T) {
	cmd := exec.Command("ping", "-n", "30", "127.0.0.1")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	start := time.Now()
	err, report := guard(cmd, time.Second, t.Name())
	if !errors.Is(err, errHung) {
		t.Fatalf("err %v, report %q", err, report)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("gave up after %v", took)
	}
	t.Log(report)
	for _, want := range []string{"still running after 1s", "threads", "handles", "dump ", "killed", "output so far: \""} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	i := strings.Index(report, "dump ")
	path := strings.Fields(report[i+len("dump "):])[0]
	path = strings.TrimSuffix(path, ";")
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Errorf("dump %s: %v", path, err)
	} else {
		os.Remove(path)
	}
}
