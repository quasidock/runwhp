package guestspec

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// Seccomp is a container's seccomp profile, which init installs for its
// process and every exec, privileged or not, as runc does.
type Seccomp struct {
	// Profile is a profile in Docker's format, which init resolves against
	// the container's capabilities and its kernel, as Docker's daemon
	// resolves one; empty is Docker's default.
	Profile json.RawMessage `json:"profile,omitempty"`
	// Resolved is a profile resolved already, nerdctl's, which init
	// installs as it is.
	Resolved *specs.LinuxSeccomp `json:"resolved,omitempty"`
}

func i64(v int64) *int64 { return &v }

// DefaultDevices are the device cgroup's rules of a container that is not
// privileged, as Docker's daemon and runc give them: any node may be made,
// but only these opened.
func DefaultDevices() []specs.LinuxDeviceCgroup {
	allow := func(typ string, major, minor *int64, access string) specs.LinuxDeviceCgroup {
		return specs.LinuxDeviceCgroup{Allow: true, Type: typ, Major: major, Minor: minor, Access: access}
	}
	return []specs.LinuxDeviceCgroup{
		{Allow: false, Access: "rwm"},
		allow("c", nil, nil, "m"),
		allow("b", nil, nil, "m"),
		allow("c", i64(1), i64(3), "rwm"),    // null
		allow("c", i64(1), i64(5), "rwm"),    // zero
		allow("c", i64(1), i64(7), "rwm"),    // full
		allow("c", i64(1), i64(8), "rwm"),    // random
		allow("c", i64(1), i64(9), "rwm"),    // urandom
		allow("c", i64(5), i64(0), "rwm"),    // tty
		allow("c", i64(5), i64(1), "rwm"),    // console
		allow("c", i64(5), i64(2), "rwm"),    // ptmx
		allow("c", i64(136), nil, "rwm"),     // pts
		allow("c", i64(10), i64(200), "rwm"), // net/tun
	}
}

// ParseDeviceCgroupRule reads a rule as --device-cgroup-rule gives it,
// "c 1:3 rwm" or "b 7:* rw", say, which allows what it names.
func ParseDeviceCgroupRule(s string) (specs.LinuxDeviceCgroup, error) {
	r := specs.LinuxDeviceCgroup{Allow: true}
	fields := strings.Fields(s)
	if len(fields) != 3 {
		return r, fmt.Errorf("invalid device cgroup rule %q: it is TYPE MAJOR:MINOR ACCESS", s)
	}
	switch fields[0] {
	case "a", "b", "c":
		r.Type = fields[0]
	default:
		return r, fmt.Errorf("invalid device cgroup rule %q: the type is a, b or c", s)
	}
	major, minor, ok := strings.Cut(fields[1], ":")
	if !ok {
		return r, fmt.Errorf("invalid device cgroup rule %q: it is TYPE MAJOR:MINOR ACCESS", s)
	}
	var err error
	if r.Major, err = deviceNumber(major); err != nil {
		return r, fmt.Errorf("invalid device cgroup rule %q: %w", s, err)
	}
	if r.Minor, err = deviceNumber(minor); err != nil {
		return r, fmt.Errorf("invalid device cgroup rule %q: %w", s, err)
	}
	access := fields[2]
	if access == "" || strings.Trim(access, "rwm") != "" || len(access) > 3 {
		return r, fmt.Errorf("invalid device cgroup rule %q: the access is of r, w and m", s)
	}
	r.Access = access
	return r, nil
}

func deviceNumber(s string) (*int64, error) {
	if s == "*" {
		return nil, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("%q is not a device number", s)
	}
	return i64(int64(n)), nil
}
