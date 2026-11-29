//go:build windows

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// stateIn is ref's state in store s.
func (s *ownStore) state(ref string) stateJSON {
	s.t.Helper()
	r := s.ok("state", ref)
	var st stateJSON
	if err := json.Unmarshal([]byte(r.stdout), &st); err != nil {
		s.t.Fatalf("state %s: %v in %q", ref, err, r.stdout)
	}
	return st
}

// waitStatus waits for ref, in store s, to be status.
func (s *ownStore) waitStatus(ref, status string, d time.Duration) stateJSON {
	s.t.Helper()
	var st stateJSON
	for deadline := time.Now().Add(d); ; time.Sleep(50 * time.Millisecond) {
		if st = s.state(ref); st.Status == status {
			return st
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("container %s is %s after %v, want %s: %+v", ref, st.Status, d, status, st)
		}
	}
}

// killRunwhp ends the runwhp running ref, in store s, as a logoff would.
func (s *ownStore) killRunwhp(ref string) {
	s.t.Helper()
	st := s.state(ref)
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(st.Pid))
	if err != nil {
		s.t.Fatalf("container %s's runwhp, process %d: %v", ref, st.Pid, err)
	}
	windows.TerminateProcess(h, 1)
	windows.WaitForSingleObject(h, 10_000)
	windows.CloseHandle(h)
	s.waitStatus(ref, "stopped", 10*time.Second)
}

// startDaemon runs runwhp daemon serve on store s until the test ends,
// and waits until it serves.
func (s *ownStore) startDaemon() *exec.Cmd {
	s.t.Helper()
	cmd := command(s.t, "daemon", "serve")
	cmd.Env = append(cmd.Env, "RUNWHP_ROOT="+s.root)
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() {
		s.cli("", "daemon", "stop")
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
		}
	})
	for deadline := time.Now().Add(10 * time.Second); s.cli("", "daemon", "status").code != 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatal("the daemon never served")
		}
	}
	return cmd
}

// TestDaemonBootRestart checks that the daemon starts, as it starts, the
// containers Docker's daemon would: always ones, even stopped by hand;
// unless-stopped and on-failure ones whose runwhp died, as a logoff ends
// it; and none else.
func TestDaemonBootRestart(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	img := mirrored(t, alpine)
	s.ok("pull", img)
	sleep := []string{img, "sleep", "3600"}
	bg := func(name, policy string, cmd ...string) {
		s.ok(append([]string{"run", "-d", "--name", name, "--restart", policy}, cmd...)...)
	}
	// Started again:
	bg("always-stopped", "always", sleep...)
	bg("unless-died", "unless-stopped", sleep...)
	bg("onfailure-died", "on-failure", sleep...)
	// Left as they are:
	bg("unless-stopped", "unless-stopped", sleep...)
	bg("onfailure-ok", "on-failure", img, "true")
	bg("onfailure-spent", "on-failure:1", img, "sh", "-c", "exit 1")
	s.ok("run", "-d", "--name", "none-died", img, "sleep", "3600")
	s.ok("create", "--name", "always-created", "--restart", "always", img, "true")

	s.ok("stop", "-t", "1", "always-stopped", "unless-stopped")
	for _, name := range []string{"unless-died", "onfailure-died", "none-died"} {
		s.killRunwhp(name)
	}
	s.waitStatus("onfailure-ok", "stopped", 30*time.Second)
	if st := s.waitStatus("onfailure-spent", "stopped", 30*time.Second); st.RestartCount != 1 {
		t.Fatalf("on-failure:1 restarted %d times", st.RestartCount)
	}
	// A created container's VM is booted, and ends with its runwhp.
	s.killRunwhp("always-created")

	s.startDaemon()
	for _, name := range []string{"always-stopped", "unless-died", "onfailure-died"} {
		st := s.waitStatus(name, "running", 30*time.Second)
		if st.RestartCount != 0 {
			t.Errorf("%s: restart count %d after a start", name, st.RestartCount)
		}
	}
	for _, name := range []string{"unless-stopped", "onfailure-ok", "onfailure-spent", "none-died", "always-created"} {
		if st := s.state(name); st.Status != "stopped" {
			t.Errorf("%s was started: %+v", name, st)
		}
	}
	data, _ := os.ReadFile(filepath.Join(s.root, "daemon", "daemon.log"))
	if n := strings.Count(string(data), "started container"); n != 3 {
		t.Errorf("the log says %d started:\n%s", n, data)
	}

	// Containers outlive the daemon.
	if r := s.ok("daemon", "stop"); !strings.Contains(r.stdout, "containers keep running") {
		t.Errorf("stop: %+v", r)
	}
	if r := s.cli("", "daemon", "status"); r.code != 3 {
		t.Errorf("status after stop: %+v", r)
	}
	time.Sleep(500 * time.Millisecond)
	if st := s.state("always-stopped"); st.Status != "running" {
		t.Errorf("after the daemon stopped: %+v", st)
	}
	// A second daemon starts nothing already running.
	s.startDaemon()
	time.Sleep(time.Second)
	data, _ = os.ReadFile(filepath.Join(s.root, "daemon", "daemon.log"))
	if n := strings.Count(string(data), "started container"); n != 3 {
		t.Errorf("a second daemon started more:\n%s", data)
	}
}
