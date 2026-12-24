package fuse

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// FUSE over a byte stream.
//
// A guest's FUSE requests can be served by another guest: the guest's VMM
// forwards each request it takes from its virtio-fs queue over a stream,
// and the serving side answers on the same stream. Each message goes in a
// frame:
//
//	u32 length of the message
//	u32 replyMax: in a request, the room the guest gave for its reply;
//	    0 in a reply
//	the FUSE message itself, fuse_in_header or fuse_out_header first
//
// all little-endian. Requests that get no reply, FORGET and BATCH_FORGET,
// get none here either. Replies come in whatever order the requests finish,
// matched to them by the header's unique. A frame longer than MaxFrame ends
// the stream.

// MaxFrame is the longest message a frame may carry: a READ's or WRITE's
// data, at most MaxPages pages, and a page for its headers.
const MaxFrame = MaxPages*pageSize + pageSize

// The server may also send a note no request asked for, as FUSE's
// notifications come: a fuse_out_header whose unique is 0, with, in place
// of an error, NoteRunwhp, then the note. runwhp's are the changes the
// stream's guest did not make, which it replays; see ReplayXattr. A server
// sends them only to a session whose replayer has claimed its role, so a
// client too old to know them never gets one.
const NoteRunwhp = 0x72770001

// NoteBreak is a note's kind, as NoteRunwhp is, for breaks: what the
// stream's guest caches of a change another made, which its breakers are to
// recall, and acknowledge with a NoteAck. A server sends them only to a
// session whose breakers have claimed their role; see ReplayClaimBreaker.
const NoteBreak = 0x72770002

// NoteAck is the opcode of a note the guest's side sends unasked, in a
// request frame whose unique is 0: an acknowledgement of breaks recalled.
// It gets no reply; the server hands it to Server.OnNote.
const NoteAck = 0x72770003

// NoteMoved is a note's kind, as NoteRunwhp is: the server has handed the
// stream's session on to another, and ends the stream after it. The note
// carries the session's token, which the guest's side gives the new server;
// see Forwarder.Resume. Every request the server read was answered before
// the note, save those that waited, such as SETLKW, which get no reply; the
// guest's side sends again, to the new server, every request still waiting
// for one.
const NoteMoved = 0x72770004

// ErrMoving is what a request that waits, such as SETLKW, returns once its
// session is being handed on: it gets no reply, and the guest's side sends
// it again to the session's new server. See Move.
var ErrMoving = errors.New("fuse: the session is moving")

// ErrMoved is what ServeStreamMove returns once it has handed its session
// on.
var ErrMoved = errors.New("fuse: the session moved")

// A Move hands a stream's session on to another server, as ServeStreamMove
// serves the stream.
type Move struct {
	stop, hold func()
	asked      atomic.Bool
	mu         sync.Mutex
	token      string
}

// NewMove makes a Move. stop must make the stream's reading end, at once
// and from then on, as shutting a socket down for reading does; hold must
// end the session's requests that wait with ErrMoving.
func NewMove(stop, hold func()) *Move { return &Move{stop: stop, hold: hold} }

// Ask has the stream's session handed on under token: ServeStreamMove stops
// reading, and returns ErrMoved once the session is idle.
func (m *Move) Ask(token string) {
	m.mu.Lock()
	if m.asked.Load() {
		m.mu.Unlock()
		return
	}
	m.token = token
	m.asked.Store(true)
	m.mu.Unlock()
	m.stop()
}

func (m *Move) taken() (string, bool) {
	if m == nil || !m.asked.Load() {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.token, true
}

const (
	frameHeaderLen = 8
	streamBuffer   = 256 << 10
	// maxServing caps the requests ServeStream serves at once, SETLKW
	// aside.
	maxServing = 64
)

var errFrameTooLong = errors.New("fuse: frame too long")

// readFrame reads one frame into buf, growing it as needed, and returns
// the message, which aliases buf, and its replyMax.
func readFrame(r io.Reader, buf *[]byte) ([]byte, uint32, error) {
	var h [frameHeaderLen]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, 0, err
	}
	n := le.Uint32(h[0:])
	replyMax := le.Uint32(h[4:])
	if n > MaxFrame {
		return nil, 0, errFrameTooLong
	}
	if cap(*buf) < int(n) {
		*buf = make([]byte, n)
	}
	msg := (*buf)[:n]
	if _, err := io.ReadFull(r, msg); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, 0, err
	}
	return msg, replyMax, nil
}

type outFrame struct {
	msg      []byte
	replyMax uint32
	release  func() // called once msg has been written, or dropped
	// quiet says nobody waits for msg: the other side, if it sleeps, may
	// read it with the next.
	quiet bool
}

// quietWriter is a stream that can write without waking the other side:
// package shmstream's Stream.
type quietWriter interface {
	WriteQuiet(p []byte) (int, error)
	WakeReader() error
}

// combiningWriter writes frames from many goroutines without one of its
// own: a sender that finds nobody writing writes its frame, with whatever
// others queued meanwhile, in one write; one that finds somebody writing
// queues its frame, which that writer writes before it lets go. So a reply
// reaches the stream on the goroutine that made it, with no hand-off, and
// replies that come close together still share a write.
type combiningWriter struct {
	w      io.Writer
	failed func(error)

	writing sync.Mutex // held by the goroutine writing

	mu      sync.Mutex
	queue   []outFrame
	spare   []outFrame
	err     error
	stopped chan struct{}
	buf     []byte // what one write sends; the writer's alone

	beforeLetGo func() // for tests: called as the writer is about to let go
}

func newCombiningWriter(w io.Writer, failed func(error)) *combiningWriter {
	return &combiningWriter{w: w, failed: failed, stopped: make(chan struct{})}
}

var errStopped = errors.New("fuse: stream stopped")

// send writes f, or has it written, and reports false if the stream has
// failed or stopped; f.release is called either way, once f is written or
// dropped.
func (cw *combiningWriter) send(f outFrame) bool {
	cw.mu.Lock()
	if cw.err != nil {
		cw.mu.Unlock()
		if f.release != nil {
			f.release()
		}
		return false
	}
	cw.queue = append(cw.queue, f)
	cw.mu.Unlock()
	for cw.writing.TryLock() {
		cw.mu.Lock()
		q, err := cw.queue, cw.err
		cw.queue = cw.spare[:0]
		cw.mu.Unlock()
		if err == nil {
			err = cw.write(q)
		}
		for i := range q {
			if q[i].release != nil {
				q[i].release()
			}
			q[i] = outFrame{}
		}
		cw.mu.Lock()
		cw.spare = q[:0]
		first := err != nil && cw.err == nil
		if first {
			cw.err = err
		}
		cw.mu.Unlock()
		if cw.beforeLetGo != nil {
			cw.beforeLetGo()
		}
		cw.writing.Unlock()
		if first && !errors.Is(err, errStopped) {
			cw.failed(err)
		}
		// Look again only now: a sender that queued a frame while this
		// one still held writing found it held, and left the frame to it.
		cw.mu.Lock()
		more := len(cw.queue) > 0
		cw.mu.Unlock()
		if !more {
			break
		}
	}
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.err == nil
}

func (cw *combiningWriter) write(q []outFrame) error {
	if qw, ok := cw.w.(quietWriter); ok {
		return cw.writeEach(qw, q)
	}
	n := 0
	for _, f := range q {
		n += frameHeaderLen + len(f.msg)
	}
	if cap(cw.buf) < n {
		cw.buf = make([]byte, 0, max(n, 64<<10))
	}
	b := cw.buf[:0]
	for _, f := range q {
		b = le.AppendUint32(b, uint32(len(f.msg)))
		b = le.AppendUint32(b, f.replyMax)
		b = append(b, f.msg...)
	}
	_, err := cw.w.Write(b)
	markSent(q)
	if cap(cw.buf) > 4*streamBuffer {
		cw.buf = nil // a burst of large frames: let it go
	}
	return err
}

// writeEach writes the frames one by one, as a write to a stream in memory
// costs no system call, and need not be gathered into one: the other side
// is woken once, after them.
func (cw *combiningWriter) writeEach(w quietWriter, q []outFrame) error {
	quiet := true
	for _, f := range q {
		var h [frameHeaderLen]byte
		le.PutUint32(h[0:], uint32(len(f.msg)))
		le.PutUint32(h[4:], f.replyMax)
		if _, err := w.WriteQuiet(h[:]); err != nil {
			return err
		}
		if _, err := w.WriteQuiet(f.msg); err != nil {
			return err
		}
		quiet = quiet && f.quiet
	}
	markSent(q)
	if quiet {
		return nil
	}
	return w.WakeReader()
}

func markSent(q []outFrame) {
	if !Tracing {
		return
	}
	for _, f := range q {
		if f.replyMax != 0 && len(f.msg) >= inHeaderLen {
			Mark(TraceSent, le.Uint64(f.msg[8:]))
		}
	}
}

// stop fails every later send; frames queued are dropped.
func (cw *combiningWriter) stop() {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	if cw.err == nil {
		cw.err = errStopped
	}
	select {
	case <-cw.stopped:
	default:
		close(cw.stopped)
	}
}

// inline reports whether ServeStream serves the request msg as it reads
// it, on the goroutine reading, rather than on a goroutine of its own:
// requests that change nothing, so cannot wait for other sessions, and do
// not wait for anything else but the volume's disk.
func inline(op uint32, msg []byte) bool {
	switch op {
	case opLookup, opGetattr, opForget, opBatchForget, opReadlink, opStatfs,
		opFlush, opRelease, opReleasedir, opOpendir, opReaddir, opReaddirplus,
		opGetxattr, opListxattr, opLseek:
		return true
	case opOpen:
		// An open that truncates changes the file.
		return len(msg) >= inHeaderLen+4 && le.Uint32(msg[inHeaderLen:])&linuxOTrunc == 0
	case opRead:
		return true
	}
	return false
}

// ServeStream serves the FUSE requests framed on conn with s until conn
// fails or ends. Requests that change nothing are served as they are read;
// the rest at once, each on a goroutine of its own, so a lock request that
// waits holds up no other. Once conn ends, ServeStream calls abort, which
// must end any request still waiting, such as a SETLKW, then waits for the
// requests being served, and returns nil for a clean end of the stream.
//
// conn's Close, if it has one, must wake a Read waiting on it: ServeStream
// closes conn when a reply cannot be written.
func ServeStream(conn io.ReadWriter, s *Server, abort func()) error {
	return ServeStreamMove(conn, s, abort, nil)
}

// ServeStreamMove serves as ServeStream does, and hands the session on once
// m is asked to: it stops reading, ends the requests that wait with m's hold
// rather than abort, and waits for the rest; then it sends a NoteMoved after
// their replies and returns ErrMoved, and the caller exports the session for
// its new server and closes conn. A frame read after m was asked is
// dropped: the guest's side sends it again.
func ServeStreamMove(conn io.ReadWriter, s *Server, abort func(), m *Move) error {
	return NewStreamServer(conn, s).Serve(abort, m)
}

// A StreamServer serves a session's requests from a stream, as
// ServeStreamMove does, and from Slots beside it.
type StreamServer struct {
	conn    io.ReadWriter
	s       *Server
	cw      *combiningWriter
	replies sync.Pool // buffers for replies

	mu    sync.Mutex
	ended bool           // no more requests are taken from slots
	slow  sync.WaitGroup // those of slots answered on the stream
}

// NewStreamServer returns the server of conn's requests with s.
func NewStreamServer(conn io.ReadWriter, s *Server) *StreamServer {
	cw := newCombiningWriter(conn, func(error) {
		// Replies can no longer be sent: end the stream, which ends the
		// reading too.
		if c, ok := conn.(io.Closer); ok {
			c.Close()
		}
	})
	return &StreamServer{conn: conn, s: s, cw: cw, replies: sync.Pool{New: func() any { b := make([]byte, MaxFrame); return &b }}}
}

// ServeSlot is SlotSession's: what may take long is answered on the stream.
func (x *StreamServer) ServeSlot(req, reply []byte) (n uint32, now bool) {
	op := Opcode(req)
	if op != OpSetlkw && x.s.Inline(req) {
		return x.s.Serve(req, [][]byte{reply}), true
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.ended {
		if replyless(op) {
			return 0, true
		}
		return x.s.reply([][]byte{reply}, le.Uint64(req[8:]), nil, EIO, op), true
	}
	x.slow.Add(1)
	go func() {
		defer x.slow.Done()
		x.serve(req, MaxFrame)
	}()
	return 0, false
}

// serve serves msg and sends the reply.
func (x *StreamServer) serve(msg []byte, replyMax uint32) {
	bp := x.replies.Get().(*[]byte)
	reply := (*bp)[:min(int(replyMax), MaxFrame)]
	n := x.s.Serve(msg, [][]byte{reply})
	op := Opcode(msg)
	if n == 0 || replyless(op) {
		x.replies.Put(bp)
		return
	}
	// The guest's side answers a RELEASE itself: see answered.
	x.cw.send(outFrame{msg: reply[:n], quiet: op == opRelease || op == opReleasedir, release: func() { x.replies.Put(bp) }})
}

// Serve serves the stream, until it ends or m's session has moved.
func (x *StreamServer) Serve(abort func(), m *Move) error {
	conn, s, cw, serve := x.conn, x.s, x.cw, x.serve
	// A stream in memory is read with no system call: a buffer would only
	// have each frame copied once more.
	var br io.Reader = conn
	if _, ok := conn.(quietWriter); !ok {
		br = bufio.NewReaderSize(conn, streamBuffer)
	}
	defer cw.stop()
	if s.Notes != nil {
		go func() {
			for {
				select {
				case <-cw.stopped:
					return
				case note, ok := <-s.Notes:
					if !ok {
						return
					}
					if !cw.send(outFrame{msg: noteMessage(note)}) {
						return
					}
				}
			}
		}()
	}
	if s.Breaks != nil {
		go func() {
			for {
				select {
				case <-cw.stopped:
					return
				case b, ok := <-s.Breaks:
					if !ok {
						return
					}
					if !cw.send(outFrame{msg: noteKindMessage(NoteBreak, b)}) {
						return
					}
				}
			}
		}()
	}
	sem := make(chan struct{}, maxServing)
	var wg sync.WaitGroup
	small := sync.Pool{New: func() any { b := make([]byte, pageSize); return &b }}
	large := sync.Pool{New: func() any { return new([]byte) }} // readFrame grows them
	buf := large.Get().(*[]byte)                               // what a frame is read into
	var err error
	for {
		var msg []byte
		var replyMax uint32
		msg, replyMax, err = readFrame(br, buf)
		if err != nil || m != nil && m.asked.Load() {
			break
		}
		op := Opcode(msg)
		if op == NoteAck && le.Uint64(msg[8:]) == 0 {
			if s.OnNote != nil {
				s.OnNote(append([]byte(nil), msg[inHeaderLen:]...))
			}
			continue
		}
		if inline(op, msg) {
			if s.TimeServing {
				t0 := time.Now()
				bp := x.replies.Get().(*[]byte)
				reply := (*bp)[:min(int(replyMax), MaxFrame)]
				n := s.Serve(msg, [][]byte{reply})
				t1 := time.Now()
				if n != 0 && !replyless(op) {
					cw.send(outFrame{msg: reply[:n], release: func() { x.replies.Put(bp) }})
				} else {
					x.replies.Put(bp)
				}
				s.timing.add(t1.Sub(t0), time.Since(t1))
				continue
			}
			serve(msg, replyMax)
			continue
		}
		// The goroutine gets a copy of a small message, and of a large one
		// the buffer it was read into.
		pool := &small
		var bp *[]byte
		own := msg
		if len(msg) > pageSize {
			pool = &large
			bp = buf
			buf = large.Get().(*[]byte)
		} else {
			bp = small.Get().(*[]byte)
			own = (*bp)[:len(msg)]
			copy(own, msg)
		}
		if op != OpSetlkw {
			sem <- struct{}{}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if op != OpSetlkw {
				defer func() { <-sem }()
			}
			serve(own, replyMax)
			pool.Put(bp)
		}()
		// Go runs the goroutine just made next, on this thread, and this one
		// after it, or on another thread, or once it waits: the request is
		// served as soon as one served inline, and still holds up no other if
		// it has to wait for the other sessions, a lock or the disk.
		runtime.Gosched()
	}
	token, moved := m.taken()
	if moved {
		m.hold()
	} else if abort != nil {
		abort()
	}
	wg.Wait()
	x.mu.Lock()
	x.ended = true
	x.mu.Unlock()
	x.slow.Wait()
	if moved {
		cw.send(outFrame{msg: noteKindMessage(NoteMoved, []byte(token))})
		return ErrMoved
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// Forwarder passes a guest's FUSE requests over a stream to whatever
// serves them, as ServeStream does, and the replies back. It implements
// virtio.FsAsyncHandler: a request is only queued on the vCPU that sent it,
// and completes when its reply comes back, so requests that wait long, such
// as SETLKW, hold up no worker.
//
// Once the stream fails, every request waiting and every later one is
// answered EIO: the server's nodes and file handles were its alone, and
// cannot be taken up again on another stream, save when the server hands
// the session on itself, with a NoteMoved. Then, with Resume set, the
// Forwarder holds the requests that come, and once the stream ends, opens
// one to the session's new server, and sends it every request still
// waiting for a reply, in the order they came, then those it held. A
// FORGET sent as the server stopped reading is lost, which only leaves the
// server remembering a node longer.
type Forwarder struct {
	// Logf, when set, reports why the stream ended.
	Logf func(format string, a ...any)
	// Debugf, when set, reports when the session moved.
	Debugf func(format string, a ...any)
	// Resume, when set, opens a stream to the server a session was handed
	// on to, given the token its NoteMoved carried. It may take long, as
	// the new server may be starting; requests wait meanwhile.
	Resume func(token string) (io.ReadWriteCloser, error)

	notify atomic.Pointer[func([]byte)]
	breaks atomic.Pointer[func([]byte)]

	mu      sync.Mutex
	conn    io.ReadWriteCloser
	cw      *combiningWriter
	gen     uint64 // counts the streams
	poller  atomic.Pointer[poller]
	pending map[uint64]forwarded
	// locked holds the owners that asked about POSIX locks, by file, since
	// they last closed it: see answered.
	locked map[lockOwner]bool
	failed error
	// holding is set from a NoteMoved until the new server has been sent
	// what was waiting; requests that come meanwhile are queued.
	holding  bool
	queue    []outFrame
	movedGen uint64 // the stream whose NoteMoved came last

	// Requests counts the requests forwarded, Failed those answered EIO
	// because the stream had ended, Answered those the guest did not wait
	// for the server for, and Moves the times the session followed its
	// server's hand-over.
	Requests, Failed, Answered, Moves atomic.Uint64
}

type lockOwner struct{ node, owner uint64 }

// answered reports whether the guest is answered before the server is
// asked, or without its being asked at all; f.mu is held.
//
//   - A FLUSH, sent at each close(2), only lets go of the closing
//     process's POSIX locks on the file: if it has asked for none, there
//     is nothing to do. So it is not sent.
//   - A RELEASE, as the last close is done, has no answer but success,
//     which nobody looks at; the server must still have it, to close the
//     file and let go of its flock(2) locks. So it is sent, and waits for
//     its reply as others do, to be sent again should the session move,
//     but its guest does not wait. The stream keeps the order, so what the
//     guest sends next comes after it.
func (f *Forwarder) answered(op uint32, req []byte) (now, send bool) {
	body := req[inHeaderLen:]
	switch op {
	case opGetlk, opSetlk, opSetlkw:
		// fh, owner, start, end, type, pid, flags
		if len(body) >= 44 && le.Uint32(body[40:])&LockFlock == 0 {
			if f.locked == nil {
				f.locked = map[lockOwner]bool{}
			}
			f.locked[lockOwner{le.Uint64(req[16:]), le.Uint64(body[8:])}] = true
		}
	case opFlush:
		// fh, unused, padding, owner
		if len(body) < 24 {
			return false, true
		}
		k := lockOwner{le.Uint64(req[16:]), le.Uint64(body[16:])}
		if !f.locked[k] {
			return true, false
		}
		delete(f.locked, k)
	case opRelease, opReleasedir:
		return true, true
	}
	return false, true
}

type forwarded struct {
	req      []byte // to send again, should the session move
	replyMax uint32
	reply    [][]byte
	done     func(uint32)
}

// writeGrace is how long a Forwarder that can follow its session waits,
// after a write to its stream fails, for the stream's reading to end it:
// a server handing the session on stops reading before its NoteMoved
// comes.
const writeGrace = 2 * time.Second

// NewForwarder forwards requests over conn, which it owns from then on.
func NewForwarder(conn io.ReadWriteCloser) *Forwarder {
	f := &Forwarder{pending: make(map[uint64]forwarded)}
	f.start(conn)
	return f
}

// start has f forward over conn from then on; f.mu must be held, or f not
// yet shared.
func (f *Forwarder) start(conn io.ReadWriteCloser) {
	f.gen++
	gen := f.gen
	var cw *combiningWriter
	cw = newCombiningWriter(conn, func(err error) { f.writeFailed(cw, err) })
	f.conn, f.cw = conn, cw
	if c, ok := conn.(Polled); ok {
		p := &poller{conn: c, gen: gen}
		f.poller.Store(p)
		go p.run(f)
		return
	}
	f.poller.Store(nil)
	go f.read(conn, gen)
}

// SetNotify has notify given each note the server sends, from then on; see
// NoteRunwhp. It is called on the goroutine that reads replies, so must not
// wait. Notes that come before are dropped.
func (f *Forwarder) SetNotify(notify func(note []byte)) { f.notify.Store(&notify) }

// SetBreaks has breaks given each NoteBreak the server sends, from then on:
// the guest's breakers are to recall them, and SendNote acknowledge them.
// It is called on the goroutine that reads replies, so must not wait. A
// break before it fails the stream, as an unknown note does.
func (f *Forwarder) SetBreaks(breaks func(note []byte)) { f.breaks.Store(&breaks) }

// SendNote sends note to the server as a NoteAck, and reports whether it
// went, or waits to go to the session's new server.
func (f *Forwarder) SendNote(note []byte) bool {
	m := make([]byte, inHeaderLen+len(note))
	le.PutUint32(m[0:], uint32(len(m)))
	le.PutUint32(m[4:], NoteAck)
	copy(m[inHeaderLen:], note)
	cw, held := f.sender(outFrame{msg: m})
	if cw == nil {
		return held
	}
	return cw.send(outFrame{msg: m})
}

// sender returns the writer to send fr with, or nil if fr is not to be
// sent now: held, for the session's new server, or dropped, as the stream
// has failed.
func (f *Forwarder) sender(fr outFrame) (cw *combiningWriter, held bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.failed != nil:
		return nil, false
	case f.holding:
		f.queue = append(f.queue, fr)
		return nil, true
	}
	return f.cw, false
}

// ServeAsync forwards one request; done is called with the length of its
// reply, once it has been written into reply.
func (f *Forwarder) ServeAsync(req []byte, reply [][]byte, done func(uint32)) {
	if len(req) < inHeaderLen {
		done(0)
		return
	}
	f.Requests.Add(1)
	op := Opcode(req)
	unique := le.Uint64(req[8:])
	Mark(TraceTaken, unique)
	if replyless(op) {
		if cw, _ := f.sender(outFrame{msg: req}); cw != nil {
			cw.send(outFrame{msg: req})
		}
		done(0)
		return
	}
	fr := outFrame{msg: req, replyMax: uint32(min(capacity(reply), MaxFrame))}
	f.mu.Lock()
	if err := f.failed; err != nil {
		f.mu.Unlock()
		f.Failed.Add(1)
		done(errorReply(reply, unique, EIO))
		return
	}
	if _, twice := f.pending[unique]; twice {
		// The kernel never has two requests of one unique out: the second
		// would take the first's place, which nothing would then answer.
		f.mu.Unlock()
		f.Failed.Add(1)
		done(errorReply(reply, unique, EINVAL))
		return
	}
	now, send := f.answered(op, req)
	if now {
		f.Answered.Add(1)
	}
	if !send {
		f.mu.Unlock()
		done(errorReply(reply, unique, 0))
		return
	}
	if now {
		guest, guestReply := done, reply
		defer func() { guest(errorReply(guestReply, unique, 0)) }()
		reply, done = [][]byte{make([]byte, outHeaderLen)}, func(uint32) {}
		fr.replyMax = outHeaderLen
	}
	f.pending[unique] = forwarded{req, fr.replyMax, reply, done}
	if f.holding {
		f.queue = append(f.queue, fr)
		f.mu.Unlock()
		return
	}
	cw := f.cw
	f.mu.Unlock()
	if !cw.send(fr) && f.Resume == nil {
		f.fail(errors.New("fuse: forwarding stopped"))
	}
	// Else the request waits: for its stream's reading to end the stream,
	// or for the session's new server.
}

// LocksWaiting is how many of the requests out are for locks that others
// hold, for as long as they like.
func (f *Forwarder) LocksWaiting() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.pending {
		if Opcode(p.req) == OpSetlkw {
			n++
		}
	}
	return n
}

// Serve forwards one request and waits for its reply, as virtio.FsHandler
// asks; the device calls ServeAsync instead.
func (f *Forwarder) Serve(req []byte, reply [][]byte) uint32 {
	got := make(chan uint32, 1)
	f.ServeAsync(req, reply, func(n uint32) { got <- n })
	return <-got
}

// read reads the replies from conn, f's stream number gen.
func (f *Forwarder) read(conn io.ReadWriteCloser, gen uint64) {
	br := bufio.NewReaderSize(conn, streamBuffer)
	var buf []byte
	moved := "" // the token of the NoteMoved read
	for {
		msg, _, err := readFrame(br, &buf)
		if err == nil {
			err = f.reply(msg, gen, &moved)
		}
		if err != nil {
			f.streamEnded(moved, err)
			return
		}
	}
}

// errBadReply wraps what is wrong with a reply: the stream cannot go on,
// nor be followed.
type errBadReply struct{ error }

func (e errBadReply) Unwrap() error { return e.error }

// streamEnded is called once, as a stream's reading ends with err: the
// session has failed, unless a NoteMoved, whose token is moved, said where
// it went.
func (f *Forwarder) streamEnded(moved string, err error) {
	var bad errBadReply
	if moved != "" && f.Resume != nil && !errors.As(err, &bad) {
		f.follow(moved)
		return
	}
	f.fail(err)
}

// reply deals with a message read from f's stream number gen: a reply,
// which it completes the request with, or a note. It sets moved to a
// NoteMoved's token.
func (f *Forwarder) reply(msg []byte, gen uint64, moved *string) error {
	if len(msg) < outHeaderLen {
		return errBadReply{fmt.Errorf("fuse: reply of %d bytes is shorter than its header", len(msg))}
	}
	unique := le.Uint64(msg[8:])
	if unique == 0 {
		// A note, which no request asked for.
		switch kind := le.Uint32(msg[4:]); {
		case kind == NoteRunwhp:
			if n := f.notify.Load(); n != nil {
				(*n)(append([]byte(nil), msg[outHeaderLen:]...))
			}
		case kind == NoteBreak && f.breaks.Load() != nil:
			(*f.breaks.Load())(append([]byte(nil), msg[outHeaderLen:]...))
		case kind == NoteMoved && f.Resume != nil && len(msg) > outHeaderLen:
			*moved = string(msg[outHeaderLen:])
			f.mu.Lock()
			f.holding, f.movedGen = true, gen
			f.mu.Unlock()
		default:
			return errBadReply{fmt.Errorf("fuse: a note of kind %#x", kind)}
		}
		return nil
	}
	Mark(TraceReplyRead, unique)
	f.mu.Lock()
	p, ok := f.pending[unique]
	delete(f.pending, unique)
	f.mu.Unlock()
	if !ok {
		return errBadReply{fmt.Errorf("fuse: reply to request %d, which is not waiting", unique)}
	}
	if len(msg) > capacity(p.reply) {
		p.done(errorReply(p.reply, unique, ERANGE))
		return nil
	}
	p.done(scatter(p.reply, msg))
	Mark(TraceCompleted, unique)
	return nil
}

// follow takes the session to the server it was handed on to, with token:
// it opens a stream there, and sends it every request still waiting for a
// reply, then those held meanwhile.
func (f *Forwarder) follow(token string) {
	f.mu.Lock()
	old, oldConn := f.cw, f.conn
	f.mu.Unlock()
	old.stop()
	oldConn.Close()
	conn, err := f.Resume(token)
	if err != nil {
		f.fail(fmt.Errorf("fuse: following the session to its new server: %w", err))
		return
	}
	resent, held, ok := f.release(conn)
	if !ok {
		return
	}
	f.Moves.Add(1)
	if f.Debugf != nil {
		f.Debugf("fuse: the session moved to its new server: %d requests sent again, %d held meanwhile", resent, held)
	}
}

// NewForwarderLater makes a Forwarder that holds the requests it is given
// until Open has opened its stream.
func NewForwarderLater() *Forwarder {
	return &Forwarder{pending: make(map[uint64]forwarded), holding: true}
}

// Open opens the stream of a Forwarder from NewForwarderLater with open,
// and sends it the requests held meanwhile. If open fails, so does the
// Forwarder.
func (f *Forwarder) Open(open func() (io.ReadWriteCloser, error)) {
	conn, err := open()
	if err != nil {
		f.fail(fmt.Errorf("fuse: connecting to the server: %w", err))
		return
	}
	f.release(conn)
}

// release has f, which holds its requests, forward over conn from then on,
// and sends it every request waiting for a reply, then those held. It
// reports how many of each there were, and whether f had not failed.
func (f *Forwarder) release(conn io.ReadWriteCloser) (resent, held int, ok bool) {
	f.mu.Lock()
	if f.failed != nil {
		f.mu.Unlock()
		conn.Close()
		return 0, 0, false
	}
	// Those waiting that were sent to the old server go first, in the
	// order they came, which their uniques give; then those held.
	queued := map[uint64]bool{}
	for _, fr := range f.queue {
		if fr.replyMax != 0 {
			queued[le.Uint64(fr.msg[8:])] = true
		}
	}
	var again []uint64
	for u := range f.pending {
		if !queued[u] {
			again = append(again, u)
		}
	}
	slices.Sort(again)
	frames := make([]outFrame, 0, len(again))
	for _, u := range again {
		p := f.pending[u]
		frames = append(frames, outFrame{msg: p.req, replyMax: p.replyMax})
	}
	f.start(conn)
	cw, gen := f.cw, f.gen
	f.mu.Unlock()
	resent = len(frames)
	for {
		for _, fr := range frames {
			cw.send(fr)
		}
		f.mu.Lock()
		frames, f.queue = f.queue, nil
		if len(frames) == 0 || f.failed != nil {
			// Hold on only if the new server has handed the session on
			// already.
			if f.movedGen != gen {
				f.holding = false
			}
			f.mu.Unlock()
			break
		}
		f.mu.Unlock()
		held += len(frames)
	}
	return resent, held, true
}

// writeFailed is called once a write to the stream cw writes has failed.
// Without Resume, the stream ends then. With it, the stream's reading
// decides, as a server handing the session on stops reading before its
// NoteMoved comes; the stream ends if no NoteMoved comes soon.
func (f *Forwarder) writeFailed(cw *combiningWriter, err error) {
	if f.Resume == nil {
		f.fail(err)
		return
	}
	time.AfterFunc(writeGrace, func() {
		f.mu.Lock()
		still := f.cw == cw && !f.holding
		f.mu.Unlock()
		if still {
			f.fail(err)
		}
	})
}

// fail ends the stream: every request waiting is answered EIO.
func (f *Forwarder) fail(err error) {
	f.mu.Lock()
	if f.failed != nil {
		f.mu.Unlock()
		return
	}
	f.failed = err
	pending := f.pending
	f.pending = nil
	f.queue = nil
	cw, conn := f.cw, f.conn
	f.mu.Unlock()
	if f.Logf != nil && !errors.Is(err, errAborted) {
		f.Logf("fuse: forwarding ended, %d requests waiting: %v", len(pending), err)
	}
	TraceFlush()
	if cw != nil { // else its stream was never opened
		cw.stop()
		conn.Close()
	}
	for unique, p := range pending {
		f.Failed.Add(1)
		p.done(errorReply(p.reply, unique, EIO))
	}
}

var errAborted = errors.New("fuse: forwarding aborted")

// Abort ends the stream, answering every request still waiting, as
// virtio.Fs asks once its guest has stopped.
func (f *Forwarder) Abort() { f.fail(errAborted) }

// Close ends the stream.
func (f *Forwarder) Close() error {
	f.Abort()
	return nil
}

// Stats summarizes what was forwarded.
func (f *Forwarder) Stats() string {
	f.mu.Lock()
	waiting := len(f.pending)
	f.mu.Unlock()
	s := fmt.Sprintf("fuse requests forwarded: %d, %d answered at once, %d waiting, %d failed", f.Requests.Load(), f.Answered.Load(), waiting, f.Failed.Load())
	if f.poller.Load() != nil {
		s += ", through shared memory"
	}
	if m := f.Moves.Load(); m != 0 {
		s += fmt.Sprintf(", moved %d times", m)
	}
	return s
}

// noteMessage is a NoteRunwhp message carrying note.
func noteMessage(note []byte) []byte { return noteKindMessage(NoteRunwhp, note) }

// noteKindMessage is a note of kind carrying note.
func noteKindMessage(kind uint32, note []byte) []byte {
	m := make([]byte, outHeaderLen+len(note))
	le.PutUint32(m[0:], uint32(len(m)))
	le.PutUint32(m[4:], kind)
	copy(m[outHeaderLen:], note)
	return m
}

// errorReply writes a reply carrying only an error into dst, and returns
// its length.
func errorReply(dst [][]byte, unique uint64, e Errno) uint32 {
	if capacity(dst) < outHeaderLen {
		return 0
	}
	var h [outHeaderLen]byte
	le.PutUint32(h[0:], outHeaderLen)
	le.PutUint32(h[4:], uint32(-int32(e)))
	le.PutUint64(h[8:], unique)
	return scatter(dst, h[:])
}

// linuxOTrunc is Linux's O_TRUNC, as an OPEN's flags carry it.
const linuxOTrunc = 0o1000
