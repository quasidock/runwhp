//go:build linux

package main

import (
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestMemberNames(t *testing.T) {
	defer func() { memberIndex = 0 }()
	memberIndex = 0
	if serial(guestspec.ScratchSerial) != "scratch" || fsTag(guestspec.FSTag) != "runwhp" || port(guestspec.ExecPort) != guestspec.ExecPort {
		t.Errorf("init's own: %q %q %d", serial(guestspec.ScratchSerial), fsTag(guestspec.FSTag), port(guestspec.ExecPort))
	}
	memberIndex = 4
	if serial(guestspec.LayersSerial) != "m4-layers" || fsTag(guestspec.FSTagDelegated) != "m4-runwhp-delegated" {
		t.Errorf("member 4: %q %q", serial(guestspec.LayersSerial), fsTag(guestspec.FSTagDelegated))
	}
	if k, p := guestspec.PortMember(port(guestspec.RootPort)); k != 4 || p != guestspec.RootPort {
		t.Errorf("member 4's root port: %d %d", k, p)
	}
}

func TestMemberDirs(t *testing.T) {
	// Each of init's own mounts in the initramfs is below one a member
	// init hides, but etcDir and the cgroup hierarchy, which it shares.
	for _, p := range []string{"/layers/0", initLayerDir, "/rw", sharesDir, delegatedDir, volumeDir(3), anonDir(1), socketDir} {
		hidden := false
		for _, d := range memberDirs {
			if p == d || len(p) > len(d) && p[:len(d)+1] == d+"/" {
				hidden = true
			}
		}
		if !hidden {
			t.Errorf("%s is not hidden from a member", p)
		}
	}
	for _, d := range memberDirs {
		if d == etcDir || d == cgroupDir {
			t.Errorf("a member hides %s", d)
		}
	}
}
