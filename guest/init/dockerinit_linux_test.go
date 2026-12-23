//go:build linux

package main

import (
	"bufio"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain runs the test binary as docker-init when it is called so, as
// dockerInitCmd calls it.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == dockerInitName {
		dockerInitMain(os.Args[1:])
	}
	os.Exit(m.Run())
}

// dockerInitCmd is docker-init running script with sh.
func dockerInitCmd(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), dockerInitName)
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	return exec.Command(link, "--", "sh", "-c", script)
}

func TestDockerInitStatus(t *testing.T) {
	ownChildren(t)
	for _, c := range []struct {
		script string
		code   int
	}{
		{"true", 0},
		{"exit 7", 7},
		{"kill -TERM $$", 143},
		{"kill -9 $$", 137},
		{"exec /no/such/command", 127},
	} {
		err := dockerInitCmd(t, c.script).Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != c.code {
			t.Errorf("%s: exit %d, want %d", c.script, code, c.code)
		}
	}
	self, _ := os.Executable()
	link := filepath.Join(t.TempDir(), dockerInitName)
	os.Symlink(self, link)
	out, err := exec.Command(link, "--", "no-such-command").CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 127 || !strings.Contains(string(out), "exec no-such-command failed") {
		t.Errorf("a missing command: %v, %q", err, out)
	}
}

func TestDockerInitSignals(t *testing.T) {
	ownChildren(t)
	cmd := dockerInitCmd(t, `for s in HUP USR1 INT QUIT; do trap "echo got $s" $s; done
trap "echo got TERM; exit 3" TERM
echo ready
while :; do sleep 0.02; done`)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	next := func() string {
		got := make(chan string, 1)
		go func() {
			if lines.Scan() {
				got <- lines.Text()
			}
			close(got)
		}()
		select {
		case s := <-got:
			return s
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			t.Fatal("no line in 5 s")
			return ""
		}
	}
	if s := next(); s != "ready" {
		t.Fatalf("%q", s)
	}
	for _, s := range []syscall.Signal{syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM} {
		cmd.Process.Signal(s)
		want := "got " + unixSignalName(s)
		if got := next(); got != want {
			t.Errorf("%v: %q, want %q", s, got, want)
		}
	}
	err = cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Errorf("after TERM: %v, want exit 3", err)
	}
}

func unixSignalName(s syscall.Signal) string {
	return map[syscall.Signal]string{syscall.SIGHUP: "HUP", syscall.SIGUSR1: "USR1", syscall.SIGINT: "INT",
		syscall.SIGQUIT: "QUIT", syscall.SIGTERM: "TERM"}[s]
}

func TestDockerInitReaps(t *testing.T) {
	needNamespaces(t)
	ownChildren(t)
	// As PID 1 of a PID namespace, with a /proc of its own: the orphaned
	// sleep is its child once its parent exits, and a zombie unless it is
	// reaped.
	cmd := dockerInitCmd(t, `mount --make-rprivate / && mount -t proc proc /proc || exit 99
sh -c "sleep 0.1 &"
sleep 0.5
echo "pid1 $(cat /proc/1/comm) zombies $(cat /proc/[0-9]*/stat | awk '$3 == "Z"' | wc -l)"`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWNS}
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "pid1 "+dockerInitName+" zombies 0\n" {
		t.Errorf("%v: %q", err, out)
	}
}

// cpusAllowed is the Cpus_allowed_list line of a /proc status file.
func cpusAllowed(t *testing.T, status string) string {
	t.Helper()
	data, err := os.ReadFile(status)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(line, "Cpus_allowed_list:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Cpus_allowed_list:"))
		}
	}
	t.Fatalf("%s has no Cpus_allowed_list", status)
	return ""
}

// TestDockerInitCPUs checks that docker-init's threads, which it holds on
// one CPU while it takes every signal, get their CPUs back, and that the
// command runs on all of them.
func TestDockerInitCPUs(t *testing.T) {
	ownChildren(t)
	want := cpusAllowed(t, "/proc/self/status")
	out, err := dockerInitCmd(t, "grep Cpus_allowed_list /proc/self/status").Output()
	if err != nil || strings.Fields(string(out))[1] != want {
		t.Errorf("the command's CPUs: %v, %q, want %s", err, out, want)
	}

	c := make(chan os.Signal, 64)
	cpus := notifyAll(c)
	signal.Stop(c)
	if cpus == nil || cpus.Count() == 0 {
		t.Fatalf("notifyAll's CPUs: %v", cpus)
	}
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if got := cpusAllowed(t, "/proc/self/task/"+task.Name()+"/status"); got != want {
			t.Errorf("thread %s runs on %s, want %s", task.Name(), got, want)
		}
	}
}
