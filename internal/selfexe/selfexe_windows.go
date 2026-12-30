//go:build windows

// Package selfexe says where the running program's own files are.
//
// An installed runwhp is started through a junction, current, which leads
// to the folder of one version, and is made to lead to another as runwhp is
// upgraded. os.Executable names the program by the path it was started by,
// so what lies beside it by that path may be another version's a moment
// later: a container that restarts would boot a newer runwhp's init. Windows
// itself keeps the file a process runs, whose folder stays its version's.
package selfexe

import (
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
)

// Path is the running program's file, by a path with no junction in it.
func Path() (string, error) { return path() }

// File is the file called name beside the running program.
func File(name string) (string, error) {
	p, err := path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), name), nil
}

var path = sync.OnceValues(func() (string, error) {
	started, err := os.Executable()
	if err != nil {
		return "", err
	}
	real, err := imagePath()
	if err != nil {
		return started, nil // as good as it was without
	}
	// The name is the one it was started by: a build of runwhp moves a busy
	// program aside, and what the program starts next is the new one.
	return filepath.Join(filepath.Dir(real), filepath.Base(started)), nil
})

// imagePath is the path Windows has for the file this process runs.
func imagePath() (string, error) {
	for n := uint32(windows.MAX_PATH); ; n *= 2 {
		buf := make([]uint16, n)
		size := n
		err := windows.QueryFullProcessImageName(windows.CurrentProcess(), 0, &buf[0], &size)
		if err == nil {
			return windows.UTF16ToString(buf[:size]), nil
		}
		if err != windows.ERROR_INSUFFICIENT_BUFFER || n >= 1<<15 {
			return "", err
		}
	}
}
