package fuse

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/quasidock/runwhp/internal/shmstream"
)

// ringBell is one end of a bell: a connection whose writes do not wait.
type ringBell struct {
	in, out chan byte
	gone    chan struct{} // closed as either end closes
	once    *sync.Once
}

func (b ringBell) Read(p []byte) (int, error) {
	select {
	case p[0] = <-b.in:
		return 1, nil
	default:
	}
	select {
	case p[0] = <-b.in:
		return 1, nil
	case <-b.gone:
		return 0, errStopped
	}
}

func (b ringBell) Write(p []byte) (int, error) {
	for _, x := range p {
		b.out <- x
	}
	return len(p), nil
}

func (b ringBell) Close() error { b.once.Do(func() { close(b.gone) }); return nil }

// memoryPipes are the two ends of a stream in shared memory.
func memoryPipes(t *testing.T) (client, server *shmstream.Stream) {
	t.Helper()
	b := make([]byte, shmstream.Size+4096)
	mem := b[(4096-uintptr(unsafe.Pointer(&b[0]))%4096)%4096:][:shmstream.Size]
	x, y, gone, once := make(chan byte, 1<<16), make(chan byte, 1<<16), make(chan struct{}), new(sync.Once)
	client, err := shmstream.New(mem, shmstream.Client, ringBell{x, y, gone, once})
	if err == nil {
		server, err = shmstream.New(mem, shmstream.Server, ringBell{y, x, gone, once})
	}
	if err != nil {
		t.Fatal(err)
	}
	return client, server
}

// TestPoll has several vCPUs send requests at once and look for the
// replies: each gets its own, and most find it by looking.
func TestPoll(t *testing.T) {
	fs := &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}
	client, server := memoryPipes(t)
	served := make(chan error, 1)
	go func() { served <- ServeStream(server, &Server{FS: fs}, nil) }()
	f := NewForwarder(client)
	const vcpus, each = 4, 5000
	var found atomic.Int32
	var wg sync.WaitGroup
	for v := range vcpus {
		wg.Go(func() {
			reply := [][]byte{make([]byte, 64)}
			for i := range each {
				unique := uint64(1 + v*each + i)
				size := 1 + i%600 // each write's reply says how much it wrote
				req := withUnique(request(opWrite, 5, uint64(7), unique, uint32(size), uint32(0), uint64(0), uint32(0), uint32(0), make([]byte, size)), unique)
				var came atomic.Bool
				got := make(chan uint32, 1)
				f.ServeAsync(req, reply, func(n uint32) { came.Store(true); got <- n })
				f.Poll(came.Load)
				if came.Load() {
					found.Add(1)
				}
				select {
				case n := <-got:
					if n != outHeaderLen+8 || le.Uint64(reply[0][8:]) != unique || le.Uint32(reply[0][16:]) != uint32(size) {
						t.Errorf("request %d: %d bytes, for request %d, %d written", unique, n, le.Uint64(reply[0][8:]), le.Uint32(reply[0][16:]))
						return
					}
				case <-time.After(20 * time.Second):
					t.Errorf("request %d was never answered", unique)
					return
				}
			}
		})
	}
	wg.Wait()
	if n := found.Load(); n < vcpus*each/2 {
		t.Errorf("%d of %d replies were found by looking", n, vcpus*each)
	}
	f.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the server's stream did not end")
	}
}

// TestPollGivesUp has a reply come long after its vCPU stopped looking,
// and one come while another vCPU looks for its own.
func TestPollGivesUp(t *testing.T) {
	fs := &movingFS{lockFS: newLockFS(), writes: map[int64]int{}}
	client, server := memoryPipes(t)
	go ServeStream(server, &Server{FS: fs}, func() { fs.hold(true) })
	f := NewForwarder(client)
	defer f.Close()
	lk := func(op uint32, unique, owner uint64, typ uint32) []byte {
		return withUnique(request(op, 5, uint64(7), owner, uint64(0), uint64(LockToEnd), typ, uint32(77), uint32(0), uint32(0)), unique)
	}
	for i := range 20 {
		u := uint64(10 * (i + 1))
		if errno, _ := call(t, f, lk(opSetlk, u, 1, LockWrite)); errno != 0 {
			t.Fatalf("setlk: %v", errno)
		}
		reply := [][]byte{make([]byte, 64)}
		got := make(chan uint32, 1)
		var came atomic.Bool
		f.ServeAsync(lk(opSetlkw, u+1, 2, LockWrite), reply, func(n uint32) { came.Store(true); got <- n })
		start := time.Now()
		f.Poll(came.Load)
		if came.Load() || time.Since(start) < pollSpin {
			t.Fatalf("the vCPU stopped looking after %v, answered %v", time.Since(start), came.Load())
		}
		if i%2 == 0 {
			time.Sleep(2 * time.Millisecond)
		}
		if errno, _ := call(t, f, lk(opSetlk, u+2, 1, LockUnlock)); errno != 0 {
			t.Fatalf("unlock: %v", errno)
		}
		select {
		case <-got:
		case <-time.After(10 * time.Second):
			t.Fatal("the reply that came late was never read")
		}
		if errno, _ := call(t, f, lk(opSetlk, u+3, 2, LockUnlock)); errno != 0 {
			t.Fatalf("unlock: %v", errno)
		}
	}
}

// TestPollServerGone answers EIO what waits as the server ends, whoever
// looks.
func TestPollServerGone(t *testing.T) {
	for i := range 50 {
		client, server := memoryPipes(t)
		f := NewForwarder(client)
		got := make(chan uint32, 1)
		var came atomic.Bool
		reply := [][]byte{make([]byte, 64)}
		f.ServeAsync(withUnique(request(opStatfs, 1), 1), reply, func(n uint32) { came.Store(true); got <- n })
		go func() {
			time.Sleep(time.Duration(i) * 10 * time.Microsecond)
			server.Close()
		}()
		f.Poll(came.Load)
		select {
		case n := <-got:
			if n != outHeaderLen || Errno(-int32(le.Uint32(reply[0][4:]))) != EIO {
				t.Fatalf("answered %d bytes, errno %d", n, -int32(le.Uint32(reply[0][4:])))
			}
		case <-time.After(10 * time.Second):
			t.Fatal("never answered")
		}
	}
}
