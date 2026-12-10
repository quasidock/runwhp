//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// The host tells init, on guestspec.WatchPort, of the changes it makes to
// the container's bind mounts, and other containers to its shared volumes.
// Init's replayer makes each again through the guest's file system, which
// its server answers without making it, so that inotify raises the events
// the container's watchers would see had the change been made here; see
// fuse.ReplayXattr. It replays only changes to what something watches: a
// replay costs a few requests to the host, and most containers watch
// nothing.

// replayer runs every replay on one thread, whose id the file systems'
// servers know as the replayer's: whatever else that thread asked of them
// would be answered as a replay.
type replayer struct {
	work chan func()
}

func newReplayer() *replayer {
	r := &replayer{work: make(chan func())}
	go func() {
		runtime.LockOSThread() // for good: the thread is the replayer's
		for f := range r.work {
			f()
		}
	}()
	return r
}

// do runs f on the replayer's thread.
func (r *replayer) do(f func()) {
	done := make(chan struct{})
	r.work <- func() {
		defer close(done)
		f()
	}
	<-done
}

// watchFS is a file system whose changes made elsewhere init replays.
type watchFS struct {
	fd  int    // the mount's root
	dev uint64 // the kernel's s_dev of it, as inotify's fdinfo shows it
}

type watchServer struct {
	r       *replayer
	shares  *watchFS // nil if none
	deleg   *watchFS
	volumes map[int]*watchFS // shared volumes, by index in Spec's volumes

	censusAt time.Time
	watched  map[uint64]map[uint64]bool // inodes watched, by s_dev
}

// startWatchServer claims the replayer's role on the shares' and shared
// volumes' file systems and listens on WatchPort, or logs why it cannot. It
// runs before the container's process starts, so that no process of the
// container's can claim the role first.
func startWatchServer(spec *guestspec.Spec) {
	if !spec.Watch {
		return
	}
	s := &watchServer{r: newReplayer(), volumes: map[int]*watchFS{}}
	claim := func(fd int, what string) *watchFS {
		if err := unix.Fsetxattr(fd, fuse.ReplayXattr, []byte(fuse.ReplayClaim), 0); err != nil {
			logf("changes made elsewhere to %s will raise no inotify events: %v", what, err)
			return nil
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return nil
		}
		return &watchFS{fd: fd, dev: kernelDev(st.Dev)}
	}
	s.r.do(func() {
		if storage.shares >= 0 {
			s.shares = claim(storage.shares, "the bind mounts")
		}
		if storage.delegated >= 0 {
			s.deleg = claim(storage.delegated, "the delegated bind mounts")
		}
		for j, fd := range storage.sharedVolumes {
			if fs := claim(fd, "a shared volume"); fs != nil {
				s.volumes[storage.sharedIndex[j]] = fs
			}
		}
	})
	if s.shares == nil && s.deleg == nil && len(s.volumes) == 0 {
		return
	}
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port(guestspec.WatchPort)})
		if err == nil {
			err = unix.Listen(fd, 1)
		}
		if err != nil {
			unix.Close(fd)
		}
	}
	if err != nil {
		logf("host changes to bind mounts will raise no inotify events: vsock: %v", err)
		return
	}
	go func() {
		for {
			nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
				continue
			}
			if err != nil {
				logf("watch server: accept: %v", err)
				return
			}
			conn := os.NewFile(uintptr(nfd), "vsock")
			if err := s.serve(conn); err != nil {
				debugf("watch server: %v", err)
			}
			conn.Close()
		}
	}()
}

// kernelDev turns stat's st_dev into the kernel's dev_t, which fdinfo
// prints: MAJOR<<20 | MINOR.
func kernelDev(dev uint64) uint64 {
	return uint64(unix.Major(dev))<<20 | uint64(unix.Minor(dev))
}

// serve replays the batches the host sends on conn, answering each.
func (s *watchServer) serve(conn *os.File) error {
	r := bufio.NewReaderSize(conn, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return err
		}
		var b guestspec.WatchBatch
		if err := json.Unmarshal(line, &b); err != nil {
			return err
		}
		ack := guestspec.WatchAck{Seq: b.Seq}
		s.refreshCensus(len(b.Changes))
		for _, c := range b.Changes {
			switch ok, err := s.replay(c); {
			case ok:
				ack.Replayed++
			case err != nil && len(ack.Errors) < 4:
				ack.Errors = append(ack.Errors, fmt.Sprintf("%s of %s: %v", c.Op, c.Path, err))
				fallthrough
			default:
				ack.Skipped++
			}
		}
		out, _ := json.Marshal(ack)
		if _, err := conn.Write(append(out, '\n')); err != nil {
			return err
		}
	}
}

// censusFor is how long a census of the watches holds: one costs about a
// millisecond for every 300 descriptors the guest's processes hold, and a
// watch added since, on a directory made a moment ago, has its watcher read
// the directory, which shows what the changes not replayed made.
const censusFor = 100 * time.Millisecond

func (s *watchServer) refreshCensus(n int) {
	if n == 0 || time.Since(s.censusAt) < censusFor && s.watched != nil {
		return
	}
	s.watched = inotifyCensus("/proc")
	s.censusAt = time.Now()
}

// inotifyCensus lists the inodes every process's inotify instances watch,
// by device, from proc's fdinfo.
func inotifyCensus(proc string) map[uint64]map[uint64]bool {
	out := map[uint64]map[uint64]bool{}
	pids, _ := os.ReadDir(proc)
	for _, p := range pids {
		if c := p.Name()[0]; c < '0' || c > '9' {
			continue
		}
		dir := proc + "/" + p.Name()
		fds, _ := os.ReadDir(dir + "/fd")
		for _, f := range fds {
			if link, err := os.Readlink(dir + "/fd/" + f.Name()); err != nil || link != "anon_inode:inotify" {
				continue
			}
			b, err := os.ReadFile(dir + "/fdinfo/" + f.Name())
			if err != nil {
				continue
			}
			parseInotifyFdinfo(string(b), out)
		}
	}
	return out
}

// parseInotifyFdinfo adds the watches an inotify descriptor's fdinfo lists,
// "inotify wd:1 ino:1a2b sdev:19 mask:fce ...", to out.
func parseInotifyFdinfo(info string, out map[uint64]map[uint64]bool) {
	for _, line := range strings.Split(info, "\n") {
		if !strings.HasPrefix(line, "inotify ") {
			continue
		}
		var ino, dev uint64
		var okIno, okDev bool
		for _, f := range strings.Fields(line) {
			k, v, _ := strings.Cut(f, ":")
			switch k {
			case "ino":
				n, err := strconv.ParseUint(v, 16, 64)
				ino, okIno = n, err == nil
			case "sdev":
				n, err := strconv.ParseUint(v, 16, 64)
				dev, okDev = n, err == nil
			}
		}
		if okIno && okDev {
			if out[dev] == nil {
				out[dev] = map[uint64]bool{}
			}
			out[dev][ino] = true
		}
	}
}

// wants reports whether anything watches what c changed on fs: the file,
// the directory it is in, or, for a rename, the directory it left. An inode
// number the host gives as 0 is one the guest does not know, and so cannot
// watch.
func (s *watchServer) wants(fs *watchFS, c guestspec.WatchChange) bool {
	set := s.watched[fs.dev]
	if len(set) == 0 {
		return false
	}
	return c.Ino != 0 && set[c.Ino] || c.Dir != 0 && set[c.Dir] || c.OldDir != 0 && set[c.OldDir]
}

// replay replays c, if anything watches it, and reports whether it did, or
// why it could not.
func (s *watchServer) replay(c guestspec.WatchChange) (bool, error) {
	fs := s.shares
	if c.Delegated {
		fs = s.deleg
	}
	rel := func(p string) string {
		if p == "" {
			return strconv.Itoa(c.Share)
		}
		return strconv.Itoa(c.Share) + "/" + p
	}
	if c.Volume != nil {
		// A shared volume's paths are its server's, from the root.
		fs, rel = s.volumes[*c.Volume], func(p string) string { return p }
	}
	if fs == nil || !s.wants(fs, c) {
		return false, nil
	}
	var err error
	s.r.do(func() { err = replayChange(fs.fd, c, rel(c.Path), rel(c.Old)) })
	if errors.Is(err, errNotReplayed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	debugf("replayed %s of %s", c.Op, c.Path)
	return true, nil
}

var errNotReplayed = errors.New("not a change to replay")

// replayChange makes c again under the root fd, path being where it was
// made and old a rename's old name, both relative to fd. It runs on the
// replayer's thread.
func replayChange(fd int, c guestspec.WatchChange, path, old string) error {
	intend := func(op fuse.IntentOp, mode uint32, p, o string) error {
		in := fuse.Intent{Op: op, Mode: mode, Path: p, Old: o, Inos: c.Inos, OldInos: c.OldInos}
		return unix.Fsetxattr(fd, fuse.ReplayXattr, in.Encode(), 0)
	}
	drop := func() { unix.Fsetxattr(fd, fuse.ReplayXattr, []byte(fuse.ReplayClear), 0) }
	// A file written to and renamed or removed since is to be shown to the
	// replayer as the guest knew it.
	modifyIntent := func() (func(), error) {
		if err := intend(fuse.IntentModify, unix.S_IFREG, path, ""); err != nil {
			return nil, err
		}
		return drop, nil
	}
	mode := c.Mode & unix.S_IFMT
	switch c.Op {
	case guestspec.WatchCreate:
		if mode == 0 {
			mode = unix.S_IFREG
		}
		if err := intend(fuse.IntentCreate, mode, path, ""); err != nil {
			return err
		}
		var err error
		switch mode {
		case unix.S_IFDIR:
			err = unix.Mkdirat(fd, path, 0o755)
		case unix.S_IFLNK:
			err = unix.Symlinkat(".", fd, path)
		default:
			err = unix.Mknodat(fd, path, mode|0o644, 0)
		}
		if err != nil {
			drop()
			if errors.Is(err, unix.EEXIST) && mode == unix.S_IFREG {
				// The guest knew the name already: the file changed.
				return modifyAt(fd, path, c.Size, modifyIntent)
			}
		}
		return err
	case guestspec.WatchRemove:
		if mode == 0 {
			mode = unix.S_IFREG
		}
		if err := intend(fuse.IntentRemove, mode, path, ""); err != nil {
			return err
		}
		flags := 0
		if mode == unix.S_IFDIR {
			flags = unix.AT_REMOVEDIR
		}
		err := unix.Unlinkat(fd, path, flags)
		if errors.Is(err, unix.EISDIR) && c.Mode == 0 {
			// The host no longer knew it was a directory; the guest did.
			if err = intend(fuse.IntentRemove, unix.S_IFDIR, path, ""); err == nil {
				err = unix.Unlinkat(fd, path, unix.AT_REMOVEDIR)
			}
		}
		if err != nil {
			drop()
		}
		if errors.Is(err, unix.ENOENT) {
			return errNotReplayed // removed already, as told twice
		}
		return err
	case guestspec.WatchRename:
		if mode == 0 {
			mode = unix.S_IFREG
		}
		if err := intend(fuse.IntentRename, mode, path, old); err != nil {
			return err
		}
		err := unix.Renameat(fd, old, fd, path)
		if err != nil {
			drop()
		}
		return err
	case guestspec.WatchModify:
		if mode != 0 && mode != unix.S_IFREG {
			return errNotReplayed // only a file's content is written to
		}
		return modifyAt(fd, path, c.Size, modifyIntent)
	}
	return errNotReplayed
}

// modifyAt replays a write to a file: an open for writing, a truncate to the
// size it has, and a close, which raise IN_OPEN, IN_MODIFY and
// IN_CLOSE_WRITE. The server answers the open without the page cache, so
// the guest reads what the host wrote.
// If the file is gone from path, renamed or removed since, intend says so to
// the server first, and the open is tried again.
func modifyAt(fd int, path string, size int64, intend func() (func(), error)) error {
	const flags = unix.O_WRONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_NOCTTY | unix.O_CLOEXEC
	f, err := unix.Openat(fd, path, flags, 0)
	if errors.Is(err, unix.ENOENT) {
		done, ierr := intend()
		if ierr != nil {
			return err
		}
		defer done()
		f, err = unix.Openat(fd, path, flags, 0)
	}
	if err != nil {
		return err
	}
	defer unix.Close(f)
	if err := unix.Ftruncate(f, max(size, 0)); err != nil {
		return fmt.Errorf("truncating: %w", err)
	}
	return nil
}
