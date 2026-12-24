package guestfiles

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const opaqueXattr = "trusted.overlay.opaque"

// xattrs are the PAX records of the extended attributes of f that go in a
// tar: go-archive's, the capabilities alone.
func xattrs(f *os.File) map[string]string {
	if c, err := fgetxattr(f, "security.capability"); err == nil && c != nil {
		const xattrCapsSz2, versionOffset, vfsCapRevision2, vfsCapRevision3 = 20, 3, 2, 3
		if len(c) > versionOffset && c[versionOffset] == vfsCapRevision3 && len(c) >= xattrCapsSz2 {
			c[versionOffset] = vfsCapRevision2
			c = c[:xattrCapsSz2]
		}
		return map[string]string{paxSchilyXattr + "security.capability": string(c)}
	}
	return nil
}

// allXattrs are all that a layer keeps, which are the same.
func allXattrs(f *os.File) map[string]string { return xattrs(f) }

// opaque reports whether the directory f is overlayfs's opaque kind.
func opaque(f *os.File) bool {
	v, err := fgetxattr(f, opaqueXattr)
	return err == nil && string(v) == "y"
}

// device is the number of the device st is of, for a tar's header.
func device(st *syscall.Stat_t) (major, minor int64) {
	if st.Mode&unix.S_IFBLK != 0 || st.Mode&unix.S_IFCHR != 0 {
		return int64(unix.Major(st.Rdev)), int64(unix.Minor(st.Rdev))
	}
	return 0, 0
}

// makeNode makes a device or a FIFO.
func makeNode(dirfd int, name string, mode, major, minor uint32) error {
	return unix.Mknodat(dirfd, name, mode, int(unix.Mkdev(major, minor)))
}

func setXattr(f *os.File, name, value string) error {
	return unix.Fsetxattr(int(f.Fd()), name, []byte(value), 0)
}

// readOnly reports whether what dir is on is mounted read-only.
func readOnly(dir string) bool {
	var fs unix.Statfs_t
	return unix.Statfs(dir, &fs) == nil && fs.Flags&unix.ST_RDONLY != 0
}

func fgetxattr(f *os.File, attr string) ([]byte, error) {
	buf := make([]byte, 128)
	for {
		n, err := unix.Fgetxattr(int(f.Fd()), attr, buf)
		switch {
		case errors.Is(err, unix.ERANGE):
			buf = make([]byte, 2*len(buf))
			continue
		case errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP):
			return nil, nil
		case err != nil:
			return nil, err
		}
		return buf[:n], nil
	}
}
