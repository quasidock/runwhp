// Package shmstream carries a byte stream each way between two processes,
// or a process and a guest, through memory they share: two rings, one each
// way, that each side reads and writes with no system call. What is sent
// reaches a side that is looking at once; a side that is not looking has
// said so in the memory, and is woken with a byte on the bell, a connection
// the two sides have besides, whose end also ends the stream.
//
// The memory is the server's, to give to another stream once this one has
// ended: so the client closes the bell only once it has stopped touching
// the memory, and the server, to end the stream, says so on the bell and
// waits for the client to close it; see Gone.
//
// Neither side trusts the other: the indexes it reads are checked against
// the ring, and what it reads is copied out of the memory before anyone
// looks at it.
package shmstream

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"unsafe"
)

const (
	headerSize = 4096
	// RingSize is how many bytes each ring holds: the longest FUSE frame,
	// 528,392 bytes, and some.
	RingSize = 520 << 10
	// Size is how much memory a stream takes. It starts on a page, zeroed.
	Size = headerSize + 2*RingSize
)

// A Side is one end of a stream.
type Side int

const (
	Client Side = iota // connects
	Server             // serves
)

// What a byte on the bell says.
const (
	bellRing = 1 // look again
	bellEnd  = 2 // the server has ended the stream
)

// ErrCorrupt means the other side wrote indexes that cannot be.
var ErrCorrupt = errors.New("shmstream: the other side corrupted the shared memory")

// ring is one direction's indexes, in the shared memory: how many bytes
// were ever written and read, each on a cache line that one side writes,
// and whether the reader, or the writer, sleeps and wants the bell.
type ring struct {
	written    atomic.Uint64
	_          [56]byte
	read       atomic.Uint64
	_          [56]byte
	readerIdle atomic.Uint32
	_          [60]byte
	writerIdle atomic.Uint32
	_          [60]byte
}

type header struct{ rings [2]ring }

// Stream is one side of a stream. One goroutine at a time may read, and
// one write.
type Stream struct {
	bell io.ReadWriteCloser
	side Side

	// use is held, shared, by whatever touches the memory, and taken by
	// Close, after which nothing but Look does.
	use sync.RWMutex
	in  direction
	out direction

	// data and space wake a reader waiting for bytes, and a writer
	// waiting for room.
	data, space Waker

	// spin, if set, looks at the ring for the reader for a while; see
	// SetSpinner.
	spin func()

	closed  atomic.Bool
	deaf    atomic.Bool           // CloseRead was called
	bellErr atomic.Pointer[error] // why the bell ended
	gone    chan struct{}         // closed once it has
	once    sync.Once
	bellMu  sync.Mutex
}

type direction struct {
	r   *ring
	buf []byte
	// at is this side's own index, which only it moves: the copy in the
	// shared memory is for the other side, and is never read back.
	at uint64
	// seen is the other side's index as last read, once checked.
	seen uint64
}

// A Waker lets one goroutine wait for others. Wait returns once Wake has
// been called since the last Wait returned.
type Waker interface {
	Wake()
	Wait()
}

type chanWaker chan struct{}

func (c chanWaker) Wake() {
	select {
	case c <- struct{}{}:
	default:
	}
}
func (c chanWaker) Wait() { <-c }

// New makes side's end of the stream in mem, Size bytes that start on a
// page and were zero before either side used them. bell connects the two
// sides; the stream owns it from then on, and carries nothing else on it.
func New(mem []byte, side Side, bell io.ReadWriteCloser) (*Stream, error) {
	if len(mem) < Size || uintptr(unsafe.Pointer(&mem[0]))%64 != 0 {
		return nil, errors.New("shmstream: the memory is too small, or not aligned")
	}
	h := (*header)(unsafe.Pointer(&mem[0]))
	ringBuf := func(i int) []byte { return mem[headerSize+i*RingSize:][:RingSize:RingSize] }
	s := &Stream{bell: bell, side: side, data: make(chanWaker, 1), space: make(chanWaker, 1), gone: make(chan struct{})}
	s.out = direction{r: &h.rings[side], buf: ringBuf(int(side))}
	s.in = direction{r: &h.rings[1-side], buf: ringBuf(1 - int(side))}
	go s.listen()
	return s, nil
}

// SetWaker has the reader wait on w, rather than on a channel. It must be
// called before the first Read.
func (s *Stream) SetWaker(w Waker) { s.data = w }

// SetSpinner has Read, before it waits, call spin, rather than ask the
// other side for the bell. Whoever spins is to call Look until it gives up,
// and then Arm: what spin starts must do so after every call. It must be
// called before the first Read.
func (s *Stream) SetSpinner(spin func()) { s.spin = spin }

// Gone is closed once the bell has ended: the client no longer touches the
// memory, or its process has ended.
func (s *Stream) Gone() <-chan struct{} { return s.gone }

// listen reads the bell until it ends.
func (s *Stream) listen() {
	defer close(s.gone)
	var b [64]byte
	for {
		n, err := s.bell.Read(b[:])
		if err == nil && s.side == Client && bytes.IndexByte(b[:n], bellEnd) >= 0 {
			eof := io.EOF
			s.bellErr.CompareAndSwap(nil, &eof)
		}
		if err != nil {
			s.bellErr.CompareAndSwap(nil, &err)
		}
		s.data.Wake()
		s.space.Wake()
		if err != nil {
			return
		}
	}
}

func (s *Stream) ring(what byte) error {
	s.bellMu.Lock()
	defer s.bellMu.Unlock()
	_, err := s.bell.Write([]byte{what})
	return err
}

// Ended is why no more can come, once the other side has ended the stream
// or this one closed it, and nil before. What the other side sent before is
// still there to read.
func (s *Stream) Ended() error { return s.ended() }

// ended is why no more can come, once the bell has ended or the stream was
// closed.
func (s *Stream) ended() error {
	if s.closed.Load() {
		return net.ErrClosed
	}
	if err := s.bellErr.Load(); err != nil {
		return *err
	}
	return nil
}

// Buffered is how many bytes wait to be read. Any goroutine may call it;
// if another reads meanwhile, there may be fewer.
func (s *Stream) Buffered() (int, error) {
	s.use.RLock()
	defer s.use.RUnlock()
	if s.closed.Load() {
		return 0, net.ErrClosed
	}
	n := s.in.r.written.Load() - s.in.r.read.Load()
	if n > RingSize {
		return 0, ErrCorrupt
	}
	return int(n), nil
}

func (s *Stream) buffered() (int, error) {
	if s.closed.Load() {
		return 0, net.ErrClosed
	}
	d := &s.in
	w := d.r.written.Load()
	if w-d.at > RingSize || w < d.seen {
		return 0, ErrCorrupt
	}
	d.seen = w
	return int(w - d.at), nil
}

// Look reports whether anything waits to be read, or the stream has ended,
// and wakes the reader if so. Any goroutine may call it, as long as the
// memory is mapped.
func (s *Stream) Look() bool {
	if !s.deaf.Load() && s.ended() == nil && s.in.r.written.Load() == s.in.r.read.Load() {
		return false
	}
	s.data.Wake()
	return true
}

// Arm asks the other side to ring the bell when it next writes, for a
// reader nobody looks out for any more, and then looks once more.
func (s *Stream) Arm() bool {
	s.use.RLock()
	defer s.use.RUnlock()
	if !s.closed.Load() {
		s.in.r.readerIdle.Store(1)
	}
	return s.Look()
}

// Disarm says that somebody looks out for the reader again: the other side
// need not ring.
func (s *Stream) Disarm() {
	s.use.RLock()
	defer s.use.RUnlock()
	if !s.closed.Load() && s.in.r.readerIdle.Load() != 0 {
		s.in.r.readerIdle.Store(0)
	}
}

// Wait returns once anything waits to be read, or the stream has ended. It
// reads nothing, so another goroutine may read meanwhile.
func (s *Stream) Wait() {
	for !s.Arm() {
		s.data.Wait()
	}
}

// Read reads what there is, waiting for something if there is nothing.
func (s *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if s.closed.Load() {
			return 0, net.ErrClosed
		}
		if s.deaf.Load() {
			return 0, io.EOF
		}
		// Taken before the ring is looked at: what the other side wrote
		// before it ended the bell is still read.
		end := s.ended()
		n, err := s.TryRead(p)
		if n > 0 || err != nil {
			return n, err
		}
		if end != nil {
			return 0, end
		}
		if s.spin != nil {
			s.spin()
		} else if s.Arm() {
			s.Disarm()
			continue
		}
		s.data.Wait()
		s.Disarm()
	}
}

// TryRead reads what there is, and nothing if there is nothing.
func (s *Stream) TryRead(p []byte) (int, error) {
	s.use.RLock()
	defer s.use.RUnlock()
	n, err := s.buffered()
	if n == 0 || err != nil {
		return 0, err
	}
	n = min(n, len(p))
	d := &s.in
	at := int(d.at % RingSize)
	c := copy(p[:n], d.buf[at:])
	copy(p[c:n], d.buf)
	d.at += uint64(n)
	d.r.read.Store(d.at)
	if d.r.writerIdle.Load() != 0 && d.r.writerIdle.Swap(0) != 0 {
		// Should the bell have ended, what is read still counts.
		s.ring(bellRing)
	}
	return n, nil
}

// Peek copies the next len(p) bytes without reading them, and reports
// whether there were as many.
func (s *Stream) Peek(p []byte) (bool, error) {
	s.use.RLock()
	defer s.use.RUnlock()
	n, err := s.buffered()
	if n < len(p) || err != nil {
		return false, err
	}
	at := int(s.in.at % RingSize)
	c := copy(p, s.in.buf[at:])
	copy(p[c:], s.in.buf)
	return true, nil
}

// Write writes all of p, waiting while the ring is full.
func (s *Stream) Write(p []byte) (int, error) { return s.write(p, false) }

// piece is the most a write puts in the ring before it tells the other
// side.
const piece = 32 << 10

// WakeReader rings for the other side's reader, if it sleeps: for what
// WriteQuiet wrote.
func (s *Stream) WakeReader() error {
	s.use.RLock()
	defer s.use.RUnlock()
	if err := s.ended(); err != nil {
		return err
	}
	return s.wakeReader()
}

// WriteQuiet writes p without waking a reader that sleeps, which finds it
// with what is next written to it, for what nobody waits for.
func (s *Stream) WriteQuiet(p []byte) (int, error) { return s.write(p, true) }

func (s *Stream) write(p []byte, quiet bool) (int, error) {
	written := 0
	for written < len(p) {
		// With the ring full, a reader that sleeps must be woken to make
		// room.
		if quiet && len(p)-written > RingSize/2 {
			quiet = false
		}
		n, err := s.tryWrite(p[written:], quiet)
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			s.space.Wait()
		}
	}
	return written, nil
}

// tryWrite writes as much of p as there is room for. If there is none, it
// has asked the other side for the bell once there is, and woken it.
func (s *Stream) tryWrite(p []byte, quiet bool) (int, error) {
	s.use.RLock()
	defer s.use.RUnlock()
	if err := s.ended(); err != nil {
		if err == io.EOF {
			err = io.ErrClosedPipe
		}
		return 0, err
	}
	d := &s.out
	n, err := s.room()
	if n == 0 && err == nil {
		d.r.writerIdle.Store(1)
		n, err = s.room()
	}
	if err != nil {
		return 0, err
	}
	if n == 0 {
		// What fills it may all have been written quietly.
		return 0, s.wakeReader()
	}
	// A piece at a time, so that the other side copies the first out while
	// the next is copied in.
	n = min(n, len(p), piece)
	at := int(d.at % RingSize)
	c := copy(d.buf[at:], p[:n])
	copy(d.buf, p[c:n])
	d.at += uint64(n)
	d.r.written.Store(d.at)
	if !quiet {
		err = s.wakeReader()
	}
	return n, err
}

// wakeReader rings the bell if the other side's reader sleeps.
func (s *Stream) wakeReader() error {
	r := s.out.r
	if r.readerIdle.Load() != 0 && r.readerIdle.Swap(0) != 0 {
		return s.ring(bellRing)
	}
	return nil
}

// room is how many bytes the ring written to has room for.
func (s *Stream) room() (int, error) {
	d := &s.out
	r := d.r.read.Load()
	if r > d.at || r < d.seen || d.at-r > RingSize {
		return 0, ErrCorrupt
	}
	d.seen = r
	return RingSize - int(d.at-r), nil
}

// CloseRead ends the reading alone: a Read waiting returns io.EOF, as do
// later ones, whatever still waits to be read.
func (s *Stream) CloseRead() {
	s.deaf.Store(true)
	s.data.Wake()
}

// Close ends the stream, both ways: a Read or Write waiting returns
// net.ErrClosed. Once it returns, this side touches the memory no more,
// save in Look. A client then closes the bell, which tells the server so;
// a server says on the bell that the stream has ended, for the client to
// close it, and must wait for Gone before it uses the memory again, and
// close the bell itself.
func (s *Stream) Close() error {
	var err error
	s.once.Do(func() {
		s.closed.Store(true)
		s.data.Wake()
		s.space.Wake()
		s.use.Lock()
		s.use.Unlock()
		if s.side == Client {
			err = s.bell.Close()
		} else {
			err = s.ring(bellEnd)
		}
	})
	return err
}
