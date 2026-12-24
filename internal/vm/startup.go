package vm

import (
	"sync"
	"time"
)

// A vCPU but the first waits for the guest to start it, with the INIT and
// start-up interrupts (SIPI) of the x86 multiprocessor protocol. FreeBSD
// gives each 5 s, spinning, and panics if it has not begun by then. Linux
// gives each 10 s, and goes on without it, so that one that begins later runs
// on the stack of another, and the guest crashes, or hangs for good. On a
// host whose processors are all busy, a vCPU's thread may get one later than
// that. So the interrupts exit to runwhp, which passes them on, and lets the
// vCPU that sent them go on once the other has begun: the guest's seconds
// begin only then.

// Kinds of interrupt an ICR asks for, which are WHV_INTERRUPT_TYPE's too.
const (
	icrInit = 5
	icrSipi = 6
)

// icr is what a guest wrote to a local APIC's interrupt command register, in
// xAPIC mode, to send an interrupt to other vCPUs.
type icr uint64

func (c icr) kind() uint32   { return uint32(c>>8) & 7 }
func (c icr) vector() uint32 { return uint32(c) & 0xff }

// deassert reports whether an INIT is the end of one, which processors since
// the Pentium 4 ignore.
func (c icr) deassert() bool { return c.kind() == icrInit && c>>14&3 == 2 }

// names reports whether the interrupt is sent to the vCPU index, whose APIC
// ID is the same, by the vCPU from.
func (c icr) names(index, from uint32) bool {
	switch c >> 18 & 3 {
	case 1:
		return index == from
	case 2:
		return true
	case 3:
		return index != from
	}
	to := uint32(c >> 56)
	if c>>11&1 != 0 { // logical, in the flat model
		return index < 8 && to>>index&1 != 0
	}
	return to == index || to == 0xff
}

// starter starts vCPUs as the guest asks. The zero value has none.
type starter struct {
	mu sync.Mutex
	// waiting are the vCPUs that wait for a SIPI, by their index: a SIPI
	// to another does nothing.
	waiting []bool
	send    func(kind, index, vector uint32) error
	// did counts what a vCPU has done that the hypervisor has a hand in, such
	// as CPUID, which a kernel's first steps on a processor are full of. How
	// long it has run would not do: WHP counts there what the host asks of
	// it too, and brings that up to date only now and then.
	did func(index uint32) (uint64, error)
	// hold, if set, is called for each vCPU that has begun, before the one
	// that started it goes on.
	hold func()
}

func newStarter(cpus int, send func(kind, index, vector uint32) error, did func(index uint32) (uint64, error), hold func()) *starter {
	s := &starter{waiting: make([]bool, cpus), send: send, did: did, hold: hold}
	for i := 1; i < cpus; i++ {
		s.waiting[i] = true
	}
	return s
}

// interrupt passes on an INIT or SIPI that the vCPU from sent, and returns
// once the vCPUs it started have begun, or stop is closed.
func (s *starter) interrupt(from uint32, c icr, stop <-chan struct{}) error {
	started, err := s.pass(from, c)
	for _, vp := range started {
		// It has soon, unless the host is busy: a try takes about 1 us.
		for tries := 0; !s.began(vp); tries++ {
			if tries < 1000 {
				continue
			}
			select {
			case <-stop:
				return err
			case <-time.After(time.Millisecond):
			}
		}
		if s.hold != nil {
			s.hold()
		}
	}
	return err
}

// startedCPU is a vCPU just started, and what it had done by then.
type startedCPU struct {
	index uint32
	did   uint64
}

// began reports whether a vCPU has begun since it was started, or that this
// cannot be told.
func (s *starter) began(vp startedCPU) bool {
	did, err := s.did(vp.index)
	return err != nil || did != vp.did
}

func (s *starter) pass(from uint32, c icr) (started []startedCPU, err error) {
	if c.deassert() {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.waiting {
		index := uint32(i)
		if !c.names(index, from) {
			continue
		}
		switch c.kind() {
		case icrInit:
			if s.waiting[i] {
				continue // it is as an INIT leaves it
			}
			if err := s.send(icrInit, index, 0); err != nil {
				return started, err
			}
			s.waiting[i] = true
		case icrSipi:
			if !s.waiting[i] {
				continue
			}
			did, _ := s.did(index)
			if err := s.send(icrSipi, index, c.vector()); err != nil {
				return started, err
			}
			s.waiting[i] = false
			started = append(started, startedCPU{index, did})
		}
	}
	return started, nil
}
