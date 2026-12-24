package fuse

import (
	"testing"
	"time"
)

// FreeBSD's open flags are not Linux's: what its fusefs sends must not be
// taken for O_TRUNC, which would empty a file it means to open.
func TestFreeBSDOpenFlags(t *testing.T) {
	const (
		bsdCreat = 0x200   // O_CREAT, Linux's O_TRUNC
		bsdExec  = 0x40000 // O_EXEC
	)
	var got uint32
	fs := &fakeFS{
		open:   func(flags uint32) (uint64, error) { got = flags; return 7, nil },
		create: func(_ string, flags uint32) (Entry, uint64, error) { got = flags; return Entry{Node: 3}, 7, nil },
	}
	for _, c := range []struct {
		freebsd    bool
		op, flags  uint32
		want       uint32
		whatItIsOf string
	}{
		{true, opCreate, bsdCreat | 1, OCreat | OWronly, "a create to write"},
		{true, opCreate, bsdCreat | 2, OCreat | ORdwr, "a create to read and write"},
		{true, opOpen, 0, ORdonly, "an open to read"},
		{true, opOpen, 2, ORdwr, "an open to read and write"},
		{true, opOpen, bsdExec, ORdonly, "an open to run"},
		{false, opCreate, OCreat | OExcl | OTrunc | OWronly, OCreat | OExcl | OTrunc | OWronly, "Linux's create"},
		{false, opOpen, OAppend | OWronly, OAppend | OWronly, "Linux's open"},
	} {
		s := &Server{FS: fs, FreeBSD: c.freebsd}
		req := request(c.op, 2, c.flags, uint32(0o644), uint64(0), "name")
		got = ^uint32(0)
		s.Serve(req, [][]byte{make([]byte, 4096)})
		if got != c.want {
			t.Errorf("%s has the flags %#x, want %#x", c.whatItIsOf, got, c.want)
		}
	}
}

// attrFS gives its file the attributes a.
type attrFS struct {
	fakeFS
	a Attr
}

func (f *attrFS) Getattr(Context, uint64) (Attr, error) { return f.a, nil }

// A FreeBSD guest keeps a file's pages from one open to the next only if the
// file is as it was: a change of the same size counts.
func TestFreeBSDKeepsUnchanged(t *testing.T) {
	at := time.Unix(100, 0)
	fs := &attrFS{a: Attr{Size: 5, Mtime: at, Ctime: at}}
	s := &Server{FS: fs, FreeBSD: true}
	reply := make([]byte, 4096)
	open := func(what string, want uint32) {
		t.Helper()
		s.Serve(request(opOpen, 2, uint32(0), uint32(0)), [][]byte{reply})
		if got := le.Uint32(reply[outHeaderLen+8:]); got != want {
			t.Errorf("%s: the open's flags are %#x, want %#x", what, got, want)
		}
	}
	open("the first open", 0)
	open("the same file", fopenKeepCache)
	fs.a.Mtime = at.Add(time.Microsecond)
	open("written to, of the same size", 0)
	open("the same file again", fopenKeepCache)
	fs.a.Ctime = at.Add(time.Second)
	open("written to, its time put back", 0)
	fs.a.Size = 6
	open("longer", 0)
	open("as it was", fopenKeepCache)
	s.Serve(request(opForget, 2, uint64(1)), [][]byte{reply})
	open("forgotten", 0)
	s.FreeBSD = false
	fs.a.Size = 7
	open("Linux's, which looks for itself", fopenKeepCache)
}

// What the replayer writes reaches no file.
func TestReplayedWrite(t *testing.T) {
	wrote := 0
	s := &Server{FS: &replayFS{fakeFS: fakeFS{write: func(off int64, data []byte) (int, error) { wrote += len(data); return len(data), nil }}}}
	reply := make([]byte, 4096)
	serve := func(req []byte) (int32, []byte) {
		n := s.Serve(req, [][]byte{reply})
		return int32(le.Uint32(reply[4:])), reply[outHeaderLen:n]
	}
	write := request(opWrite, 2, uint64(7), uint64(0), uint32(1), make([]byte, 20), []byte("x"))
	if e, _ := serve(write); e != 0 || wrote != 1 {
		t.Fatalf("a write before the claim: %d, %d bytes", e, wrote)
	}
	// request's process, 77, claims.
	if e, _ := serve(request(opSetxattr, RootID, uint32(len(ReplayClaim)), uint32(0), ReplayXattr, []byte(ReplayClaim))); e != 0 {
		t.Fatalf("the claim: %d", e)
	}
	if e, out := serve(write); e != 0 || le.Uint32(out) != 1 || wrote != 1 {
		t.Errorf("the replayer's write: %d, % x; %d bytes written", e, out, wrote)
	}
	other := append([]byte(nil), write...)
	le.PutUint32(other[32:], 78)
	if e, _ := serve(other); e != 0 || wrote != 2 {
		t.Errorf("another's write: %d; %d bytes written", e, wrote)
	}
}
