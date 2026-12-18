//go:build windows

package e2e

import (
	"strings"
	"testing"
	"time"
)

// TestPID1 checks that a container's process is PID 1 of a PID namespace
// of its own, as Docker's is: its ps and an exec's see only the
// container's processes, a member's only its own, and a build step's
// shell is PID 1 too. PID 1 keeps the kernel's rules: a signal it has no
// handler for does nothing, so stop waits out the timeout and kills it.
func TestPID1(t *testing.T) {
	parallel(t)
	expect(t, run(t, alpine, "sh", "-c", "echo $$; ps -o pid,comm"), "1\nPID   COMMAND\n    1 ps\n", 0)

	host := running(t)
	if r := cli(t, "exec", host, "ps", "-o", "pid,comm"); r.code != 0 || !strings.HasPrefix(r.stdout, "PID   COMMAND\n    1 sleep\n") || strings.Count(r.stdout, "\n") != 3 {
		t.Errorf("exec's ps: %+v", r)
	}
	// From an exec, PID 1 ignores even SIGKILL, as the kernel has it.
	expect(t, cli(t, "exec", host, "kill", "-9", "1"), "", 0)
	time.Sleep(300 * time.Millisecond)
	expect(t, cli(t, "exec", host, "cat", "/proc/1/comm"), "sleep\n", 0)

	// A member is PID 1 of its own, and its host does not see it.
	expect(t, run(t, "--network", "container:"+host, alpine, "sh", "-c", "echo $$; ps -o pid,comm"), "1\nPID   COMMAND\n    1 ps\n", 0)
	detached(t, "--name", newName(t), "--network", "container:"+host, alpine, "sleep", "601")
	if r := cli(t, "exec", host, "ps", "-o", "args"); r.code != 0 || strings.Contains(r.stdout, "601") {
		t.Errorf("the host's ps, with a member: %+v", r)
	}

	// stop of a PID 1 with no handler takes the timeout, then SIGKILL.
	start := time.Now()
	expect(t, cli(t, "stop", "-t", "1", host), host+"\n", 0)
	if d := time.Since(start); d < 900*time.Millisecond || d > 5*time.Second {
		t.Errorf("stop -t 1 of sleep took %v", d)
	}
	expect(t, cli(t, "wait", host), "137\n", 0)
	// One that handles SIGTERM ends at once.
	trapped := newName(t)
	detached(t, "--name", trapped, alpine, "sh", "-c", "trap 'exit 5' TERM; echo ready; while :; do sleep 0.1; done")
	waitLog(t, trapped, "ready")
	start = time.Now()
	cli(t, "stop", trapped)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("stop of a trapping PID 1 took %v", d)
	}
	expect(t, cli(t, "wait", trapped), "5\n", 0)

	// A build step's shell.
	s := newOwnStore(t)
	dir := buildDir(t, map[string]string{"Dockerfile": "FROM " + mirrored(t, alpine) + "\nRUN echo $$ > /pid\n"})
	s.ok("build", "-t", "pid1:1", dir)
	expect(t, s.ok("run", "--rm", "pid1:1", "cat", "/pid"), "1\n", 0)
}

// TestInit checks --init as Docker's: a docker-init at /sbin/docker-init
// is PID 1, runs the command, passes it signals, reaps what is left to it
// and exits as the command does, 128 and the signal's number for a signal.
func TestInit(t *testing.T) {
	parallel(t)
	expect(t, run(t, "--init", alpine, "sh", "-c", `cat /proc/1/comm; tr '\0' ' ' < /proc/1/cmdline; echo; [ $$ != 1 ] && echo child`),
		"docker-init\n/sbin/docker-init -- sh -c cat /proc/1/comm; tr '\\0' ' ' < /proc/1/cmdline; echo; [ $$ != 1 ] && echo child \nchild\n", 0)
	for script, code := range map[string]int{"exit 7": 7, "kill -TERM $$": 143, "kill -9 $$": 137} {
		if r := run(t, "--init", alpine, "sh", "-c", script); r.code != code {
			t.Errorf("--init sh -c %q: %+v, want exit %d", script, r, code)
		}
	}
	// The orphan is reaped, not left a zombie.
	expect(t, run(t, "--init", alpine, "sh", "-c", `sh -c "sleep 0.2 &"; sleep 1; ps -o stat= | grep -c Z`), "0\n", 1)
	// Read-only, with a user of its own.
	expect(t, run(t, "--init", "--read-only", "-u", "1000", alpine, "sh", "-c", "id -u; cat /proc/1/comm"), "1000\ndocker-init\n", 0)

	// The signals reach the command, and stop's ends it at once.
	name := newName(t)
	detached(t, "--name", name, "--init", alpine, "sh", "-c",
		`for s in HUP USR1 INT QUIT; do trap "echo got $s" $s; done; trap "echo got TERM; exit 3" TERM; echo ready; while :; do sleep 0.1; done`)
	waitLog(t, name, "ready")
	for _, s := range []string{"HUP", "USR1", "INT", "QUIT"} {
		if r := cli(t, "kill", name, s); r.code != 0 {
			t.Fatalf("kill %s: %+v", s, r)
		}
		waitLog(t, name, "got "+s)
	}
	start := time.Now()
	cli(t, "stop", name)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("stop took %v", d)
	}
	expect(t, cli(t, "wait", name), "3\n", 0)

	// A command that handles no SIGTERM ends of it, as PID 1 would not.
	sleeper := newName(t)
	detached(t, "--name", sleeper, "--init", alpine, "sleep", "600")
	start = time.Now()
	cli(t, "stop", sleeper)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("stop of sleep took %v", d)
	}
	expect(t, cli(t, "wait", sleeper), "143\n", 0)
}

// TestInitClients checks --init through the docker CLI, as HostConfig.Init,
// which inspect gives back as Docker does, and compose's init: true.
func TestInitClients(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	if out := d.dok("run", "--rm", "--init", img, "cat", "/proc/1/comm"); out != "docker-init\n" {
		t.Errorf("docker run --init: %q", out)
	}
	d.dok("create", "--name", "i1", "--init", img, "true")
	d.dok("create", "--name", "i0", img, "true")
	if out := d.dok("inspect", "-f", "{{json .HostConfig.Init}}", "i1", "i0"); out != "true\nnull\n" {
		t.Errorf("HostConfig.Init: %q, want true and null", out)
	}
	if r := d.docker1("run", "--rm", "--init", img, "true"); strings.Contains(r.stderr, "WARNING") {
		t.Errorf("warned of --init: %q", r.stderr)
	}

	p := newComposeProject(t, newOwnStore(t), map[string]string{"compose.yaml": composeFile(t, `services:
  a: {image: "%ALPINE%", init: true, command: [sleep, "600"]}
`)})
	r := p.ok("up", "-d")
	if strings.Contains(r.stderr, "init") {
		t.Errorf("up warned of init: %q", r.stderr)
	}
	expect(t, p.ok("exec", "-T", "a", "cat", "/proc/1/comm"), "docker-init\n", 0)
	start := time.Now()
	p.ok("stop", "a")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("stop took %v", d)
	}
}

// kindNode is kind v0.33.0's default node image: kind's entrypoint, then
// systemd as PID 1.
const kindNode = "kindest/node:v1.37.0"

// TestSystemdBoot runs kind's node image as kind starts one: privileged,
// with a terminal, tmpfs on /tmp and /run, an anonymous /var and
// /lib/modules bound. The entrypoint remounts /sys read-only and makes /
// shared; systemd, PID 1, boots to multi-user.target and says so on
// /dev/console, which kind waits for in the log. stop sends the image's
// stop signal, SIGRTMIN+3, on which systemd shuts down promptly.
func TestSystemdBoot(t *testing.T) {
	parallel(t)
	image := mirrored(t, kindNode)
	name := newName(t)
	detached(t, "--name", name, "--privileged", "-t", "--tmpfs", "/tmp", "--tmpfs", "/run",
		"-v", "/var", "-v", "/lib/modules:/lib/modules:ro", image)
	waitLogLong(t, name, "Multi-User System", time.Minute)
	expect(t, cli(t, "exec", name, "cat", "/proc/1/comm"), "systemd\n", 0)
	if r := cli(t, "exec", name, "systemctl", "is-system-running", "--wait"); r.stdout != "running\n" {
		failed := cli(t, "exec", name, "systemctl", "--failed", "--no-legend")
		t.Errorf("systemctl is-system-running: %+v; failed units: %s", r, failed.stdout)
	}
	start := time.Now()
	if r := cli(t, "stop", name); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("stop took %v", d)
	}
}

// linuxserverBase is a linuxserver.io base image: s6-overlay's /init is
// its entrypoint.
const linuxserverBase = "ghcr.io/linuxserver/baseimage-alpine:3.24"

// TestS6Overlay runs a linuxserver.io base image: s6-overlay's /init, PID
// 1, runs the image's init scripts and supervises its services, a command
// runs under it with its status as the container's, and stop's SIGTERM
// brings it down in order, promptly.
func TestS6Overlay(t *testing.T) {
	parallel(t)
	image := mirrored(t, linuxserverBase)
	if r := run(t, image, "sh", "-c", "echo pid1 is $(cat /proc/1/comm); exit 3"); r.code != 3 || !strings.Contains(r.stdout, "pid1 is s6-svscan\n") {
		t.Errorf("a command under s6-overlay: %+v", r)
	}
	name := newName(t)
	detached(t, "--name", name, image)
	waitLogLong(t, name, "[ls.io-init] done.", time.Minute)
	// s6-overlay's shutdown takes some 3 s of its own: Docker 29's stop of
	// this image took 3.4 s, and runwhp's takes 3.2, 5.2 in a busy run on
	// 16 vCPUs. What counts is that s6 ends the container itself, with 0,
	// before stop's 10 s run out and SIGKILL ended it with 137.
	start := time.Now()
	if r := cli(t, "stop", name); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	if d := time.Since(start); d > 9*time.Second {
		t.Errorf("stop took %v", d)
	}
	expect(t, cli(t, "wait", name), "0\n", 0)
}

// waitLogLong is waitLog for a log that may take longer than its 15 s, as
// a system's boot in a busy test run may.
func waitLogLong(t *testing.T, ref, want string, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); ; time.Sleep(200 * time.Millisecond) {
		r := cli(t, "logs", ref)
		if strings.Contains(r.stdout, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("logs of %s never held %q in %v: %+v", ref, want, d, r)
		}
	}
}
