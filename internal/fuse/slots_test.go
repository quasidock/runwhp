package fuse

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// guestMem is guest memory from slotsBase on.
type guestMem []byte

const slotsBase = 1 << 20

func (m guestMem) Slice(addr, n uint64) ([]byte, bool) {
	if addr < slotsBase || addr-slotsBase > uint64(len(m)) || n > uint64(len(m))-(addr-slotsBase) {
		return nil, false
	}
	return m[addr-slotsBase:][:n:n], true
}

func (m guestMem) slot(n int) Slot { return Slot(m[n*SlotSize:][:SlotSize]) }

// evenSlowFS says that even nodes are slow to reach.
type evenSlowFS struct{ fakeFS }

func (*evenSlowFS) Slow(node uint64) bool { return node%2 == 0 }

// A request in a slot is answered there, or, if it may take long, on the
// session's stream.
func TestSlots(t *testing.T) {
	guest, host := net.Pipe()
	defer guest.Close()
	fs := &evenSlowFS{fakeFS{lookup: func(_ uint64, name string) (Entry, error) {
		return Entry{Node: 5, Attr: Attr{Ino: 5, Size: uint64(len(name))}}, nil
	}}}
	x := NewStreamServer(host, &Server{FS: fs})
	served := make(chan error, 1)
	go func() { served <- x.Serve(nil, nil) }()
	mem := make(guestMem, 2*SlotSize)
	slots := &Slots{Base: slotsBase, Sessions: []SlotSession{x, x}}
	ring := func(n int, req []byte) (uint32, []byte) {
		copy(mem.slot(n).Room(), req)
		mem.slot(n).Fill(len(req))
		slots.Ring(mem, uint32(n))
		return mem.slot(n).Answer()
	}
	for n := range 2 {
		how, b := ring(n, request(opLookup, 1, "four"))
		if how != SlotAnswered || len(b) < outHeaderLen+128 || le.Uint64(b[8:]) != 42 || le.Uint64(b[outHeaderLen+48:]) != 4 {
			t.Errorf("slot %d: answered %d, % x", n, how, b)
		}
	}
	if how, b := ring(0, request(opForget, 1, uint64(1))); how != SlotAnswered || len(b) != 0 {
		t.Errorf("a request without an answer: %d, % x", how, b)
	}
	if how, _ := ring(0, request(opLookup, 2, "slow")); how != SlotLater {
		t.Errorf("a slow request: %d", how)
	}
	var buf []byte
	guest.SetReadDeadline(time.Now().Add(10 * time.Second))
	if b, _, err := readFrame(guest, &buf); err != nil || le.Uint64(b[8:]) != 42 || le.Uint64(b[outHeaderLen:]) != 5 {
		t.Errorf("on the stream: % x, %v", b, err)
	}
	// Those the host does not take are left as they were.
	slots.Ring(mem, 2)
	slots.Sessions = slots.Sessions[:1]
	if how, _ := ring(1, request(opLookup, 1, "x")); how != 0 {
		t.Errorf("a slot of no session: %d", how)
	}
	for _, n := range []int{0, inHeaderLen - 1, MaxFrame + 1} {
		mem.slot(0).Fill(n)
		slots.Ring(mem, 0)
		if how, _ := mem.slot(0).Answer(); how != 0 {
			t.Errorf("a request of %d bytes: %d", n, how)
		}
	}
	// Framed is the request, as the stream takes it.
	req := request(opGetattr, 1)
	copy(mem.slot(0).Room(), req)
	if f := mem.slot(0).Framed(len(req)); !bytes.Equal(f[frameHeaderLen:], req) {
		t.Errorf("framed % x, want % x", f[frameHeaderLen:], req)
	}

	guest.Close()
	if err := <-served; err != nil {
		t.Error(err)
	}
	if how, b := ring(0, request(opLookup, 2, "slow")); how != SlotAnswered || int32(le.Uint32(b[4:])) != -int32(EIO) {
		t.Errorf("a slow request after the stream's end: %d, % x", how, b)
	}
}

// FuzzSlots rings with anything in the slots' memory: the host writes no
// further than the slot, and answers only what is a request.
func FuzzSlots(f *testing.F) {
	for _, r := range seedRequests() {
		f.Add(r, uint32(len(r)), uint32(0))
	}
	f.Add([]byte{}, ^uint32(0), ^uint32(0))
	mem := make(guestMem, 3*SlotSize)
	untouched := bytes.Repeat([]byte{0xa5}, SlotSize)
	f.Fuzz(func(t *testing.T, msg []byte, size, n uint32) {
		fs := newFuzzFS()
		fs.aborted = true
		conn := newFuzzConn(nil)
		x := NewStreamServer(conn, &Server{FS: fs, FreeBSD: size%2 == 1, Logf: func(string, ...any) {}})
		slots := &Slots{Base: slotsBase + SlotSize, Sessions: []SlotSession{x}}
		for _, i := range []int{0, 2} {
			copy(mem.slot(i), untouched)
		}
		copy(mem.slot(1).Room(), msg)
		mem.slot(1).Fill(int(size))
		if size%3 == 0 {
			n %= 2
		}
		slots.Ring(mem, n)
		how, answer := mem.slot(1).Answer()
		if (how != 0) != (n == 0 && size >= inHeaderLen && size <= MaxFrame) {
			t.Errorf("a request of %d bytes in slot %d was answered %d", size, n, how)
		}
		if len(answer) != 0 && (len(answer) < outHeaderLen || int(le.Uint32(answer)) != len(answer)) {
			t.Errorf("an answer of %d bytes says %d", len(answer), le.Uint32(answer))
		}
		x.slow.Wait()
		for _, i := range []int{0, 2} {
			if !bytes.Equal(mem.slot(i), untouched) {
				t.Errorf("slot %d was written to", i)
			}
		}
	})
}
