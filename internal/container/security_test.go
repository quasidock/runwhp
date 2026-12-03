package container

import (
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestParseSecurityOpts(t *testing.T) {
	for _, c := range []struct {
		opts       string
		given      string
		nnp, paths bool
		err        string
	}{
		{opts: ""},
		{opts: "no-new-privileges", given: "no-new-privileges", nnp: true},
		{opts: "no-new-privileges=true", given: "no-new-privileges=true", nnp: true},
		{opts: "no-new-privileges:true", given: "no-new-privileges:true", nnp: true},
		{opts: "no-new-privileges:false", given: "no-new-privileges:false"},
		{opts: "no-new-privileges:maybe", err: `invalid --security-opt: "no-new-privileges:maybe"`},
		{opts: "label=disable label:type:x label:a=b", given: "label=disable label:type:x label:a=b"},
		{opts: "seccomp=unconfined apparmor:unconfined", given: "seccomp=unconfined apparmor:unconfined"},
		{opts: "systempaths=unconfined", paths: true},
		{opts: "seccomp=/p.json", err: "--security-opt seccomp=/p.json is not supported"},
		{opts: "apparmor=docker-default", err: "is not supported"},
		{opts: "bogus=1", err: "invalid --security-opt"},
		{opts: "bogus", err: "invalid --security-opt"},
	} {
		got, err := ParseSecurityOpts(strings.Fields(c.opts))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: %v, want %q", c.opts, err, c.err)
			}
			continue
		}
		if err != nil || strings.Join(got.Given, " ") != c.given || got.NoNewPrivileges != c.nnp || got.SystemPathsUnconfined != c.paths {
			t.Errorf("%q: %+v, %v", c.opts, got, err)
		}
	}
}

// TestCaps checks whose capabilities are bounded: not a privileged
// container's, nor those of one made before iteration 33.
func TestCaps(t *testing.T) {
	if c := (&Config{CapAdd: []string{"CAP_SYS_PTRACE"}}).Caps(); c != nil {
		t.Errorf("made before iteration 33: %#x", *c)
	}
	if c := (&Config{Confined: true, Privileged: true, CapDrop: []string{"ALL"}}).Caps(); c != nil {
		t.Errorf("privileged: %#x", *c)
	}
	if c := (&Config{Confined: true}).Caps(); c == nil || *c != guestspec.DefaultCaps {
		t.Errorf("by default: %v", c)
	}
	if c := (&Config{Confined: true, CapDrop: []string{"ALL"}}).Caps(); c == nil || *c != 0 {
		t.Errorf("none: %v", c)
	}
}
