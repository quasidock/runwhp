//go:build windows

package volume

import "fmt"

// WrongSystem is why a container cannot have volume v: a FreeBSD container
// needs one with UFS, and a Linux container one without.
func WrongSystem(v *Volume, freebsd bool) error {
	if freebsd {
		return fmt.Errorf("volume %s is for Linux containers: a FreeBSD container takes a volume it made itself, or one made with 'runwhp volume create -o type=ufs NAME'", v.Name)
	}
	return fmt.Errorf("volume %s is for FreeBSD containers: it has FreeBSD's file system, UFS", v.Name)
}
