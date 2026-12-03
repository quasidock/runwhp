//go:build windows

package e2e

import (
	"os"
	"path/filepath"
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
		{"--security-opt", "seccomp=no-such.json", "opening seccomp profile (no-such.json) failed"},
		{"--security-opt", "apparmor=docker-default", "is not supported"},
		{"--device-cgroup-rule", "c 1:1 x", "invalid device cgroup rule"},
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

// TestReadOnly checks that --read-only makes the root, and the files runwhp
// binds in it, read-only, and leaves what is mounted there writable, and
// that cp goes into the latter only, the container running or stopped.
func TestReadOnly(t *testing.T) {
	parallel(t)
	name := newName(t)
	detached(t, "--name", name, "--read-only", "-w", "/made/here", "--tmpfs", "/run", "-v", "/vol", alpine, "sleep", "300")
	const script = `
for f in /x /etc/hosts /etc/resolv.conf /etc/hostname /made/here/x /run/x /vol/x /dev/shm/x /dev/x; do
	echo hi 2>/dev/null >> $f && echo $f
done; pwd`
	r := execIn(t, name, "sh", "-c", "("+script+") 2>/dev/null")
	expect(t, r, "/run/x\n/vol/x\n/dev/shm/x\n/dev/x\n/made/here\n", 0)
	dir := buildDir(t, map[string]string{"f": "hi"})
	copyIn := func() {
		t.Helper()
		if r := cli(t, "cp", dir+`\f`, name+":/f"); r.code == 0 || !strings.Contains(r.stderr, "container rootfs is marked read-only") {
			t.Errorf("cp to the root: %+v", r)
		}
		if r := cli(t, "cp", dir+`\f`, name+":/vol/f"); r.code != 0 {
			t.Errorf("cp to a volume: %+v", r)
		}
		if r := cli(t, "cp", name+":/etc/alpine-release", dir+`\out`); r.code != 0 {
			t.Errorf("cp out: %+v", r)
		}
	}
	copyIn()
	if r := cli(t, "stop", "-t", "0", name); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	copyIn()
	if r := cli(t, "start", name); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	expect(t, execIn(t, name, "sh", "-c", "cat /vol/f; touch /y 2>/dev/null || echo read-only"), "hiread-only\n", 0)
	tag := strings.ToLower(newName(t))
	if r := cli(t, "commit", name, tag); r.code != 0 {
		t.Errorf("commit: %+v", r)
	}
	t.Cleanup(func() { cli(t, "rmi", "-f", tag) })
}

// TestShmSize checks /dev/shm's size, Docker's 64 MiB by default.
func TestShmSize(t *testing.T) {
	parallel(t)
	const show = "df -k /dev/shm | awk 'END {print $2}'"
	expect(t, run(t, alpine, "sh", "-c", show), "65536\n", 0)
	expect(t, run(t, "--shm-size", "200m", alpine, "sh", "-c", show), "204800\n", 0)
}

// TestSysctl sets a parameter of the network's and one of the kernel's, and
// checks that one that does not exist fails the start.
func TestSysctl(t *testing.T) {
	parallel(t)
	r := run(t, "--sysctl", "net.core.somaxconn=1234", "--sysctl", "vm.max_map_count=262144", "--sysctl", "net.ipv4.ip_unprivileged_port_start=1000",
		alpine, "cat", "/proc/sys/net/core/somaxconn", "/proc/sys/vm/max_map_count", "/proc/sys/net/ipv4/ip_unprivileged_port_start")
	expect(t, r, "1234\n262144\n1000\n", 0)
	if r := run(t, "--sysctl", "net.core.nope=1", alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "--sysctl net.core.nope") {
		t.Errorf("no such parameter: %+v", r)
	}
}

// TestUlimit checks --ulimit in the container's process, its execs and as
// another user, with the capabilities and errors the command has without.
func TestUlimit(t *testing.T) {
	parallel(t)
	const show = "ulimit -Sn; ulimit -Hn; ulimit -Sc; ulimit -Hu"
	flags := []string{"--ulimit", "nofile=2000:3000", "--ulimit", "core=0", "--ulimit", "nproc=500"}
	const want = "2000\n3000\n0\n500\n"
	for _, user := range []string{"0", "1000"} {
		for range 5 { // The process's own start raises a limit, once.
			expect(t, run(t, append(flags, "-u", user, alpine, "sh", "-c", show)...), want, 0)
		}
	}
	name := running(t, append(flags, "--cap-drop", "NET_RAW", "--security-opt", "no-new-privileges")...)
	expect(t, execIn(t, name, "sh", "-c", show), want, 0)
	expect(t, execIn(t, name, "sh", "-c", showCaps), "00000000a80405fb 00000000a80405fb 1 \n", 0)
	expect(t, execIn(t, "-u", "1000", name, "sh", "-c", show+"; id -u; ls /proc/self/fd | wc -l"), want+"1000\n4\n", 0)
	expect(t, execIn(t, name, "cat", "/proc/1/comm", "/proc/self/comm"), "init\ncat\n", 0)
	if r := execIn(t, name, "/nope"); r.code != 127 {
		t.Errorf("a command that is not there: %+v", r)
	}
	if r := execIn(t, name, "/etc/passwd"); r.code != 126 {
		t.Errorf("a file that is no program: %+v", r)
	}
	// Without nofile, it is as it is without --ulimit.
	expect(t, run(t, "--ulimit", "core=0", alpine, "sh", "-c", "ulimit -Sn; ulimit -Hn"), "1024\n1048576\n", 0)
	for _, u := range []string{"nope=1", "nofile=3:2"} {
		if r := run(t, "--ulimit", u, alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "invalid --ulimit") {
			t.Errorf("--ulimit %s: %+v", u, r)
		}
	}
}

// hardened is a service with the settings hardened compose files have, whose
// process shows what it makes of them.
const hardened = `
services:
  app:
    image: "%ALPINE%"
    user: "1000:1000"
    cap_drop: [ALL]
    cap_add: [NET_BIND_SERVICE]
    security_opt: ["no-new-privileges:true", "seccomp:./deny-mkdir.json"]
    read_only: true
    tmpfs: [/tmp]
    shm_size: 32m
    sysctls: {net.core.somaxconn: 2048}
    ulimits: {nofile: {soft: 5000, hard: 6000}}
    pids_limit: 60
    cpus: 0.5
    command:
      - sh
      - -c
      - |
        awk '/^CapBnd|^NoNewPrivs|^Seccomp:/ {print $$2}' /proc/self/status
        touch /x 2>/dev/null || echo read-only
        touch /tmp/x && echo tmp
        mkdir /tmp/d 2>/dev/null || echo no-mkdir
        df -k /dev/shm | awk 'END {print $$2}'
        cat /proc/sys/net/core/somaxconn /sys/fs/cgroup/pids.max /sys/fs/cgroup/cpu.max
        ulimit -Sn; ulimit -Hn
`

const hardenedOut = "0000000000000400\n1\n2\nread-only\ntmp\nno-mkdir\n32768\n2048\n60\n50000 100000\n5000\n6000\n"

// TestComposeHardened runs the hardened service with runwhp compose, which
// has nothing to warn of.
func TestComposeHardened(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": "name: e2ehard\n" + composeFile(t, hardened), "deny-mkdir.json": denyMkdir})
	r := p.ok("up", "--no-log-prefix")
	if !strings.Contains(r.stdout, hardenedOut) || strings.Contains(r.stdout+r.stderr, "ignored") || strings.Contains(strings.ToLower(r.stderr), "warning") {
		t.Errorf("up: %+v", r)
	}
	p.ok("down", "-t", "0")
}

// TestDockerHardened runs it with Docker Compose, through the Engine API,
// and checks what inspect says of a container docker run made alike.
func TestDockerHardened(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	img := d.image(alpine)
	const show = "{{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.ShmSize}} {{.HostConfig.Sysctls}} {{.HostConfig.PidsLimit}} {{.HostConfig.NanoCpus}} {{len .HostConfig.MaskedPaths}} {{range .HostConfig.Ulimits}}{{.}}{{end}}"
	r := d.docker1("create", "--name", "hard", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--shm-size", "32m",
		"--sysctl", "net.core.somaxconn=2048", "--ulimit", "nofile=5000:6000", "--pids-limit", "60", "--cpus", "0.5", img, "true")
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("create: %+v", r)
	}
	want := "[ALL] [no-new-privileges] true 33554432 map[net.core.somaxconn:2048] 60 500000000 12 map[Hard:6000 Name:nofile Soft:5000]\n"
	if out := d.dok("inspect", "-f", show, "hard"); out != want {
		t.Errorf("inspect: %q, want %q", out, want)
	}
	if out := d.dok("inspect", "-f", "{{.HostConfig.PidsLimit}} {{.HostConfig.ShmSize}} {{.HostConfig.ReadonlyRootfs}}", strings.TrimSpace(d.dok("create", img, "true"))); out != "<no value> 67108864 false\n" && out != "<nil> 67108864 false\n" {
		t.Errorf("inspect of a plain one: %q", out)
	}
	// The docker CLI reads a profile's file and sends its JSON.
	profile := filepath.Join(buildDir(t, map[string]string{"p.json": denyMkdir}), "p.json")
	if out := d.dok("run", "--rm", "--security-opt", "seccomp="+profile, img, "sh", "-c", "mkdir /d 2>/dev/null || echo no-mkdir"); out != "no-mkdir\n" {
		t.Errorf("run with a profile: %q", out)
	}
	if out := d.dok("info", "-f", "{{.SecurityOptions}}"); out != "[name=seccomp,profile=builtin name=cgroupns name=vm]\n" {
		t.Errorf("info: %q", out)
	}
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	installPlugin(t, d, plugin, "docker-compose.exe")
	dir := buildDir(t, map[string]string{"compose.yaml": "name: dochard\n" + strings.ReplaceAll(hardened, "%ALPINE%", img), "deny-mkdir.json": denyMkdir})
	compose := func(args ...string) result {
		return d.docker1(append([]string{"compose", "--project-directory", dir}, args...)...)
	}
	t.Cleanup(func() { compose("down", "-t", "0") })
	if r := compose("up", "--no-log-prefix"); !strings.Contains(r.stdout, hardenedOut) || strings.Contains(r.stderr, "ignored") {
		t.Errorf("compose up: %+v", r)
	}
}

// TestOpenStdio checks that a user other than root can open the standard
// streams by name, as nginx-unprivileged's logs do, in the container's
// process and in an exec.
func TestOpenStdio(t *testing.T) {
	parallel(t)
	const script = "echo out >> /dev/stdout; echo err >> /dev/stderr; cat /dev/stdin"
	check := func(r result) {
		t.Helper()
		if r.code != 0 || r.stdout != "out\nin" || r.stderr != "err\n" {
			t.Errorf("%+v", r)
		}
	}
	check(runWithInput(t, strings.NewReader("in"), "-i", "-u", "1000", alpine, "sh", "-c", script))
	cmd := command(t, "exec", "-i", "-u", "1000", running(t), "sh", "-c", script)
	var stdout, stderr strings.Builder
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("in"), &stdout, &stderr
	err := cmd.Run()
	check(result{stdout.String(), stderr.String(), exitCode(err)})
}
