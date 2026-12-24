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

// allXattrs are the PAX records of f's attributes with names of FreeBSD's
// "user" namespace, as setXattr takes them, for a layer.
func allXattrs(f *os.File) map[string]string {
	fd := int(f.Fd())
	n, err := unix.ExtattrListFd(fd, unix.EXTATTR_NAMESPACE_USER, 0, 0)
	if err != nil || n <= 0 {
		return nil
	}
	list := make([]byte, n)
	if n, err = unix.ExtattrListFd(fd, unix.EXTATTR_NAMESPACE_USER, uintptr(unsafe.Pointer(&list[0])), len(list)); err != nil {
		return nil
	}
	records := map[string]string{}
	// Each name comes after a byte with its length.
	for list = list[:min(n, len(list))]; len(list) > 0 && int(list[0]) < len(list); {
		name := string(list[1 : 1+int(list[0])])
		list = list[1+int(list[0]):]
		size, err := unix.ExtattrGetFd(fd, unix.EXTATTR_NAMESPACE_USER, name, 0, 0)
		if err != nil || size <= 0 {
			continue
		}
		value := make([]byte, size)
		if size, err = unix.ExtattrGetFd(fd, unix.EXTATTR_NAMESPACE_USER, name, uintptr(unsafe.Pointer(&value[0])), len(value)); err != nil {
			continue
		}
		records[paxSchilyXattr+"user."+name] = string(value[:size])
	}
	return records
}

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

// layers answers RootChanges and RootDiff: a FreeBSD container's writable
// layer is the host's to keep, below its file system, so its files are
// compared with its image's. UFS gives a file another change time with
// whatever is done to it, its contents, owner or links, and a program
// cannot set that; the file keeps its number, and its generation tells it
// from a later one that has the number again.
func (s *Server) layers(conn io.Writer, op string) error {
	now, done, err := s.Root()
	if err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	defer done()
	// What a program wrote through a mapping changes the file's time only as
	// its pages are written, which this has begin.
	if err := unix.Sync(); err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	c := &comparison{now: now, was: s.Base, skip: s.Skip, exclude: s.Anon, hidden: s.Hidden, same: func(a, b *unix.Stat_t) bool {
		return a.Ino == b.Ino && a.Gen == b.Gen && a.Ctim == b.Ctim
	}}
	cs, err := c.changes()
	if err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	if op == guestspec.RootChanges {
		return s.reply(conn, guestspec.RootReply{Changes: cs})
	}
	if err := s.reply(conn, guestspec.RootReply{}); err != nil {
		return err
	}
	return c.tar(conn, cs)
}
