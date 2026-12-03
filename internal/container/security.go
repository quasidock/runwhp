package container

import (
	"fmt"
	"strings"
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

// ParseSecurityOpts reads --security-opt's options. SELinux labels, and no
// seccomp or AppArmor profile, are taken, as a guest has none of the three;
// a profile is refused.
func ParseSecurityOpts(opts []string) (SecurityOpts, error) {
	var s SecurityOpts
	for _, o := range opts {
		// Docker takes a colon too, its older separator.
		key, value, found := o, "", false
		if i := strings.IndexAny(o, "=:"); i >= 0 {
			key, value, found = o[:i], o[i+1:], true
		}
		switch {
		case key == "label":
		case key == "no-new-privileges" && (!found || value == "true"):
			s.NoNewPrivileges = true
		case key == "no-new-privileges" && value == "false":
			s.NoNewPrivileges = false
		case key == "systempaths" && value == "unconfined":
			s.SystemPathsUnconfined = true
			continue
		case (key == "seccomp" || key == "apparmor") && value == "unconfined":
		case key == "seccomp" || key == "apparmor":
			return s, fmt.Errorf("--security-opt %s is not supported: runwhp's containers have no %s profile", o, key)
		default:
			return s, fmt.Errorf("invalid --security-opt: %q", o)
		}
		s.Given = append(s.Given, o)
	}
	return s, nil
}
