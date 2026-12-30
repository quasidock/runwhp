//go:build windows

// Package selfexe says where the running program's own files are.
//
// An installed runwhp is started as bin\runwhp.exe, a hard link to the
// runwhp.exe of one version, versions\X\runwhp.exe, beside which its other
// files are; as runwhp is upgraded, the name goes to the next version's. A
// program must not look beside the path it was started by, then, nor for
// what has that name now: a container that restarts would boot a newer
// runwhp's init. The file a process runs stays the same, though, and its
// other name says which version's it is.
package selfexe

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Path is the running program's file, among the files of its version.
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
	image := ImagePath(os.Getpid())
	if image == "" {
		return started, nil // as good as it was without
	}
	// The name is the one it was started by: a build of runwhp moves a busy
	// program aside, and what the program starts next is the new one.
	return filepath.Join(filepath.Dir(Real(image)), filepath.Base(started)), nil
})

// ImagePath is the program the process pid runs, or empty. It is the name
// the file was opened by, or that name's new one if it was renamed since.
func ImagePath(pid int) string {
	h := windows.CurrentProcess()
	if pid != os.Getpid() {
		var err error
		if h, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)); err != nil {
			return ""
		}
		defer windows.CloseHandle(h)
	}
	for n := uint32(windows.MAX_PATH); n <= 1<<15; n *= 2 {
		buf := make([]uint16, n)
		size := n
		switch err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err {
		case nil:
			return windows.UTF16ToString(buf[:size])
		case windows.ERROR_INSUFFICIENT_BUFFER:
		default:
			return ""
		}
	}
	return ""
}

// Real is the name among a version's files of the program at p, which may
// be a link to it in an installed runwhp's bin, or p.
func Real(p string) string {
	bin := filepath.Dir(p)
	if !strings.EqualFold(filepath.Base(bin), "bin") {
		return p
	}
	fi, err := os.Stat(p)
	if err != nil {
		return p
	}
	for _, name := range linkNames(p) { // without the drive
		of := filepath.Join(filepath.Dir(bin), "versions", filepath.Base(filepath.Dir(name)), filepath.Base(name))
		if there, err := os.Stat(of); err == nil && os.SameFile(fi, there) {
			return of
		}
	}
	return p
}

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procFindFirstName = kernel32.NewProc("FindFirstFileNameW")
	procFindNextName  = kernel32.NewProc("FindNextFileNameW")
)

// linkNames lists the names of the file at p, as paths on its volume.
func linkNames(p string) []string {
	path, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return nil
	}
	buf := make([]uint16, 1<<15)
	n := uint32(len(buf))
	h, _, _ := procFindFirstName.Call(uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0])))
	if windows.Handle(h) == windows.InvalidHandle {
		return nil // or its file system has no links
	}
	defer windows.FindClose(windows.Handle(h))
	var names []string
	for ok := uintptr(1); ok != 0; {
		names = append(names, windows.UTF16ToString(buf))
		n = uint32(len(buf))
		ok, _, _ = procFindNextName.Call(h, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0])))
	}
	return names
}
