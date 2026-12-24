package guestfiles

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// xattrs are the PAX records of the extended attributes of f that go in a
// tar: none, as go-archive's are Linux's capabilities alone.
func xattrs(*os.File) map[string]string { return nil }

// opaque is for overlayfs's directories, which FreeBSD has none of.
func opaque(*os.File) bool { return false }

// device is the number of the device st is of, for a tar's header.
func device(st *syscall.Stat_t) (major, minor int64) {
	if k := st.Mode & syscall.S_IFMT; k == syscall.S_IFBLK || k == syscall.S_IFCHR {
		return int64(unix.Major(st.Rdev)), int64(unix.Minor(st.Rdev))
	}
	return 0, 0
}

const sysMkfifoat = 497

// makeNode makes a FIFO: a device is one only in devfs.
func makeNode(dirfd int, name string, mode, _, _ uint32) error {
	if mode&unix.S_IFMT != unix.S_IFIFO {
		return errors.New("FreeBSD has devices in /dev alone: " + name + " cannot be made")
	}
	p, err := unix.BytePtrFromString(name)
	if err != nil {
		return err
	}
	if _, _, e := unix.Syscall(sysMkfifoat, uintptr(dirfd), uintptr(unsafe.Pointer(p)), uintptr(mode&0o7777)); e != 0 {
		return e
	}
	return nil
}

// setXattr sets an attribute of Linux's "user" names, which FreeBSD has too,
// and passes over others, Linux's own.
func setXattr(f *os.File, name, value string) error {
	attr, ok := strings.CutPrefix(name, "user.")
	if !ok || value == "" {
		return nil
	}
	b := []byte(value)
	_, err := unix.ExtattrSetFd(int(f.Fd()), unix.EXTATTR_NAMESPACE_USER, attr, uintptr(unsafe.Pointer(&b[0])), len(b))
	return err
}

// readOnly reports whether what dir is on is mounted read-only.
func readOnly(dir string) bool {
	var fs unix.Statfs_t
	return unix.Statfs(dir, &fs) == nil && fs.Flags&unix.MNT_RDONLY != 0
}

// layers answers RootChanges and RootDiff, which take a writable layer apart
// from the rest: a FreeBSD container's is the host's to keep.
func (s *Server) layers(conn io.Writer, op string) error {
	return s.reply(conn, guestspec.RootReply{Error: "a FreeBSD container has no layers to compare"})
}
