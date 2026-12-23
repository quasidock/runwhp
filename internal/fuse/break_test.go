package fuse

import (
	"net"
	"testing"
	"time"
)

// breakFS grants leases, keeps pages as told, and notes which requests came
// from breakers.
type breakFS struct {
	fakeFS
	claims int
	keep   bool
	broke  []bool // Context.Break, request by request
}

func (f *breakFS) BreakerClaimed() { f.claims++ }

func (f *breakFS) KeepCache(c Context, node uint64) bool { return f.keep }

func (f *breakFS) Lookup(c Context, parent uint64, name string) (Entry, error) {
	f.broke = append(f.broke, c.Break)
	return Entry{Node: 5, Attr: Attr{Ino: 5, Mode: ModeFile, Lease: 3 * time.Second}, Lease: 2 * time.Second}, nil
}

func (f *breakFS) Getattr(c Context, node uint64) (Attr, error) {
	f.broke = append(f.broke, c.Break)
	return Attr{Ino: node, Mode: ModeFile, Lease: 4 * time.Second}, nil
}

// Any number of breakers claim; their requests carry Context.Break; a new
// mount has none until they claim again.
func TestBreakerClaims(t *testing.T) {
	fs := &breakFS{}
	s := &Server{FS: fs, Timeout: -1}
	for _, pid := range []uint32{70, 71, 72} {
		if errno, _, _ := serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaimBreaker), pid)); errno != 0 {
			t.Fatalf("claim by %d: %v", pid, errno)
		}
	}
	if fs.claims != 3 {
		t.Errorf("BreakerClaimed called %d times, want 3", fs.claims)
	}
	for _, pid := range []uint32{70, 72, 99} {
		serve(t, s, withPID(request(opGetattr, 5, uint32(0), uint32(0), uint64(0)), pid))
	}
	if want := []bool{true, true, false}; len(fs.broke) != 3 || fs.broke[0] != want[0] || fs.broke[1] != want[1] || fs.broke[2] != want[2] {
		t.Errorf("Context.Break %v, want %v", fs.broke, want)
	}
	serve(t, s, request(opInit, 0, uint32(7), uint32(45), uint32(0), uint32(0)))
	fs.broke = nil
	serve(t, s, withPID(request(opGetattr, 5, uint32(0), uint32(0), uint64(0)), 70))
	if len(fs.broke) != 1 || fs.broke[0] {
		t.Errorf("a breaker before claiming on a new mount: Context.Break %v", fs.broke)
	}
	if errno, _, _ := serve(t, &Server{FS: &fakeFS{}}, setxattr(ReplayXattr, []byte(ReplayClaimBreaker), 70)); errno != EOPNOTSUPP {
		t.Errorf("claim on a file system without breakers: %v, want EOPNOTSUPP", errno)
	}
}

// A reply's leases override the server's timeout: the name's and the
// attributes' each their own.
func TestLeasesInReplies(t *testing.T) {
	s := &Server{FS: &breakFS{}, Timeout: -1}
	errno, out, _ := serve(t, s, request(opLookup, RootID, "f"))
	if errno != 0 || le.Uint64(out[16:]) != 2 || le.Uint64(out[24:]) != 3 {
		t.Errorf("lookup: errno %v, entry_valid %d, attr_valid %d; want 2 and 3", errno, le.Uint64(out[16:]), le.Uint64(out[24:]))
	}
	errno, out, _ = serve(t, s, request(opGetattr, 5, uint32(0), uint32(0), uint64(0)))
	if errno != 0 || le.Uint64(out[0:]) != 4 {
		t.Errorf("getattr: errno %v, attr_valid %d; want 4", errno, le.Uint64(out[0:]))
	}
}

// A KeepCacher says whether opens keep a file's pages; a breaker's never do.
func TestKeepCacher(t *testing.T) {
	for _, keep := range []bool{false, true} {
		fs := &breakFS{keep: keep}
		s := &Server{FS: fs, NoKeepCache: true}
		_, out, _ := serve(t, s, request(opOpen, 5, uint32(0), uint32(0)))
		if got := le.Uint32(out[8:])&fopenKeepCache != 0; got != keep {
			t.Errorf("KeepCache %v: open flags %#x", keep, le.Uint32(out[8:]))
		}
	}
	fs := &breakFS{keep: true}
	s := &Server{FS: fs}
	serve(t, s, setxattr(ReplayXattr, []byte(ReplayClaimBreaker), 70))
	_, out, _ := serve(t, s, withPID(request(opOpen, 5, uint32(0), uint32(0)), 70))
	if f := le.Uint32(out[8:]); f&fopenKeepCache != 0 {
		t.Errorf("a breaker's open flags %#x keep the cache", f)
	}
}

// Breaks reach the forwarder's guest, between replies, and its
// acknowledgements reach the server, which answers none.
func TestBreakNotes(t *testing.T) {
	client, server := net.Pipe()
	breaks := make(chan []byte)
	acks := make(chan string, 4)
	go ServeStream(server, &Server{FS: &fakeFS{}, Breaks: breaks, OnNote: func(b []byte) { acks <- string(b) }}, nil)
	f := NewForwarder(client)
	t.Cleanup(func() { f.Close(); server.Close() })
	got := make(chan string, 4)
	f.SetBreaks(func(b []byte) { got <- string(b) })
	breaks <- []byte(`{"id":1}`)
	select {
	case g := <-got:
		if g != `{"id":1}` {
			t.Errorf("break %q", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no break")
	}
	if !f.SendNote([]byte(`{"id":1}`)) {
		t.Fatal("SendNote failed")
	}
	select {
	case a := <-acks:
		if a != `{"id":1}` {
			t.Errorf("ack %q", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ack")
	}
	// The stream goes on: the ack got no reply the forwarder took for one.
	if errno, _ := call(t, f, request(opStatfs, 1)); errno == EIO {
		t.Error("the stream failed after an ack")
	}
}

// A forwarder that takes no breaks fails the stream on one, as on any note
// it does not know: a server sends them only to guests whose breakers
// claimed.
func TestBreakNotTaken(t *testing.T) {
	client, server := net.Pipe()
	breaks := make(chan []byte)
	go ServeStream(server, &Server{FS: &fakeFS{}, Breaks: breaks}, nil)
	f := NewForwarder(client)
	t.Cleanup(func() { f.Close(); server.Close() })
	breaks <- []byte(`{"id":1}`)
	// The server has the break now, but may answer requests before it has
	// sent it.
	for deadline := time.Now().Add(5 * time.Second); ; {
		errno, _ := call(t, f, request(opStatfs, 1))
		if errno == EIO {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a break not taken: %v, want EIO", errno)
		}
	}
}
