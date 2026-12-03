package guestspec

import (
	"strings"
	"testing"
)

// TestContainerCaps checks the capabilities of a container against those
// Docker 29.10 gave one asked for the same, less CAP_SYS_BOOT.
func TestContainerCaps(t *testing.T) {
	const sysBoot = 1 << 22
	for _, c := range []struct {
		add, drop string
		docker    Caps
	}{
		{"", "", 0xa80425fb},
		{"", "ALL", 0},
		{"", "NET_RAW", 0xa80405fb},
		{"CHOWN", "ALL", 0x1},
		{"ALL", "", 0x1ffffffffff},
		{"ALL", "CHOWN", 0x1fffffffffe},
		{"ALL", "ALL", 0x1ffffffffff},
		{"ALL", "ALL CHOWN", 0x1fffffffffe},
		{"SYS_ADMIN", "SYS_ADMIN", 0xa82425fb},
		{"CHOWN", "CHOWN", 0xa80425fb},
		{"NET_ADMIN", "", 0xa80435fb},
		{"", "sys_boot", 0xa80425fb},
	} {
		add, err := ParseCaps(strings.Fields(c.add))
		if err != nil {
			t.Fatal(err)
		}
		drop, err := ParseCaps(strings.Fields(c.drop))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := ContainerCaps(add, drop), c.docker&^sysBoot; got != want {
			t.Errorf("--cap-add %q --cap-drop %q: %#x, want %#x", c.add, c.drop, got, want)
		}
	}
	// Linux 6.18 has 41.
	if len(capNames) != 41 {
		t.Errorf("%d capabilities", len(capNames))
	}
}

func TestParseCaps(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
		err   string
	}{
		{nil, "", ""},
		{[]string{"sys_ptrace"}, "CAP_SYS_PTRACE", ""},
		{[]string{"SYS_PTRACE", "net_admin", "cap_sys_ptrace"}, "CAP_NET_ADMIN CAP_SYS_PTRACE", ""},
		{[]string{"all"}, "ALL", ""},
		{[]string{"NOPE"}, "", `unknown capability: "CAP_NOPE"`},
		{[]string{""}, "", "unknown capability"},
	} {
		got, err := ParseCaps(c.names)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: %v, want %q", c.names, err, c.err)
			}
			continue
		}
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%q: %q, %v; want %q", c.names, got, err, c.want)
		}
	}
}
