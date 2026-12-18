package container

import (
	"errors"
	"fmt"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// Docker's bounds for a CPU quota and its period, in microseconds, and the
// period a quota has by default.
const (
	minCPUPeriod     = 1000
	maxCPUPeriod     = 1000000
	minCPUQuota      = 1000
	defaultCPUPeriod = 100000
)

// QuotaNanoCPUs is the CPU time --cpu-quota and --cpu-period allow, as
// --cpus gives it, in billionths of a CPU: 0 if the quota sets no limit.
// A period of 0 is the default.
func QuotaNanoCPUs(quota, period int64) (int64, error) {
	if period != 0 && (period < minCPUPeriod || period > maxCPUPeriod) {
		return 0, errors.New("CPU cfs period can not be less than 1ms (i.e. 1000) or larger than 1s (i.e. 1000000)")
	}
	if quota > 0 && quota < minCPUQuota {
		return 0, errors.New("CPU cfs quota can not be less than 1ms (i.e. 1000)")
	}
	if quota <= 0 {
		return 0, nil
	}
	if period == 0 {
		period = defaultCPUPeriod
	}
	if quota > 1<<33 { // More than any machine's, and 1e9 times it fits an int64.
		return 0, fmt.Errorf("invalid CPU cfs quota %d", quota)
	}
	return quota * 1e9 / period, nil
}

// SetNanoCPUs gives the container nano billionths of a CPU: that many
// vCPUs, rounded up, and a quota if it is not a whole number of them.
func (c *Config) SetNanoCPUs(nano int64) {
	c.CPUs, c.NanoCPUs = int((nano+1e9-1)/1e9), 0
	if nano%1e9 != 0 {
		c.NanoCPUs = nano
	}
}

// AllNanoCPUs is the CPU time the container may use, in billionths of a
// CPU, whole or not.
func (c *Config) AllNanoCPUs() int64 {
	if c.NanoCPUs != 0 {
		return c.NanoCPUs
	}
	return int64(c.CPUs) * 1e9
}

// Resources are what update changes of a container's resources. What is
// zero stays as it is.
type Resources struct {
	// NanoCPUs is CPU time in billionths of a CPU.
	NanoCPUs int64  `json:"nanoCPUs,omitempty"`
	Memory   uint64 `json:"memory,omitempty"`
	// PidsLimit, when negative, takes the limit away.
	PidsLimit int64 `json:"pidsLimit,omitempty"`
	// CpusetCpus and CpusetMems are --cpuset-cpus and --cpuset-mems.
	CpusetCpus string `json:"cpusetCpus,omitempty"`
	CpusetMems string `json:"cpusetMems,omitempty"`
}

// ErrResourcesRunning refuses to change what a running container's VM
// cannot change.
var ErrResourcesRunning = errors.New("its VM cannot change that while it runs: stop the container first")

// With is c with its resources changed as r says.
func (c *Config) With(r Resources) *Config {
	n := *c
	if r.CpusetMems != "" {
		n.CpusetMems = r.CpusetMems
	}
	if r.CpusetCpus != "" {
		n.CpusetCpus = r.CpusetCpus
	}
	if r.NanoCPUs != 0 {
		n.SetNanoCPUs(r.NanoCPUs)
	}
	if r.Memory != 0 {
		n.Memory = r.Memory
	}
	if r.PidsLimit != 0 {
		n.PidsLimit = max(r.PidsLimit, 0)
	}
	return &n
}

// CheckRunning checks that a running container of configuration c, whose VM
// has so many vCPUs, can have its resources changed as r says. maxMemory is
// the most memory the VM can have plugged while it runs, or 0 if its memory
// cannot change.
func (r Resources) CheckRunning(c *Config, vcpus int, maxMemory uint64) error {
	if r.Memory != 0 && r.Memory != c.Memory {
		if maxMemory == 0 {
			return fmt.Errorf("the container has %d MiB of memory, and %w", c.Memory>>20, ErrResourcesRunning)
		}
		if r.Memory > maxMemory {
			return fmt.Errorf("the container's VM can have at most %d MiB of memory, and %w", maxMemory>>20, ErrResourcesRunning)
		}
	}
	if n := c.With(r).VCPUs(); r.NanoCPUs != 0 && n > vcpus {
		return fmt.Errorf("the container's VM has %d vCPUs, too few for %g CPUs, and %w", vcpus, float64(r.NanoCPUs)/1e9, ErrResourcesRunning)
	}
	return nil
}

// Limits are the limits init holds the container's processes to, in a VM
// with so many vCPUs: no quota for as much CPU time as those have.
//
// A CPU set of fewer CPUs than the VM has vCPUs, given the container while
// it ran, holds its processes to as many of the vCPUs.
func (c *Config) Limits(vcpus int) guestspec.Limits {
	l := guestspec.Limits{PidsLimit: c.PidsLimit}
	if n := c.AllNanoCPUs(); n < int64(vcpus)*1e9 {
		l.NanoCPUs = n
	}
	if n := len(c.CPUSet()); n > 0 && n < vcpus {
		l.CPUs = FormatCPUList(seq(n))
	}
	return l
}
