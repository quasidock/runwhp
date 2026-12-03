//go:build windows

package e2e

import (
	"strings"
	"testing"
	"time"
)

// Docker's default capabilities, as a process's status shows them, and
// every one a container can have: all but CAP_SYS_BOOT.
const (
	dockerCaps = "00000000a80425fb"
	allCaps    = "000001ffffbfffff"
	noCaps     = "0000000000000000"
)

// showCaps prints a shell's effective and bounding capabilities, and
// whether no_new_privs is set.
const showCaps = `awk '/^(CapEff|CapBnd|NoNewPrivs)/ {printf "%s ", $2}' /proc/self/status; echo`

// TestCaps checks the capabilities of a container's process, as root and
// as another user, and that Docker's defaults, --cap-add, --cap-drop,
// --privileged and no-new-privileges make them what Docker's are.
func TestCaps(t *testing.T) {
	parallel(t)
	for _, c := range []struct {
		flags    string
		eff, bnd string
		nnp      string
	}{
		{"", dockerCaps, dockerCaps, "0"},
		{"-u 1000", noCaps, dockerCaps, "0"},
		{"--cap-drop ALL", noCaps, noCaps, "0"},
		{"--cap-drop net_raw", "00000000a80405fb", "00000000a80405fb", "0"},
		{"--cap-drop ALL --cap-add CHOWN", "0000000000000001", "0000000000000001", "0"},
		{"--cap-add ALL", allCaps, allCaps, "0"},
		{"--cap-add NET_ADMIN -u 1000", noCaps, "00000000a80435fb", "0"},
		{"--security-opt no-new-privileges", dockerCaps, dockerCaps, "1"},
		{"--privileged --cap-drop ALL", allCaps, allCaps, "0"},
		{"--privileged --security-opt no-new-privileges", allCaps, allCaps, "1"},
	} {
		r := run(t, append(strings.Fields(c.flags), alpine, "sh", "-c", showCaps)...)
		if want := c.eff + " " + c.bnd + " " + c.nnp + " \n"; r.stdout != want {
			t.Errorf("run %s: %q, want %q (stderr %q)", c.flags, r.stdout, want, r.stderr)
		}
	}
	for _, c := range []struct{ flag, value, want string }{
		{"--cap-add", "SYS_BOOT", "SYS_BOOT is not supported"},
		{"--cap-add", "NOPE", `unknown capability: "CAP_NOPE"`},
		{"--cap-drop", "NOPE", `unknown capability: "CAP_NOPE"`},
		{"--security-opt", "seccomp=/p.json", "is not supported"},
	} {
		if r := run(t, c.flag, c.value, alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s %s: %+v", c.flag, c.value, r)
		}
	}
}

// TestCapsElsewhere checks what else is held to a container's capabilities:
// its execs, unless privileged, its healthcheck, and a build's RUN.
func TestCapsElsewhere(t *testing.T) {
	parallel(t)
	name := running(t, "--cap-drop", "ALL", "--cap-add", "KILL", "--security-opt", "no-new-privileges",
		"--health-cmd", "("+showCaps+") > /health", "--health-interval", "1s")
	const held = "0000000000000020 0000000000000020 1 \n"
	expect(t, execIn(t, name, "sh", "-c", showCaps), held, 0)
	expect(t, execIn(t, "-u", "1000", name, "sh", "-c", showCaps), noCaps+" 0000000000000020 1 \n", 0)
	// As with Docker, a privileged exec keeps no_new_privs.
	expect(t, execIn(t, "--privileged", name, "sh", "-c", showCaps), allCaps+" "+allCaps+" 1 \n", 0)
	// An exec after a privileged one is held again.
	expect(t, execIn(t, name, "sh", "-c", showCaps), held, 0)
	waitFor(t, 20*time.Second, func() bool { return execIn(t, name, "cat", "/health").stdout == held })
	// Init, whose threads the confined ones were, keeps its own.
	expect(t, execIn(t, name, "awk", "/^CapBnd/ {print $2}", "/proc/1/status"), allCaps+"\n", 0)

	tag := strings.ToLower(newName(t))
	dir := buildDir(t, map[string]string{"Dockerfile": "FROM " + alpine + "\nRUN (" + showCaps + ") > /caps\n"})
	if r := cli(t, "build", "-q", "-t", tag, dir); r.code != 0 {
		t.Fatalf("build: %+v", r)
	}
	t.Cleanup(func() { cli(t, "rmi", "-f", tag) })
	expect(t, run(t, tag, "cat", "/caps"), dockerCaps+" "+dockerCaps+" 0 \n", 0)
}

// TestConfined checks that a container's root, without the capabilities
// for it, can neither change the kernel nor reach init, and that
// systempaths=unconfined and --cap-add give it back what they say.
func TestConfined(t *testing.T) {
	parallel(t)
	const script = `
echo '|/x' > /proc/sys/kernel/core_pattern && echo core_pattern
ls /proc/1/root && echo init
head -c1 /proc/1/mem && echo mem
mount -t tmpfs none /mnt && echo mount
mount -o remount,rw /proc/sys && echo remount
umount /proc/sys && echo umount
date -s '2020-01-01 00:00:00' && [ $(date +%Y) = 2020 ] && echo date
[ -s /proc/keys ] && echo keys
echo done`
	for _, drop := range [][]string{nil, {"--cap-drop", "ALL"}} {
		r := run(t, append(drop, alpine, "sh", "-c", "("+script+") 2>/dev/null | grep -v UTC")...)
		expect(t, r, "done\n", 0)
	}
	r := run(t, "--security-opt", "systempaths=unconfined", alpine, "sh", "-c", "echo 3 > /proc/sys/vm/drop_caches && echo dropped")
	expect(t, r, "dropped\n", 0)
	r = run(t, "--cap-add", "SYS_ADMIN", alpine, "sh", "-c", "mount -t tmpfs none /mnt && echo mounted; echo 3 > /proc/sys/vm/drop_caches")
	expect(t, r, "mounted\n", 1)
}

// TestNoNewPrivileges checks that a setuid program gives its user's
// privileges, and not with no-new-privileges.
func TestNoNewPrivileges(t *testing.T) {
	parallel(t)
	for _, c := range []struct {
		flags []string
		want  string
	}{{nil, "0\n"}, {[]string{"--security-opt", "no-new-privileges:true"}, "1000\n"}} {
		name := newName(t)
		detached(t, append(append([]string{"--name", name}, c.flags...), debian, "sleep", "300")...)
		expect(t, execIn(t, name, "sh", "-c", "cp /usr/bin/id /suid && chmod 4755 /suid"), "", 0)
		expect(t, execIn(t, "-u", "1000", name, "/suid", "-u"), c.want, 0)
	}
}

// TestUnprivilegedNetwork checks that a user other than root, without
// capabilities, can listen on a port below 1024 and ping, as with Docker.
func TestUnprivilegedNetwork(t *testing.T) {
	parallel(t)
	r := run(t, "-u", "1000", "--cap-drop", "ALL", alpine, "sh", "-c", `
echo hi | nc -l -p 80 & sleep 0.5
nc 127.0.0.1 80 </dev/null
ping -c 1 -W 2 127.0.0.1 | grep -c 'bytes from'`)
	expect(t, r, "hi\n1\n", 0)
}

// TestDefaultLimits checks that a container's processes may open as many
// files as Docker's, and raise the limit that far without a capability.
func TestDefaultLimits(t *testing.T) {
	parallel(t)
	const show = "ulimit -Sn; ulimit -Hn; ulimit -u"
	name := running(t)
	for _, r := range []result{execIn(t, name, "sh", "-c", show), run(t, alpine, "sh", "-c", show)} {
		expect(t, r, "1024\n1048576\nunlimited\n", 0)
	}
	expect(t, run(t, "-u", "1000", "--cap-drop", "ALL", alpine, "sh", "-c", "ulimit -n 65536 && ulimit -Sn"), "65536\n", 0)
}
