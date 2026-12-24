package fuse

import (
	"bytes"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fuzzFS is a file system with every optional part, which answers anything.
type fuzzFS struct{ *lockFS }

func newFuzzFS() *fuzzFS {
	f := &fuzzFS{newLockFS()}
	e := Entry{Node: 2, Attr: Attr{Ino: 2, Mode: ModeFile | 0o644, Size: 5}}
	f.lookup = func(uint64, string) (Entry, error) { return e, nil }
	f.read = func(off int64, buf []byte) (int, error) { return copy(buf, "data"), nil }
	f.write = func(off int64, data []byte) (int, error) { return len(data), nil }
	f.setattr = func(SetattrIn) (Attr, error) { return e.Attr, nil }
	f.readdir = func(off uint64, plus bool, add func(DirEntry) bool) error {
		for i := off; i < 300 && add(DirEntry{Name: string(bytes.Repeat([]byte{'n'}, int(i%255)+1)), Off: i + 1, Entry: e}); i++ {
		}
		return nil
	}
	return f
}

func (f *fuzzFS) GetattrHandle(Context, uint64, uint64) (Attr, error) { return Attr{Size: 1}, nil }
func (f *fuzzFS) Fallocate(Context, uint64, uint64, uint64, uint64, uint32) error {
	return nil
}
func (f *fuzzFS) Slow(node uint64) bool { return node%2 == 0 }

// seedRequests are requests as the kernel makes them.
func seedRequests() [][]byte {
	var pad [64]byte
	reqs := [][]byte{
		request(opInit, 0, uint32(7), uint32(39), uint32(1<<17), ^uint32(0), ^uint32(0), pad[:]),
		request(opLookup, 1, "name"), request(opGetattr, 2, uint32(1), uint32(0), uint64(7)),
		request(opRead, 2, uint64(7), uint64(0), uint32(4096), pad[:20]),
		request(opWrite, 2, uint64(7), uint64(0), uint32(4), pad[:20], []byte("data")),
		request(opForget, 2, uint64(1)), request(opBatchForget, 0, uint32(1), uint32(0), uint64(2), uint64(1)),
		request(opReaddir, 1, uint64(9), uint64(0), uint32(4096), pad[:20]), request(NoteAck, 0, "note"),
		request(OpSetlkw, 2, uint64(7), uint64(1), uint64(0), uint64(LockToEnd), uint32(1), uint32(1), uint64(0)),
	}
	for op := range uint32(maxOpcode) {
		reqs = append(reqs, request(op, 2, pad[:], "a", "b"))
	}
	return reqs
}

// FuzzServer serves any bytes as a request, with any room for its reply.
func FuzzServer(f *testing.F) {
	for i, r := range seedRequests() {
		f.Add(r, uint16(i*97), uint16(8))
	}
	f.Fuzz(func(t *testing.T, req []byte, room, split uint16) {
		fs := newFuzzFS()
		fs.aborted = true // a lock that waits is not served here
		s := &Server{FS: fs, Logf: func(string, ...any) {}, FreeBSD: split%2 == 1}
		check := func(flags uint32) {
			if s.FreeBSD && flags&^(OAccMode|OCreat) != 0 {
				t.Fatalf("a FreeBSD guest opened with %#x", flags)
			}
		}
		fs.open = func(flags uint32) (uint64, error) { check(flags); return 7, nil }
		fs.create = func(_ string, flags uint32) (Entry, uint64, error) { check(flags); return Entry{Node: 3}, 7, nil }
		reply := make([]byte, room)
		cut := min(int(split), len(reply))
		s.Inline(req)
		n := s.Serve(req, [][]byte{reply[:cut], nil, reply[cut:]})
		if int(n) > len(reply) {
			t.Fatalf("a reply of %d bytes in %d", n, len(reply))
		}
		if n != 0 && (n < outHeaderLen || le.Uint32(reply) != n) {
			t.Fatalf("a reply of %d bytes says % x", n, reply[:min(n, outHeaderLen)])
		}
	})
}

// fuzzConn is a stream whose other side sends in and then ends it.
type fuzzConn struct {
	in     io.Reader
	closed chan struct{}
	once   sync.Once
}

func newFuzzConn(in []byte) *fuzzConn {
	return &fuzzConn{in: bytes.NewReader(in), closed: make(chan struct{})}
}
func (c *fuzzConn) Read(p []byte) (int, error)  { return c.in.Read(p) }
func (c *fuzzConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *fuzzConn) Close() error                { c.once.Do(func() { close(c.closed) }); return nil }

// ends fails the test if f takes 20 s.
func ends(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		buf := make([]byte, 64<<10)
		t.Fatalf("%s: not done in 20 s\n%s", what, buf[:runtime.Stack(buf, true)])
	}
}

func frame(msg []byte, replyMax uint32) []byte {
	b := le.AppendUint32(nil, uint32(len(msg)))
	return append(le.AppendUint32(b, replyMax), msg...)
}

// FuzzStream reads any bytes at both ends of a stream: as the requests a
// server gets, and as the replies and notes a container's runwhp gets from
// a server another container's guest may run. Each request forwarded must
// be answered once, whatever comes.
func FuzzStream(f *testing.F) {
	var all []byte
	for _, r := range seedRequests() {
		f.Add(frame(r, 4096), uint8(1))
		all = append(all, frame(r, 200)...)
	}
	f.Add(all, uint8(3))
	reply := func(unique uint64, errno int32, body string) []byte {
		w := &writer{}
		w.u32(uint32(outHeaderLen + len(body)))
		w.u32(uint32(errno))
		w.u64(unique)
		return frame(append(w.b, body...), 0)
	}
	f.Add(append(reply(42, 0, "data"), reply(42, 0, "again")...), uint8(2))
	f.Add(append(reply(0, 1, "note"), frame(noteKindMessage(NoteBreak, []byte("b")), 0)...), uint8(2))
	f.Add(frame(noteKindMessage(NoteMoved, []byte("token")), 0), uint8(2))
	f.Fuzz(func(t *testing.T, in []byte, same uint8) {
		fs := newFuzzFS()
		s := &Server{FS: fs, Logf: func(string, ...any) {}, OnNote: func([]byte) {}}
		ends(t, "serving", func() { ServeStream(newFuzzConn(in), s, fs.abort) })

		// The same as a FreeBSD guest's requests, passed on to a server that
		// answers with the same.
		relayed := NewForwarder(newFuzzConn(in))
		r := NewRelay(newFuzzConn(in), relayed)
		ends(t, "relaying", func() {
			r.Run()
			for _, req := range seedRequests() {
				r.ServeSlot(req, make([]byte, MaxFrame))
			}
			relayed.Close()
		})

		fw := NewForwarder(newFuzzConn(in))
		fw.SetNotify(func([]byte) {})
		fw.SetBreaks(func([]byte) {})
		var answered atomic.Int64
		sent := 0
		for i, r := range seedRequests() {
			if i%3 == int(same%3) {
				le.PutUint64(r[8:], uint64(i)) // else all of one unique
			}
			sent++
			var once atomic.Bool
			buf := make([]byte, 100)
			fw.ServeAsync(r, [][]byte{buf[:50], buf[50:]}, func(n uint32) {
				if !once.CompareAndSwap(false, true) {
					t.Error("a request was answered twice")
				}
				if n > 100 {
					t.Errorf("a reply of %d bytes in 100", n)
				}
				answered.Add(1)
			})
		}
		ends(t, "closing", func() { fw.Close(); fw.Abort() })
		for deadline := time.Now().Add(5 * time.Second); answered.Load() != int64(sent); runtime.Gosched() {
			if time.Now().After(deadline) {
				t.Fatalf("%d of %d requests were answered", answered.Load(), sent)
			}
		}
	})
}
