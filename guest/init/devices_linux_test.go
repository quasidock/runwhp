//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// deviceCgroup makes a cgroup below the test's own, held to rules, or
// skips the test where it cannot.
func deviceCgroup(t *testing.T, rules []specs.LinuxDeviceCgroup) *containerCgroup {
	t.Helper()
	self, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || !strings.HasPrefix(string(self), "0::") {
		t.Skip("no cgroup v2")
	}
	dir := "/sys/fs/cgroup" + strings.TrimSpace(strings.TrimPrefix(string(self), "0::"))
	dir = fmt.Sprintf("%s/runwhp-devices-%d", strings.TrimSuffix(dir, "/"), os.Getpid())
	g, err := openCgroup(dir)
	if err != nil {
		t.Skipf("making a cgroup: %v", err)
	}
	t.Cleanup(func() {
		g.dir.Close()
		g.freeze.Close()
		g.events.Close()
		os.Remove(dir)
	})
	if err := g.limitDevices(rules); err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("no BPF here: %v", err)
		}
		t.Fatal(err)
	}
	return g
}

func TestDeviceCgroupDefault(t *testing.T) {
	g := deviceCgroup(t, guestspec.DefaultDevices())
	attr := &syscall.ProcAttr{Sys: &syscall.SysProcAttr{}}
	g.procAttr(attr.Sys)
	dir := t.TempDir()
	out, code := forkSh(t, confinement{}, attr, fmt.Sprintf(`
		echo x >/dev/null && echo "null ok"
		head -c1 /dev/zero >/dev/null && echo "zero ok"
		mknod %[1]s/loop b 7 0 && echo "mknod ok"
		head -c1 %[1]s/loop >/dev/null 2>&1 || echo "loop refused"
		mknod %[1]s/mem c 1 1 && echo "mknod mem ok"
		head -c1 %[1]s/mem >/dev/null 2>&1 || echo "mem refused"`, dir))
	want := "null ok\nzero ok\nmknod ok\nloop refused\nmknod mem ok\nmem refused\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d: %q, want %q", code, out, want)
	}
}

func TestDeviceCgroupRules(t *testing.T) {
	var rules []specs.LinuxDeviceCgroup
	for _, s := range []string{"b 7:* rw", "c 1:1 r"} {
		r, err := guestspec.ParseDeviceCgroupRule(s)
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, r)
	}
	g := deviceCgroup(t, append(guestspec.DefaultDevices(), rules...))
	attr := &syscall.ProcAttr{Sys: &syscall.SysProcAttr{}}
	g.procAttr(attr.Sys)
	dir := t.TempDir()
	out, code := forkSh(t, confinement{}, attr, fmt.Sprintf(`
		mknod %[1]s/loop b 7 0
		(: <%[1]s/loop) 2>/dev/null && echo "loop opened"
		mknod %[1]s/mem c 1 1
		(: <%[1]s/mem) 2>/dev/null && echo "mem read"
		(: <>%[1]s/mem) 2>/dev/null || echo "mem not written"`, dir))
	want := "loop opened\nmem read\nmem not written\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d: %q, want %q", code, out, want)
	}
}

func TestDeviceProgramRefuses(t *testing.T) {
	if _, err := deviceProgram([]specs.LinuxDeviceCgroup{{Allow: true, Type: "x"}}); err == nil {
		t.Fatal("type x taken")
	}
	if _, err := deviceProgram([]specs.LinuxDeviceCgroup{{Allow: true, Access: "rx"}}); err == nil {
		t.Fatal("access x taken")
	}
}
