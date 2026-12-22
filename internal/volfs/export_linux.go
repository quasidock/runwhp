//go:build linux

package volfs

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// Moving a session to another server.
//
// A volume a running container has to itself is served to others by that
// container's guest; when the container ends, its sessions move to a guest
// of the volume's own, which mounts the same disk once the first has let
// it go. Export records what a guest's kernel knows the session by: its
// nodes, which are inode numbers, its open files and their locks, and its
// claims. Import, on the other mount, opens them all again: each node by
// the path it had, if that still names its inode, else by its file handle;
// each open file from its node, with its flags, and a listing at the
// offset it had reached, as ext4's offsets are its names' hashes, kept on
// disk; and takes its locks again, which nobody else can hold, as the
// guest that served them has let the disk go.
//
// The session must be idle as it is exported: no request being served, as
// the stream that carries them has stopped. It must hold no leases: the
// guest serving a volume its container has to itself grants none.
//
// A file removed while open lives only as long as the mount that had it:
// it is gone on the other, and its node and handles with it, which the
// guest's kernel then gets ESTALE and EBADF for.

// SessionState is a session as Export records it.
type SessionState struct {
	Token         string                  `json:"token"`
	Nodes         []NodeState             `json:"nodes"`
	Handles       []HandleState           `json:"handles,omitempty"`
	NextFh        uint64                  `json:"nextFh"`
	Ghosts        uint64                  `json:"ghosts,omitempty"`
	Breaking      bool                    `json:"breaking,omitempty"`
	UncachedUntil int64                   `json:"uncachedUntil,omitempty"`
	Claimed       bool                    `json:"claimed,omitempty"`
	Notes         []guestspec.WatchChange `json:"notes,omitempty"`
	Intent        *fuse.Intent            `json:"intent,omitempty"`
	Stream        fuse.StreamState        `json:"stream"`
}

// NodeState is one node of a session.
type NodeState struct {
	ID     uint64 `json:"id"`
	Mode   uint32 `json:"mode"` // type bits
	Lookup uint64 `json:"lookup"`
	// Ghost says the guest was shown it, removed, by the replayer: it has
	// no file.
	Ghost bool `json:"ghost,omitempty"`
	// Path is where it was, relative to the volume's root, if known;
	// Handle and HandleType its file handle.
	Path       string `json:"path,omitempty"`
	Handle     []byte `json:"handle,omitempty"`
	HandleType int32  `json:"handleType,omitempty"`
	// Owners are the POSIX lock owners with locks on it.
	Owners []OwnerState `json:"owners,omitempty"`
}

// OwnerState is one lock owner's locks on a file.
type OwnerState struct {
	Owner uint64      `json:"owner"`
	Locks []LockRange `json:"locks"`
}

// LockRange is one lock: Type is unix.F_RDLCK or unix.F_WRLCK; Len 0 is to
// the end of the file.
type LockRange struct {
	Type  int16 `json:"type"`
	Start int64 `json:"start"`
	Len   int64 `json:"len"`
}

// HandleState is one open file of a session.
type HandleState struct {
	Fh   uint64 `json:"fh"`
	Node uint64 `json:"node"`
	// Replay says it is the replayer's, with no file of its own.
	Replay bool `json:"replay,omitempty"`
	Flags  int  `json:"flags,omitempty"`
	Dir    bool `json:"dir,omitempty"`
	// Pos is a listing's offset: of the first entry read but not sent, or
	// of the next read.
	Pos uint64 `json:"pos,omitempty"`
	// Flock is the flock(2) lock held on it: unix.LOCK_SH, LOCK_EX or 0.
	Flock int `json:"flock,omitempty"`
}

// Export records the session, idle, for Import on another mount of the
// volume, under token.
func (s *Session) Export(token string, stream fuse.StreamState) (SessionState, error) {
	st := SessionState{Token: token, Stream: stream, Breaking: s.breaking.Load(), UncachedUntil: s.uncachedUntil.Load()}
	w := &s.v.watchers
	w.mu.Lock()
	st.Claimed = w.list[s]
	w.mu.Unlock()
	s.note.mu.Lock()
	st.Notes = append(st.Notes, s.note.pending...)
	s.note.mu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	st.NextFh, st.Ghosts = s.nextFh, s.ghosts
	if s.intent != nil {
		in := *s.intent
		st.Intent = &in
	}
	for _, n := range s.nodes {
		ns := NodeState{ID: n.id, Mode: n.mode, Lookup: n.lookup}
		switch {
		case n.id == fuse.RootID:
		case n.fd < 0:
			ns.Ghost = true
		default:
			if p, ok := s.v.nodePath(n.fd); ok {
				ns.Path = p
			}
			h, _, err := unix.NameToHandleAt(n.fd, "", unix.AT_EMPTY_PATH)
			if err != nil && ns.Path == "" {
				// Neither: it cannot be found again.
				continue
			}
			if err == nil {
				ns.Handle, ns.HandleType = h.Bytes(), h.Type()
			}
		}
		for owner, fd := range n.owners {
			locks, err := heldLocks(fd, "OFDLCK")
			if err != nil {
				return st, fmt.Errorf("the locks of owner %#x on node %d: %w", owner, n.id, err)
			}
			if len(locks) > 0 {
				ns.Owners = append(ns.Owners, OwnerState{Owner: owner, Locks: locks})
			}
		}
		st.Nodes = append(st.Nodes, ns)
	}
	for fh, h := range s.handles {
		hs := HandleState{Fh: fh, Node: h.node.id, Dir: h.dir != nil}
		if h.fd < 0 {
			hs.Replay = true
			st.Handles = append(st.Handles, hs)
			continue
		}
		flags, err := unix.FcntlInt(uintptr(h.fd), unix.F_GETFL, 0)
		if err != nil {
			return st, fmt.Errorf("the flags of handle %d: %w", fh, err)
		}
		hs.Flags = flags
		if h.dir != nil {
			h.dir.mu.Lock()
			hs.Pos = h.dir.pos
			h.dir.mu.Unlock()
		} else {
			locks, err := heldLocks(h.fd, "FLOCK")
			if err != nil {
				return st, fmt.Errorf("the flock of handle %d: %w", fh, err)
			}
			for _, l := range locks {
				hs.Flock = unix.LOCK_SH
				if l.Type == unix.F_WRLCK {
					hs.Flock = unix.LOCK_EX
				}
			}
		}
		st.Handles = append(st.Handles, hs)
	}
	return st, nil
}

// nodePath returns where fd is, relative to the volume's root.
func (v *Volume) nodePath(fd int) (string, bool) {
	link, err := readlink(procPath(fd))
	if err != nil || strings.HasSuffix(link, " (deleted)") {
		return "", false
	}
	if link == v.dir {
		return "", false
	}
	return strings.CutPrefix(link, v.dir+"/")
}

// heldLocks reads the locks of kind, OFDLCK or FLOCK, that the open file
// description fd holds, from its fdinfo.
func heldLocks(fd int, kind string) ([]LockRange, error) {
	b, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil {
		return nil, err
	}
	var out []LockRange
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "lock:")
		if !ok {
			continue
		}
		l, ok, err := parseLockLine(rest, kind)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, l)
		}
	}
	return out, nil
}

// parseLockLine reads one fdinfo lock line after "lock:", as
// "\t1: OFDLCK ADVISORY  WRITE -1 07:00:12 1 3": its kind, its mode, its
// type, the owner's pid, the file, and its first and last bytes, or EOF.
// ok is false for a lock of another kind, or one blocked waiting ("->").
func parseLockLine(line, kind string) (LockRange, bool, error) {
	f := strings.Fields(line)
	if len(f) < 8 || f[1] == "->" {
		return LockRange{}, false, nil
	}
	if f[1] != kind {
		return LockRange{}, false, nil
	}
	l := LockRange{Type: unix.F_RDLCK}
	switch f[3] {
	case "WRITE":
		l.Type = unix.F_WRLCK
	case "READ":
	default:
		return LockRange{}, false, fmt.Errorf("a lock of type %q", f[3])
	}
	start, err := strconv.ParseInt(f[6], 10, 64)
	if err != nil {
		return LockRange{}, false, fmt.Errorf("a lock starting at %q", f[6])
	}
	l.Start = start
	if f[7] != "EOF" {
		end, err := strconv.ParseInt(f[7], 10, 64)
		if err != nil || end < start {
			return LockRange{}, false, fmt.Errorf("a lock ending at %q", f[7])
		}
		l.Len = end - start + 1
	}
	return l, true, nil
}

// imported are sessions Import made, waiting for their guests' streams.
type imported struct {
	mu       sync.Mutex
	sessions map[string]*Session
	streams  map[string]fuse.StreamState
}

// Import opens the sessions states recorded on another mount of this
// volume, each to be taken up by Resume with its token. It returns the
// nodes and handles that could not be found again, each with why.
func (v *Volume) Import(states []SessionState) (lost []string, err error) {
	v.imported.mu.Lock()
	defer v.imported.mu.Unlock()
	if v.imported.sessions == nil {
		v.imported.sessions, v.imported.streams = map[string]*Session{}, map[string]fuse.StreamState{}
	}
	for _, st := range states {
		if st.Token == "" {
			return lost, errors.New("a session without a token")
		}
		s, l := v.importSession(st)
		lost = append(lost, l...)
		v.imported.sessions[st.Token] = s
		v.imported.streams[st.Token] = st.Stream
	}
	return lost, nil
}

// Resume takes up the imported session token, once: its session, and what
// its stream's server is to know of the guest.
func (v *Volume) Resume(token string) (*Session, fuse.StreamState, bool) {
	v.imported.mu.Lock()
	defer v.imported.mu.Unlock()
	s, ok := v.imported.sessions[token]
	if !ok {
		return nil, fuse.StreamState{}, false
	}
	stream := v.imported.streams[token]
	delete(v.imported.sessions, token)
	delete(v.imported.streams, token)
	return s, stream, true
}

// DropImported closes the imported sessions no stream took up, and returns
// how many there were.
func (v *Volume) DropImported() int {
	v.imported.mu.Lock()
	ss := v.imported.sessions
	v.imported.sessions, v.imported.streams = nil, nil
	v.imported.mu.Unlock()
	for _, s := range ss {
		s.Close()
	}
	return len(ss)
}

// Imported reports how many imported sessions wait to be taken up.
func (v *Volume) Imported() int {
	v.imported.mu.Lock()
	defer v.imported.mu.Unlock()
	return len(v.imported.sessions)
}

func (v *Volume) importSession(st SessionState) (s *Session, lost []string) {
	s = v.NewSession()
	miss := func(f string, a ...any) { lost = append(lost, st.Token+": "+fmt.Sprintf(f, a...)) }
	s.nextFh, s.ghosts = st.NextFh, st.Ghosts
	s.intent = st.Intent
	s.breaking.Store(st.Breaking)
	s.uncachedUntil.Store(st.UncachedUntil)
	for _, ns := range st.Nodes {
		if ns.ID == fuse.RootID {
			root := s.nodes[fuse.RootID]
			root.lookup = max(ns.Lookup, 1)
			v.retakeOwners(root, ns.Owners)
			continue
		}
		n := &node{id: ns.ID, fd: -1, ino: ns.ID, mode: ns.Mode, lookup: ns.Lookup, owners: map[uint64]int{}}
		if !ns.Ghost {
			fd, err := v.reopen(ns)
			if err != nil {
				miss("node %d (%q): %v", ns.ID, ns.Path, err)
				continue
			}
			n.fd = fd
		}
		s.nodes[ns.ID] = n
		v.retakeOwners(n, ns.Owners)
	}
	for _, hs := range st.Handles {
		n, ok := s.nodes[hs.Node]
		if !ok {
			miss("handle %d of node %d: the node is lost", hs.Fh, hs.Node)
			continue
		}
		if hs.Replay {
			s.handles[hs.Fh] = &handle{fd: -1, node: n}
			continue
		}
		if n.fd < 0 {
			miss("handle %d of node %d: the node has no file", hs.Fh, hs.Node)
			continue
		}
		if hs.Dir {
			fd, err := unix.Open(procPath(n.fd), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				miss("listing %d of node %d: %v", hs.Fh, hs.Node, err)
				continue
			}
			if hs.Pos != 0 {
				if _, err := unix.Seek(fd, int64(hs.Pos), 0); err != nil {
					unix.Close(fd)
					miss("listing %d of node %d at %d: %v", hs.Fh, hs.Node, hs.Pos, err)
					continue
				}
			}
			s.handles[hs.Fh] = &handle{fd: fd, node: n, dir: &dirStream{pos: hs.Pos}}
			n.listing++
			continue
		}
		// F_GETFL keeps O_NOFOLLOW, which a /proc path refuses.
		flags := hs.Flags&^(unix.O_CREAT|unix.O_EXCL|unix.O_TRUNC|unix.O_NOCTTY|unix.O_NOFOLLOW) | unix.O_CLOEXEC
		fd, err := unix.Open(procPath(n.fd), flags, 0)
		if err != nil {
			miss("handle %d of node %d: %v", hs.Fh, hs.Node, err)
			continue
		}
		if hs.Flock != 0 {
			if err := unix.Flock(fd, hs.Flock|unix.LOCK_NB); err != nil {
				miss("the flock of handle %d of node %d: %v", hs.Fh, hs.Node, err)
			}
		}
		s.handles[hs.Fh] = &handle{fd: fd, node: n}
	}
	if len(st.Notes) > 0 {
		s.note.mu.Lock()
		s.note.pending = append(s.note.pending, st.Notes...)
		s.note.mu.Unlock()
		select {
		case s.note.wake <- struct{}{}:
		default:
		}
	}
	if st.Claimed {
		s.Claimed()
	}
	return s, lost
}

// reopen opens what ns names on this mount, as an O_PATH descriptor: by
// its path, if that names its inode still, else by its file handle.
func (v *Volume) reopen(ns NodeState) (int, error) {
	if ns.Path != "" {
		fd, err := unix.Openat(v.root, ns.Path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == nil {
			if st, err := fstat(fd); err == nil && st.Ino == ns.ID {
				return fd, nil
			}
			unix.Close(fd)
		}
	}
	if len(ns.Handle) == 0 {
		return -1, errors.New("no file handle, and its path names another file")
	}
	// open_by_handle_at takes a mount's descriptor that is not O_PATH.
	fd, err := unix.OpenByHandleAt(v.rootRD, unix.NewFileHandle(ns.HandleType, ns.Handle), unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC)
	if err != nil {
		return -1, fmt.Errorf("by its handle: %w", err)
	}
	if st, err := fstat(fd); err != nil || st.Ino != ns.ID {
		unix.Close(fd)
		return -1, errors.New("its handle names another file")
	}
	return fd, nil
}

// retakeOwners takes each owner's locks on n again, on a descriptor of the
// owner's own, as ownerFd opens one.
func (v *Volume) retakeOwners(n *node, owners []OwnerState) {
	if n.fd < 0 {
		return
	}
	for _, o := range owners {
		flags := unix.O_RDWR
		if n.mode != fuse.ModeFile {
			flags = unix.O_RDONLY
		}
		fd, err := unix.Open(procPath(n.fd), flags|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		for _, l := range o.Locks {
			fl := unix.Flock_t{Type: l.Type, Start: l.Start, Len: l.Len}
			unix.FcntlFlock(uintptr(fd), unix.F_OFD_SETLK, &fl)
		}
		n.owners[o.Owner] = fd
	}
}
