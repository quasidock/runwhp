package main

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// The slots of package fuse: a request of the kernel's is read into one, and
// answered there by the host while the processor that rings for it waits,
// rather than sent over the control link, which wakes a thread at each step.

const (
	// slotSpin is how long the thread that passes requests on looks for the
	// next before it sleeps: waking it takes longer than most requests.
	slotSpin = 200 * time.Microsecond
	// slotLate is how long it may be at one before another looks after those
	// that wait.
	slotLate = time.Millisecond
)

// outl writes v to an I/O port, for a thread that has opened /dev/io.
func outl(port uint16, v uint32)

// numberedSlot is a slot and what to ring for it with.
type numberedSlot struct {
	fuse.Slot
	n int
}

// slotsOf are the slots of the session with the stream named, or none if
// there is no way to them.
func slotsOf(s *guestspec.Slots, stream string) []numberedSlot {
	if s == nil {
		return nil
	}
	all, err := mapSlots(s)
	if err != nil {
		return nil // which was logged
	}
	var slots []numberedSlot
	for i, of := range s.Of {
		if of == stream {
			slots = append(slots, numberedSlot{all[i], i})
		}
	}
	return slots
}

var slotMemory []fuse.Slot

// mapSlots maps the slots' memory, once.
func mapSlots(s *guestspec.Slots) (_ []fuse.Slot, err error) {
	if slotMemory != nil {
		return slotMemory, nil
	}
	defer func() {
		if err != nil {
			logf("the host's files go over the control link: %v", err)
		}
	}()
	fd, err := unix.Open("/dev/mem", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening /dev/mem: %w", err)
	}
	defer unix.Close(fd)
	b, err := syscall.Mmap(fd, int64(s.At), len(s.Of)*fuse.SlotSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mapping the memory shared with the host: %w", err)
	}
	slotMemory = make([]fuse.Slot, len(s.Of))
	for i := range slotMemory {
		slotMemory[i] = b[i*fuse.SlotSize : (i+1)*fuse.SlotSize]
	}
	return slotMemory, nil
}

// slotPump passes a session's requests on through slots, each with a thread
// of its own. The first does so alone, as most programs ask for one thing at
// a time and the kernel would wake another thread for each request if more
// than one waited; the others help while there is more to do.
type slotPump struct {
	p     *pump
	slots []numberedSlot
	more  chan struct{} // there is, for a helper

	since atomic.Int64 // when the first began the request it is at, or 0
	last  atomic.Int64 // and when it began the last
	awake chan struct{}
}

func (p *pump) throughSlots(slots []numberedSlot) {
	s := &slotPump{p: p, slots: slots, more: make(chan struct{}, len(slots)), awake: make(chan struct{}, 1)}
	go s.first()
	for n := 1; n < len(slots); n++ {
		go s.help(n)
	}
	if len(slots) > 1 {
		go s.watch()
	}
}

// ports has the calling goroutine keep its thread, which may use I/O ports
// from then on.
func ports() error {
	runtime.LockOSThread()
	if _, err := unix.Open("/dev/io", unix.O_RDWR|unix.O_CLOEXEC, 0); err != nil {
		return fmt.Errorf("opening /dev/io: %w", err)
	}
	return nil
}

func (s *slotPump) first() {
	if err := ports(); err != nil {
		logf("%s: over the control link: %v", s.p.name, err)
		s.p.requests()
		return
	}
	defer unix.Shutdown(s.p.conn, unix.SHUT_WR) // the host's server ends
	for {
		for until := time.Now().Add(slotSpin); !s.p.pending() && time.Now().Before(until); {
		}
		size, ok := s.p.kernelNext(s.slots[0].Room())
		if !ok {
			return // and the helpers sleep on, until the machine ends
		}
		now := time.Now().UnixNano()
		s.since.Store(now)
		if now-s.last.Swap(now) > int64(slotLate) {
			select {
			case s.awake <- struct{}{}:
			default:
			}
		}
		if len(s.slots) > 1 && s.p.pending() {
			s.call()
		}
		s.pass(0, size)
		s.since.Store(0)
	}
}

// call has a helper look, if one is free.
func (s *slotPump) call() {
	select {
	case s.more <- struct{}{}:
	default:
	}
}

func (s *slotPump) help(n int) {
	if err := ports(); err != nil {
		debugf("%s: a helper fewer: %v", s.p.name, err)
		return
	}
	for range s.more {
		for {
			size, err := unix.Read(s.p.dev, s.slots[n].Room())
			if err != nil || size == 0 {
				break // there is no more
			}
			if s.p.pending() {
				s.call()
			}
			s.pass(n, size)
		}
	}
}

// watch calls a helper when the first has been long at one request and
// others wait, for as long as requests come.
func (s *slotPump) watch() {
	for range s.awake {
		for time.Now().UnixNano()-s.last.Load() < int64(20*slotLate) || s.since.Load() != 0 {
			time.Sleep(slotLate)
			if at := s.since.Load(); at != 0 && time.Now().UnixNano()-at > int64(slotLate) && s.p.pending() {
				s.call()
			}
		}
	}
}

// pass has the host answer the request of size bytes in slot n. What it does
// not answer there comes on the stream.
func (s *slotPump) pass(n, size int) {
	p, slot := s.p, s.slots[n]
	if !p.expect(slot.Room()[:size]) {
		return
	}
	slot.Fill(size)
	outl(guestspec.DoorbellPort, uint32(slot.n))
	switch how, answer := slot.Answer(); how {
	case fuse.SlotAnswered:
		if len(answer) > 0 {
			p.answer(answer)
		}
	case fuse.SlotLater:
	default:
		if err := p.send(slot.Framed(size)); err != nil {
			logf("%s: sending a request: %v", p.name, err)
			p.fail()
		}
	}
}

// pending reports whether the kernel has a request to read, or no more.
func (p *pump) pending() bool {
	n, _ := unix.Poll([]unix.PollFd{{Fd: int32(p.dev), Events: unix.POLLIN}}, 0)
	return n > 0
}

// kernelNext reads the kernel's next request into b, or returns false once the
// file system is unmounted.
func (p *pump) kernelNext(b []byte) (int, bool) {
	for {
		n, err := unix.Read(p.dev, b)
		if errors.Is(err, unix.EAGAIN) {
			unix.Poll([]unix.PollFd{{Fd: int32(p.dev), Events: unix.POLLIN}}, -1)
			continue
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			debugf("%s: unmounted: %v", p.name, err) // ENODEV
			return 0, false
		}
		return n, true
	}
}
