//go:build windows

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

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

var procNtResumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

// jailedCommand runs cmd in a job of its own that kills everything in it
// when closed and lets nothing leave it, as some ssh servers and CI
// runners make, and returns the job's close.
func jailedCommand(t *testing.T, cmd *exec.Cmd) (closeJob func()) {
	t.Helper()
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		t.Fatal(err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		cmd.Process.Kill()
		t.Fatal(err)
	}
	if r, _, _ := procNtResumeProcess.Call(uintptr(h)); r != 0 {
		t.Fatalf("NtResumeProcess: %#x", r)
	}
	var once sync.Once
	closeJob = func() { once.Do(func() { windows.CloseHandle(job) }) }
	t.Cleanup(closeJob)
	return closeJob
}

// parentOf is the pid of process pid's parent.
func parentOf(t *testing.T, pid int) int {
	t.Helper()
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if int(e.ProcessID) == pid {
			return int(e.ParentProcessID)
		}
	}
	t.Fatalf("no process %d", pid)
	return 0
}

// TestDaemonStartsBackground checks that, while the daemon runs, the
// runwhps a command starts in the background are the daemon's, and so
// outlive a job that kills what is in it as it closes; and that without
// it they do not.
func TestDaemonStartsBackground(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	img := mirrored(t, alpine)
	s.ok("pull", img)
	daemon := s.startDaemon()

	runJailed := func(env []string, args ...string) (result, func()) {
		cmd := command(t, args...)
		cmd.Env = append(append(cmd.Env, "RUNWHP_ROOT="+s.root), env...)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		closeJob := jailedCommand(t, cmd)
		err := cmd.Wait()
		return result{stdout.String(), stderr.String(), exitCode(err)}, closeJob
	}

	r, closeJob := runJailed(nil, "run", "-d", "--name", "kept", img, "sleep", "3600")
	if r.code != 0 || strings.Contains(r.stderr, "warning") {
		t.Fatalf("run -d in a job: %+v", r)
	}
	st := s.waitStatus("kept", "running", 10*time.Second)
	if p := parentOf(t, st.Pid); p != daemon.Process.Pid {
		t.Errorf("the container's runwhp %d is %d's, not the daemon's, %d", st.Pid, p, daemon.Process.Pid)
	}
	closeJob()
	time.Sleep(time.Second)
	if st := s.state("kept"); st.Status != "running" {
		t.Errorf("the container ended with the job: %+v", st)
	}
	// Output to a file it was given still reaches the file.
	out := filepath.Join(t.TempDir(), "out.txt")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	cmd := command(t, "run", "-d", "--name", "to-file", img, "echo", "to the file")
	cmd.Env, cmd.Stdout = append(cmd.Env, "RUNWHP_ROOT="+s.root), f
	err = cmd.Run()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	s.waitStatus("to-file", "stopped", 10*time.Second)
	if data, _ := os.ReadFile(out); !strings.Contains(string(data), "to the file") {
		t.Errorf("the file holds %q", data)
	}

	// The Engine API's server too.
	r, closeJob = runJailed(nil, "docker-api", "start")
	if r.code != 0 {
		t.Fatalf("docker-api start in a job: %+v", r)
	}
	t.Cleanup(func() { s.cli("", "docker-api", "stop") })
	closeJob()
	time.Sleep(time.Second)
	if r := s.cli("", "docker-api", "status"); r.code != 0 {
		t.Errorf("the API ended with the job: %+v", r)
	}
	s.ok("docker-api", "stop")

	// Without the daemon, what is started in a job ends with it.
	r, closeJob = runJailed([]string{"RUNWHP_DAEMON=0"}, "run", "-d", "--name", "jailed", img, "sleep", "3600")
	if r.code != 0 || !strings.Contains(r.stderr, "daemon enable") {
		t.Fatalf("run -d in a job, without the daemon: %+v", r)
	}
	closeJob()
	s.waitStatus("jailed", "stopped", 10*time.Second)
}

// TestDaemonEnable registers the daemon's scheduled task for a store of
// the test's own, as you log on, which needs no administrator, checks
// that the task's daemon starts what runs in the background and the
// Engine API, and removes the task. It registers a real scheduled task,
// so it runs only with RUNWHP_E2E_DAEMON_TASK=1; with =s4u it registers
// the task that outlives a logoff, which UAC asks consent for.
func TestDaemonEnable(t *testing.T) {
	mode := os.Getenv("RUNWHP_E2E_DAEMON_TASK")
	if mode == "" {
		t.Skip("registers a scheduled task: set RUNWHP_E2E_DAEMON_TASK=1, or s4u")
	}
	s := newOwnStore(t)
	img := mirrored(t, alpine)
	s.ok("pull", img)
	args := []string{"daemon", "enable", "--docker-api"}
	wantLogon := "batch"
	if mode != "s4u" {
		args, wantLogon = append(args, "--logon-only"), "interactive"
	}
	t.Cleanup(func() {
		if r := s.cli("", "daemon", "disable"); r.code != 0 {
			t.Errorf("disable: %+v", r)
		}
		s.cli("", "docker-api", "stop")
	})
	r := s.ok(args...)
	if !strings.Contains(r.stdout, `\runwhp\daemon-`) || !strings.Contains(r.stdout, "Engine API") {
		t.Errorf("enable: %+v", r)
	}
	st := s.ok("daemon", "status").stdout
	if !strings.Contains(st, wantLogon+" logon") {
		t.Errorf("status: %s", st)
	}
	var daemon struct{ Pid int }
	if m := regexp.MustCompile(`process +(\d+),`).FindStringSubmatch(st); m != nil {
		daemon.Pid, _ = strconv.Atoi(m[1])
	} else {
		t.Fatalf("status names no process: %s", st)
	}
	if r := s.cli("", "docker-api", "status"); r.code != 0 {
		t.Errorf("the daemon did not start the API: %+v", r)
	}
	s.ok("run", "-d", "--name", "by-task", img, "sleep", "3600")
	c := s.waitStatus("by-task", "running", 10*time.Second)
	if parentOf(t, c.Pid) != daemon.Pid {
		t.Errorf("the container's runwhp %d is %d's, not the task's daemon %d", c.Pid, parentOf(t, c.Pid), daemon.Pid)
	}
	var session uint32
	windows.ProcessIdToSessionId(uint32(c.Pid), &session)
	if mode == "s4u" && session != 0 {
		t.Errorf("the container's runwhp is in session %d", session)
	}

	if r := s.ok("daemon", "disable"); !strings.Contains(r.stdout, "containers keep running") {
		t.Errorf("disable: %+v", r)
	}
	if r := s.cli("", "daemon", "status"); r.code != 3 || !strings.Contains(r.stdout, "none:") {
		t.Errorf("status after disable: %+v", r)
	}
	if st := s.state("by-task"); st.Status != "running" {
		t.Errorf("after disable: %+v", st)
	}
}
