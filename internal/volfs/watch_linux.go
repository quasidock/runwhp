//go:build linux

package volfs

import (
	"encoding/json"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// Each container sees its own changes to a shared volume raise inotify
// events, as its kernel makes them, but not the others': their requests
// reach only the server. So the server notes each change a session makes
// and tells every other session whose guest replays changes, a batch at a
// time; that guest's replayer then makes the change again, which its
// session answers as made already. See fuse.ReplayXattr.

const (
	noteEvery      = 20 * time.Millisecond
	notePendingMax = 1 << 16
)

// watchers is the sessions whose guests replay others' changes.
type watchers struct {
	mu   sync.Mutex
	list map[*Session]bool
}

// noted is what a session has yet to tell its guest.
type noted struct {
	mu       sync.Mutex
	pending  []guestspec.WatchChange
	modified map[uint64]bool // inodes with a modify pending
	dropped  int
	wake     chan struct{}
}

// Notes returns the notes the session's guest is to be sent, for
// fuse.Server.Notes.
func (s *Session) Notes() <-chan []byte { return s.notes }

// Claimed implements fuse.ReplayClaimer: the guest replays others' changes
// from now on, so it is told of them.
func (s *Session) Claimed() {
	w := &s.v.watchers
	w.mu.Lock()
	if w.list[s] {
		w.mu.Unlock()
		return
	}
	w.list[s] = true
	w.mu.Unlock()
	go s.sendNotes()
}

// leave stops telling the session of changes, as it closes.
func (s *Session) leave() {
	w := &s.v.watchers
	w.mu.Lock()
	delete(w.list, s)
	w.mu.Unlock()
}

// sendNotes sends what is pending every noteEvery, until the session closes.
func (s *Session) sendNotes() {
	for {
		select {
		case <-s.closed:
			return
		case <-s.note.wake:
		}
		select {
		case <-s.closed:
			return
		case <-time.After(noteEvery):
		}
		s.note.mu.Lock()
		cs := s.note.pending
		s.note.pending, s.note.modified = nil, map[uint64]bool{}
		s.note.mu.Unlock()
		b, err := json.Marshal(cs)
		if err != nil {
			continue
		}
		select {
		case <-s.closed:
			return
		case s.notes <- b:
		}
	}
}

// others returns the sessions, but from, whose guests replay changes.
func (v *Volume) others(from *Session) []*Session {
	w := &v.watchers
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*Session
	for s := range w.list {
		if s != from {
			out = append(out, s)
		}
	}
	return out
}

func (s *Session) queue(c guestspec.WatchChange) {
	n := &s.note
	n.mu.Lock()
	if c.Op == guestspec.WatchModify {
		if n.modified[c.Ino] {
			n.mu.Unlock()
			return
		}
		n.modified[c.Ino] = true
	}
	if len(n.pending) >= notePendingMax {
		n.dropped++
		n.mu.Unlock()
		return
	}
	n.pending = append(n.pending, c)
	n.mu.Unlock()
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// pathOf returns where the directory fd is, relative to the volume's root,
// and the inode numbers of its path's elements; ok is false if it has been
// removed.
func (v *Volume) pathOf(fd int) (rel string, inos []uint64, ok bool) {
	if fd == v.root {
		return "", nil, true
	}
	link, err := readlink(procPath(fd))
	if err != nil || strings.HasSuffix(link, " (deleted)") {
		return "", nil, false
	}
	if link == v.dir {
		return "", nil, true
	}
	rel, ok = strings.CutPrefix(link, v.dir+"/")
	if !ok {
		return "", nil, false
	}
	at := ""
	for _, e := range strings.Split(rel, "/") {
		at = path.Join(at, e)
		var st unix.Stat_t
		if err := unix.Fstatat(v.root, at, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return "", nil, false
		}
		inos = append(inos, st.Ino)
	}
	return rel, inos, true
}

func readlink(p string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlink(p, buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

// nameChange is a change to a name in a directory, noted before it is made
// as a remove or rename needs the name's inode first.
type nameChange struct {
	others []*Session
	dir    string
	inos   []uint64 // the directory's path's
	dirIno uint64
	name   string
	ino    uint64
	mode   uint32
}

// beforeName notes name in p ahead of a change to it, if any other guest
// replays changes; nil if none does.
func (s *Session) beforeName(p *node, name string, needFile bool) *nameChange {
	others := s.v.others(s)
	if len(others) == 0 {
		return nil
	}
	dir, inos, ok := s.v.pathOf(p.fd)
	if !ok {
		return nil
	}
	nc := &nameChange{others: others, dir: dir, inos: inos, dirIno: p.ino, name: name}
	if needFile {
		var st unix.Stat_t
		if unix.Fstatat(p.fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
			nc.ino, nc.mode = st.Ino, st.Mode&unix.S_IFMT
		}
	}
	return nc
}

func (nc *nameChange) path() string { return path.Join(nc.dir, nc.name) }

func (nc *nameChange) pathInos(ino uint64) []uint64 {
	return append(append([]uint64(nil), nc.inos...), ino)
}

// made tells the others of a file made: e is its entry.
func (nc *nameChange) made(e fuse.Entry) {
	if nc == nil {
		return
	}
	c := guestspec.WatchChange{Op: guestspec.WatchCreate, Path: nc.path(), Mode: e.Attr.Mode & unix.S_IFMT,
		Ino: e.Attr.Ino, Dir: nc.dirIno, Inos: nc.pathInos(e.Attr.Ino)}
	for _, o := range nc.others {
		o.queue(c)
	}
}

// removed tells the others of a name removed.
func (nc *nameChange) removed() {
	if nc == nil {
		return
	}
	c := guestspec.WatchChange{Op: guestspec.WatchRemove, Path: nc.path(), Mode: nc.mode, Ino: nc.ino, Dir: nc.dirIno,
		Inos: nc.pathInos(nc.ino)}
	for _, o := range nc.others {
		o.queue(c)
	}
}

// renamed tells the others of nc's name renamed to to's.
func (nc *nameChange) renamed(to *nameChange) {
	if nc == nil || to == nil {
		return
	}
	c := guestspec.WatchChange{Op: guestspec.WatchRename, Path: to.path(), Old: nc.path(), Mode: nc.mode, Ino: nc.ino,
		Dir: to.dirIno, OldDir: nc.dirIno, Inos: to.pathInos(nc.ino), OldInos: nc.pathInos(nc.ino)}
	for _, o := range nc.others {
		o.queue(c)
	}
}

// modified tells the others the file n was written to, or its attributes
// changed.
func (s *Session) modified(n *node) {
	others := s.v.others(s)
	if len(others) == 0 || n.mode != fuse.ModeFile {
		return
	}
	link, err := readlink(procPath(n.fd))
	if err != nil || strings.HasSuffix(link, " (deleted)") {
		return
	}
	rel, ok := strings.CutPrefix(link, s.v.dir+"/")
	if !ok {
		return
	}
	// The inode numbers of its path, so that a guest replaying the write
	// after the file was renamed or removed is shown the file it knew.
	var inos []uint64
	at := ""
	for _, e := range strings.Split(rel, "/") {
		at = path.Join(at, e)
		var st unix.Stat_t
		if unix.Fstatat(s.v.root, at, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return // gone already: what came of it is told next
		}
		inos = append(inos, st.Ino)
	}
	dirIno := s.v.ino
	if len(inos) > 1 {
		dirIno = inos[len(inos)-2]
	}
	c := guestspec.WatchChange{Op: guestspec.WatchModify, Path: rel, Mode: unix.S_IFREG, Ino: n.ino, Dir: dirIno, Inos: inos}
	if fst, err := fstat(n.fd); err == nil {
		c.Size = fst.Size
	}
	for _, o := range others {
		o.queue(c)
	}
}

// Replaying.

// Intend implements fuse.Replayer.
func (s *Session) Intend(c fuse.Context, in fuse.Intent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.Op == "" {
		s.intent = nil
	} else {
		s.intent = &in
	}
	return nil
}

// at reports where the intent names name in p: the element index of its
// path, or of its old path if old, or -1.
func (s *Session) at(it *fuse.Intent, p *node, name string) (k int, old bool) {
	for _, o := range []bool{false, true} {
		pth, inos := it.Path, it.Inos
		if o {
			pth, inos = it.Old, it.OldInos
		}
		if pth == "" {
			continue
		}
		elems := strings.Split(pth, "/")
		if len(inos) == len(elems) {
			for i, e := range elems {
				parent := uint64(fuse.RootID)
				if i > 0 {
					parent = inos[i-1]
				}
				if e == name && p.id == parent {
					return i, o
				}
			}
			continue
		}
		// Without inode numbers, only the last element, by its parent's path.
		dir, _, ok := s.v.pathOf(p.fd)
		if ok && name == elems[len(elems)-1] && dir == path.Dir("/" + pth)[1:] {
			return len(elems) - 1, o
		}
	}
	return -1, false
}

// replayLookup answers the replayer's LOOKUP of name in p, if the intent
// names it: as it was before the change.
func (s *Session) replayLookup(p *node, name string) (fuse.Entry, error, bool) {
	s.mu.Lock()
	it := s.intent
	s.mu.Unlock()
	if it == nil {
		return fuse.Entry{}, nil, false
	}
	k, old := s.at(it, p, name)
	if k < 0 {
		return fuse.Entry{}, nil, false
	}
	elems, inos := strings.Split(it.Path, "/"), it.Inos
	if old {
		elems, inos = strings.Split(it.Old, "/"), it.OldInos
	}
	last := k == len(elems)-1
	var want uint64
	if len(inos) == len(elems) {
		want = inos[k]
	}
	switch {
	case last && it.Op == fuse.IntentModify:
		// The file written to, as it is, unless renamed or removed since:
		// then as the guest knew it.
		if e, err := s.entry(p, name); err == nil {
			if want == 0 || e.Node == want {
				return e, nil, true
			}
			s.Forget(e.Node, 1)
		}
		return s.shown(want, fuse.ModeFile), nil, true
	case last && !old && it.Op != fuse.IntentRemove:
		return fuse.Entry{}, fuse.ENOENT, true // not made yet
	case !last:
		// A directory on the way: as it is, unless it is gone or another.
		if e, err := s.entry(p, name); err == nil {
			if want == 0 || e.Node == want {
				return e, nil, true
			}
			s.Forget(e.Node, 1)
		}
		return s.shown(want, fuse.ModeDir), nil, true
	case old && it.Op == fuse.IntentRename:
		// The file renamed, as it is now at its new name.
		if fd, err := unix.Openat(s.v.root, it.Path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); err == nil {
			if e, err := s.adopt(fd); err == nil {
				return e, nil, true
			}
		}
	}
	return s.shown(want, it.Mode), nil, true
}

// shown counts a lookup of the node the guest knows by id, if any, and
// returns its entry, or a ghost's of the type mode, for a file the volume no
// longer has.
func (s *Session) shown(id uint64, mode uint32) fuse.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.nodes[id]; ok && id != 0 {
		n.lookup++
		a := fuse.Attr{Ino: n.ino, Mode: n.mode | 0o755, Nlink: 1}
		if st, err := fstat(n.fd); err == nil {
			a = attrOf(&st)
			// Removed, the file has no links; the guest knew it with some,
			// and its kernel would take none for its removal, before the
			// change that removes it is replayed.
			a.Nlink = max(a.Nlink, 1)
		}
		return fuse.Entry{Node: id, Attr: a}
	}
	if id == 0 {
		s.ghosts++
		id = ghostID | s.ghosts
	}
	if mode&unix.S_IFMT == 0 {
		mode = unix.S_IFREG
	}
	s.nodes[id] = &node{id: id, fd: -1, ino: id, mode: mode & unix.S_IFMT, lookup: 1, owners: map[uint64]int{}}
	now := time.Now()
	return fuse.Entry{Node: id, Attr: fuse.Attr{Ino: id, Mode: mode&unix.S_IFMT | 0o755, Nlink: 1, Atime: now, Mtime: now, Ctime: now}}
}

// ghostID marks the ids of ghosts the guest knew by no inode number.
const ghostID = 1 << 63

// replayCreate answers the replayer's MKNOD, MKDIR, SYMLINK or CREATE of
// name in p: the file made, as it is, or a ghost if it is gone again.
func (s *Session) replayCreate(parent uint64, name string, mode uint32) (fuse.Entry, error) {
	p, err := s.parent(parent, name)
	if err != nil {
		return fuse.Entry{}, err
	}
	s.mu.Lock()
	it := s.intent
	s.mu.Unlock()
	if it == nil || it.Op != fuse.IntentCreate {
		return fuse.Entry{}, fuse.EPERM
	}
	if k, old := s.at(it, p, name); k != len(strings.Split(it.Path, "/"))-1 || old {
		return fuse.Entry{}, fuse.EPERM
	}
	s.Intend(fuse.Context{}, fuse.Intent{})
	if e, err := s.entry(p, name); err == nil {
		if e.Attr.Mode&unix.S_IFMT == mode&unix.S_IFMT {
			return e, nil
		}
		s.Forget(e.Node, 1)
	}
	var want uint64
	if len(it.Inos) > 0 {
		want = it.Inos[len(it.Inos)-1]
	}
	return s.shown(want, mode), nil
}

// replayDone answers the replayer's UNLINK, RMDIR or RENAME: the change is
// made already.
func (s *Session) replayDone(parent uint64, name string, op fuse.IntentOp) error {
	p, err := s.parent(parent, name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	it := s.intent
	s.mu.Unlock()
	if it == nil || it.Op != op {
		return fuse.EPERM
	}
	if k, _ := s.at(it, p, name); k < 0 {
		return fuse.EPERM
	}
	s.Intend(fuse.Context{}, fuse.Intent{})
	return nil
}

// replayAttr answers the replayer's GETATTR and SETATTR: the file's
// attributes as they are, with a link at least, or a ghost's, of the type
// the guest knew, for a file the volume no longer has.
func (s *Session) replayAttr(id uint64) (fuse.Attr, error) {
	a, err := s.getattr(id)
	if err == nil {
		a.Nlink = max(a.Nlink, 1) // its removal, if any, is yet to be replayed
		return a, nil
	}
	n, nerr := s.node(id)
	if nerr != nil {
		return fuse.Attr{}, err
	}
	now := time.Now()
	return fuse.Attr{Ino: n.ino, Mode: n.mode | 0o644, Nlink: 1, Atime: now, Mtime: now, Ctime: now}, nil
}
