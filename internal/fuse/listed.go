package fuse

import (
	"sync"
	"time"
)

// listed are the entries of directories a guest has just listed, with their
// attributes, for the look-ups that follow. FreeBSD's fusefs has no
// READDIRPLUS: it lists names, and looks each up as a program asks for it.
// The file system has the attributes with the names, as for Linux, whose
// kernel keeps them as long as these are kept: the server's Timeout, from
// the listing on.
//
// Each entry is one look-up the file system has counted, which a LOOKUP it
// answers takes over, and which is forgotten otherwise.
type listed struct {
	mu      sync.Mutex
	names   map[nodeName]listedEntry
	nodes   map[uint64]int // how many names each node has here
	begun   uint64         // changes begun so far
	running int            // and those not ended
}

type nodeName struct {
	dir  uint64
	name string
}

type listedEntry struct {
	Entry
	until time.Time
}

// maxListed bounds the entries kept.
const maxListed = 8192

// take returns the entry name of dir as listed, and how long it still holds.
func (l *listed) take(dir uint64, name string) (Entry, time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := nodeName{dir, name}
	e, ok := l.names[k]
	left := time.Until(e.until)
	if !ok || left <= 0 {
		return Entry{}, 0, false
	}
	l.remove(k, e)
	return e.Entry, left, true
}

func (l *listed) remove(k nodeName, e listedEntry) {
	delete(l.names, k)
	if l.nodes[e.Node]--; l.nodes[e.Node] == 0 {
		delete(l.nodes, e.Node)
	}
}

// drop takes out the entries that match, and has fs forget them.
func (l *listed) drop(fs FileSystem, match func(nodeName, listedEntry) bool) {
	var gone []uint64
	l.mu.Lock()
	for k, e := range l.names {
		if match(k, e) {
			l.remove(k, e)
			gone = append(gone, e.Node)
		}
	}
	l.mu.Unlock()
	for _, n := range gone {
		fs.Forget(n, 1)
	}
}

// A listing is one READDIR's entries.
type listing struct {
	l       *listed
	dir     uint64
	begun   uint64
	alone   bool // no change was under way as it began
	until   time.Time
	entries []DirEntry
}

func (l *listed) list(fs FileSystem, dir uint64, keep time.Duration) *listing {
	now := time.Now()
	l.drop(fs, func(_ nodeName, e listedEntry) bool { return !now.Before(e.until) })
	l.mu.Lock()
	defer l.mu.Unlock()
	return &listing{l: l, dir: dir, begun: l.begun, alone: l.running == 0, until: now.Add(keep)}
}

// end keeps the entries listed, unless something may have changed since it
// began: what they say may then be old already.
func (g *listing) end(fs FileSystem) {
	var gone []uint64
	l := g.l
	l.mu.Lock()
	ok := g.alone && l.begun == g.begun
	for _, e := range g.entries {
		// Of a file of several names, one going changes what the others say.
		linked := e.Entry.Attr.Nlink > 1 && e.Entry.Attr.Mode&ModeType != ModeDir
		if !ok || linked || e.Entry.Attr.Uncached || len(l.names) >= maxListed {
			gone = append(gone, e.Entry.Node)
			continue
		}
		k := nodeName{g.dir, e.Name}
		if old, there := l.names[k]; there {
			l.remove(k, old)
			gone = append(gone, old.Node)
		}
		if l.names == nil {
			l.names, l.nodes = map[nodeName]listedEntry{}, map[uint64]int{}
		}
		l.names[k] = listedEntry{e.Entry, g.until}
		l.nodes[e.Entry.Node]++
	}
	l.mu.Unlock()
	for _, n := range gone {
		fs.Forget(n, 1)
	}
}

// changes begins the change that a request of the guest's makes, if it makes
// one, and returns what ends it: what is listed of the files, names and
// directories it may change is dropped before it is made.
func (l *listed) changes(fs FileSystem, op uint32, node uint64, body []byte) (end func()) {
	var nodes [2]uint64
	var names [2]nodeName
	nodes[0] = node
	r := &reader{b: body}
	switch op {
	default:
		return nil
	case opSetattr, opWrite, opFallocate, opSetxattr, opRemovexattr, opRelease:
	case opCopyRange: // fh_in, off_in, nodeid_out
		r.skip(16)
		nodes[1] = r.u64()
	case opUnlink, opRmdir, opSymlink:
		names[0] = nodeName{node, r.name()}
	case opMkdir: // mode, umask
		r.skip(8)
		names[0] = nodeName{node, r.name()}
	case opMknod, opCreate: // four words
		r.skip(16)
		names[0] = nodeName{node, r.name()}
	case opLink: // the file linked
		nodes[1] = r.u64()
		names[0] = nodeName{node, r.name()}
	case opRename, opRename2: // the new directory, and rename2's flags
		nodes[1] = r.u64()
		if op == opRename2 {
			r.skip(8)
		}
		names[0] = nodeName{node, r.name()}
		names[1] = nodeName{nodes[1], r.name()}
	}
	l.mu.Lock()
	l.begun++
	l.running++
	// Nearly always nothing of it is listed.
	some := false
	for i := range 2 {
		_, named := l.names[names[i]]
		some = some || named || l.nodes[nodes[i]] > 0
	}
	if some && names[0].name != "" {
		// The files the names are of: their links and times change too.
		for _, n := range names {
			if e, ok := l.names[n]; ok && nodes[1] == 0 {
				nodes[1] = e.Node
			}
		}
	}
	l.mu.Unlock()
	if some {
		l.drop(fs, func(k nodeName, e listedEntry) bool {
			return e.Node == nodes[0] || e.Node == nodes[1] || k == names[0] || k == names[1]
		})
	}
	return func() {
		l.mu.Lock()
		l.running--
		l.mu.Unlock()
	}
}

// DropListed drops what is kept of listings: the host has changed something.
func (s *Server) DropListed() {
	if !s.FreeBSD {
		return
	}
	s.listed.mu.Lock()
	s.listed.begun++
	s.listed.mu.Unlock()
	s.listed.drop(s.FS, func(nodeName, listedEntry) bool { return true })
}
