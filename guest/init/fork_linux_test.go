//go:build linux

package main

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// forkSh runs script with sh through c's forkExec and returns its output
// and exit code.
func forkSh(t *testing.T, c confinement, attr *syscall.ProcAttr, script string) (string, int) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if attr == nil {
		attr = &syscall.ProcAttr{}
	}
	if attr.Files == nil {
		attr.Files = []uintptr{^uintptr(0), w.Fd(), w.Fd()}
	}
	pid, done, err := children.start(func() (int, error) {
		return c.forkExec("/bin/sh", []string{"sh", "-c", script}, attr)
	})
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	out := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		out.WriteString(string(buf[:n]))
		if err != nil {
			break
		}
	}
	_ = pid
	return out.String(), waitExit(t, done)
}

func TestForkExecAttributes(t *testing.T) {
	// Where another user may go.
	dir, err := os.MkdirTemp("/tmp", "fork")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	os.Chmod(dir, 0o777)
	out, code := forkSh(t, confinement{}, &syscall.ProcAttr{
		Dir: dir,
		Env: []string{"A=1", "PATH=/usr/bin:/bin"},
		Sys: &syscall.SysProcAttr{
			Setsid:     true,
			Credential: &syscall.Credential{Uid: 65534, Gid: 65533, Groups: []uint32{5, 7}},
		},
	}, `echo "$A $(pwd) $(id -u) $(id -g) $(id -G)"; test "$(cut -d' ' -f6 /proc/self/stat)" = "$$" && echo session; exit 4`)
	want := "1 " + dir + " 65534 65533 65533 5 7\nsession\n"
	if code != 4 || out != want {
		t.Fatalf("exit %d, output %q; want 4, %q", code, out, want)
	}
}

func TestForkExecFiles(t *testing.T) {
	// The files are moved into place whatever their numbers, and stdin
	// closed: a -1.
	r, w, _ := os.Pipe()
	defer r.Close()
	out, code := forkSh(t, confinement{}, &syscall.ProcAttr{
		Files: []uintptr{^uintptr(0), w.Fd(), 2, w.Fd()},
	}, `echo one; echo three >&3; read x 2>/dev/null; echo "stdin $?"`)
	w.Close()
	b := make([]byte, 100)
	n, _ := r.Read(b)
	got := out + string(b[:n])
	if code != 0 || !strings.Contains(got, "one\n") || !strings.Contains(got, "three\n") || !strings.Contains(got, "stdin 1") {
		t.Fatalf("exit %d, %q", code, got)
	}
}

func TestForkExecLimits(t *testing.T) {
	out, _ := forkSh(t, confinement{rlimits: []guestspec.Rlimit{{Type: unix.RLIMIT_NPROC, Soft: 77, Hard: 88}}},
		nil, `ulimit -Sn; ulimit -Hn; awk '/^Max processes/ { print $3; print $4 }' /proc/self/limits`)
	if want := "1024\n1048576\n77\n88\n"; out != want {
		t.Fatalf("limits %q, want %q", out, want)
	}
	out, _ = forkSh(t, confinement{rlimits: []guestspec.Rlimit{{Type: unix.RLIMIT_NOFILE, Soft: 2000, Hard: 3000}}},
		nil, `ulimit -Sn; ulimit -Hn`)
	if want := "2000\n3000\n"; out != want {
		t.Fatalf("limits %q, want %q", out, want)
	}
}

func TestForkExecConfined(t *testing.T) {
	caps := guestspec.DefaultCaps
	out, _ := forkSh(t, confinement{caps: &caps, noNewPrivileges: true}, nil,
		`grep -E '^(CapBnd|NoNewPrivs)' /proc/self/status`)
	if want := "CapBnd:\t00000000a80425fb\nNoNewPrivs:\t1\n"; out != want {
		t.Fatalf("%q, want %q", out, want)
	}
}

// denyUname is a seccomp filter that has uname fail with EPERM.
func denyUname(t *testing.T) *seccompFilter {
	t.Helper()
	prog, err := bpf.Assemble([]bpf.Instruction{
		bpf.LoadAbsolute{Off: 0, Size: 4}, // nr
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: unix.SYS_UNAME, SkipFalse: 1},
		bpf.RetConstant{Val: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		bpf.RetConstant{Val: unix.SECCOMP_RET_ALLOW},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &seccompFilter{insns: make([]unix.SockFilter, len(prog))}
	for i, in := range prog {
		f.insns[i] = unix.SockFilter{Code: in.Op, Jt: in.Jt, Jf: in.Jf, K: in.K}
	}
	f.prog = unix.SockFprog{Len: uint16(len(f.insns)), Filter: &f.insns[0]}
	return f
}

func TestForkExecSeccomp(t *testing.T) {
	user := &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	for _, nnp := range []bool{false, true} {
		if have, _ := unix.PrctlRetInt(unix.PR_CAPBSET_READ, unix.CAP_SYS_ADMIN, 0, 0, 0); have != 1 && !nnp {
			t.Log("without CAP_SYS_ADMIN, a filter goes in only with no_new_privs")
			continue
		}
		// Without no_new_privs the filter goes in while the child is
		// root, so a user's process gets it too.
		out, _ := forkSh(t, confinement{noNewPrivileges: nnp, filter: denyUname(t)}, &syscall.ProcAttr{Sys: user},
			`uname 2>&1; echo "$?"; grep Seccomp: /proc/self/status`)
		if !strings.Contains(out, "\n1\nSeccomp:\t2\n") {
			t.Fatalf("no_new_privs %v: %q", nnp, out)
		}
	}
}

func TestForkExecFailures(t *testing.T) {
	_, err := confinement{}.forkExec("/no/such", []string{"x"}, &syscall.ProcAttr{})
	if !errors.Is(err, syscall.ENOENT) || err != syscall.ENOENT {
		t.Fatalf("exec of a missing file: %v", err)
	}
	_, err = confinement{}.forkExec("/bin/true", []string{"true"}, &syscall.ProcAttr{Dir: "/no/such"})
	if !errors.Is(err, syscall.ENOENT) || !strings.Contains(err.Error(), "working directory") {
		t.Fatalf("missing directory: %v", err)
	}
}
