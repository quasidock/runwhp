package fuse

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// halfPipe is one end of a stream whose reading can be stopped alone, as
// shutting a socket down for reading does.
type halfPipe struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p halfPipe) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p halfPipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p halfPipe) Close() error {
	p.r.Close()
	p.w.Close()
	return nil
}

func halfPipes() (client, server halfPipe) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	return halfPipe{s2cR, c2sW}, halfPipe{c2sR, s2cW}
}

// movingFS is a lockFS whose waits end with ErrMoving while it holds, and
// which counts the writes it is given, by offset.
type movingFS struct {
	*lockFS
	holding bool
	wmu     sync.Mutex
	writes  map[int64]int
}

func (f *movingFS) hold(on bool) {
	f.mu.Lock()
	f.holding = on
	f.cond.Broadcast()
	f.mu.Unlock()
}

func (f *movingFS) Setlk(c Context, node, fh, owner uint64, lk Lock, flags uint32, wait bool) error {
	if !wait || lk.Type == LockUnlock {
		return f.lockFS.Setlk(c, node, fh, owner, lk, flags, wait)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for {
		if f.holding {
			return ErrMoving
		}
		if h, ok := f.holder[node]; !ok || h == owner {
			f.holder[node] = owner
			return nil
		}
		f.cond.Wait()
	}
}

func (f *movingFS) Write(c Context, node, fh uint64, off int64, data []byte) (int, error) {
	f.wmu.Lock()
	f.writes[off]++
	f.wmu.Unlock()
	return len(data), nil
}

// A session handed on mid-stream follows its server: every request is
// answered, none EIO, each write is made once, and a lock waiter waits on
// at the new server.
func TestForwarderFollows(t *testing.T) {
	t.Run("pipe", func(t *testing.T) {
		testForwarderFollows(t, func() (io.ReadWriteCloser, io.ReadWriteCloser, func()) {
			c, s := halfPipes()
			return c, s, func() { s.r.CloseWithError(io.EOF) }
		})
	})
	t.Run("memory", func(t *testing.T) {
		testForwarderFollows(t, func() (io.ReadWriteCloser, io.ReadWriteCloser, func()) {
			c, s := memoryPipes(t)
			return c, s, s.CloseRead
		})
	})
}

// testForwarderFollows is TestForwarderFollows over the streams that pipes
// returns: a client's end, a server's, and what ends the server's reading.
func testForwarderFollows(t *testing.T, pipes func() (client, server io.ReadWriteCloser, stop func())) {
	fs := &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}
	client, server, stop := pipes()
	m := NewMove(stop, func() { fs.hold(true) })
	movedA := make(chan error, 1)
	go func() {
		err := ServeStreamMove(server, &Server{FS: fs}, nil, m)
		server.Close() // as the guest does once it has exported the session
		movedA <- err
	}()

	var tokens []string
	servedB := make(chan error, 1)
	f := NewForwarder(client)
	f.Resume = func(token string) (io.ReadWriteCloser, error) {
		tokens = append(tokens, token)
		// The new server takes the session up once the old has let go.
		if err := <-movedA; !errors.Is(err, ErrMoved) {
			t.Errorf("the old server: %v, want ErrMoved", err)
		}
		fs.hold(false)
		c, s, _ := pipes()
		go func() { servedB <- ServeStream(s, &Server{FS: fs}, nil) }()
		return c, nil
	}
	var logged []string
	var lmu sync.Mutex
	f.Logf = func(format string, a ...any) {
		lmu.Lock()
		logged = append(logged, format)
		lmu.Unlock()
	}
	t.Cleanup(func() { f.Close() })

	lk := func(op uint32, unique, owner uint64, typ uint32) []byte {
		return withUnique(request(op, 5, uint64(7), owner, uint64(0), uint64(LockToEnd), typ, uint32(77), uint32(0), uint32(0)), unique)
	}
	if errno, _ := call(t, f, lk(opSetlk, 1, 1, LockWrite)); errno != 0 {
		t.Fatalf("setlk: %v", errno)
	}
	waitReply := [][]byte{make([]byte, 64)}
	waited := make(chan uint32, 2)
	f.ServeAsync(lk(opSetlkw, 2, 2, LockWrite), waitReply, func(n uint32) { waited <- n })

	// Writes, eight at a time, with the move half way.
	const writes = 2000
	var wg sync.WaitGroup
	var failed, done atomic.Int32
	sem := make(chan struct{}, 8)
	for i := range writes {
		sem <- struct{}{}
		if i == writes/2 {
			m.Ask("tok-1")
		}
		wg.Add(1)
		req := withUnique(request(opWrite, 5, uint64(7), uint64(i), uint32(1), uint32(0), uint64(0), uint32(0), uint32(0), []byte{'x'}), uint64(100+i))
		reply := [][]byte{make([]byte, 64)}
		f.ServeAsync(req, reply, func(n uint32) {
			if n < outHeaderLen || le.Uint32(reply[0][4:]) != 0 {
				failed.Add(1)
			}
			done.Add(1)
			<-sem
			wg.Done()
		})
		f.Poll(func() bool { return int(done.Load()) > i })
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Errorf("%d of %d writes failed across the move", failed.Load(), writes)
	}
	fs.wmu.Lock()
	for i := range writes {
		if n := fs.writes[int64(i)]; n != 1 {
			t.Errorf("write %d made %d times", i, n)
		}
	}
	fs.wmu.Unlock()
	if len(tokens) != 1 || tokens[0] != "tok-1" {
		t.Errorf("resumed with %q", tokens)
	}

	// The waiter waits on, at the new server, until the lock is let go.
	select {
	case n := <-waited:
		t.Fatalf("the waiter was answered (%d bytes, errno %d) while the lock was held", n, -int32(le.Uint32(waitReply[0][4:])))
	case <-time.After(50 * time.Millisecond):
	}
	if errno, _ := call(t, f, lk(opSetlk, 3, 1, LockUnlock)); errno != 0 {
		t.Fatalf("unlock: %v", errno)
	}
	select {
	case n := <-waited:
		if n != outHeaderLen || le.Uint32(waitReply[0][4:]) != 0 {
			t.Fatalf("the waiter: %d bytes, errno %d", n, -int32(le.Uint32(waitReply[0][4:])))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiter was not granted the lock at the new server")
	}
	select {
	case n := <-waited:
		t.Fatalf("the waiter answered twice (%d bytes)", n)
	case <-time.After(20 * time.Millisecond):
	}
	if f.Moves.Load() != 1 || f.Failed.Load() != 0 {
		t.Errorf("moves %d, failed %d", f.Moves.Load(), f.Failed.Load())
	}
	f.Close()
	select {
	case <-servedB:
	case <-time.After(10 * time.Second):
		t.Fatal("the new server's stream did not end")
	}
}

// A session whose new server cannot be reached fails as a stream that
// ends does.
func TestForwarderFollowFails(t *testing.T) {
	fs := &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}
	client, server := halfPipes()
	m := NewMove(func() { server.r.CloseWithError(io.EOF) }, func() { fs.hold(true) })
	go func() {
		ServeStreamMove(server, &Server{FS: fs}, nil, m)
		server.Close()
	}()
	f := NewForwarder(client)
	f.Resume = func(string) (io.ReadWriteCloser, error) { return nil, errors.New("no server") }
	t.Cleanup(func() { f.Close() })
	lk := func(op uint32, unique, owner uint64) []byte {
		return withUnique(request(op, 5, uint64(7), owner, uint64(0), uint64(LockToEnd), uint32(LockWrite), uint32(77), uint32(0), uint32(0)), unique)
	}
	call(t, f, lk(opSetlk, 1, 1))
	reply := [][]byte{make([]byte, 64)}
	waited := make(chan uint32, 1)
	f.ServeAsync(lk(opSetlkw, 2, 2), reply, func(n uint32) { waited <- n })
	time.Sleep(20 * time.Millisecond)
	m.Ask("tok")
	select {
	case n := <-waited:
		if n != outHeaderLen || Errno(-int32(le.Uint32(reply[0][4:]))) != EIO {
			t.Fatalf("waiter answered %d bytes, errno %d", n, -int32(le.Uint32(reply[0][4:])))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("waiter not answered")
	}
	if errno, _ := call(t, f, withUnique(request(opStatfs, 1), 3)); errno != EIO {
		t.Fatalf("request after the failed move: %v, want EIO", errno)
	}
}

// A forwarder that cannot follow its session fails at a NoteMoved, as at
// any note it does not know.
func TestForwarderNoResume(t *testing.T) {
	fs := &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}
	client, server := halfPipes()
	m := NewMove(func() { server.r.CloseWithError(io.EOF) }, func() { fs.hold(true) })
	go func() {
		ServeStreamMove(server, &Server{FS: fs}, nil, m)
		server.Close()
	}()
	f := NewForwarder(client)
	t.Cleanup(func() { f.Close() })
	if errno, _ := call(t, f, withUnique(request(opStatfs, 1), 1)); errno != 0 {
		t.Fatalf("statfs: %v", errno)
	}
	m.Ask("tok")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if errno, _ := call(t, f, withUnique(request(opStatfs, 1), 2)); errno == EIO {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the forwarder went on after the server moved the session")
		}
		time.Sleep(time.Millisecond)
	}
}
