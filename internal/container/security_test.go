package container

import (
	"os"
	"path/filepath"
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
		{opts: "seccomp=/p.json", err: "seccomp=/p.json: not a seccomp profile's JSON"},
		{opts: "seccomp=builtin", given: "seccomp=builtin"},
		{opts: `seccomp={"defaultAction":"SCMP_ACT_ALLOW"}`, given: `seccomp={"defaultAction":"SCMP_ACT_ALLOW"}`},
		{opts: `seccomp:{"defaultAction":"SCMP_ACT_NOTIFY"}`, err: "NOTIFY"},
		{opts: `seccomp={"defaultAction":`, err: "--security-opt seccomp"},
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

func TestReadSeccompProfiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.json"), []byte("{\n  \"defaultAction\": \"SCMP_ACT_ALLOW\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSeccompProfiles([]string{"seccomp=p.json", "seccomp:" + filepath.Join(dir, "p.json"),
		"seccomp=unconfined", "seccomp=builtin", `seccomp={"a":1}`, "no-new-privileges"}, dir)
	want := `seccomp={"defaultAction":"SCMP_ACT_ALLOW"} seccomp={"defaultAction":"SCMP_ACT_ALLOW"} ` +
		`seccomp=unconfined seccomp=builtin seccomp={"a":1} no-new-privileges`
	if err != nil || strings.Join(got, " ") != want {
		t.Fatalf("%q, %v", got, err)
	}
	if _, err := ReadSeccompProfiles([]string{"seccomp=missing.json"}, dir); err == nil || !strings.Contains(err.Error(), "missing.json") {
		t.Fatalf("a missing file: %v", err)
	}
}

// TestSeccomp checks which profile a container gets: Docker's default
// unless it asks for another, and none if privileged, unconfined or made
// before iteration 33.
func TestSeccomp(t *testing.T) {
	custom := `{"defaultAction":"SCMP_ACT_ALLOW"}`
	for _, c := range []struct {
		cfg  Config
		want string
	}{
		{Config{}, "none"},
		{Config{Confined: true, Privileged: true}, "none"},
		{Config{Confined: true}, "default"},
		{Config{Confined: true, SecurityOpt: []string{"seccomp=unconfined"}}, "none"},
		{Config{Confined: true, SecurityOpt: []string{"seccomp=unconfined", "seccomp=builtin"}}, "default"},
		{Config{Confined: true, SecurityOpt: []string{"seccomp:" + custom}}, custom},
	} {
		got := "none"
		if s := c.cfg.Seccomp(); s != nil {
			got = "default"
			if len(s.Profile) != 0 {
				got = string(s.Profile)
			}
		}
		if got != c.want {
			t.Errorf("%+v: %s, want %s", c.cfg, got, c.want)
		}
	}
}

func TestDevices(t *testing.T) {
	if d := (&Config{}).Devices(); d != nil {
		t.Errorf("made before iteration 33: %v", d)
	}
	if d := (&Config{Confined: true, Privileged: true}).Devices(); d != nil {
		t.Errorf("privileged: %v", d)
	}
	base := len(guestspec.DefaultDevices())
	d := (&Config{Confined: true, DeviceCgroupRules: []string{"b 7:* rw"}}).Devices()
	if len(d) != base+1 || d[base].Type != "b" || *d[base].Major != 7 || d[base].Minor != nil || d[base].Access != "rw" || !d[base].Allow {
		t.Errorf("with a rule: %+v", d)
	}
}
