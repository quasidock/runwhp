package virtio

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// program is a fuzzer's input, read as what a guest does.
type program []byte

func (p *program) take(n int) uint64 {
	var b [8]byte
	k := copy(b[:n], *p)
	*p = (*p)[k:]
	return le.Uint64(b[:])
}

// fuzzMem is guest RAM that can be given back, as Balloon and Mem ask.
type fuzzMem struct{ testMem }

func (m fuzzMem) Contains(addr, n uint64) bool { _, ok := m.Slice(addr, n); return ok }
func (m fuzzMem) Discard(addr, n uint64) bool {
	b, ok := m.Slice(addr, n)
	clear(b)
	return ok
}

// fuzzDevices makes each kind of device, with something at the host's end
// of it that takes and gives data, and returns what stops that.
var fuzzDevices = []func() (dev Device, host func(p *program), stop func()){
	func() (Device, func(*program), func()) {
		return &Blk{File: newMemFile(1 << 16), Sectors: 128, Flush: true, Discard: true, Serial: "s", Workers: 2, Queues: 2}, nil, nil
	},
	func() (Device, func(*program), func()) {
		n := &Net{Recv: func(frame []byte, off Offload) {}, Backlog: 1 << 16}
		return n, func(p *program) {
			f := GetFrame(int(p.take(2)))
			n.DeliverWith(f, Offload{NeedsCsum: p.take(1)&1 != 0, Start: uint16(p.take(2)), Offset: uint16(p.take(2))})
		}, nil
	},
	func() (Device, func(*program), func()) {
		n := &Net{RecvParts: func(parts [][]byte, off Offload) {
			for _, p := range parts {
				io.Discard.Write(p)
			}
		}}
		return n, func(p *program) { n.Deliver(GetFrame(int(p.take(2)))) }, nil
	},
	func() (Device, func(*program), func()) {
		con := &Console{Ports: []Port{{Name: "out", Out: io.Discard}, {Name: "in", In: strings.NewReader(strings.Repeat("x", 100000))}}}
		return con, func(*program) { con.Connected("in") }, nil
	},
	func() (Device, func(*program), func()) {
		v := &Vsock{CID: guestCID}
		l, _ := v.Listen(7)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					io.CopyN(c, c, 1<<20)
					c.Close()
				}()
			}
		}()
		return v, func(p *program) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()
			if c, err := v.Dial(ctx, uint32(p.take(1))); err == nil {
				c.Close()
			}
		}, func() { l.Close() }
	},
	func() (Device, func(*program), func()) {
		return &Fs{Tag: "t", Workers: 2, RequestQueues: 2, Handler: fsHandlerFunc(func(req []byte, reply [][]byte) uint32 {
			n := uint32(0)
			for _, b := range reply {
				n += uint32(copy(b, req))
			}
			return n
		})}, nil, nil
	},
	func() (Device, func(*program), func()) { return &Balloon{}, nil, nil },
	func() (Device, func(*program), func()) {
		m := NewMem(0x40000, 0x40000, 0x1000)
		return m, func(p *program) { m.SetRequested(p.take(3)) }, nil
	},
	func() (Device, func(*program), func()) { return &Pmem{Start: 1 << 32, Size: 1 << 21}, nil, nil },
}

// FuzzDevice sets a device up as a driver does, and then has the guest do
// as the input says. Whatever that is, the device may not crash, reach
// past the guest's memory or its disk, nor fail to end.
func FuzzDevice(f *testing.F) {
	for kind := range fuzzDevices {
		// Requests with one buffer each way, kicked; then garbage.
		seed := []byte{byte(kind)}
		for q := range byte(4) {
			seed = append(seed, 1, q, 0, 0x00, 0x80, 0x40, 0, 1, 1, q, 1, 0x00, 0x90, 0x00, 1, 2, 2, q, 1, 0)
		}
		f.Add(seed)
		f.Add(append(slices.Clone(seed), 3, 0x14, 0, 1, 0, 0, 0, 0, 5, 9, 9, 9, 9, 9, 2, 0, 0xff, 0xff, 4, 0x04, 0, 2, 0, 0))
	}
	// A vsock connection request to port 7, and its data.
	req := []byte{4, 0, 0x00, 0x80, 44}
	h := vsockHeader{srcCID: guestCID, dstCID: vsockHostCID, srcPort: 9, dstPort: 7, typ: vsockTypeStream, op: vsockOpRequest, bufAlloc: 1 << 16}
	hdr := make([]byte, vsockHeaderLen)
	h.put(hdr)
	req = append(append(req, hdr...), 1, vsockTxQueue, 0, 0x00, 0x80, 44, 0, 0, 2, vsockTxQueue, 1, 0)
	f.Add(req)

	f.Fuzz(func(t *testing.T, in []byte) {
		if len(in) == 0 || len(in) > 4096 {
			return
		}
		p := program(in)
		dev, host, stop := fuzzDevices[p.take(1)%uint64(len(fuzzDevices))]()
		d := newDriverOpts(t, dev, func(m testMem) Memory { return fuzzMem{m} }, len(in)%2 == 0)
		poke := func(at uint64, b []byte) {
			d.tr.lock() // the race detector's sake: a guest takes no lock
			defer d.tr.unlock()
			copy(d.mem[at%uint64(len(d.mem)):], b)
		}
		for len(p) > 0 {
			switch p.take(1) % 8 {
			case 0: // memory
				at := p.take(2)
				n := min(int(p.take(1)), len(p))
				poke(at, p[:n])
				p = p[n:]
			case 1: // a descriptor
				q := d.queues[int(p.take(1))%dev.NumQueues()]
				i := p.take(1) % uint64(q.size)
				var e [16]byte
				le.PutUint64(e[0:], p.take(2))
				le.PutUint32(e[8:], uint32(p.take(2)))
				le.PutUint16(e[12:], uint16(p.take(1)&3))
				le.PutUint16(e[14:], uint16(p.take(1)))
				poke(q.desc+16*i, e[:])
			case 2: // chains offered, and a kick
				d.offer(int(p.take(1))%dev.NumQueues(), uint16(p.take(2)))
			case 3: // a register of BAR 0's
				at, n := p.take(2), 1<<(p.take(1)%4)
				d.pci.Write(at, n, p.take(4))
				d.pci.Read(at, n)
			case 4: // configuration space
				at, n := int(p.take(2)%PCIConfigSize), 1<<(p.take(1)%3)
				d.pci.ConfigWrite(at&^(n-1), n, uint32(p.take(2)))
				d.pci.ConfigRead(at&^(n-1), n)
			case 5:
				if host != nil {
					host(&p)
				}
			case 6: // a ring's index and address, as a driver sets them
				d.pci.Write(commonQueueSel, 2, p.take(1))
				d.pci.Write(commonQueueSize, 2, p.take(2))
				d.pci.Write([]uint64{commonQueueDesc, commonQueueDriver, commonQueueDevice}[p.take(1)%3], 8, p.take(8))
				d.pci.Write(commonQueueEnable, 2, 1)
			case 7:
				d.pci.Write(barNotify+4*(p.take(1)%16), 2, 0)
			}
		}
		returnsIn(t, 20*time.Second, "the drain", func() {
			if dr, ok := dev.(interface{ Drain(context.Context) bool }); ok && !dr.Drain(context.Background()) {
				t.Error("not drained")
			}
			d.tr.Close()
		})
		if stop != nil {
			stop()
		}
	})
}

// FuzzQueue reads a queue whose rings and memory are the input, and returns
// each chain: every buffer must lie in memory, and no more chains be out
// than the queue has room for.
func FuzzQueue(f *testing.F) {
	f.Add(uint16(16), uint64(0), uint64(256), uint64(512), true, make([]byte, 1024))
	f.Add(uint16(3), uint64(8), uint64(0), uint64(0), false, []byte{0, 0, 9, 0, 1, 0, 2, 0, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 1, 0, 1, 0})
	f.Add(uint16(256), ^uint64(15), ^uint64(3), ^uint64(0), true, make([]byte, 64))
	f.Fuzz(func(t *testing.T, size uint16, desc, avail, used uint64, eventIdx bool, in []byte) {
		mem := testMem(append(make([]byte, 0, len(in)+16), in...))
		q := &Queue{Size: uint32(size), Ready: true, Desc: desc, Avail: avail, Used: used, eventIdx: eventIdx}
		if !q.ready() {
			return
		}
		var out []uint16
		for range 1000 {
			var head uint16
			if len(out)%2 == 0 {
				c, ok, err := q.Pop(mem)
				if !ok {
					break
				}
				if err == nil && len(c.Buffers) > int(size) {
					t.Fatalf("a chain of %d buffers in a queue of %d", len(c.Buffers), size)
				}
				head = c.Head
			} else {
				h, ranges, ok, err := q.PopRanges(mem)
				if !ok {
					break
				}
				for _, r := range ranges {
					if _, in := mem.Slice(r.Addr, uint64(r.Len)); !in && err == nil {
						t.Fatalf("a range at %#x of %d bytes is not in memory", r.Addr, r.Len)
					}
				}
				head = h
			}
			if out = append(out, head); len(out) > int(size) {
				t.Fatalf("%d chains are out of a queue of %d", len(out), size)
			}
			if in[0]%3 == 0 { // now and then some go back
				q.Push(mem, out[0], 1)
				q.needInterrupt(mem)
				out = out[1:]
			}
		}
	})
}
