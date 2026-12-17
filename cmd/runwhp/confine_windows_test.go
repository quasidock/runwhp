//go:build windows

package main

import (
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestParseCapAdd(t *testing.T) {
	if got, err := parseCapAdd([]string{"sys_ptrace", "all"}); err != nil || strings.Join(got, " ") != "ALL CAP_SYS_PTRACE" {
		t.Errorf("%q, %v", got, err)
	}
	// A reboot ends the container's PID 1, not its VM, as in Docker.
	if got, err := parseCapAdd([]string{"sys_boot"}); err != nil || strings.Join(got, " ") != "CAP_SYS_BOOT" {
		t.Errorf("SYS_BOOT: %q, %v", got, err)
	}
	for _, c := range []struct {
		name, err string
	}{
		{"NOPE", `invalid --cap-add: unknown capability: "CAP_NOPE"`},
	} {
		if _, err := parseCapAdd([]string{"NET_ADMIN", c.name}); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, want %q", c.name, err, c.err)
		}
	}
}

// TestConfine checks what run's flags make of a container's confinement.
func TestConfine(t *testing.T) {
	var s runSpec
	if err := s.confine(nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(s.maskedPaths) != len(guestspec.DefaultMaskedPaths) || len(s.readonlyPaths) != len(guestspec.DefaultReadonlyPaths) {
		t.Errorf("by default: %q, %q", s.maskedPaths, s.readonlyPaths)
	}
	s = runSpec{}
	if err := s.confine([]string{"chown"}, []string{"all", "sys_boot"}, []string{"systempaths=unconfined", "no-new-privileges"}, []string{"b 7:* rw"}); err != nil {
		t.Fatal(err)
	}
	if s.maskedPaths != nil || s.readonlyPaths != nil || !s.security.NoNewPrivileges ||
		strings.Join(s.capAdd, " ") != "CAP_CHOWN" || strings.Join(s.capDrop, " ") != "ALL CAP_SYS_BOOT" ||
		strings.Join(s.deviceCgroupRules, ",") != "b 7:* rw" {
		t.Errorf("%+v", s)
	}
	if err := s.confine(nil, []string{"nope"}, nil, nil); err == nil || !strings.Contains(err.Error(), `invalid --cap-drop: unknown capability: "CAP_NOPE"`) {
		t.Errorf("--cap-drop nope: %v", err)
	}
	for _, r := range []string{"x 1:1 r", "c 1 r", "c 1:1 rx", "c a:1 r", "c 1:1"} {
		if err := s.confine(nil, nil, nil, []string{r}); err == nil || !strings.Contains(err.Error(), "invalid device cgroup rule") {
			t.Errorf("--device-cgroup-rule %q: %v", r, err)
		}
	}
}

func TestParseSysctls(t *testing.T) {
	m, err := parseSysctls([]string{"net.core.somaxconn = 1024", "net/ipv4/conf/eth0.5/forwarding=1", "kernel.domainname="})
	if err != nil || len(m) != 3 || m["net.core.somaxconn"] != "1024" || m["net/ipv4/conf/eth0.5/forwarding"] != "1" {
		t.Errorf("%v, %v", m, err)
	}
	for _, s := range []string{"net.core.somaxconn", "=1", "net=1", "../../etc/passwd=1", "net..core=1", "/net/core=1", "net/../../x=1"} {
		if m, err := parseSysctls([]string{s}); err == nil {
			t.Errorf("%s: %v", s, m)
		}
	}
}

func TestParseShmSize(t *testing.T) {
	for s, want := range map[string]int64{"": 0, "0": 0, "1g": 1 << 30, "1000": 1000} {
		if got, err := parseShmSize(s); err != nil || got != want {
			t.Errorf("%q: %d, %v", s, got, err)
		}
	}
	for _, s := range []string{"-1", "x"} {
		if n, err := parseShmSize(s); err == nil {
			t.Errorf("%q: %d", s, n)
		}
	}
}
