//go:build windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/ext4"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procFindWindowExW            = user32.NewProc("FindWindowExW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procSendMessageW             = user32.NewProc("SendMessageW")
)

// sessionWindow is the window through which Windows tells the runwhp pid
// that its session ends, once it has one.
func sessionWindow(t *testing.T, pid int) uintptr {
	t.Helper()
	class, _ := windows.UTF16PtrFromString("runwhp-container")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		for h := uintptr(0); ; {
			h, _, _ = procFindWindowExW.Call(0, h, uintptr(unsafe.Pointer(class)), 0)
			if h == 0 {
				break
			}
			var owner uint32
			procGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&owner)))
			if int(owner) == pid {
				return h
			}
		}
	}
	t.Fatalf("process %d made no window", pid)
	return 0
}

// TestEndSession sends one container's runwhp what Windows sends it as a user
// signs out: every container of the store stops with its own signal and exit
// code, the volume they share is left clean by its server, and the daemon
// starts them again as their policies say. A shutdown that is cancelled
// changes nothing.
func TestEndSession(t *testing.T) {
	parallel(t)
	const queryEndSession, endSession, logoff = 0x11, 0x16, 0x80000000
	s := newOwnStore(t)
	img := mirrored(t, alpine)
	s.ok("volume", "create", "--opt", "shared=true", "both")
	bg := func(name, policy, onTerm string, more ...string) {
		args := append([]string{"run", "-d", "--name", name, "--restart", policy, "-v", "both:/both"}, more...)
		s.ok(append(args, img, "sh", "-c", "trap '"+onTerm+"' TERM; echo up; while :; do sleep 0.1; done")...)
	}
	bg("one", "unless-stopped", "echo one >> /both/log; exit 3")
	bg("two", "always", "sleep 1; echo two >> /both/log; exit 4")
	bg("deaf", "no", "", "--stop-timeout", "1")
	s.ok("run", "-d", "--name", "gone", "--rm", "--init", img, "sleep", "1000")
	s.ok("create", "--name", "made", "--restart", "always", img, "true")
	for _, name := range []string{"one", "two", "deaf"} {
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(s.ok("logs", name).stdout, "up"); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s never came up", name)
			}
		}
	}

	w := sessionWindow(t, s.state("one").Pid)
	if r, _, _ := procSendMessageW.Call(w, queryEndSession, 0, logoff); r != 1 {
		t.Errorf("WM_QUERYENDSESSION: %d", r)
	}
	procSendMessageW.Call(w, endSession, 0, logoff)
	time.Sleep(300 * time.Millisecond)
	if st := s.state("one"); st.Status != "running" {
		t.Fatalf("after a cancelled shutdown: %+v", st)
	}

	procSendMessageW.Call(w, queryEndSession, 0, logoff)
	start := time.Now()
	procSendMessageW.Call(w, endSession, 1, logoff)
	t.Logf("WM_ENDSESSION returned after %v", time.Since(start).Round(time.Millisecond))
	for name, code := range map[string]int{"one": 3, "two": 4, "deaf": 137} {
		if st := s.state(name); st.Status != "stopped" || st.ExitCode == nil || *st.ExitCode != code || st.Error != "" {
			t.Errorf("%s: %+v, exit code %v", name, st, st.ExitCode)
		}
	}
	if st := s.state("made"); st.Status != "stopped" {
		t.Errorf("made: %+v", st)
	}
	f, err := os.Open(filepath.Join(s.root, "volumes", "both", "disk.ext4"))
	if err != nil {
		t.Fatalf("the volume's disk, after its server stopped: %v", err)
	}
	st, err := ext4.ReadState(f)
	f.Close()
	if err != nil || !st.Clean {
		t.Errorf("the volume is left %+v, %v", st, err)
	}
	if log, _ := os.ReadFile(filepath.Join(s.root, "volumes", "both", "server.log")); !strings.Contains(string(log), "asked to stop") {
		t.Errorf("the volume's server:\n%s", log)
	}
	if r := s.cli("", "state", "gone"); r.code == 0 {
		t.Errorf("a --rm container is left: %s", r.stdout)
	}

	s.startDaemon()
	s.waitStatus("one", "running", 30*time.Second)
	s.waitStatus("two", "running", 30*time.Second)
	for _, name := range []string{"deaf", "made"} {
		if st := s.state(name); st.Status != "stopped" {
			t.Errorf("%s was started: %+v", name, st)
		}
	}
	if r := s.ok("exec", "one", "cat", "/both/log"); r.stdout != "one\ntwo\n" {
		t.Errorf("the volume holds %q", r.stdout)
	}
}
