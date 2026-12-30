package virtio

import (
	"context"
	"io"
	"runtime"
	"testing"
	"time"
)

// These are drivers no kernel has, as a container that took over its guest's
// kernel could make one.

// offer puts the chain that starts at descriptor 0 in queue qi n times, more
// than it has descriptors for if n says so, and kicks it.
func (d *driver) offer(qi int, n uint16) {
	d.tr.lock()
	q := d.queues[qi]
	for i := range uint64(q.size) {
		le.PutUint16(d.mem[q.avail+4+2*i:], 0)
	}
	q.availIdx += n
	le.PutUint16(d.mem[q.avail+2:], q.availIdx)
	d.tr.unlock()
	d.kick(qi)
}

// describe writes descriptor i of queue qi.
func (d *driver) describe(qi int, i uint64, b buf, next bool) {
	e := d.mem[d.queues[qi].desc+16*i:]
	var flags uint16
	if b.write {
		flags |= descWrite
	}
	if next {
		flags |= descNext
	}
	le.PutUint64(e[0:], b.addr)
	le.PutUint32(e[8:], b.n)
	le.PutUint16(e[12:], flags)
	le.PutUint16(e[14:], uint16(i+1))
}

// returnsIn fails the test if f takes longer than d, which it says is what.
func returnsIn(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		buf := make([]byte, 64<<10)
		t.Fatalf("%s: not done in %v\n%s", what, d, buf[:runtime.Stack(buf, true)])
	}
}

// TestChainTooLong names nearly all of the guest's memory in each buffer of
// a chain: the device must not copy it as often.
func TestChainTooLong(t *testing.T) {
	served := 0
	f := &Fs{Tag: "t", Handler: fsHandlerFunc(func(req []byte, reply [][]byte) uint32 { served = len(req); return 0 })}
	n := &Net{Recv: func([]byte, Offload) { t.Error("the device passed on an endless frame") }}
	p := &Net{RecvParts: func([][]byte, Offload) { t.Error("the device passed on an endless frame's parts") }}
	v := &Vsock{CID: guestCID}
	for _, c := range []struct {
		dev Device
		q   int
	}{{f, fsRequestQueue}, {n, netTxQueue}, {p, netTxQueue}, {v, vsockTxQueue}} {
		d := newDriver(t, c.dev)
		size := uint64(d.queues[c.q].size)
		for i := range size {
			d.describe(c.q, i, buf{0x8000, uint32(len(d.mem) - 0x8000), false}, i < size-1)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		d.offer(c.q, 1)
		d.collectN(c.q, 1)
		runtime.ReadMemStats(&after)
		if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
			t.Errorf("%T: a chain of %d MiB had the device allocate %d MiB", c.dev, size*uint64(len(d.mem))>>20, got>>20)
		}
	}
	if served != 0 {
		t.Errorf("a request of %d bytes was served", served)
	}
}

// TestQueueIndexTooFar has the guest's index pass more chains than the queue
// has room for, all of them bad, which a device answers at once: none is
// taken, and the queue goes on once the index makes sense.
func TestQueueIndexTooFar(t *testing.T) {
	blk := &Blk{File: newMemFile(1 << 16), Sectors: 128, Workers: 1}
	d := newDriver(t, blk)
	size := d.queues[0].size
	d.describe(0, 0, buf{0x8000, 1, false}, false)
	for _, n := range []uint16{size + 1, 40000 - size - 1} { // 17 on, then 40,000
		if d.offer(0, n); blk.Requests.Load() != 0 {
			t.Fatalf("%d chains were taken of a queue of %d", blk.Requests.Load(), size)
		}
	}
	d.offer(0, size-40000) // back to a whole queue's worth
	if n := blk.Requests.Load(); n != uint64(size) {
		t.Fatalf("%d chains were taken, want %d", n, size)
	}
	if !blk.Drain(context.Background()) {
		t.Error("not drained")
	}
}

// TestQueueOverrun offers more chains than a queue has descriptors: only as
// many are taken as could be out at once.
func TestQueueOverrun(t *testing.T) {
	release := make(chan struct{})
	served := make(chan struct{}, 1<<17)
	f := &Fs{Tag: "t", Workers: 1, Handler: fsHandlerFunc(func(req []byte, reply [][]byte) uint32 {
		served <- struct{}{}
		<-release
		return 0
	})}
	d := newDriver(t, f)
	size := d.queues[fsRequestQueue].size
	d.describe(fsRequestQueue, 0, buf{0x8000, 64, false}, false)
	go d.offer(fsRequestQueue, size) // the vCPU serves the first itself
	waitFor(t, "two requests served at once", func() bool { return len(served) == 2 })
	returnsIn(t, 5*time.Second, "more kicks", func() {
		for range 4 {
			go d.offer(fsRequestQueue, size)
		}
		d.tr.lock()
		held := d.tr.queues[fsRequestQueue].held
		d.tr.unlock()
		if held != uint32(size) {
			t.Errorf("%d chains are out, of a queue of %d", held, size)
		}
	})
	close(release)
	returnsIn(t, 10*time.Second, "the drain", func() {
		if !f.Drain(context.Background()) {
			t.Error("not drained")
		}
	})
}

// TestResetsWhileBusy resets a device over and over with its requests out,
// each of which so leaves a queue's worth behind for the workers: the
// device's channel fills, and a kick must not wait for room in it with the
// lock the workers need.
func TestResetsWhileBusy(t *testing.T) {
	release := make(chan struct{})
	f := &Fs{Tag: "t", Workers: 1, Handler: slowHandler{release}}
	var out syncBuffer
	con := &Console{Ports: []Port{{Name: "a", Out: writerFunc(func(p []byte) (int, error) { <-release; return out.Write(p) })}}}
	for _, c := range []struct {
		dev Device
		q   int
	}{{f, fsRequestQueue}, {con, 5}} {
		var d *driver
		returnsIn(t, 20*time.Second, "resets and kicks", func() {
			d = newDriver(t, c.dev)
			for i := range 200 {
				if i > 0 {
					d.pci.Write(commonStatus, 1, 0)
					d.next, d.queues = 0x1000, map[int]*driverQueue{}
					clear(d.mem[:0x8000])
					d.pci.Write(commonDrvFeatSel, 4, 1)
					d.pci.Write(commonDrvFeatures, 4, 1)
					d.pci.Write(commonStatus, 1, 1|2|8)
					for q := range c.dev.NumQueues() {
						d.setupQueue(q, 16)
					}
					d.pci.Write(commonStatus, 1, 1|2|8|4)
				}
				d.describe(c.q, 0, buf{0x8000, 64, false}, false)
				d.offer(c.q, 16)
			}
		})
	}
	close(release)
	returnsIn(t, 20*time.Second, "the drains", func() {
		if !f.Drain(context.Background()) || !con.Drain(context.Background()) {
			t.Error("not drained")
		}
	})
}

// slowHandler serves nothing until its channel is closed, on workers alone.
type slowHandler struct{ release chan struct{} }

func (h slowHandler) Serve(req []byte, reply [][]byte) uint32 { <-h.release; return 0 }
func (h slowHandler) Inline(req []byte) bool                  { return false }

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestVsockUntaken sends packets for no connection, each owed a reset, with
// no buffer to take a reset in: the device holds back once many wait, and
// goes on once the guest takes them.
func TestVsockUntaken(t *testing.T) {
	g := newVsockGuest(t, 0, 256)
	h := vsockHeader{srcCID: guestCID, dstCID: vsockHostCID, typ: vsockTypeStream, op: vsockOpRW, srcPort: 1, dstPort: 2}
	h.put(g.d.mem[0x80000:])
	g.d.describe(vsockTxQueue, 0, buf{0x80000, vsockHeaderLen, false}, false)
	size := g.d.queues[vsockTxQueue].size
	waiting := func() int {
		g.d.tr.lock()
		defer g.d.tr.unlock()
		return len(g.dev.ctrl)
	}
	sent := uint64(0)
	for range vsockMaxCtrl/int(size) + 1 { // the last are not taken yet
		g.d.offer(vsockTxQueue, size)
		sent += uint64(size)
	}
	if n := waiting(); n != vsockMaxCtrl {
		t.Errorf("%d resets wait, want %d", n, vsockMaxCtrl)
	}
	for range 16 {
		g.post(g.d.alloc(256))
	}
	g.d.kick(vsockRxQueue)
	waitFor(t, "every packet taken and answered", func() bool {
		g.recv()
		return g.dev.TxPackets.Load() == sent && waiting() == 0
	})
}

// TestVsockManyConns opens more connections than the device takes.
func TestVsockManyConns(t *testing.T) {
	g := newVsockGuest(t, 16, 256)
	l, err := g.dev.Listen(7)
	if err != nil {
		t.Fatal(err)
	}
	var opened, refused int
	for i := range vsockMaxConns + 50 {
		g.send(vsockHeader{op: vsockOpRequest, srcPort: uint32(1000 + i), dstPort: 7, bufAlloc: 1 << 16}, nil)
		g.d.next = 0x40000 // what send allocated
		switch p := g.expect2(); p.h.op {
		case vsockOpResponse:
			opened++
			if _, err := l.Accept(); err != nil {
				t.Fatal(err)
			}
		case vsockOpRst:
			refused++
		}
	}
	if opened != vsockMaxConns || refused != 50 {
		t.Errorf("%d connections opened and %d refused, want %d and 50", opened, refused, vsockMaxConns)
	}
}

// expect2 waits for the next packet, whatever it is.
func (g *vsockGuest) expect2() vsockPacket {
	g.t.Helper()
	var got []vsockPacket
	waitFor(g.t, "a packet", func() bool { got = g.recv(); return len(got) > 0 })
	return got[0]
}

// TestConsoleReadyAgain has the driver say over and over that it is ready,
// taking no message about the ports.
func TestConsoleReadyAgain(t *testing.T) {
	con := &Console{Ports: []Port{{Name: "a", Out: io.Discard}, {Name: "b", Out: io.Discard}}}
	d := newDriver(t, con)
	le.PutUint16(d.mem[0x80004:], ctrlDeviceReady)
	le.PutUint16(d.mem[0x80006:], 1)
	d.describe(ctrlTxQueue, 0, buf{0x80000, 8, false}, false)
	for range 1000 {
		d.offer(ctrlTxQueue, d.queues[ctrlTxQueue].size)
	}
	d.tr.lock()
	defer d.tr.unlock()
	if n := len(con.pending); n != 2 {
		t.Errorf("%d messages wait, want one for each port", n)
	}
}
