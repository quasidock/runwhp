//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// containerSys is the container process's: PID 1 of a PID namespace of its
// own, in a mount namespace of its own.
func containerSys() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWNS}
}

// needNamespaces skips the test where namespaces cannot be made, as in a
// container without CAP_SYS_ADMIN.
func needNamespaces(t *testing.T) {
	t.Helper()
	if _, done, err := children.Start(func() (int, error) {
		return confinement{mounts: procMounts()}.forkExec("/bin/true", []string{"true"}, &syscall.ProcAttr{Sys: containerSys()})
	}); err != nil {
		t.Skipf("no namespaces here: %v", err)
	} else {
		waitExit(t, done)
	}
}

func mountCount(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func TestForkExecPIDNamespace(t *testing.T) {
	needNamespaces(t)
	ro, err := readOnlyFlags("/proc")
	if err != nil {
		t.Fatal(err)
	}
	ops := append(procMounts(),
		mountOp{source: "/dev/null", target: "/proc/kcore", flags: syscall.MS_BIND},
		mountOp{source: "/proc/sys", target: "/proc/sys", flags: syscall.MS_BIND | syscall.MS_REC},
		mountOp{target: "/proc/sys", flags: ro})
	before := mountCount(t)
	out, code := forkSh(t, confinement{mounts: ops}, &syscall.ProcAttr{Sys: containerSys()}, `
echo "pid $$"
cat /proc/1/comm
for p in /proc/[0-9]*; do [ "${p#/proc/}" -lt 10 ] || echo "outside $p"; done
echo "kcore $(wc -c < /proc/kcore)"
if (echo "$(cat /proc/sys/kernel/domainname)" > /proc/sys/kernel/domainname) 2>/dev/null; then echo sys writable; else echo sys read-only; fi
kill -9 $$
echo "survived kill -9"
exit 3`)
	want := "pid 1\nsh\nkcore 0\nsys read-only\nsurvived kill -9\n"
	if code != 3 || out != want {
		t.Fatalf("exit %d, output %q; want 3, %q", code, out, want)
	}
	if after := mountCount(t); after != before {
		t.Errorf("init's mounts went from %d to %d", before, after)
	}
	if fi, err := os.Stat("/proc/kcore"); err != nil || fi.Size() == 0 {
		t.Errorf("init's /proc/kcore is hidden too: %v", err)
	}
}

// waitUntil polls cond for up to 5 s.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("no %s after 5 s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExecJoinsContainer(t *testing.T) {
	needNamespaces(t)
	defer mainPid.Store(0)
	if _, err := cgroup.forkExec(confinement{}, "/bin/true", []string{"true"}, &syscall.ProcAttr{Sys: &syscall.SysProcAttr{}}); err == nil {
		t.Fatal("an exec started before the container's process")
	}

	// The container's process, with a tmpfs only its mount namespace has.
	ops := append(procMounts(), mountOp{source: "tmpfs", target: "/mnt", fstype: "tmpfs"})
	sys := containerSys()
	sys.Setsid = true
	pid, done, err := children.Start(func() (int, error) {
		return confinement{mounts: ops}.forkExec("/bin/sh", []string{"sh", "-c", "touch /mnt/main-only; exec sleep 600"},
			&syscall.ProcAttr{Sys: sys})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		syscall.Kill(pid, syscall.SIGKILL)
		waitExit(t, done)
	}()
	waitUntil(t, "sleep", func() bool {
		comm, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
		return string(comm) == "sleep\n"
	})
	mainPid.Store(int32(pid))

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	attr := &syscall.ProcAttr{Files: []uintptr{^uintptr(0), w.Fd(), w.Fd()}, Sys: &syscall.SysProcAttr{Setsid: true}}
	_, edone, err := children.Start(func() (int, error) {
		return cgroup.forkExec(confinement{}, "/bin/sh",
			[]string{"sh", "-c", `echo "pid $$"; cat /proc/1/comm; ls /mnt; kill -9 1; sleep 0.1; cat /proc/1/comm`}, attr)
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	b := new(strings.Builder)
	buf := make([]byte, 512)
	for {
		n, err := r.Read(buf)
		b.WriteString(string(buf[:n]))
		if err != nil {
			break
		}
	}
	code := waitExit(t, edone)
	lines := strings.Split(b.String(), "\n")
	if code != 0 || len(lines) < 4 || lines[0] == "pid 1" || !strings.HasPrefix(lines[0], "pid ") ||
		lines[1] != "sleep" || lines[2] != "main-only" || lines[3] != "sleep" {
		t.Fatalf("exit %d, output %q: not in the container's namespaces, or PID 1 died of an exec's kill -9", code, b.String())
	}
	// The thread that started it went back to init's namespaces: what
	// it starts next is not in the container's.
	own, _ := os.Readlink("/proc/self/ns/pid")
	for range 5 {
		if out, _ := forkSh(t, confinement{}, nil, "readlink /proc/self/ns/pid"); out != own+"\n" {
			t.Fatalf("a process init started next is in %q, not %q", out, own)
		}
	}
	if _, err := os.Stat("/mnt/main-only"); err == nil {
		t.Error("the container's tmpfs is init's")
	}
}

func TestForkExecConsole(t *testing.T) {
	needNamespaces(t)
	defer func(r string) { root = r }(root)
	root = "/"
	master, slave, err := openPTY("/dev/pts")
	if err != nil {
		t.Skipf("no terminal here: %v", err)
	}
	defer master.Close()
	defer slave.Close()
	before, _ := os.Stat("/dev/console")
	op, err := consoleMount(slave.Name())
	if err != nil {
		t.Fatal(err)
	}
	if before == nil {
		defer os.Remove("/dev/console")
	}
	var st syscall.Stat_t
	if err := syscall.Stat(slave.Name(), &st); err != nil {
		t.Fatal(err)
	}
	out, code := forkSh(t, confinement{mounts: append(procMounts(), op)}, &syscall.ProcAttr{Sys: containerSys()},
		`stat -c '%t,%T' /dev/console`)
	want := strconv.FormatUint(st.Rdev>>8&0xfff, 16) + "," + strconv.FormatUint(st.Rdev&0xff|st.Rdev>>12&0xfff00, 16) + "\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, /dev/console %q; want the terminal's, %q", code, out, want)
	}
	var after syscall.Stat_t
	if err := syscall.Stat("/dev/console", &after); err == nil && after.Rdev == st.Rdev {
		t.Error("init's /dev/console is the terminal too")
	}
}

func TestConfinePathsProc(t *testing.T) {
	defer func(r string, m []mountOp) { root, containerMounts = r, m }(root, containerMounts)
	root = "/"
	spec := &guestspec.Spec{
		MaskedPaths:   []string{"/proc/kcore", "/proc/acpi", "/proc/no-such"},
		ReadonlyPaths: []string{"/proc/sys", "/proc/sysrq-trigger"},
	}
	before := mountCount(t)
	if err := confinePaths(spec); err != nil {
		t.Fatal(err)
	}
	if after := mountCount(t); after != before {
		t.Errorf("init's mounts went from %d to %d for /proc's paths alone", before, after)
	}
	var got []string
	for _, op := range containerMounts {
		switch {
		case op.detach:
			got = append(got, "detach "+op.target)
		case op.source == "" && op.flags&syscall.MS_REMOUNT != 0:
			got = append(got, "ro "+op.target)
		default:
			got = append(got, op.source+" "+op.target)
		}
	}
	want := []string{" /", "detach /proc", "proc /proc", "/dev/null /proc/kcore"}
	if _, err := os.Stat("/proc/acpi"); err == nil {
		want = append(want, "tmpfs /proc/acpi")
	}
	want = append(want, "/proc/sys /proc/sys", "ro /proc/sys", "/proc/sysrq-trigger /proc/sysrq-trigger", "ro /proc/sysrq-trigger")
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("ops\n%q, want\n%q", got, want)
	}
	if !inProc("proc") || !inProc("/proc/sys/../kcore") || inProc("/procs") || inProc("/sys/firmware") {
		t.Error("inProc")
	}
}
