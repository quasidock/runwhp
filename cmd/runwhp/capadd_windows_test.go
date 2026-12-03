//go:build windows

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestParseCapAdd(t *testing.T) {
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
		{[]string{"NET_ADMIN", "cap_sys_boot"}, "", "SYS_BOOT is not supported"},
	} {
		got, err := parseCapAdd(c.names)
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
	// Linux 6.18 has 41.
	if len(capabilities) != 41 || !slices.IsSorted(capabilities) {
		t.Errorf("%d capabilities, sorted %v", len(capabilities), slices.IsSorted(capabilities))
	}
}
