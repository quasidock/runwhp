package fuse

import (
	"bufio"
	"errors"
	"fmt"
	"io"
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
func readFrame(r *bufio.Reader, buf *[]byte) ([]byte, uint32, error) {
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
	if Tracing {
		for _, f := range q {
			if f.replyMax != 0 && len(f.msg) >= inHeaderLen {
				Mark(TraceSent, le.Uint64(f.msg[8:]))
			}
		}
	}
	if cap(cw.buf) > 4*streamBuffer {
		cw.buf = nil // a burst of large frames: let it go
	}
	return err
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
	br := bufio.NewReaderSize(conn, streamBuffer)
	cw := newCombiningWriter(conn, func(error) {
		// Replies can no longer be sent: end the stream, which ends the
		// reading too.
		if c, ok := conn.(io.Closer); ok {
			c.Close()
		}
	})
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
	replies := sync.Pool{New: func() any { b := make([]byte, MaxFrame); return &b }}
	small := sync.Pool{New: func() any { b := make([]byte, pageSize); return &b }}
	large := sync.Pool{New: func() any { b := make([]byte, MaxFrame); return &b }}
	serve := func(msg []byte, replyMax uint32) {
		bp := replies.Get().(*[]byte)
		reply := (*bp)[:min(int(replyMax), MaxFrame)]
		n := s.Serve(msg, [][]byte{reply})
		if n == 0 || replyless(Opcode(msg)) {
			replies.Put(bp)
			return
		}
		cw.send(outFrame{msg: reply[:n], release: func() { replies.Put(bp) }})
	}
	var buf []byte // the frame read; served inline, or copied
	var err error
	for {
		var msg []byte
		var replyMax uint32
		msg, replyMax, err = readFrame(br, &buf)
		if err != nil {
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
				bp := replies.Get().(*[]byte)
				reply := (*bp)[:min(int(replyMax), MaxFrame)]
				n := s.Serve(msg, [][]byte{reply})
				t1 := time.Now()
				if n != 0 && !replyless(op) {
					cw.send(outFrame{msg: reply[:n], release: func() { replies.Put(bp) }})
				} else {
					replies.Put(bp)
				}
				s.timing.add(t1.Sub(t0), time.Since(t1))
				continue
			}
			serve(msg, replyMax)
			continue
		}
		pool := &small
		if len(msg) > pageSize {
			pool = &large
		}
		bp := pool.Get().(*[]byte)
		own := (*bp)[:len(msg)]
		copy(own, msg)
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
	}
	if abort != nil {
		abort()
	}
	wg.Wait()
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
// cannot be taken up again on another stream.
type Forwarder struct {
	// Logf, when set, reports why the stream ended.
	Logf func(format string, a ...any)

	conn   io.ReadWriteCloser
	cw     *combiningWriter
	notify atomic.Pointer[func([]byte)]
	breaks atomic.Pointer[func([]byte)]

	mu      sync.Mutex
	pending map[uint64]forwarded
	failed  error

	// Requests counts the requests forwarded, and Failed those answered
	// EIO because the stream had ended.
	Requests, Failed atomic.Uint64
}

type forwarded struct {
	reply [][]byte
	done  func(uint32)
}

// NewForwarder forwards requests over conn, which it owns from then on.
func NewForwarder(conn io.ReadWriteCloser) *Forwarder {
	f := &Forwarder{conn: conn, pending: make(map[uint64]forwarded)}
	f.cw = newCombiningWriter(conn, func(err error) { f.fail(err) })
	go f.read()
	return f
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
// went.
func (f *Forwarder) SendNote(note []byte) bool {
	m := make([]byte, inHeaderLen+len(note))
	le.PutUint32(m[0:], uint32(len(m)))
	le.PutUint32(m[4:], NoteAck)
	copy(m[inHeaderLen:], note)
	return f.cw.send(outFrame{msg: m})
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
		f.cw.send(outFrame{msg: req})
		done(0)
		return
	}
	f.mu.Lock()
	if err := f.failed; err != nil {
		f.mu.Unlock()
		f.Failed.Add(1)
		done(errorReply(reply, unique, EIO))
		return
	}
	f.pending[unique] = forwarded{reply, done}
	f.mu.Unlock()
	if !f.cw.send(outFrame{msg: req, replyMax: uint32(min(capacity(reply), MaxFrame))}) {
		f.fail(errors.New("fuse: forwarding stopped"))
	}
}

// Serve forwards one request and waits for its reply, as virtio.FsHandler
// asks; the device calls ServeAsync instead.
func (f *Forwarder) Serve(req []byte, reply [][]byte) uint32 {
	got := make(chan uint32, 1)
	f.ServeAsync(req, reply, func(n uint32) { got <- n })
	return <-got
}

func (f *Forwarder) read() {
	br := bufio.NewReaderSize(f.conn, streamBuffer)
	var buf []byte
	for {
		msg, _, err := readFrame(br, &buf)
		if err != nil {
			f.fail(err)
			return
		}
		if len(msg) < outHeaderLen {
			f.fail(fmt.Errorf("fuse: reply of %d bytes is shorter than its header", len(msg)))
			return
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
			default:
				f.fail(fmt.Errorf("fuse: a note of kind %#x", kind))
				return
			}
			continue
		}
		Mark(TraceReplyRead, unique)
		f.mu.Lock()
		p, ok := f.pending[unique]
		delete(f.pending, unique)
		f.mu.Unlock()
		if !ok {
			f.fail(fmt.Errorf("fuse: reply to request %d, which is not waiting", unique))
			return
		}
		if len(msg) > capacity(p.reply) {
			p.done(errorReply(p.reply, unique, ERANGE))
			continue
		}
		p.done(scatter(p.reply, msg))
		Mark(TraceCompleted, unique)
	}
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
	f.mu.Unlock()
	if f.Logf != nil && !errors.Is(err, errAborted) {
		f.Logf("fuse: forwarding ended, %d requests waiting: %v", len(pending), err)
	}
	TraceFlush()
	f.cw.stop()
	f.conn.Close()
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
	return fmt.Sprintf("fuse requests forwarded: %d, %d waiting, %d failed", f.Requests.Load(), waiting, f.Failed.Load())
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
