package fuse

import (
	"io"
	"sync/atomic"
	"testing"
	"time"
)

// countFS is a movingFS that counts the closes it is told of.
type countFS struct {
	*movingFS
	released atomic.Int32
}

func (f *countFS) Release(node, fh uint64) { f.released.Add(1) }

// TestAnswered has a FLUSH reach the server only if its owner asked for
// POSIX locks on the file, and a RELEASE reach it always, though the guest
// waits for neither.
func TestAnswered(t *testing.T) {
	fs := &countFS{movingFS: &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}}
	client, server := memoryPipes(t)
	go ServeStream(server, &Server{FS: fs}, nil)
	f := NewForwarder(client)
	defer f.Close()
	unique := uint64(0)
	send := func(req []byte) Errno {
		t.Helper()
		unique++
		errno, _ := call(t, f, withUnique(req, unique))
		return errno
	}
	flush := func(node, owner uint64) {
		t.Helper()
		if e := send(request(opFlush, node, uint64(7), uint64(0), owner)); e != 0 {
			t.Fatalf("flush: %v", e)
		}
	}
	lock := func(node, owner uint64, typ, flags uint32) {
		t.Helper()
		if e := send(request(opSetlk, node, uint64(7), owner, uint64(0), uint64(LockToEnd), typ, uint32(77), flags, uint32(0))); e != 0 {
			t.Fatalf("setlk: %v", e)
		}
	}
	flushed := func(want ...uint64) {
		t.Helper()
		if e := send(request(opStatfs, 1)); e != 0 { // after them, in order
			t.Fatal(e)
		}
		fs.lockFS.mu.Lock()
		defer fs.lockFS.mu.Unlock()
		if len(fs.lockFS.flushed) != len(want) {
			t.Fatalf("the server was told of flushes by %v, want %v", fs.lockFS.flushed, want)
		}
		for i := range want {
			if fs.lockFS.flushed[i] != want[i] {
				t.Fatalf("the server was told of flushes by %v, want %v", fs.lockFS.flushed, want)
			}
		}
	}
	flush(5, 1)
	flushed()
	lock(5, 1, LockWrite, 0)
	flush(5, 2) // another process
	flush(6, 1) // another file
	flushed()
	flush(5, 1)
	flushed(1)
	flush(5, 1) // its locks are gone
	flushed(1)
	lock(5, 3, LockWrite, LockFlock) // a flock goes with the RELEASE
	flush(5, 3)
	flushed(1)

	for range 100 {
		if e := send(request(opRelease, 5, uint64(7), uint32(0), uint32(0), uint64(0))); e != 0 {
			t.Fatalf("release: %v", e)
		}
	}
	flushed(1)
	if n := fs.released.Load(); n != 100 {
		t.Errorf("the server was told of %d releases, want 100", n)
	}
	if n := f.Answered.Load(); n != 105 {
		t.Errorf("%d requests answered at once, want 105", n)
	}
}

// TestReleaseFollows has RELEASEs answered while the session moves reach
// one server or the other, once each.
func TestReleaseFollows(t *testing.T) {
	fs := &countFS{movingFS: &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}}
	client, server := memoryPipes(t)
	m := NewMove(server.CloseRead, func() {})
	moved := make(chan struct{})
	go func() {
		ServeStreamMove(server, &Server{FS: fs}, nil, m)
		server.Close()
		close(moved)
	}()
	f := NewForwarder(client)
	defer f.Close()
	f.Resume = func(string) (io.ReadWriteCloser, error) {
		<-moved
		c, s := memoryPipes(t)
		go ServeStream(s, &Server{FS: fs}, nil)
		return c, nil
	}
	const n = 2000
	for i := range n {
		if i == n/2 {
			m.Ask("token")
		}
		errno, _ := call(t, f, withUnique(request(opRelease, 5, uint64(i), uint32(0), uint32(0), uint64(0)), uint64(i+1)))
		if errno != 0 {
			t.Fatalf("release %d: %v", i, errno)
		}
	}
	for end := time.Now().Add(10 * time.Second); fs.released.Load() < n && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if got := fs.released.Load(); got != n {
		t.Errorf("%d releases reached a server, want %d", got, n)
	}
}
