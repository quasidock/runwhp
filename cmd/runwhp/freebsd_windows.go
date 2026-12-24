//go:build windows

package main

import (
	"fmt"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/vmm"
)

// wantsFreeBSD reports whether the container is asked to be a FreeBSD one,
// which run knows before it has the image only if --platform says so.
func (s *runSpec) wantsFreeBSD() bool {
	return s.platform != nil && platform.Normalize(*s.platform).OS == "freebsd"
}

// freebsdRefusal is why a container of s, with the network plan, cannot be
// a FreeBSD one, or nil if it can: what FreeBSD has nothing like, and what
// runwhp does not do for it yet, is refused rather than ignored.
func freebsdRefusal(s *runSpec, network networkOptions) error {
	if s.via != "" {
		return fmt.Errorf("FreeBSD containers cannot be made through %s yet: use runwhp's own run and create", s.via)
	}
	_, member := (&container.Config{NetworkMode: network.mode}).NetworkContainer()
	for _, r := range []struct {
		given bool
		what  string
	}{
		{s.kernel != "" || len(s.modules) > 0 || s.guestInit != "" || len(s.layers) > 0, "--kernel, --module, --guest-init or --layer"},
		{network.mode == container.NetworkHost, "--network host"},
		{member, "--network container:NAME"},
		{s.privileged, "--privileged"},
		{len(s.capAdd) > 0, "--cap-add"},
		{len(s.capDrop) > 0, "--cap-drop"},
		{len(s.security.Given) > 0 || s.security.NoNewPrivileges, "--security-opt"},
		{len(s.deviceCgroupRules) > 0, "--device-cgroup-rule"},
		{s.shmSize != 0, "--shm-size"},
		{len(s.sysctls) > 0, "--sysctl"},
		{s.pidsLimit > 0, "--pids-limit"},
		{s.nanoCPUs%1e9 != 0, "a fraction of a CPU in --cpus"},
		{s.storageSize != defaultDiskSize, "--storage-opt size"},
		{len(s.volumesFrom) > 0, "--volumes-from"},
	} {
		if r.given {
			return fmt.Errorf("FreeBSD containers do not take %s", r.what)
		}
	}
	for _, u := range s.ulimits {
		for _, l := range container.Rlimits([]container.Ulimit{u}) {
			if _, ok := guestspec.FreeBSDRlimit(l.Type); !ok {
				return fmt.Errorf("FreeBSD containers do not take --ulimit %s, a limit of Linux's alone", u.Name)
			}
		}
	}
	for _, m := range s.mounts {
		switch m.kind {
		case guestspec.MountTmpfs:
		case guestspec.MountVolume:
			if m.shared {
				return fmt.Errorf("%s: FreeBSD containers do not share volumes", m.target)
			}
		case guestspec.MountBind:
		default:
			return fmt.Errorf("%s: FreeBSD containers do not take the host's sockets or pipes", m.target)
		}
	}
	return nil
}

// setFreeBSD gives cfg, a FreeBSD container's, the defaults its guest has.
func setFreeBSD(cfg *container.Config, s *runSpec) {
	if s.memoryDefault {
		cfg.Memory = vmm.FreeBSDMemory
	}
}
