package container

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/seccomp"
)

// SecurityOpts is what --security-opt asks of a container.
type SecurityOpts struct {
	// Given are the options that say something of the container's, as
	// Docker's HostConfig keeps them: all but systempaths, which Docker's
	// client turns into no masked and no read-only paths.
	Given []string
	// NoNewPrivileges keeps a process from gaining privileges by what it
	// runs, a setuid program, say.
	NoNewPrivileges bool
	// SystemPathsUnconfined leaves /proc and /sys as the kernel has them.
	SystemPathsUnconfined bool
}

// ParseSecurityOpts reads --security-opt's options. SELinux labels are
// taken, as a guest has no SELinux, and no AppArmor profile, as it has no
// AppArmor; a seccomp profile is taken as its JSON, as Docker's client
// sends the file's, builtin, Docker's default, or unconfined, none.
func ParseSecurityOpts(opts []string) (SecurityOpts, error) {
	var s SecurityOpts
	for _, o := range opts {
		key, value, found := splitSecurityOpt(o)
		switch {
		case key == "label":
		case key == "no-new-privileges" && (!found || value == "true"):
			s.NoNewPrivileges = true
		case key == "no-new-privileges" && value == "false":
			s.NoNewPrivileges = false
		case key == "systempaths" && value == "unconfined":
			s.SystemPathsUnconfined = true
			continue
		case key == "seccomp" && (value == "unconfined" || value == "builtin"):
		case key == "seccomp" && strings.HasPrefix(strings.TrimSpace(value), "{"):
			if err := seccomp.CheckProfile([]byte(value)); err != nil {
				return s, fmt.Errorf("--security-opt seccomp: %w", err)
			}
		case key == "seccomp":
			return s, fmt.Errorf("--security-opt seccomp=%s: not a seccomp profile's JSON, builtin or unconfined", value)
		case key == "apparmor" && value == "unconfined":
		case key == "apparmor":
			return s, fmt.Errorf("--security-opt %s is not supported: runwhp's containers have no AppArmor profile", o)
		default:
			return s, fmt.Errorf("invalid --security-opt: %q", o)
		}
		s.Given = append(s.Given, o)
	}
	return s, nil
}

// ReadSeccompProfiles reads the seccomp profiles opts name by file, as the
// docker CLI reads them, and puts each file's JSON, compacted, in place of
// its name: what the Engine API and ParseSecurityOpts take. A relative name
// is read in dir, as Docker Compose reads it in the project's directory.
func ReadSeccompProfiles(opts []string, dir string) ([]string, error) {
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		key, value, found := splitSecurityOpt(o)
		if key != "seccomp" || !found || value == "unconfined" || value == "builtin" || strings.HasPrefix(strings.TrimSpace(value), "{") {
			out = append(out, o)
			continue
		}
		name := value
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		b, err := os.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("opening seccomp profile (%s) failed: %w", value, err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, b); err != nil {
			return nil, fmt.Errorf("compacting json for seccomp profile (%s) failed: %w", value, err)
		}
		out = append(out, "seccomp="+compact.String())
	}
	return out, nil
}

// splitSecurityOpt splits an option into its name and value, at an equals
// sign or at a colon, Docker's older separator.
func splitSecurityOpt(o string) (key, value string, found bool) {
	if i := strings.IndexAny(o, "=:"); i >= 0 {
		return o[:i], o[i+1:], true
	}
	return o, "", false
}

// Seccomp is the container's seccomp profile: Docker's default unless its
// --security-opt names another, or unconfined; nil for none, as a
// privileged container and one made before iteration 33 have.
func (c *Config) Seccomp() *guestspec.Seccomp {
	if !c.Confined || c.Privileged {
		return nil
	}
	profile := &guestspec.Seccomp{Resolved: c.SpecSeccomp}
	for _, o := range c.SecurityOpt {
		key, value, _ := splitSecurityOpt(o)
		if key != "seccomp" {
			continue
		}
		switch value {
		case "unconfined":
			profile = nil
		case "builtin":
			profile = &guestspec.Seccomp{}
		default:
			profile = &guestspec.Seccomp{Profile: json.RawMessage(value)}
		}
	}
	return profile
}

// Devices are the rules of the container's device cgroup: Docker's, and
// --device-cgroup-rule's; nil, every device, for a privileged container and
// one made before iteration 33.
func (c *Config) Devices() []specs.LinuxDeviceCgroup {
	if !c.Confined || c.Privileged {
		return nil
	}
	if c.SpecDevices != nil {
		return c.SpecDevices
	}
	rules := guestspec.DefaultDevices()
	for _, r := range c.DeviceCgroupRules {
		if rule, err := guestspec.ParseDeviceCgroupRule(r); err == nil {
			rules = append(rules, rule)
		}
	}
	return rules
}
