//go:build linux

package main

import "testing"

func TestIsMemberCgroup(t *testing.T) {
	for _, c := range []struct {
		data string
		want bool
	}{
		{"0::/pod/m3\n", true},
		{"0::/pod/m12/sub\n", true},
		{"0::/pod/container\n", false},
		{"0::/pod/container/docker/abc\n", false},
		{"0::/pod/mx\n", false},
		{"0::/pod/m\n", false},
		{"0::/\n", false},
		{"", false},
	} {
		if got := isMemberCgroup([]byte(c.data)); got != c.want {
			t.Errorf("%q: %v", c.data, got)
		}
	}
}

func TestProcFilter(t *testing.T) {
	read := func(s string) func() ([]byte, error) { return func() ([]byte, error) { return []byte(s), nil } }
	// The guest's own container, with no members: no cgroup is read.
	f := procFilter{}
	if !f.skipPid(1) || !f.skipPid(2) || f.skipPid(3) || !f.skipParent(2) || f.skipParent(1) {
		t.Errorf("own, no members: %+v", f)
	}
	if f.skipCgroup(func() ([]byte, error) { t.Fatal("read a cgroup without members"); return nil, nil }) {
		t.Error("skipped by cgroup without members")
	}
	// With members, their inits and processes are passed over.
	f = procFilter{inits: map[int]bool{40: true}}
	if !f.skipPid(40) || f.skipPid(41) {
		t.Errorf("member init: %+v", f)
	}
	if !f.skipCgroup(read("0::/pod/m1\n")) || f.skipCgroup(read("0::/pod/container\n")) {
		t.Error("cgroups")
	}
	// A member init's own /proc: pid 1 is the member init, and 2 is the
	// container's, as are its children.
	f = procFilter{member: true}
	if !f.skipPid(1) || f.skipPid(2) || f.skipParent(2) {
		t.Errorf("member: %+v", f)
	}
}

func TestCPUUsage(t *testing.T) {
	if n := cpuUsage([]byte("usage_usec 1234\nuser_usec 1000\nsystem_usec 234\n")); n != 1234 {
		t.Errorf("%d", n)
	}
	if cpuUsage(nil) != 0 {
		t.Error("empty")
	}
}
