//go:build linux || freebsd

// Package replay makes a change made elsewhere to a container's files, on
// the host say, once more through the guest's own file system, whose server
// answers without making it, so that the container's watchers see it as they
// would one made there. See fuse.ReplayXattr.
package replay

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// ErrNotReplayed is what Change returns for a change there is nothing to
// replay of.
var ErrNotReplayed = errors.New("not a change to replay")

// A Root is the root of a file system with a replay server, for one
// process to replay changes in: the one its server knows as its replayer.
type Root struct {
	FD int
	// Tell gives the server a value of fuse.ReplayXattr.
	Tell func(value []byte) error
}

func (r *Root) intend(op fuse.IntentOp, mode uint32, c *guestspec.WatchChange, path, old string) error {
	return r.Tell(fuse.Intent{Op: op, Mode: mode, Path: path, Old: old, Inos: c.Inos, OldInos: c.OldInos}.Encode())
}

func (r *Root) drop() { r.Tell([]byte(fuse.ReplayClear)) }

// Change makes c again, path being where it was made and old a rename's old
// name, both relative to the root.
func (r *Root) Change(c guestspec.WatchChange, path, old string) error {
	mode := c.Mode & unix.S_IFMT
	switch c.Op {
	case guestspec.WatchCreate:
		if mode == 0 {
			mode = unix.S_IFREG
		}
		if err := r.intend(fuse.IntentCreate, mode, &c, path, ""); err != nil {
			return err
		}
		var err error
		switch mode {
		case unix.S_IFDIR:
			err = unix.Mkdirat(r.FD, path, 0o755)
		case unix.S_IFLNK:
			err = unix.Symlinkat(".", r.FD, path)
		default:
			err = makeNode(r.FD, path, mode)
		}
		if err != nil {
			r.drop()
			if errors.Is(err, unix.EEXIST) && mode == unix.S_IFREG {
				// The guest knew the name already: the file changed.
				return r.modify(&c, path)
			}
		}
		return err
	case guestspec.WatchRemove:
		if mode == 0 {
			mode = unix.S_IFREG
		}
		if err := r.intend(fuse.IntentRemove, mode, &c, path, ""); err != nil {
			return err
		}
		flags := 0
		if mode == unix.S_IFDIR {
			flags = unix.AT_REMOVEDIR
		}
		err := unix.Unlinkat(r.FD, path, flags)
		if errors.Is(err, isDirectory) && c.Mode == 0 {
			// The host no longer knew it was a directory; the guest did.
			if err = r.intend(fuse.IntentRemove, unix.S_IFDIR, &c, path, ""); err == nil {
				err = unix.Unlinkat(r.FD, path, unix.AT_REMOVEDIR)
			}
		}
		if err != nil {
			r.drop()
		}
		if errors.Is(err, unix.ENOENT) {
			return ErrNotReplayed // removed already, as told twice
		}
		return err
	case guestspec.WatchRename:
		if mode == 0 {
			mode = unix.S_IFREG
		}
		if err := r.intend(fuse.IntentRename, mode, &c, path, old); err != nil {
			return err
		}
		err := unix.Renameat(r.FD, old, r.FD, path)
		if err != nil {
			r.drop()
		}
		return err
	case guestspec.WatchModify:
		if mode != 0 && mode != unix.S_IFREG {
			return ErrNotReplayed // only a file's content is written to
		}
		return r.modify(&c, path)
	}
	return ErrNotReplayed
}

// Refresh has the guest's kernel drop what it caches of the file at path,
// which has changed: the server says so as the replayer opens it. It is
// opened for writing, though nothing is written: FreeBSD's kernel may have
// readers use a handle for reading that is not their own.
func (r *Root) Refresh(path string) error {
	f, err := unix.Openat(r.FD, path, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	return unix.Close(f)
}

// modify replays a write to a file: an open for writing, what the kernel
// takes for a write, and a close, which raise IN_OPEN, IN_MODIFY and
// IN_CLOSE_WRITE. The server answers the open without the page cache, so
// the guest reads what the host wrote.
// If the file is gone from path, renamed or removed since, the server is
// told so first, and shows it as the guest knew it, and the open is tried
// again.
func (r *Root) modify(c *guestspec.WatchChange, path string) error {
	const flags = unix.O_WRONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_NOCTTY | unix.O_CLOEXEC | openFlags
	f, err := unix.Openat(r.FD, path, flags, 0)
	if errors.Is(err, unix.ENOENT) {
		if r.intend(fuse.IntentModify, unix.S_IFREG, c, path, "") != nil {
			return err
		}
		defer r.drop()
		f, err = unix.Openat(r.FD, path, flags, 0)
	}
	if err != nil {
		return err
	}
	defer unix.Close(f)
	if err := write(f); err != nil {
		return fmt.Errorf("writing: %w", err)
	}
	if err := unix.Ftruncate(f, max(c.Size, 0)); err != nil {
		return fmt.Errorf("truncating: %w", err)
	}
	return nil
}
