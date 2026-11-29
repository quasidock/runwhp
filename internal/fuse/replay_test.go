package fuse

import (
	"net"
	"reflect"
	"testing"
	"time"
)

// replayFS is a fakeFS that takes intents and notes who asked.
type replayFS struct {
	fakeFS
	intents []Intent
	replay  []bool // Context.Replay of each Lookup and Open
}

func (f *replayFS) Intend(c Context, in Intent) error {
	f.intents = append(f.intents, in)
	return nil
}

func (f *replayFS) Lookup(c Context, parent uint64, name string) (Entry, error) {
	f.replay = append(f.replay, c.Replay)
	return Entry{}, ENOENT
}

func (f *replayFS) Open(c Context, node uint64, flags uint32) (uint64, error) {
	f.replay = append(f.replay, c.Replay)
	return 7, nil
}

// withPID sets a request's pid.
func withPID(req []byte, pid uint32) []byte {
	le.PutUint32(req[32:], pid)
	return req
}

func setxattr(name string, value []byte, pid uint32) []byte {
	return withPID(request(opSetxattr, RootID, uint32(len(value)), uint32(0), name, value), pid)
}

func TestIntentEncoding(t *testing.T) {
	for _, in := range []Intent{
		{Op: IntentCreate, Mode: ModeFile, Path: "0/a b/c"},
		{Op: IntentRemove, Mode: ModeDir, Path: "1/x"},
		{Op: IntentRename, Mode: ModeLink, Path: "0/new", Old: "0/old\nname"},
		{Op: IntentRemove, Mode: ModeFile, Path: "_data/d/f", Inos: []uint64{0xc, 0x1f, 7}},
		{Op: IntentRename, Mode: ModeDir, Path: "a/b", Old: "c", Inos: []uint64{2, 3}, OldInos: []uint64{4}},
	} {
		got, ok := ParseIntent(in.Encode())
		if !ok || !reflect.DeepEqual(got, in) {
			t.Errorf("%+v: round trip gave %+v, %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "create", "create\x00100000", "create\x00100000\x00", "rename\x00100000\x00a",
		"move\x00100000\x00a", "create\x00777\x00a", "create\x00x\x00a", "remove\x00100000\x00a\x00b",
		"remove\x00100000\x00a\x00i=zz", "remove\x00100000\x00a\x00i=1\x00i=2", "remove\x00100000\x00a\x00i="} {
		if in, ok := ParseIntent([]byte(bad)); ok {
			t.Errorf("%q parsed as %+v", bad, in)
		}
	}
}

func TestReplayClaim(t *testing.T) {
	fs := &replayFS{}
	s := &Server{FS: fs}
	in := Intent{Op: IntentCreate, Mode: ModeFile, Path: "0/x"}

	// Before a claim, an intent is refused.
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, in.Encode(), 77)); errno != EPERM {
		t.Errorf("intent before a claim: %v, want EPERM", errno)
	}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaim), 77)); errno != 0 {
		t.Fatalf("claim: %v", errno)
	}
	// The claimant may claim again; no one else may.
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaim), 77)); errno != 0 {
		t.Errorf("claim again: %v", errno)
	}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaim), 78)); errno != EPERM {
		t.Errorf("a second claimant: %v, want EPERM", errno)
	}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, in.Encode(), 78)); errno != EPERM {
		t.Errorf("an intent from another: %v, want EPERM", errno)
	}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, in.Encode(), 77)); errno != 0 {
		t.Errorf("intent: %v", errno)
	}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte("create\x00x"), 77)); errno != EINVAL {
		t.Errorf("bad intent: %v, want EINVAL", errno)
	}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClear), 77)); errno != 0 {
		t.Errorf("clear: %v", errno)
	}
	if len(fs.intents) != 2 || !reflect.DeepEqual(fs.intents[0], in) || !reflect.DeepEqual(fs.intents[1], Intent{}) {
		t.Errorf("intents %+v", fs.intents)
	}

	// The replayer's lookups are flagged, and its missing names are not
	// cached; anyone else's are.
	errno, out, _ := serve(t, s, withPID(request(opLookup, RootID, "x"), 77))
	if errno != ENOENT || len(out) != 0 {
		t.Errorf("replayer's missing name: errno %v, %d bytes; want ENOENT, uncached", errno, len(out))
	}
	errno, out, _ = serve(t, s, withPID(request(opLookup, RootID, "x"), 78))
	if errno != 0 || le.Uint64(out[0:]) != 0 {
		t.Errorf("another's missing name: errno %v; want a negative entry", errno)
	}

	// The replayer's opens drop the page cache.
	_, out, _ = serve(t, s, withPID(request(opOpen, 5, uint32(1), uint32(0)), 77))
	if f := le.Uint32(out[8:]); f&fopenKeepCache != 0 {
		t.Errorf("replayer's open flags %#x keep the cache", f)
	}
	_, out, _ = serve(t, s, withPID(request(opOpen, 5, uint32(0), uint32(0)), 78))
	if f := le.Uint32(out[8:]); f&fopenKeepCache == 0 {
		t.Errorf("another's open flags %#x drop the cache", f)
	}
	if want := []bool{true, false, true, false}; len(fs.replay) != 4 || fs.replay[0] != want[0] || fs.replay[1] != want[1] ||
		fs.replay[2] != want[2] || fs.replay[3] != want[3] {
		t.Errorf("Context.Replay %v, want %v", fs.replay, want)
	}

	// A new mount has no replayer until one claims.
	serve(t, s, request(opInit, 0, uint32(7), uint32(45), uint32(0), uint32(0)))
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaim), 78)); errno != 0 {
		t.Errorf("claim after INIT: %v", errno)
	}
}

func TestReplayUnsupported(t *testing.T) {
	s := &Server{FS: &fakeFS{}}
	if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaim), 77)); errno != EOPNOTSUPP {
		t.Errorf("claim on a file system without replay: %v, want EOPNOTSUPP", errno)
	}
}

// claimFS counts claims.
type claimFS struct {
	replayFS
	claims int
}

func (f *claimFS) Claimed() { f.claims++ }

func TestReplayClaimed(t *testing.T) {
	fs := &claimFS{}
	s := &Server{FS: fs}
	for _, pid := range []uint32{77, 77, 78} {
		serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaim), pid))
	}
	if fs.claims != 1 {
		t.Errorf("Claimed called %d times, want once", fs.claims)
	}
}

// Notes reach the forwarder's Notify, between replies; an unknown kind of
// note ends the stream.
func TestNotes(t *testing.T) {
	client, server := net.Pipe()
	notes := make(chan []byte)
	go ServeStream(server, &Server{FS: &fakeFS{}, Notes: notes}, nil)
	f := NewForwarder(client)
	t.Cleanup(func() { f.Close(); server.Close() })
	got := make(chan string, 4)
	f.SetNotify(func(b []byte) { got <- string(b) })
	notes <- []byte("first")
	call(t, f, request(opStatfs, 1))
	notes <- []byte(`[{"op":"create"}]`)
	for _, want := range []string{"first", `[{"op":"create"}]`} {
		select {
		case g := <-got:
			if g != want {
				t.Errorf("note %q, want %q", g, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no note %q", want)
		}
	}

	// A note of another kind is no reply anyone waits for.
	c2, s2 := net.Pipe()
	f2 := NewForwarder(c2)
	defer f2.Close()
	go func() {
		m := noteMessage([]byte("x"))
		le.PutUint32(m[4:], 1) // FUSE_NOTIFY_POLL
		var h [frameHeaderLen]byte
		le.PutUint32(h[0:], uint32(len(m)))
		s2.Write(append(h[:], m...))
	}()
	if errno, _ := call(t, f2, request(opStatfs, 1)); errno != EIO {
		t.Errorf("after an unknown note: %v, want EIO", errno)
	}
	s2.Close()
}

// A ghost's name and attributes are not cached.
func TestUncached(t *testing.T) {
	fs := &fakeFS{
		lookup: func(parent uint64, name string) (Entry, error) {
			return Entry{Node: 5, Attr: Attr{Ino: 5, Mode: ModeFile, Uncached: name == "ghost"}}, nil
		},
		setattr: func(in SetattrIn) (Attr, error) { return Attr{Ino: 5, Mode: ModeFile, Uncached: true}, nil },
	}
	s := &Server{FS: fs}
	for _, tc := range []struct {
		name string
		want uint64
	}{{"ghost", 0}, {"real", 1}} {
		_, out, _ := serve(t, s, request(opLookup, RootID, tc.name))
		if le.Uint64(out[16:]) != tc.want || le.Uint64(out[24:]) != tc.want {
			t.Errorf("%s: entry_valid %d, attr_valid %d, want %d", tc.name, le.Uint64(out[16:]), le.Uint64(out[24:]), tc.want)
		}
	}
	_, out, _ := serve(t, s, request(opSetattr, 5, make([]byte, 88)))
	if le.Uint64(out[0:]) != 0 {
		t.Errorf("a ghost's setattr: attr_valid %d, want 0", le.Uint64(out[0:]))
	}
}
