//go:build windows

package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// confine reads --cap-add, --cap-drop, --security-opt and
// --device-cgroup-rule into s. Without them, a container has Docker's
// default capabilities, seccomp profile and devices, and Docker's masked
// and read-only paths.
func (s *runSpec) confine(capAdd, capDrop, securityOpt, deviceCgroupRules []string) error {
	var err error
	if s.capAdd, err = parseCapAdd(capAdd); err != nil {
		return err
	}
	if s.capDrop, err = guestspec.ParseCaps(capDrop); err != nil {
		return fmt.Errorf("invalid --cap-drop: %w", err)
	}
	if s.security, err = container.ParseSecurityOpts(securityOpt); err != nil {
		return err
	}
	for _, r := range deviceCgroupRules {
		if _, err := guestspec.ParseDeviceCgroupRule(r); err != nil {
			return err
		}
	}
	s.deviceCgroupRules = deviceCgroupRules
	if !s.security.SystemPathsUnconfined {
		s.maskedPaths, s.readonlyPaths = guestspec.DefaultMaskedPaths, guestspec.DefaultReadonlyPaths
	}
	return nil
}

// parseShmSize reads --shm-size's bytes, as --memory's are read: 0, the
// default, for none.
func parseShmSize(s string) (int64, error) {
	if s == "" || s == "0" {
		return 0, nil
	}
	n, err := parseSize(s)
	if err != nil {
		return 0, fmt.Errorf("invalid --shm-size %q", s)
	}
	return int64(n), nil
}

var sysctlName = regexp.MustCompile(`^[A-Za-z0-9_-]+([./][A-Za-z0-9_-]+)+$`)

// checkSysctls checks the names of --sysctl's kernel parameters. Any is
// taken, where Docker takes only a namespace's, as a container has a kernel
// of its own: vm.max_map_count, say.
func checkSysctls(m map[string]string) error {
	for name := range m {
		if !sysctlName.MatchString(name) {
			return fmt.Errorf("invalid --sysctl: %q is no kernel parameter's name", name)
		}
	}
	return nil
}

// parseSysctls reads --sysctl's NAME=VALUE.
func parseSysctls(list []string) (map[string]string, error) {
	var m map[string]string
	for _, kv := range list {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("invalid --sysctl %q: give NAME=VALUE", kv)
		}
		if m == nil {
			m = map[string]string{}
		}
		m[strings.TrimSpace(name)] = strings.TrimSpace(value)
	}
	return m, checkSysctls(m)
}

// parseCapAdd checks --cap-add's capabilities, and returns them as Docker
// keeps them. CAP_SYS_BOOT, with which a container could end its VM under
// runwhp, is refused, and not among ALL, as --privileged has none.
func parseCapAdd(names []string) ([]string, error) {
	caps, err := guestspec.ParseCaps(names)
	if err != nil {
		return nil, fmt.Errorf("invalid --cap-add: %w", err)
	}
	if slices.Contains(caps, "CAP_SYS_BOOT") {
		return nil, errors.New("--cap-add SYS_BOOT is not supported: the container could end its VM under runwhp")
	}
	return caps, nil
}
