package container

import "strings"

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
