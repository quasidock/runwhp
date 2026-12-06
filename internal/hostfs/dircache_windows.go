//go:build windows

package hostfs

import (
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/fuse"
)

// Two things the guest asks of a directory over and over as it fills or
// empties one, runwhp answers from what it knows while the folder watcher
// runs, rather than asking Windows, which on NTFS takes 0.1 ms or more
// beside the files just written:
//
//   - Whether a name is missing from a directory the guest made, as the
//     kernel looks each name up before it creates the file. runwhp knows
//     every name the guest put there since; any other change the watcher
//     sees there makes it ask Windows again.
//   - A directory's attributes, which the kernel asks for again after each
//     change the guest makes in it. runwhp keeps them for dirAttrFor, and
//     moves their times on with the guest's own changes there; another
//     program's change to a name in it, as the watcher sees it, drops them.
//
// What the watcher has yet to tell of, some 20 ms on, the guest may not
// see meanwhile, as a name it looked up is missing for a second anyway.
// Whatever could leave the watcher behind, lost records, a directory moved
// on the host, or the guest moving one, drops it all.

// dirAttrFor is how long a directory's attributes are kept, at most.
const dirAttrFor = time.Second

// dirsCached reports whether directories' names and attributes may be
// kept: only while a watcher on every share tells runwhp of others'
// changes.
func (fs *FS) dirsCached() bool {
	return int(fs.dirsUp.Load()) == len(fs.shares) && !fs.dirsOff.Load()
}

// fold is how names and paths are compared here: as NTFS does, by their
// upper case, in which a folded name that differs may still be the same
// file, but only for a directory that tells case apart, where runwhp then
// asks Windows.
func fold(s string) string { return strings.ToUpper(s) }

// knowNewDirLocked notes that the guest made the empty directory n.
func (fs *FS) knowNewDirLocked(n *node) {
	if !fs.dirsCached() || !n.dir {
		return
	}
	if fs.trackDirLocked(n) {
		n.names = map[string]int{}
	}
}

// trackDirLocked has the watcher's records about n's path reach n, and
// reports whether they will: not if another node has the path.
func (fs *FS) trackDirLocked(n *node) bool {
	if n.dpath != "" {
		return true
	}
	k := fold(string(fs.pathLocked(n)))
	if o := fs.dirs[k]; o != nil {
		fs.untrackLocked(o) // two nodes for one directory: neither is kept
		return false
	}
	n.dpath = k
	fs.dirs[k] = n
	return true
}

// missingLocked reports whether runwhp knows name is not in p.
func (fs *FS) missingLocked(p *node, name string) bool {
	if p.names == nil || !fs.dirsCached() {
		return false
	}
	return p.names[fold(name)] == 0
}

// adding counts name in directory p, as the guest is about to put it
// there, ahead of the watcher's record of it, and returns what to call
// with whether it did.
func (fs *FS) adding(p *node, name string) (done func(ok bool)) {
	k := fold(name)
	fs.mu.Lock()
	names := p.names
	if names != nil {
		names[k]++
	}
	fs.mu.Unlock()
	return func(ok bool) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		if ok {
			fs.changedLocked(p, "")
			return
		}
		if names != nil { // p's, or one no longer used if p was forgotten since
			if names[k] <= 1 {
				delete(names, k)
			} else {
				names[k]--
			}
		}
	}
}

// changedLocked notes the guest's own change in directory p, and that
// name, if any, is removed from it.
func (fs *FS) changedLocked(p *node, removed string) {
	if p == nil {
		return
	}
	p.dgen++
	if p.dpath == "" {
		// The same directory reached through another share, or another
		// name, is no longer as runwhp knows it there.
		if len(fs.dirs) > 0 && p.parent != nil {
			if o := fs.dirs[fold(string(fs.pathLocked(p)))]; o != nil {
				fs.untrackLocked(o)
			}
		}
		return
	}
	if p.names != nil {
		if removed != "" {
			// A name counted twice, as a rename over it may, stays
			// counted: runwhp then asks Windows.
			k := fold(removed)
			if p.names[k] <= 1 {
				delete(p.names, k)
			} else {
				p.names[k]--
			}
		}
	}
	if !p.dattrAt.IsZero() {
		now := time.Now()
		p.dattr.Mtime, p.dattr.Ctime = now, now
	}
}

// staleLocked notes that Windows has a name in p that runwhp took for
// missing: what it knows of p is wrong.
func (fs *FS) staleLocked(p *node, name string) {
	if p.names != nil && p.names[fold(name)] == 0 {
		fs.logf("%s: a name missing from what runwhp knew of the directory", name)
		fs.untrackLocked(p)
	}
}

// dirAttr returns n's kept attributes, if it has some still good, and
// otherwise the generation to give keepDirAttr.
func (fs *FS) dirAttr(n *node) (fuse.Attr, uint64, bool) {
	if !n.dir || n.parent == nil || !fs.dirsCached() {
		return fuse.Attr{}, 0, false
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if n.dattrAt.IsZero() || time.Since(n.dattrAt) > dirAttrFor {
		return fuse.Attr{}, n.dgen, false
	}
	return n.dattr, 0, true
}

// keepDirAttr keeps a, which Windows gave as directory n's at at, unless
// n changed since dirAttr gave gen.
func (fs *FS) keepDirAttr(n *node, a fuse.Attr, at time.Time, gen uint64) {
	if !n.dir || n.parent == nil || !fs.dirsCached() {
		return
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.nodes[n.id] != n || n.dgen != gen {
		return
	}
	if fs.trackDirLocked(n) {
		n.dattr, n.dattrAt = a, at
	}
}

// dropDirAttr forgets n's kept attributes, as after changing them.
func (fs *FS) dropDirAttr(n *node) {
	fs.mu.Lock()
	n.dgen++
	n.dattrAt = time.Time{}
	fs.mu.Unlock()
}

// hostChanged forgets what runwhp knows of the directory another program
// changed, as the watcher told of it in e, and of e's file, should that be
// a directory it removed or moved.
func (fs *FS) hostChanged(e *hostEvent) {
	full, dir, ok := fs.hostPaths(e)
	if !ok {
		return
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.dirs) == 0 {
		return
	}
	if n := fs.dirs[dir]; n != nil {
		fs.untrackLocked(n)
	}
	switch e.action {
	case actionRemoved:
		if n := fs.dirs[full]; n != nil {
			fs.untrackLocked(n)
		}
	case actionRenamedOld:
		// What lay under it has moved with it, under paths runwhp
		// does not know.
		for k, n := range fs.dirs {
			if k == full || strings.HasPrefix(k, full+`\`) {
				fs.untrackLocked(n)
			}
		}
	}
}

// hostPaths gives the folded host paths, as runwhp knows them, of e's
// file and of its directory, and reports whether e may concern what it
// knows of a directory.
func (fs *FS) hostPaths(e *hostEvent) (full, dir string, ok bool) {
	sh := fs.shares[e.share]
	if sh.File || e.full == "" {
		return "", "", false
	}
	root := string(ntPath(sh.win))
	if len(e.full) < len(root) || !strings.EqualFold(e.full[:len(root)], root) {
		fs.forgetDirs()
		return "", "", false
	}
	full = fold(string(sh.root) + e.full[len(root):])
	return full, full[:strings.LastIndexByte(full, '\\')], true
}

// nameAppeared checks a name the watcher saw appear, whoever made it,
// against what runwhp knows of its directory: one the guest made just
// as another program did, the watcher takes for the guest's own.
func (fs *FS) nameAppeared(e *hostEvent) {
	if e.action != actionAdded && e.action != actionRenamedNew {
		return
	}
	full, dir, ok := fs.hostPaths(e)
	if !ok {
		return
	}
	fs.mu.Lock()
	if n := fs.dirs[dir]; n != nil && n.names != nil && n.names[full[len(dir)+1:]] == 0 {
		fs.untrackLocked(n)
	}
	fs.mu.Unlock()
}

// untrackPathLocked forgets what runwhp knows of the directory at host
// path p, as the guest removes it.
func (fs *FS) untrackPathLocked(p path) {
	if n := fs.dirs[fold(string(p))]; n != nil {
		fs.untrackLocked(n)
	}
}

func (fs *FS) untrackLocked(n *node) {
	n.names, n.dattrAt = nil, time.Time{}
	n.dgen++
	if n.dpath != "" {
		delete(fs.dirs, n.dpath)
		n.dpath = ""
	}
}

// forgetDirs forgets what runwhp knows of every directory.
func (fs *FS) forgetDirs() {
	fs.mu.Lock()
	fs.forgetDirsLocked()
	fs.mu.Unlock()
}

func (fs *FS) forgetDirsLocked() {
	for _, n := range fs.dirs {
		n.names, n.dattrAt, n.dpath = nil, time.Time{}, ""
		n.dgen++
	}
	clear(fs.dirs)
}
