package container

import (
	"errors"
	"strings"
)

// CheckFreeBSD is why the container, if it is a FreeBSD one, cannot have its
// resources changed as r says: its guest has no quotas and no cgroups.
func (c *Config) CheckFreeBSD(r Resources) error {
	switch {
	case !c.FreeBSD():
		return nil
	case r.NanoCPUs%1e9 != 0:
		return errors.New("FreeBSD containers do not take a fraction of a CPU in --cpus")
	case r.PidsLimit > 0:
		return errors.New("FreeBSD containers do not take --pids-limit")
	}
	return nil
}

// FreeBSD reports whether the container is a FreeBSD one: its image is of
// freebsd/amd64, and its guest boots FreeBSD.
func (c *Config) FreeBSD() bool { return strings.HasPrefix(c.Platform, "freebsd/") }

// OS is the container's operating system, as Docker names it.
func (c *Config) OS() string {
	if c.FreeBSD() {
		return "freebsd"
	}
	return "linux"
}
