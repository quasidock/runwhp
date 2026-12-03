//go:build linux

package main

import (
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// withSeccomp loads s's filter as the container's for the test.
func withSeccomp(t *testing.T, spec *guestspec.Spec) confinement {
	t.Helper()
	if have, _ := unix.PrctlRetInt(unix.PR_CAPBSET_READ, unix.CAP_SYS_ADMIN, 0, 0, 0); have != 1 && !spec.NoNewPrivileges {
		t.Skip("without CAP_SYS_ADMIN, a filter goes in only with no_new_privs")
	}
	t.Cleanup(func() { containerSeccomp = nil })
	if err := loadSeccomp(spec); err != nil {
		t.Fatal(err)
	}
	return confinementOf(spec)
}

func TestSeccompDefaultProfile(t *testing.T) {
	caps := guestspec.DefaultCaps
	c := withSeccomp(t, &guestspec.Spec{Caps: &caps, Seccomp: &guestspec.Seccomp{}})
	if c.filter == nil {
		t.Fatal("no filter")
	}
	// unshare and keyctl are refused, clone3 gets ENOSYS for glibc to fall
	// back to clone, and what a shell does is allowed.
	out, code := forkSh(t, c, &syscall.ProcAttr{}, `
		unshare -U true 2>/dev/null; echo "unshare $?"
		grep Seccomp: /proc/self/status`)
	if code != 0 || !strings.Contains(out, "unshare 1\n") || !strings.Contains(out, "Seccomp:\t2\n") {
		t.Fatalf("exit %d: %q", code, out)
	}
}

func TestSeccompCapabilities(t *testing.T) {
	// CAP_SYS_ADMIN brings unshare back, as Docker's profile has it.
	caps := guestspec.DefaultCaps | guestspec.NamedCaps([]string{"CAP_SYS_ADMIN"})
	c := withSeccomp(t, &guestspec.Spec{Caps: &caps, Seccomp: &guestspec.Seccomp{}})
	out, code := forkSh(t, c, &syscall.ProcAttr{}, `unshare -U true; echo "unshare $?"`)
	if code != 0 || out != "unshare 0\n" {
		t.Fatalf("exit %d: %q", code, out)
	}
}

func TestSeccompCustomProfile(t *testing.T) {
	profile, _ := json.Marshal(map[string]any{
		"defaultAction": "SCMP_ACT_ALLOW",
		"syscalls":      []any{map[string]any{"names": []string{"mkdir", "mkdirat"}, "action": "SCMP_ACT_ERRNO", "errnoRet": 13}},
	})
	c := withSeccomp(t, &guestspec.Spec{Seccomp: &guestspec.Seccomp{Profile: profile}})
	dir := t.TempDir()
	out, _ := forkSh(t, c, &syscall.ProcAttr{}, `mkdir `+dir+`/x 2>&1; echo "$?"`)
	if !strings.Contains(out, "Permission denied") {
		t.Fatalf("%q", out)
	}
	if _, err := os.Stat(dir + "/x"); err == nil {
		t.Fatal("mkdir got through")
	}
}

func TestSeccompBadProfile(t *testing.T) {
	t.Cleanup(func() { containerSeccomp = nil })
	err := loadSeccomp(&guestspec.Spec{Seccomp: &guestspec.Seccomp{Profile: json.RawMessage(`{"defaultAction":"SCMP_ACT_NOTIFY"}`)}})
	if err == nil {
		t.Fatal("a NOTIFY profile loaded")
	}
}
