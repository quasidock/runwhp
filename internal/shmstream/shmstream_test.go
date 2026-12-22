package shmstream

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// alignedMem is zeroed memory for a stream, on a page.
func alignedMem() []byte {
	b := make([]byte, Size+4096)
	skip := (4096 - int(uintptr(unsafe.Pointer(&b[0]))%4096)) % 4096
	return b[skip:][:Size]
}

// bell is one end of a net.Pipe that never blocks a write, as the pipe and
// the vsock connection behind it do not, and counts them.
type bell struct {
	net.Conn
	rings atomic.Uint64
	out   chan byte
	once  sync.Once
	stop  chan struct{}
}

func newBell(c net.Conn) *bell {
	b := &bell{Conn: c, out: make(chan byte, 1<<16), stop: make(chan struct{})}
	go func() {
		for {
			select {
			case x := <-b.out:
				if _, err := c.Write([]byte{x}); err != nil {
					return
				}
			case <-b.stop:
				c.Close()
				return
			}
		}
	}()
	return b
}

func (b *bell) Write(p []byte) (int, error) {
	b.rings.Add(1)
	for _, x := range p {
		b.out <- x
	}
	return len(p), nil
}

func (b *bell) Close() error { b.once.Do(func() { close(b.stop) }); return nil }

func pair(t *testing.T) (client, server *Stream, cb, sb *bell, mem []byte) {
	t.Helper()
	a, b := net.Pipe()
	mem = alignedMem()
	cb, sb = newBell(a), newBell(b)
	client, err := New(mem, Client, cb)
	if err != nil {
		t.Fatal(err)
	}
	if server, err = New(mem, Server, sb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close(); sb.Close() })
	return client, server, cb, sb, mem
}

// TestBothWays sends random bytes both ways at once in random pieces, many
// times the rings' size and longer than them, and checks what comes.
func TestBothWays(t *testing.T) {
	c, s, _, _, _ := pair(t)
	const total = 64 << 20
	var wg sync.WaitGroup
	for i, dir := range [][2]*Stream{{c, s}, {s, c}} {
		sums := make(chan uint32, 1)
		wg.Go(func() {
			r := rand.New(rand.NewPCG(1, uint64(i)))
			sum := crc32.NewIEEE()
			for left := total; left > 0; {
				n := 1 + r.IntN(300)
				if r.IntN(100) == 0 {
					n = 1 + r.IntN(3*RingSize)
				}
				b := make([]byte, min(n, left))
				for k := range b {
					b[k] = byte(r.Uint32())
				}
				if n, err := dir[0].Write(b); n != len(b) || err != nil {
					t.Errorf("write: %d of %d, %v", n, len(b), err)
					return
				}
				sum.Write(b)
				left -= len(b)
			}
			sums <- sum.Sum32()
		})
		wg.Go(func() {
			sum := crc32.NewIEEE()
			if _, err := io.CopyN(sum, dir[1], total); err != nil {
				t.Errorf("read: %v", err)
				return
			}
			if got, want := sum.Sum32(), <-sums; got != want {
				t.Errorf("direction %d: sum %#x, want %#x", i, got, want)
			}
		})
	}
	wg.Wait()
}

// TestNoWakeLost answers a million small messages one at a time: a wake-up
// lost would stop it for good. Both sides sleep between messages, or look
// a while first, as they come.
func TestNoWakeLost(t *testing.T) {
	c, s, cb, _, _ := pair(t)
	const n = 1_000_000
	go func() {
		var b [16]byte
		for {
			if _, err := io.ReadFull(s, b[:]); err != nil {
				return
			}
			if _, err := s.Write(b[:]); err != nil {
				return
			}
		}
	}()
	done := make(chan error, 1)
	var at atomic.Uint64
	go func() {
		var b, r [16]byte
		for i := range uint64(n) {
			at.Store(i)
			binary.LittleEndian.PutUint64(b[:], i)
			if _, err := c.Write(b[:]); err != nil {
				done <- err
				return
			}
			for range i % 7 * 20 { // now and then the answer is there already
				if n, _ := c.Buffered(); n > 0 {
					break
				}
			}
			if _, err := io.ReadFull(c, r[:]); err != nil {
				done <- err
				return
			}
			if r != b {
				done <- errors.New("another answer")
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatalf("stuck at message %d", at.Load())
	}
	t.Logf("%d messages rang the bell %d times", n, cb.rings.Load())
}

// TestSpinner has a goroutine look out for the server's reader, as the
// guest's does: while it looks, no bell rings, and once it gives up, one
// does.
func TestSpinner(t *testing.T) {
	c, s, cb, _, _ := pair(t)
	kick := make(chan struct{}, 1)
	s.SetSpinner(func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	const window = 50 * time.Millisecond
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-kick:
			case <-stop:
				return
			}
			for end := time.Now().Add(window); time.Now().Before(end); {
				if s.Look() {
					break
				}
			}
			s.Arm()
		}
	}()
	got := make(chan byte, 1)
	go func() {
		var b [1]byte
		for {
			if _, err := s.Read(b[:]); err != nil {
				return
			}
			got <- b[0]
		}
	}()
	for i := range 200 {
		if i%20 == 19 {
			time.Sleep(2 * window) // it gives up
		}
		if _, err := c.Write([]byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		select {
		case b := <-got:
			if b != byte(i) {
				t.Fatalf("got %d, want %d", b, i)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("message %d never came", i)
		}
	}
	if n := cb.rings.Load(); n < 5 || n > 150 {
		t.Errorf("the bell rang %d times, want about 10", n)
	}
}

// TestQuiet writes what wakes nobody: a reader that sleeps gets it with
// the next write that does, or once the ring is full.
func TestQuiet(t *testing.T) {
	c, s, _, sb, _ := pair(t)
	got := make(chan int, 1)
	total := 0
	read := func(want int) {
		go func() {
			b := make([]byte, want)
			n, _ := io.ReadFull(c, b)
			got <- n
		}()
	}
	read(2)
	time.Sleep(20 * time.Millisecond) // it sleeps
	s.WriteQuiet([]byte{1})
	select {
	case <-got:
		t.Fatal("read before anything woke it")
	case <-time.After(20 * time.Millisecond):
	}
	if sb.rings.Load() != 0 {
		t.Error("a quiet write rang the bell")
	}
	s.Write([]byte{2})
	within(t, "the read", func() { total += <-got })
	// More, quietly, than the ring holds, and never a write that wakes.
	const many = 3 * RingSize / 100
	read(100 * many)
	within(t, "the quiet writes", func() {
		for range many {
			s.WriteQuiet(make([]byte, 100))
		}
	})
	s.Write(nil)
	s.wakeReader()
	within(t, "the read of them all", func() { total += <-got })
	if total != 2+100*many {
		t.Errorf("read %d bytes, want %d", total, 2+100*many)
	}
}

// TestWait has one goroutine wait while others read.
func TestWait(t *testing.T) {
	c, s, _, _, _ := pair(t)
	for i := range 100 {
		done := make(chan struct{})
		go func() { c.Wait(); close(done) }()
		if i%2 == 0 {
			time.Sleep(time.Millisecond)
		}
		s.Write([]byte{1, 2, 3})
		<-done
		var b [2]byte
		if ok, err := c.Peek(b[:]); !ok || err != nil || b != [2]byte{1, 2} {
			t.Fatalf("peeked %v, %v, %v", b, ok, err)
		}
		if n, err := c.TryRead(make([]byte, 10)); n != 3 || err != nil {
			t.Fatalf("read %d, %v", n, err)
		}
	}
}

func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not end", what)
	}
}

// TestServerEnds has the server send its last bytes and end the stream:
// the client reads them, then EOF, its writes fail, and the server learns
// when the client has let go of the memory.
func TestServerEnds(t *testing.T) {
	c, s, _, _, _ := pair(t)
	full := make(chan error, 1)
	go func() { _, err := c.Write(make([]byte, 2*RingSize)); full <- err }() // waits for room
	time.Sleep(10 * time.Millisecond)
	s.CloseRead()
	if _, err := s.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("a read after CloseRead: %v", err)
	}
	s.Write([]byte("last"))
	within(t, "the server's close", func() { s.Close() })
	within(t, "the client's write", func() {
		if err := <-full; err == nil {
			t.Error("a write to a stream that ended succeeded")
		}
	})
	b, err := io.ReadAll(c)
	if string(b) != "last" || err != nil {
		t.Errorf("read %q, %v", b, err)
	}
	select {
	case <-s.Gone():
		t.Error("the client is gone before it closed")
	case <-time.After(20 * time.Millisecond):
	}
	c.Close()
	within(t, "the client's leaving", func() { <-s.Gone() })
}

// TestClientEnds has the client close while the server waits both to read
// and to write, and touches the memory no more.
func TestClientEnds(t *testing.T) {
	c, s, _, _, _ := pair(t)
	var wg sync.WaitGroup
	wg.Go(func() { s.Write(make([]byte, 2*RingSize)) })
	wg.Go(func() {
		for b := make([]byte, 1); ; { // what the client wrote, then the end
			if _, err := s.Read(b); err != nil {
				return
			}
		}
	})
	wg.Go(func() {
		for { // until Close
			if _, err := c.Write([]byte{1}); err != nil {
				return
			}
			if _, err := c.TryRead(make([]byte, 8)); err != nil {
				return
			}
		}
	})
	time.Sleep(10 * time.Millisecond)
	c.Close()
	within(t, "the server", wg.Wait)
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Errorf("a read after Close: %v", err)
	}
}

// TestCorrupt gives each side indexes that cannot be.
func TestCorrupt(t *testing.T) {
	for _, bad := range []uint64{RingSize + 1, 1 << 63, ^uint64(0)} {
		c, _, _, _, mem := pair(t)
		h := (*header)(unsafe.Pointer(&mem[0]))
		h.rings[Server].written.Store(bad)
		if _, err := c.Read(make([]byte, 16)); err != ErrCorrupt {
			t.Errorf("read with %#x written: %v", bad, err)
		}
		h.rings[Client].read.Store(bad)
		if _, err := c.Write(make([]byte, 16)); err != ErrCorrupt {
			t.Errorf("write with %#x read: %v", bad, err)
		}
	}
	// One that goes back.
	c, s, _, _, mem := pair(t)
	s.Write(bytes.Repeat([]byte{1}, 100))
	if _, err := c.Read(make([]byte, 50)); err != nil {
		t.Fatal(err)
	}
	(*header)(unsafe.Pointer(&mem[0])).rings[Server].written.Store(60)
	if _, err := c.Read(make([]byte, 50)); err != ErrCorrupt {
		t.Errorf("read after the index went back: %v", err)
	}
}
