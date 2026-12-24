package fuse

import (
	"bufio"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// A Relay passes the requests of a FreeBSD guest's session, which come on a
// stream or in slots, on to a server that serves Linux's kernels: another
// guest, through a Forwarder. That server may be an older runwhp's, or one
// that never heard of FreeBSD, so what FreeBSD's fusefs says otherwise than
// Linux's kernel is put in Linux's words here.
type Relay struct {
	// Wait is how long the processor that asked for something in a slot
	// waits there for the answer, which else comes on the stream.
	Wait time.Duration

	f       *Forwarder
	conn    io.ReadWriter
	cw      *combiningWriter
	replies sync.Pool
}

// NewRelay returns a Relay that passes on the requests on conn to f.
func NewRelay(conn io.ReadWriter, f *Forwarder) *Relay {
	cw := newCombiningWriter(conn, func(error) {
		if c, ok := conn.(io.Closer); ok {
			c.Close()
		}
	})
	return &Relay{f: f, conn: conn, cw: cw, replies: sync.Pool{New: func() any { b := make([]byte, MaxFrame); return &b }}}
}

// FreeBSD's types of fcntl(2)'s locks, F_RDLCK and so on.
const (
	FreeBSDLockRead   = 1
	FreeBSDLockUnlock = 2
	FreeBSDLockWrite  = 3
)

// lockTypeAt is where the lock's type is in a GETLK's, SETLK's or SETLKW's
// body, after its fh, owner, start and end, and in a GETLK's answer, after
// its start and end.
const (
	lockTypeAt      = 32
	lockTypeReplyAt = 16
)

// fromFreeBSD puts a request of FreeBSD's fusefs in Linux's words.
//
//   - Its open flags are numbered otherwise: its O_CREAT is Linux's O_TRUNC,
//     which would empty the file. It sends no more of them than how the file
//     is opened, and O_CREAT with a CREATE. And it reads through a handle
//     opened for writing alone, a page it writes in part, so such a one is
//     opened for both.
//   - So are its locks' types: what it calls an unlock is Linux's too, but
//     its lock to read would be Linux's to write.
func fromFreeBSD(req []byte) {
	op := Opcode(req)
	body := req[min(inHeaderLen, len(req)):]
	switch op {
	case opOpen, opCreate:
		if len(body) < 4 {
			return
		}
		flags := le.Uint32(body) & OAccMode
		if flags == OWronly {
			flags = ORdwr
		}
		if op == opCreate {
			flags |= OCreat
		}
		le.PutUint32(body, flags)
	case opGetlk, opSetlk, opSetlkw:
		if len(body) < lockTypeAt+4 {
			return
		}
		switch t := body[lockTypeAt:]; le.Uint32(t) {
		case FreeBSDLockRead:
			le.PutUint32(t, LockRead)
		case FreeBSDLockWrite:
			le.PutUint32(t, LockWrite)
		case FreeBSDLockUnlock:
			le.PutUint32(t, LockUnlock)
		default:
			le.PutUint32(t, ^uint32(0)) // the server refuses it
		}
	}
}

// toFreeBSD puts reply, what the server answered op with, in FreeBSD's
// words, and has the guest read and write each file at the server: it has
// no way to be told that another guest changed one, and a program that has
// a file open and takes a lock on it, as a database does, is to read what
// the last to have the lock wrote. Mapping a file, and running one, work as
// they do, from pages read since the last open.
func toFreeBSD(op uint32, reply []byte) {
	at := outHeaderLen + 8
	switch op {
	case opGetlk:
		if at := outHeaderLen + lockTypeReplyAt; len(reply) >= at+4 {
			t := map[uint32]uint32{LockRead: FreeBSDLockRead, LockWrite: FreeBSDLockWrite, LockUnlock: FreeBSDLockUnlock}[le.Uint32(reply[at:])]
			le.PutUint32(reply[at:], t)
		}
		return
	case opOpen, opOpendir:
	case opCreate:
		at += 128 // the entry
	default:
		return
	}
	if len(reply) < at+4 {
		return // an error
	}
	flags := le.Uint32(reply[at:]) &^ (fopenKeepCache | fopenCacheDir)
	if op != opOpendir {
		flags |= fopenDirectIO
	}
	le.PutUint32(reply[at:], flags)
}

// relayed is a request in a slot: who comes first, its answer or the end of
// the wait for it, says where the answer goes.
type relayed struct {
	state atomic.Int32
	n     uint32
	ready chan struct{}
}

const (
	relayWaiting = iota
	relayAnswered
	relayLate
)

// ServeSlot is SlotSession's.
func (r *Relay) ServeSlot(req, reply []byte) (uint32, bool) {
	op := Opcode(req)
	if op == OpSetlkw {
		r.pass(req)
		return 0, false
	}
	fromFreeBSD(req)
	bp := r.replies.Get().(*[]byte)
	w := &relayed{ready: make(chan struct{})}
	r.f.ServeAsync(req, [][]byte{*bp}, func(n uint32) {
		toFreeBSD(op, (*bp)[:n])
		w.n = n
		if w.state.CompareAndSwap(relayWaiting, relayAnswered) {
			close(w.ready)
			return
		}
		r.send(op, n, bp)
	})
	r.f.Poll(func() bool { return w.state.Load() == relayAnswered })
	if w.state.Load() == relayWaiting {
		t := time.NewTimer(r.Wait)
		select {
		case <-w.ready:
		case <-t.C:
		}
		t.Stop()
	}
	if w.state.CompareAndSwap(relayWaiting, relayLate) {
		return 0, false
	}
	n := uint32(copy(reply, (*bp)[:w.n]))
	r.replies.Put(bp)
	return n, true
}

// send sends the first n bytes of bp on the stream, if they are an answer.
func (r *Relay) send(op, n uint32, bp *[]byte) {
	if n == 0 || replyless(op) {
		r.replies.Put(bp)
		return
	}
	r.cw.send(outFrame{msg: (*bp)[:n], release: func() { r.replies.Put(bp) }})
}

// pass passes on a request whose answer goes on the stream.
func (r *Relay) pass(req []byte) {
	op := Opcode(req)
	fromFreeBSD(req)
	if op == OpSetlkw {
		// It may wait for long, with others, and its answer is short.
		buf := make([]byte, outHeaderLen)
		r.f.ServeAsync(req, [][]byte{buf}, func(n uint32) { r.cw.send(outFrame{msg: buf[:n]}) })
		return
	}
	bp := r.replies.Get().(*[]byte)
	r.f.ServeAsync(req, [][]byte{*bp}, func(n uint32) {
		toFreeBSD(op, (*bp)[:n])
		r.send(op, n, bp)
	})
}

// Run passes on the requests on the stream until it ends, and returns nil
// for a clean end. The caller closes the Forwarder after it.
func (r *Relay) Run() error {
	defer r.cw.stop()
	br := bufio.NewReaderSize(r.conn, streamBuffer)
	var buf []byte
	for {
		msg, _, err := readFrame(br, &buf)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(msg) < inHeaderLen {
			return errors.New("fuse: a request shorter than its header")
		}
		// The Forwarder keeps it until it is answered.
		r.pass(append([]byte(nil), msg...))
	}
}
