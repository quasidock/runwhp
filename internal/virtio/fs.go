package virtio

import (
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quasidock/runwhp/internal/fstrace"
	"github.com/quasidock/runwhp/internal/fuse"
)

// Queues of a virtio-fs device (virtio spec 5.11.2).
const (
	fsHiprioQueue  = 0 // FORGET requests, which get no reply
	fsRequestQueue = 1

	fsTagLen         = 36
	defaultFsWorkers = 16
)

// FsHandler serves the FUSE requests of an Fs device.
type FsHandler interface {
	// Serve handles one request. req is the driver-readable part of the
	// chain, copied out of guest memory, so Serve may keep it. reply is the
	// driver-writable part, in order, still in guest memory: Serve fills it
	// from the start and returns how many bytes it wrote. Serve is called
	// from several goroutines at once.
	Serve(req []byte, reply [][]byte) uint32
}

// FsAsyncHandler is implemented by FsHandlers that pass requests on, to be
// served elsewhere, rather than serve them on the goroutine that calls
// them. ServeAsync takes one request, as Serve does, and returns at once;
// done is called, once, with the length of the reply written into reply;
// req is the handler's until then, and no longer.
// The device calls ServeAsync on the vCPU that sent the request, and holds
// no worker while it waits, so requests that wait long, such as a lock
// request, hold up no other.
//
// If the handler also has an Abort method, Drain calls it once the guest
// has stopped: it must answer every request still waiting.
type FsAsyncHandler interface {
	ServeAsync(req []byte, reply [][]byte, done func(written uint32))
}

// FsPoller is implemented by FsAsyncHandlers whose replies the vCPU that
// waits for them can look for itself. Poll does so, for a while at most,
// until done reports they have come.
type FsPoller interface {
	Poll(done func() bool)
}

// InlineHandler is implemented by handlers that know which requests may take
// long. Inline reports whether req may be served on the vCPU that sent it;
// those it refuses go to a worker.
type InlineHandler interface {
	Inline(req []byte) bool
}

// Fs is a virtio-fs device. It serves requests on
// goroutines of its own, so the vCPU never waits for the host's file system,
// and requests complete in whatever order they finish.
type Fs struct {
	Tag     string // the mount tag; at most 36 bytes
	Handler FsHandler
	// Workers caps the requests served at once. Zero means 16.
	Workers int
	// RequestQueues is how many request queues the driver may use, one for
	// each of several vCPUs. Zero means one.
	RequestQueues int
	// AsyncWait is how long the vCPU that started an FsAsyncHandler's
	// requests waits for them to complete before it goes back to its
	// guest. Zero goes back at once.
	AsyncWait time.Duration

	// Requests counts requests, BytesIn the bytes they carried from the guest
	// and BytesOut the bytes of their replies, and Inline those served on the
	// vCPU that sent them.
	Requests, BytesIn, BytesOut, Inline atomic.Uint64

	once     sync.Once
	work     chan fsChain
	stop     chan struct{}
	stopOnce sync.Once
	inflight sync.WaitGroup // chains not yet returned to the driver
	taken    atomic.Uint64  // requests counted in inflight, ever

	gen int // guarded by the queues' locks; bumped by Reset
}

type fsChain struct {
	t     *Transport
	gen   int
	q     int
	head  uint16
	req   []byte
	reply [][]byte
	// pooled, if set, is req's buffer, from largeRequests.
	pooled *[]byte
}

// largeRequests are the buffers of an FsAsyncHandler's large requests,
// used again once they are answered: making one afresh, half a MiB of
// zeroes for a large write, costs about as much as copying it.
var largeRequests = sync.Pool{New: func() any { return new([]byte) }}

// largeRequest is the size past which a request's buffer is one of them.
const largeRequest = 64 << 10

// maxRequest is the longest request a driver sends, a WRITE's. A chain
// that holds more is malformed: its buffers may name the guest's RAM many
// times over, all of which the request would be copied from.
const maxRequest = fuse.MaxFrame

func (f *Fs) DeviceID() uint32 { return 26 }
func (f *Fs) NumQueues() int   { return fsRequestQueue + max(f.RequestQueues, 1) }
func (f *Fs) ParallelQueues()  {}

// QueueVectors is Blk's, for the request queues.
func (f *Fs) QueueVectors() bool { return f.RequestQueues > 1 }

func (f *Fs) Features() uint64 { return FeatVersion1 }

func (f *Fs) Config() []byte {
	cfg := make([]byte, fsTagLen+4) // tag, num_request_queues
	copy(cfg[:fsTagLen], f.Tag)
	le.PutUint32(cfg[fsTagLen:], uint32(f.NumQueues()-fsRequestQueue))
	return cfg
}

func (f *Fs) Reset() { f.gen++ }

func (f *Fs) init() {
	f.once.Do(func() {
		n := f.Workers
		if n <= 0 {
			n = defaultFsWorkers
		}
		// A queue holds at most MaxQueueSize chains; the spare room covers
		// chains from before a reset still waiting to be served. So the
		// channel never fills and Notify never blocks the vCPU.
		f.work = make(chan fsChain, 2*MaxQueueSize*f.NumQueues())
		f.stop = make(chan struct{})
		for range n {
			go f.worker()
		}
	})
}

// Notify hands every chain the driver made available to the workers. The
// transport calls NotifyDeferred instead; Notify is there for the Device
// interface.
func (f *Fs) Notify(t *Transport, qi int) {
	for _, ch := range f.take(t, qi) {
		f.dispatch(ch)
	}
}

// NotifyDeferred takes every chain the driver made available. The vCPU that
// kicked serves the first itself, once the transport's lock is released,
// and the workers serve the rest, as Blk does: handing a request to a worker
// leaves the vCPU halted until the worker's interrupt wakes it, which costs
// more than most requests take. A request the handler says may take long,
// such as one that would have Windows fetch a file from the network, goes to
// a worker all the same, so as not to hold up the vCPU.
func (f *Fs) NotifyDeferred(t *Transport, qi int) func() {
	kicked := fstrace.Start()
	chains := f.take(t, qi)
	if _, ok := f.Handler.(FsAsyncHandler); ok {
		// Starting a request only passes it on, so the vCPU starts them
		// all. Then it waits a while for their replies: a vCPU that goes
		// back to its guest halts there, and waking it from the halt
		// costs more than most replies take to come.
		if len(chains) == 0 {
			return nil
		}
		f.inflight.Add(len(chains))
		f.taken.Add(uint64(len(chains)))
		return func() {
			if f.AsyncWait <= 0 {
				for _, ch := range chains {
					f.Inline.Add(1)
					f.serveThen(ch, func() {})
				}
				return
			}
			w := asyncWaiters.Get().(*asyncWaiter)
			w.left.Store(int32(len(chains)))
			for _, ch := range chains {
				f.Inline.Add(1)
				f.serveThen(ch, w.done)
			}
			if p, ok := f.Handler.(FsPoller); ok {
				p.Poll(w.came)
			}
			if w.wait(f.AsyncWait) {
				// Every completion has come: none will touch it again.
				asyncWaiters.Put(w)
			}
			if fuse.Tracing {
				for _, ch := range chains {
					if len(ch.req) >= 16 {
						fuse.Mark(fuse.TraceReleased, binary.LittleEndian.Uint64(ch.req[8:]))
					}
				}
			}
		}
	}
	first := -1
	for i, ch := range chains {
		if first < 0 && f.inline(ch.req) {
			first = i
			continue
		}
		traceWorker.Add(1)
		f.dispatch(ch)
	}
	if first >= 0 {
		traceInline.Add(1)
	}
	if first < 0 {
		return nil
	}
	ch := chains[first]
	f.inflight.Add(1)
	f.taken.Add(1)
	return func() {
		f.Inline.Add(1)
		start := fstrace.Start()
		f.serve(ch)
		traceServe.Since(start)
		traceKick.Since(kicked)
	}
}

// inline reports whether a request may be served on the vCPU.
func (f *Fs) inline(req []byte) bool {
	h, ok := f.Handler.(InlineHandler)
	return !ok || h.Inline(req)
}

// take pops every chain the driver made available and returns those that
// need serving, answering malformed ones at once. The transport's lock is
// held.
func (f *Fs) take(t *Transport, qi int) []fsChain {
	f.init()
	q := t.Queue(qi)
	if q == nil {
		return nil
	}
	_, async := f.Handler.(FsAsyncHandler)
	bad := false
	var chains []fsChain
	for {
		c, ok, err := q.Pop(t.Memory())
		if !ok {
			break
		}
		n := readable(c.Buffers)
		if err != nil || n > maxRequest {
			q.Push(t.Memory(), c.Head, 0)
			bad = true
			continue
		}
		ch := fsChain{t: t, gen: f.gen, q: qi, head: c.Head}
		if async && n > largeRequest {
			ch.pooled = largeRequests.Get().(*[]byte)
			if cap(*ch.pooled) < n {
				*ch.pooled = make([]byte, 0, n)
			}
			ch.req = (*ch.pooled)[:0]
		} else {
			ch.req = make([]byte, 0, n)
		}
		for _, b := range c.Buffers {
			if b.Writable {
				ch.reply = append(ch.reply, b.Data)
			} else {
				ch.req = append(ch.req, b.Data...)
			}
		}
		chains = append(chains, ch)
	}
	if bad {
		t.Interrupt(qi)
	}
	return chains
}

// dispatch hands ch to a worker, or, as Blk's does, to a goroutine of its
// own should there be no room.
func (f *Fs) dispatch(ch fsChain) {
	f.inflight.Add(1)
	f.taken.Add(1)
	select {
	case f.work <- ch:
	default:
		go f.serve(ch)
	}
}

func (f *Fs) worker() {
	for {
		select {
		case ch := <-f.work:
			f.serve(ch)
		case <-f.stop:
			return
		}
	}
}

// serve handles a request counted in flight and returns it to the driver.
func (f *Fs) serve(ch fsChain) { f.serveThen(ch, nil) }

// serveThen serves a request, calling then, if set, once it is complete.
func (f *Fs) serveThen(ch fsChain, then func()) {
	if h, ok := f.Handler.(FsAsyncHandler); ok {
		h.ServeAsync(ch.req, ch.reply, func(written uint32) {
			f.Requests.Add(1)
			f.BytesIn.Add(uint64(len(ch.req)))
			f.BytesOut.Add(uint64(written))
			f.complete(ch, written)
			if ch.pooled != nil {
				largeRequests.Put(ch.pooled)
			}
			if then != nil {
				then()
			}
		})
		return
	}
	var written uint32
	if f.Handler != nil {
		written = f.Handler.Serve(ch.req, ch.reply)
	}
	f.Requests.Add(1)
	f.BytesIn.Add(uint64(len(ch.req)))
	f.BytesOut.Add(uint64(written))
	f.complete(ch, written)
}

// Load is how many requests are out, but for those that wait for a lock
// some process holds, and how many were answered.
func (f *Fs) Load() (waiting int, answered uint64) {
	answered = f.Requests.Load() // first: a request answered since only waits less
	waiting = int(f.taken.Load() - answered)
	if h, ok := f.Handler.(interface{ LocksWaiting() int }); ok {
		waiting -= h.LocksWaiting()
	}
	return max(waiting, 0), answered
}

func (f *Fs) complete(ch fsChain, written uint32) {
	ch.t.DoQueue(ch.q, func() {
		if ch.gen != f.gen {
			return
		}
		if q := ch.t.Queue(ch.q); q != nil {
			q.Push(ch.t.Memory(), ch.head, written)
			ch.t.Interrupt(ch.q)
		}
	})
	f.inflight.Done()
}

// Drain is called once the guest has stopped. It waits until every request
// has been served, or until ctx is done, and reports whether the device is
// idle, that is, no longer writing to guest memory.
func (f *Fs) Drain(ctx context.Context) bool {
	f.init()
	if a, ok := f.Handler.(interface{ Abort() }); ok {
		a.Abort()
	}
	done := make(chan struct{})
	go func() {
		f.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		select {
		case <-done:
		default:
			return false
		}
	}
	f.stopOnce.Do(func() { close(f.stop) })
	return true
}

// asyncWaiter is what a vCPU waits on for the replies to the requests it
// kicked: the last completion wakes it, with no goroutine between.
type asyncWaiter struct {
	left  atomic.Int32
	ready chan struct{}
	timer *time.Timer
}

var asyncWaiters = sync.Pool{New: func() any {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return &asyncWaiter{ready: make(chan struct{}, 1), timer: t}
}}

// done counts one completion.
func (w *asyncWaiter) done() {
	if w.left.Add(-1) == 0 {
		w.ready <- struct{}{}
	}
}

// came reports whether every completion has come.
func (w *asyncWaiter) came() bool { return w.left.Load() == 0 }

// wait waits up to d for every completion, and reports whether they all
// came, in which case w may be used again.
func (w *asyncWaiter) wait(d time.Duration) bool {
	w.timer.Reset(d)
	select {
	case <-w.ready:
		w.timer.Stop()
		return true
	case <-w.timer.C:
		return false
	}
}

// What RUNWHP_TRACE=fs counts of where requests are served.
var (
	traceInline = fstrace.NewCount("fs requests inline")
	traceWorker = fstrace.NewCount("fs requests to workers")
	traceServe  = fstrace.New("fs serve inline")
	traceKick   = fstrace.New("fs kick to reply")
)
