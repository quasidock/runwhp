//go:build windows

package hostfs

import (
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

// intent is the change the guest's replayer is about to replay, with its
// names resolved to host paths. The host has made it already; see
// fuse.Replayer.
type intent struct {
	in     fuse.Intent
	target path  // the name made or removed, or the rename's new name
	old    path  // the rename's old name
	node   *node // the node shown for the rename's old name, once looked up
}

// ghostIno marks the inode numbers of nodes for files the host no longer
// has, which no file id gives.
const ghostIno = 1 << 63

// Intend implements fuse.Replayer.
func (fs *FS) Intend(c fuse.Context, in fuse.Intent) error {
	if in.Op == "" {
		fs.mu.Lock()
		fs.intent = nil
		fs.mu.Unlock()
		return nil
	}
	it := &intent{in: in}
	var err error
	if it.target, err = fs.resolve(in.Path); err != nil {
		return err
	}
	if in.Op == fuse.IntentRename {
		if it.old, err = fs.resolve(in.Old); err != nil {
			return err
		}
	}
	fs.mu.Lock()
	fs.intent = it
	fs.mu.Unlock()
	return nil
}

// resolve turns a path relative to the root of all shares, beginning with a
// share's index, into the host path of a name in a directory share.
func (fs *FS) resolve(rel string) (path, error) {
	elems := strings.Split(rel, "/")
	sh, err := fs.shareNamed(elems[0])
	if err != nil {
		return "", err
	}
	if len(elems) < 2 {
		return "", fuse.EINVAL // a share's root is neither made nor removed
	}
	if sh.File {
		return "", fuse.ENOTDIR
	}
	p := sh.root
	for _, e := range elems[1:] {
		if e == "" || e == "." || e == ".." {
			return "", fuse.EINVAL
		}
		hn, err := hostName(e)
		if err != nil {
			return "", err
		}
		p = p.child(hn)
	}
	return p, nil
}

// samePath reports whether a and b are one name: their directories alike
// but for case, as the guest may know them spelt otherwise than the host
// reported them, and their last elements exactly, as both are the guest's,
// and a rename may change only their case.
func samePath(a, b path) bool {
	if a == "" || b == "" {
		return false
	}
	i, j := strings.LastIndexByte(string(a), '\\'), strings.LastIndexByte(string(b), '\\')
	return a[i:] == b[j:] && strings.EqualFold(string(a[:i]), string(b[:j]))
}

// replayLookup answers the replayer's LOOKUP of target in p, if the intent
// names it: the name as it was before the change.
func (fs *FS) replayLookup(p *node, target path) (fuse.Entry, error, bool) {
	fs.mu.Lock()
	it := fs.intent
	fs.mu.Unlock()
	switch {
	case it == nil:
		return fuse.Entry{}, nil, false
	case samePath(target, it.target) && it.in.Op == fuse.IntentModify:
		// The file written to, renamed or removed since, as the guest knew
		// it if the host no longer has it.
		if _, _, err := statName(target); err == nil {
			return fuse.Entry{}, nil, false
		}
		return fs.shown(p, baseName(target), fuse.ModeFile), nil, true
	case samePath(target, it.target) && it.in.Op != fuse.IntentRemove:
		return fuse.Entry{}, fuse.ENOENT, true // not made yet
	case samePath(target, it.old):
		// The file renamed, as it is now at its new name.
		st, err := statPath(it.target)
		var stp *fileStat
		if err == nil {
			stp = &st
			// The node the guest knows the file by, if it does, so that
			// a watch on the file itself sees it move.
			fs.mu.Lock()
			n := fs.byKey[nodeKey{p.share, st.key}]
			if n != nil && n.parent != nil && fs.intent == it {
				n.lookups++
				it.node = n
				fs.mu.Unlock()
				return fuse.Entry{Node: n.id, Attr: fs.attr(&st)}, nil, true
			}
			fs.mu.Unlock()
		}
		n, a := fs.ghost(p, baseName(target), it.in.Mode, stp)
		fs.mu.Lock()
		if fs.intent == it {
			it.node = n
		}
		fs.mu.Unlock()
		return fuse.Entry{Node: n.id, Attr: a}, nil, true
	case samePath(target, it.target):
		// The file removed, which the host no longer has.
		e := fs.shown(p, baseName(target), it.in.Mode)
		return e, nil, true
	case within(target, it.target) || within(target, it.old):
		// A directory on the way to the change, which the host may have
		// removed since, as it removes a tree: as the guest knew it.
		if _, _, err := statName(target); err == nil {
			return fuse.Entry{}, nil, false
		}
		return fs.shown(p, baseName(target), fuse.ModeDir), nil, true
	}
	return fuse.Entry{}, nil, false
}

// within reports whether p is a directory above q.
func within(p, q path) bool {
	return len(q) > len(p) && q[len(p)] == '\\' && strings.EqualFold(string(q[:len(p)]), string(p))
}

// shown counts a lookup of the node the guest knows as name in p, which the
// host no longer has, and returns its entry as the guest last saw it: or a
// ghost's, of the type mode, if the guest knows no such node.
func (fs *FS) shown(p *node, name string, mode uint32) fuse.Entry {
	fs.mu.Lock()
	var n *node
	for _, m := range fs.nodes {
		if m.parent == p && strings.EqualFold(m.name, name) && (n == nil || m.lookups > n.lookups) {
			n = m
		}
	}
	if n != nil {
		n.lookups++
		a := fs.ghostAttr(n.typ)
		if a.Ino = n.key.ino(); n.key == (fileID{}) {
			a.Ino = ghostIno | n.id
		}
		fs.mu.Unlock()
		return fuse.Entry{Node: n.id, Attr: a}
	}
	fs.mu.Unlock()
	g, a := fs.ghost(p, name, mode, nil)
	return fuse.Entry{Node: g.id, Attr: a}
}

// ghost makes a node, with one lookup counted, for name in p, as the
// replayer must be shown it, though the host has no such file there now:
// the file st, if the host has it elsewhere, or a file of the type mode
// otherwise. No file id leads to it, so a lookup by anyone else finds the
// host's file, if any, as it is.
func (fs *FS) ghost(p *node, name string, mode uint32, st *fileStat) (*node, fuse.Attr) {
	var a fuse.Attr
	if st != nil {
		a = fs.attr(st)
	}
	if st == nil || a.Mode&fuse.ModeType != mode&fuse.ModeType {
		a = fs.ghostAttr(mode)
		st = nil
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n := &node{id: fs.nextID, share: p.share, parent: p, name: name, lookups: 1,
		dir: mode&fuse.ModeType == fuse.ModeDir, typ: a.Mode & fuse.ModeType}
	if st != nil {
		n.key = st.key
	}
	fs.nextID++
	p.kids++
	fs.nodes[n.id] = n
	if a.Ino == 0 {
		a.Ino = ghostIno | n.id
	}
	return n, a
}

// ghostAttr is the attributes of a file of the type mode the host does not
// have.
func (fs *FS) ghostAttr(mode uint32) fuse.Attr {
	owner := fs.owner.Load()
	now := time.Now()
	perm := uint32(defaultFileMode)
	if mode&fuse.ModeType == fuse.ModeDir {
		perm = defaultDirMode
	}
	return fuse.Attr{Mode: mode&fuse.ModeType | perm, Nlink: 1, Atime: now, Mtime: now, Ctime: now,
		UID: uint32(owner >> 32), GID: uint32(owner), Uncached: true}
}

// replayCreate answers the replayer's MKNOD, MKDIR, SYMLINK or CREATE of
// name in parent: the file the host made, as it is now, or a node of the
// type asked for if the host has removed it again, as a change to come will
// replay.
func (fs *FS) replayCreate(parent uint64, name string, mode uint32) (fuse.Entry, error) {
	p, target, err := fs.child(parent, name, false)
	if err != nil {
		return fuse.Entry{}, err
	}
	if p == fs.root {
		return fuse.Entry{}, fuse.EROFS
	}
	fs.mu.Lock()
	it := fs.intent
	ok := it != nil && it.in.Op == fuse.IntentCreate && samePath(target, it.target)
	if ok {
		fs.intent = nil
	}
	fs.mu.Unlock()
	if !ok {
		return fuse.Entry{}, fuse.EPERM
	}
	if st, err := statPath(target); err == nil && fs.attr(&st).Mode&fuse.ModeType == mode&fuse.ModeType {
		return fs.entry(p, baseName(target), &st), nil
	}
	n, a := fs.ghost(p, baseName(target), mode, nil)
	return fuse.Entry{Node: n.id, Attr: a}, nil
}

// replayRemove answers the replayer's UNLINK or RMDIR: the host has removed
// the file already.
func (fs *FS) replayRemove(parent uint64, name string) error {
	p, target, err := fs.child(parent, name, false)
	if err != nil {
		return err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	it := fs.intent
	if it == nil || it.in.Op != fuse.IntentRemove || !samePath(target, it.target) {
		return fuse.EPERM
	}
	fs.intent = nil
	// As an unlink does: the file's id no longer leads to the node the guest
	// knew, so a file the host makes there next, perhaps the same one
	// renamed but for case, is a node of its own.
	for _, m := range fs.nodes {
		if m.parent == p && strings.EqualFold(m.name, baseName(target)) {
			if k := (nodeKey{m.share, m.key}); fs.byKey[k] == m && !m.pinned {
				delete(fs.byKey, k)
			}
		}
	}
	return nil
}

// replayRename answers the replayer's RENAME: the host has renamed the file
// already, and only the node the guest knows it by moves.
func (fs *FS) replayRename(parent uint64, name string, newParent uint64, newName string) error {
	p, src, err := fs.child(parent, name, false)
	if err != nil {
		return err
	}
	np, dst, err := fs.child(newParent, newName, false)
	if err != nil {
		return err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	it := fs.intent
	if it == nil || it.in.Op != fuse.IntentRename || !samePath(src, it.old) || !samePath(dst, it.target) {
		return fuse.EPERM
	}
	fs.intent = nil
	n := it.node
	if n == nil || fs.nodes[n.id] != n {
		// The guest knew the old name already, so did not look it up.
		n = nil
		old := baseName(src)
		for _, m := range fs.nodes {
			if m.parent == p && strings.EqualFold(m.name, old) {
				n = m
				break
			}
		}
	}
	if n == nil {
		return nil
	}
	fs.moveLocked(n, np, baseName(dst))
	return nil
}

// replayAttr answers the replayer's GETATTR and SETATTR: the file's attributes as they
// are, or, for a file the host has renamed or removed since the write the
// replayer replays, as the guest last saw its type.
func (fs *FS) replayAttr(id uint64) (fuse.Attr, error) {
	a, err := fs.getattr(id)
	if err == nil {
		return a, nil
	}
	n, gerr := fs.get(id)
	if gerr != nil {
		return fuse.Attr{}, err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	a = fs.ghostAttr(n.typ)
	if a.Ino = n.key.ino(); n.key == (fileID{}) {
		a.Ino = ghostIno | n.id
	}
	return a, nil
}

// replayOpen opens n's file for the replayer: a handle on nothing, as the
// replayer reads and writes nothing, that stands in for one on the file
// should another process come to use it.
func (fs *FS) replayOpen(n *node) uint64 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fh := fs.nextFH
	fs.nextFH++
	fs.handles[fh] = &handle{standIn: n.key != fileID{}, key: n.key, share: n.share}
	return fh
}
