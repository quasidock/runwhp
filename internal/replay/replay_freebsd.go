package replay

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// openFlags are what a file is opened with besides for a write replayed:
// what is written then goes to the server, past the guest's cache.
const openFlags = unix.O_DIRECT

// isDirectory is what unlink says of a directory.
const isDirectory = unix.EPERM

const sysMkfifoat = 497

// makeNode makes a file by opening it, as FreeBSD's mknod makes none, and
// devices only where devfs has them.
func makeNode(fd int, path string, mode uint32) error {
	switch mode {
	case unix.S_IFREG:
		f, err := unix.Openat(fd, path, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0o644)
		if err != nil {
			return err
		}
		return unix.Close(f)
	case unix.S_IFIFO:
		p, err := unix.BytePtrFromString(path)
		if err != nil {
			return err
		}
		if _, _, e := unix.Syscall(sysMkfifoat, uintptr(fd), uintptr(unsafe.Pointer(p)), 0o644); e != 0 {
			return e
		}
		return nil
	}
	return ErrNotReplayed
}

// write writes a byte, which the server takes without writing it: FreeBSD
// tells watchers of a truncate as a change of attributes alone. The truncate
// that follows has the kernel forget what the byte did to the file's size.
func write(f int) error {
	_, err := unix.Pwrite(f, []byte{0}, 0)
	return err
}
