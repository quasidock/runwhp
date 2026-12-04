//go:build linux

package main

import (
	"fmt"
	"sync"
	"time"
	"unsafe"

	profiles "github.com/moby/profiles/seccomp"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/seccomp"
)

// containerSeccomp is the container's filter, made as init starts the
// container, for its process and every exec: nil for none.
var containerSeccomp *seccompFilter

// confineJobs make the container's seccomp filter and load its device
// program while init goes on starting it, from the moment it has the spec:
// each takes a millisecond or two.
var confineJobs struct {
	wg               sync.WaitGroup
	seccomp, devices error
	devicesFD        int
	devicesWanted    bool
}

// startConfinement starts the jobs.
func startConfinement(spec *guestspec.Spec) {
	confineJobs.wg.Go(func() {
		t := time.Now()
		confineJobs.seccomp = loadSeccomp(spec)
		stamp("seccomp filter made")
		debugf("seccomp filter made in %v", time.Since(t))
	})
	if spec.Devices != nil {
		confineJobs.devicesWanted = true
		confineJobs.wg.Go(func() {
			t := time.Now()
			confineJobs.devicesFD, confineJobs.devices = loadDeviceProgram(spec.Devices)
			stamp("device program loaded")
			debugf("device program loaded in %v", time.Since(t))
		})
	}
}

// waitConfinement waits for the jobs, before the container's process
// starts, attaches the device program to the container's cgroup, and
// returns what failed.
func waitConfinement() error {
	t := time.Now()
	confineJobs.wg.Wait()
	debugf("waited %v for the seccomp filter and device program", time.Since(t))
	if err := confineJobs.seccomp; err != nil {
		return err
	}
	if !confineJobs.devicesWanted {
		return nil
	}
	err := confineJobs.devices
	if err == nil {
		t := time.Now()
		err = cgroup.attachDevices(confineJobs.devicesFD)
		unix.Close(confineJobs.devicesFD)
		stamp("device program attached")
		debugf("device program attached in %v", time.Since(t))
	}
	if err != nil {
		return fmt.Errorf("limiting the container's devices: %w", err)
	}
	return nil
}

// loadSeccomp makes the container's filter from its profile: resolved, if
// it is Docker's, against the container's capabilities and this kernel, as
// Docker's daemon does, and compiled.
func loadSeccomp(spec *guestspec.Spec) error {
	if spec.Seccomp == nil {
		return nil
	}
	p := spec.Seccomp.Resolved
	if p == nil {
		caps := guestspec.AllCaps
		if spec.Caps != nil {
			caps = *spec.Caps
		}
		rs := &specs.Spec{Process: &specs.Process{Capabilities: &specs.LinuxCapabilities{Bounding: caps.Names()}}}
		var err error
		if len(spec.Seccomp.Profile) == 0 {
			p, err = profiles.GetDefaultProfile(rs)
		} else {
			p, err = profiles.LoadProfile(string(spec.Seccomp.Profile), rs)
		}
		if err != nil {
			return fmt.Errorf("resolving the seccomp profile: %w", err)
		}
		if p == nil {
			return nil // a profile with nothing in it, as Docker takes one
		}
	}
	f, err := seccomp.Compile(p)
	if err != nil {
		return fmt.Errorf("compiling the seccomp profile: %w", err)
	}
	containerSeccomp = newSeccompFilter(f)
	debugf("seccomp: %d instructions", len(f.Instructions))
	return nil
}

func newSeccompFilter(f *seccomp.Filter) *seccompFilter {
	sf := &seccompFilter{insns: make([]unix.SockFilter, len(f.Instructions)), flags: uintptr(f.Flags)}
	for i, in := range f.Instructions {
		sf.insns[i] = unix.SockFilter{Code: in.Code, Jt: in.Jt, Jf: in.Jf, K: in.K}
	}
	sf.prog = unix.SockFprog{Len: uint16(len(sf.insns)), Filter: (*unix.SockFilter)(unsafe.Pointer(&sf.insns[0]))}
	return sf
}
