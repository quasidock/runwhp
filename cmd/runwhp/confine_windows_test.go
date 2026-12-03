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
	for _, c := range []struct {
		name, err string
	}{
		{"NOPE", `invalid --cap-add: unknown capability: "CAP_NOPE"`},
		{"cap_sys_boot", "SYS_BOOT is not supported"},
	} {
		if _, err := parseCapAdd([]string{"NET_ADMIN", c.name}); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, want %q", c.name, err, c.err)
		}
	}
}

// TestConfine checks what run's flags make of a container's confinement.
func TestConfine(t *testing.T) {
	var s runSpec
	if err := s.confine(nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(s.maskedPaths) != len(guestspec.DefaultMaskedPaths) || len(s.readonlyPaths) != len(guestspec.DefaultReadonlyPaths) {
		t.Errorf("by default: %q, %q", s.maskedPaths, s.readonlyPaths)
	}
	s = runSpec{}
	if err := s.confine([]string{"chown"}, []string{"all", "sys_boot"}, []string{"systempaths=unconfined", "no-new-privileges"}); err != nil {
		t.Fatal(err)
	}
	if s.maskedPaths != nil || s.readonlyPaths != nil || !s.security.NoNewPrivileges ||
		strings.Join(s.capAdd, " ") != "CAP_CHOWN" || strings.Join(s.capDrop, " ") != "ALL CAP_SYS_BOOT" {
		t.Errorf("%+v", s)
	}
	if err := s.confine(nil, []string{"nope"}, nil); err == nil || !strings.Contains(err.Error(), `invalid --cap-drop: unknown capability: "CAP_NOPE"`) {
		t.Errorf("--cap-drop nope: %v", err)
	}
}
