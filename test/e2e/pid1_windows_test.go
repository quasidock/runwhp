//go:build windows

package e2e

import (
	"strings"
	"testing"
	"time"
)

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
