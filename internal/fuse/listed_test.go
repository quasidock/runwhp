package fuse

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"sync"
	"testing"
	"time"
)

// treeFS is a file system of directories in memory which counts what a
// guest has looked up of each node.
type treeFS struct {
	fakeFS
	mu      sync.Mutex
	next    uint64
	names   map[nodeName]uint64
	attrs   map[uint64]Attr
	refs    map[uint64]int
	lookups int
	listing func() // called as a listing is under way
}

func newTreeFS() *treeFS {
	return &treeFS{next: 10, names: map[nodeName]uint64{}, attrs: map[uint64]Attr{RootID: {Ino: RootID, Mode: ModeDir}, 2: {Ino: 2, Mode: ModeDir}}, refs: map[uint64]int{}}
}

func (f *treeFS) entry(n uint64) Entry { f.refs[n]++; return Entry{Node: n, Attr: f.attrs[n]} }

func (f *treeFS) Lookup(_ Context, dir uint64, name string) (Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if n, ok := f.names[nodeName{dir, name}]; ok {
		return f.entry(n), nil
	}
	return Entry{}, ENOENT
}

func (f *treeFS) Forget(node, n uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refs[node] -= int(n)
	if f.refs[node] < 0 {
		panic(fmt.Sprintf("node %d is forgotten more than it was looked up", node))
	}
}

func (f *treeFS) Readdir(_ Context, dir, _, off uint64, plus bool, add func(DirEntry) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for k := range f.names {
		if k.dir == dir {
			names = append(names, k.name)
		}
	}
	sort.Strings(names)
	for i := off; i < uint64(len(names)); i++ {
		n := f.names[nodeName{dir, names[i]}]
		e := DirEntry{Name: names[i], Off: i + 1, Entry: Entry{Attr: f.attrs[n]}}
		if plus {
			e.Entry.Node = n
		}
		if !add(e) {
			return nil
		}
		if plus {
			f.refs[n]++
		}
	}
	if f.listing != nil {
		f.mu.Unlock()
		f.listing()
		f.mu.Lock()
	}
	return nil
}

func (f *treeFS) touch(n uint64, change func(*Attr)) {
	a := f.attrs[n]
	change(&a)
	f.attrs[n] = a
}

func (f *treeFS) Create(_ Context, dir uint64, name string, _, mode uint32) (Entry, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := nodeName{dir, name}
	if n, ok := f.names[k]; ok {
		return f.entry(n), 7, nil
	}
	f.next++
	f.names[k] = f.next
	f.attrs[f.next] = Attr{Ino: f.next, Mode: ModeFile | mode, Nlink: 1}
	return f.entry(f.next), 7, nil
}

func (f *treeFS) Setattr(_ Context, n uint64, in SetattrIn) (Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touch(n, func(a *Attr) { a.Size = in.Size })
	return f.attrs[n], nil
}

func (f *treeFS) Write(_ Context, n, _ uint64, off int64, data []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touch(n, func(a *Attr) { a.Size = max(a.Size, uint64(off)+uint64(len(data))) })
	return len(data), nil
}

func (f *treeFS) Unlink(_ Context, dir uint64, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := nodeName{dir, name}
	n, ok := f.names[k]
	if !ok {
		return ENOENT
	}
	delete(f.names, k)
	f.touch(n, func(a *Attr) { a.Nlink-- })
	return nil
}

func (f *treeFS) Link(_ Context, n, dir uint64, name string) (Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := nodeName{dir, name}
	if _, ok := f.names[k]; ok {
		return Entry{}, EEXIST
	}
	f.names[k] = n
	f.touch(n, func(a *Attr) { a.Nlink++ })
	return f.entry(n), nil
}

func (f *treeFS) Rename(_ Context, dir uint64, name string, newDir uint64, newName string, _ uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	from, to := nodeName{dir, name}, nodeName{newDir, newName}
	n, ok := f.names[from]
	if !ok {
		return ENOENT
	}
	if from == to {
		return nil
	}
	if old, ok := f.names[to]; ok {
		f.touch(old, func(a *Attr) { a.Nlink-- })
	}
	delete(f.names, from)
	f.names[to] = n
	return nil
}

// guest is a FreeBSD guest's side: it sends requests, and counts what it
// has to forget.
type guest struct {
	s     *Server
	reply []byte
}

func newGuest(fs FileSystem) *guest {
	return &guest{s: &Server{FS: fs, FreeBSD: true}, reply: make([]byte, 64<<10)}
}

func (g *guest) do(op uint32, node uint64, args ...any) (int32, []byte) {
	n := g.s.Serve(request(op, node, args...), [][]byte{g.reply})
	if n == 0 {
		return 0, nil
	}
	return int32(le.Uint32(g.reply[4:])), g.reply[outHeaderLen:n]
}

// lookup returns the node, its size and its links, and forgets it.
func (g *guest) lookup(dir uint64, name string) (node, size uint64, links uint32) {
	if e, out := g.do(opLookup, dir, name); e == 0 && le.Uint64(out) != 0 {
		node, size, links = le.Uint64(out), le.Uint64(out[40+8:]), le.Uint32(out[40+64:])
		g.do(opForget, node, uint64(1))
	}
	return node, size, links
}

func (g *guest) list(dir uint64) {
	g.do(opReaddir, dir, uint64(9), uint64(0), uint32(32<<10), make([]byte, 20))
}

func (f *treeFS) unbalanced() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for n, r := range f.refs {
		if r != 0 {
			return fmt.Sprintf("node %d is looked up %d times more than forgotten", n, r)
		}
	}
	return ""
}

// The look-ups after a listing are answered from it, once each, and not once
// something has changed.
func TestListed(t *testing.T) {
	fs := newTreeFS()
	g := newGuest(fs)
	for i := range 5 {
		fs.names[nodeName{RootID, fmt.Sprint(i)}] = uint64(100 + i)
		fs.attrs[uint64(100+i)] = Attr{Ino: uint64(100 + i), Mode: ModeFile, Nlink: 1, Size: 5}
	}
	fs.touch(104, func(a *Attr) { a.Nlink = 2 })
	asked := func(what string, name string, want int) {
		t.Helper()
		was := fs.lookups
		if n, _, _ := g.lookup(RootID, name); n == 0 {
			t.Errorf("%s: %s is not there", what, name)
		}
		if got := fs.lookups - was; got != want {
			t.Errorf("%s: the file system was asked %d times, want %d", what, got, want)
		}
	}
	asked("not listed", "0", 1)
	g.list(RootID)
	asked("listed", "0", 0)
	asked("listed, and looked up", "0", 1)
	asked("of two names", "4", 1)
	g.do(opWrite, 101, uint64(7), uint64(0), uint32(4), make([]byte, 20), []byte("data"))
	asked("written to", "1", 1)
	asked("another", "2", 0)
	g.s.DropListed()
	asked("the host has changed something", "3", 1)

	g.list(RootID)
	g.list(RootID) // over the first
	fs.listing = func() {
		// Another thread of the guest's.
		(&guest{s: g.s, reply: make([]byte, 4096)}).do(opSetattr, 102, uint32(8), uint32(0), uint64(0), uint64(9), make([]byte, 64))
	}
	g.s.DropListed()
	g.list(RootID)
	fs.listing = nil
	asked("changed as it was listed", "3", 1)

	g.s.Timeout = 30 * time.Millisecond
	g.list(RootID)
	asked("in time", "0", 0)
	time.Sleep(40 * time.Millisecond)
	asked("too late", "1", 1)
	g.s.Timeout = -1
	g.s.DropListed()
	g.list(RootID)
	asked("nothing is to be kept", "2", 1)
	g.s.DropListed()
	if s := fs.unbalanced(); s != "" {
		t.Error(s)
	}
}

// Whatever a guest does, a look-up says how things are.
func TestListedTruth(t *testing.T) {
	for seed := range uint64(200) {
		rnd := rand.New(rand.NewPCG(seed, 62))
		fs := newTreeFS()
		g := newGuest(fs)
		name := func() string { return fmt.Sprint(rnd.IntN(6)) }
		dir := func() uint64 { return uint64(1 + rnd.IntN(2)) }
		some := func() uint64 {
			for _, n := range fs.names {
				return n
			}
			_, out := g.do(opCreate, RootID, uint32(0x201), uint32(0o644), uint32(0), uint32(0), "0")
			n := le.Uint64(out)
			g.do(opForget, n, uint64(1))
			return n
		}
		for step := range 300 {
			op := rnd.IntN(10)
			switch op {
			case 0, 1:
				g.list(dir())
			case 2:
				if e, out := g.do(opCreate, dir(), uint32(0x201), uint32(0o644), uint32(0), uint32(0), name()); e == 0 {
					g.do(opForget, le.Uint64(out), uint64(1))
				}
			case 3:
				g.do(opUnlink, dir(), name())
			case 4:
				g.do(opRename, dir(), dir(), name(), name())
			case 5:
				g.do(opWrite, some(), uint64(7), uint64(step), uint32(1), make([]byte, 20), []byte("x"))
			case 6:
				if e, out := g.do(opLink, dir(), some(), name()); e == 0 {
					g.do(opForget, le.Uint64(out), uint64(1))
				}
			default:
				d, n := dir(), name()
				node, size, links := g.lookup(d, n)
				want := fs.names[nodeName{d, n}]
				if a := fs.attrs[want]; node != want || node != 0 && (size != a.Size || links != a.Nlink) {
					t.Fatalf("seed %d, step %d: %d/%s is node %d of %d bytes and %d links, want %d of %d and %d", seed, step, d, n, node, size, links, want, a.Size, a.Nlink)
				}
			}
		}
		g.s.DropListed()
		if s := fs.unbalanced(); s != "" {
			t.Fatalf("seed %d: %s", seed, s)
		}
	}
}

// Several threads at once lose no count of what they look up, and see their
// own changes.
func TestListedThreads(t *testing.T) {
	fs := newTreeFS()
	s := newGuest(fs).s
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			g := &guest{s: s, reply: make([]byte, 64<<10)}
			name := fmt.Sprint(i)
			e, out := g.do(opCreate, RootID, uint32(0x201), uint32(0o644), uint32(0), uint32(0), name)
			if e != 0 {
				t.Errorf("create: %d", e)
				return
			}
			node := le.Uint64(out)
			for k := range uint64(400) {
				g.list(RootID)
				g.do(opWrite, node, uint64(7), k, uint32(1), make([]byte, 20), []byte("x"))
				if _, size, _ := g.lookup(RootID, name); size != k+1 {
					t.Errorf("%s has %d bytes, want %d", name, size, k+1)
					return
				}
				g.lookup(RootID, fmt.Sprint(k%6))
			}
			g.do(opForget, node, uint64(1))
		})
	}
	wg.Wait()
	s.DropListed()
	if s := fs.unbalanced(); s != "" {
		t.Error(s)
	}
}
