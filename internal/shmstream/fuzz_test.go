package shmstream

import (
	"encoding/binary"
	"io"
	"sync"
	"testing"
	"time"
	"unsafe"
)

// deadBell takes rings, and says nothing until it is closed.
type deadBell struct {
	once sync.Once
	end  chan struct{}
}

func (b *deadBell) Read([]byte) (int, error)    { <-b.end; return 0, io.EOF }
func (b *deadBell) Write(p []byte) (int, error) { return len(p), nil }
func (b *deadBell) Close() error                { b.once.Do(func() { close(b.end) }); return nil }

var fuzzRings = sync.Pool{New: func() any { b := alignedMem(); return &b }}

// FuzzPeer has the other side write what it likes over the indexes, while
// this one reads and writes: it may get garbage, or an error, but neither
// touch what is not in the ring nor take more than the ring holds.
func FuzzPeer(f *testing.F) {
	f.Add([]byte{0, 0, 100, 0, 0, 0, 0, 0, 0, 0, 2, 50, 0, 0, 0, 0, 0, 0, 0, 0, 3, 200, 0, 0, 0, 0, 0, 0, 0, 0}, false)
	f.Add([]byte{1, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 3, 1, 0, 0, 0, 0, 0, 0, 0, 0}, true)
	f.Fuzz(func(t *testing.T, in []byte, server bool) {
		mp := fuzzRings.Get().(*[]byte)
		defer fuzzRings.Put(mp)
		mem := *mp
		clear(mem[:headerSize])
		side := Client
		if server {
			side = Server
		}
		bell := &deadBell{end: make(chan struct{})}
		s, err := New(mem, side, bell)
		if err != nil {
			t.Fatal(err)
		}
		h := (*header)(unsafe.Pointer(&mem[0]))
		buf := make([]byte, RingSize+1000)
		for ; len(in) >= 10; in = in[10:] {
			v := binary.LittleEndian.Uint64(in[2:])
			switch in[0] % 6 {
			case 0:
				h.rings[1-side].written.Store(v)
			case 1:
				h.rings[side].read.Store(v)
			case 2: // both of the peer's indexes at once, near its own
				h.rings[1-side].written.Store(s.in.at + v%(2*RingSize))
				h.rings[side].read.Store(s.out.at - v%(2*RingSize))
			case 3:
				if n, err := s.tryWrite(buf[:v%uint64(len(buf))], in[1]%2 == 0); err == nil && n > RingSize {
					t.Fatalf("%d bytes written into a ring of %d", n, RingSize)
				}
			case 4:
				if n, err := s.TryRead(buf[:v%uint64(len(buf))]); err == nil && n > RingSize {
					t.Fatalf("%d bytes read from a ring of %d", n, RingSize)
				}
				s.Peek(buf[:v%64])
				s.Buffered()
				s.Look()
			case 5: // the indexes and flags of both, this side's own too
				b := unsafe.Slice((*byte)(unsafe.Pointer(h)), headerSize)
				binary.LittleEndian.PutUint64(b[int(in[1])%64*8:], v)
			}
		}
		done := make(chan struct{})
		go func() { s.Close(); bell.Close(); <-s.Gone(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("not closed in 10 s")
		}
	})
}
