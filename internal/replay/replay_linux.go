package replay

import "golang.org/x/sys/unix"

// openFlags are what a file is opened with besides for a write replayed.
const openFlags = 0

// isDirectory is what unlink says of a directory.
const isDirectory = unix.EISDIR

func makeNode(fd int, path string, mode uint32) error {
	return unix.Mknodat(fd, path, mode|0o644, 0)
}

// write does nothing: Linux takes the truncate that follows, to the size
// the file has, for a write.
func write(f int) error { return nil }
