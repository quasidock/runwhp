//go:build windows

package e2e

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// runWithin is run with a deadline, for containers that might stop their VM
// in a way runwhp would not notice: past it, runwhp is killed and the test
// fails.
func runWithin(t *testing.T, limit time.Duration, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, runwhp(t), runArgs(args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("still running after %v; stdout %q, stderr %q", limit, stdout.String(), stderr.String())
	}
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// capSysBoot reports, from a container, whether CAP_SYS_BOOT (bit 22) is
// in its shell's bounding set.
const capSysBoot = `echo bounding $(( 0x$(awk '/^CapBnd/{print $2}' /proc/self/status) >> 22 & 1 ))`

// TestNoReboot checks that the container cannot reset, halt or power off
// its VM itself, as a Docker container cannot: it lacks CAP_SYS_BOOT, and
// each fails with EPERM while the container carries on.
func TestNoReboot(t *testing.T) {
	parallel(t)
	script := `
for c in 'reboot -f' 'halt -f' 'poweroff -f'; do
	out=$($c 2>&1); echo "$c: $? $out"
done
` + capSysBoot + `
exit 3`
	r := runWithin(t, 30*time.Second, alpine, "sh", "-c", script)
	if r.code != 3 {
		t.Errorf("exit %d, want the container's own 3; stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	for _, c := range []string{"reboot -f", "halt -f", "poweroff -f"} {
		if !strings.Contains(r.stdout, c+": 1 ") || !strings.Contains(r.stdout, "not permitted") {
			t.Errorf("%s did not fail with EPERM:\n%s", c, r.stdout)
		}
	}
	if !strings.Contains(r.stdout, "bounding 0\n") {
		t.Errorf("the container has CAP_SYS_BOOT:\n%s", r.stdout)
	}

	// Nor does a process runwhp exec starts.
	name := running(t)
	expect(t, execIn(t, name, "sh", "-c", capSysBoot), "bounding 0\n", 0)
}

// TestSysBoot checks that a container given CAP_SYS_BOOT, or privileged,
// ends with Docker's status when it reboots, halts or powers off: its PID
// 1 is killed as if by SIGHUP for a reboot and by SIGINT otherwise, and
// the VM, with the other containers in it, carries on.
func TestSysBoot(t *testing.T) {
	parallel(t)
	for _, c := range []struct {
		flags, cmd string
		code       int
	}{
		{"--cap-add SYS_BOOT", "reboot -f", 129},
		{"--cap-add SYS_BOOT", "poweroff -f", 130},
		{"--cap-add SYS_BOOT", "halt -f", 130},
		{"--privileged", "reboot -f", 129},
		// From a child of PID 1, which is killed with the rest.
		{"--cap-add SYS_BOOT", `sh -c "reboot -f"; echo survived`, 129},
	} {
		r := runWithin(t, 30*time.Second, append(strings.Fields(c.flags), alpine, "sh", "-c", c.cmd)...)
		if r.code != c.code || r.stdout != "" {
			t.Errorf("run %s %s: %+v, want exit %d", c.flags, c.cmd, r, c.code)
		}
	}

	// A member's reboot ends the member alone; an exec's ends the
	// container it runs in.
	name := running(t)
	r := runWithin(t, 30*time.Second, "--network", "container:"+name, "--cap-add", "SYS_BOOT", alpine, "reboot", "-f")
	if r.code != 129 {
		t.Errorf("a member's reboot: %+v, want exit 129", r)
	}
	expect(t, execIn(t, name, "echo", "alive"), "alive\n", 0)
	// The seccomp profile, the container's, lets reboot through only for
	// a container that has the capability, as Docker's does.
	booted := running(t, "--cap-add", "SYS_BOOT")
	if r := execIn(t, booted, "poweroff", "-f"); r.code != 0 && r.code != 137 {
		t.Errorf("exec poweroff: %+v", r)
	}
	expect(t, cli(t, "wait", booted), "130\n", 0)
}

// TestSignalInit checks that what the container sends to its PID 1 leaves
// it running, as in Docker: busybox's reboot, halt and poweroff without
// -f signal PID 1, and PID 1 of a PID namespace takes no signal it has no
// handler for. busybox's sh has one for SIGINT, and ends of it, as in
// Docker.
func TestSignalInit(t *testing.T) {
	parallel(t)
	script := `
for s in TERM HUP USR1 USR2 PWR KILL; do kill -$s 1 || echo "kill -$s failed"; done
reboot; halt; poweroff
sleep 1
echo alive`
	r := runWithin(t, 30*time.Second, alpine, "sh", "-c", script)
	expect(t, r, "alive\n", 0)
	expect(t, runWithin(t, 30*time.Second, alpine, "sh", "-c", "kill -INT 1; sleep 1; echo alive"), "", 130)
}
