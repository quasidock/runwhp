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

// Limits are the limits init holds the container's processes to, in a VM
// with so many vCPUs: no quota for as much CPU time as those have.
func (c *Config) Limits(vcpus int) guestspec.Limits {
	l := guestspec.Limits{PidsLimit: c.PidsLimit}
	if n := c.AllNanoCPUs(); n < int64(vcpus)*1e9 {
		l.NanoCPUs = n
	}
	return l
}
