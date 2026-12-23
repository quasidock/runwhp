package vm

import (
	"sync"
	"time"
)

// A vCPU but the first waits for the guest to start it, with the INIT and
// start-up interrupts (SIPI) of the x86 multiprocessor protocol. FreeBSD
// gives each 5 s, spinning, and panics if it has not begun by then: on a host
// whose processors are all busy, a vCPU's thread may get one later than
// that. So with Plan.HoldStart the interrupts exit to runwhp, which passes
// them on, starts the vCPU's thread, and lets the vCPU that sent them go on
// once the other has run for so long: the guest's 5 s begin only then.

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
	// started are closed as the vCPUs are started the first time; nil for
	// the boot processor.
	started []chan struct{}
	send    func(kind, index, vector uint32) error
	// ran reports whether a vCPU has run for as long as it takes to begin.
	ran func(index uint32) bool
}

func newStarter(cpus int, send func(kind, index, vector uint32) error, ran func(index uint32) bool) *starter {
	s := &starter{waiting: make([]bool, cpus), started: make([]chan struct{}, cpus), send: send, ran: ran}
	for i := 1; i < cpus; i++ {
		s.waiting[i], s.started[i] = true, make(chan struct{})
	}
	return s
}

// interrupt passes on an INIT or SIPI that the vCPU from sent, and returns
// once the vCPUs it started for the first time have run, or stop is closed.
func (s *starter) interrupt(from uint32, c icr, stop <-chan struct{}) error {
	started, err := s.pass(from, c)
	for _, index := range started {
		// It has soon, unless the host is busy: a try takes about 1 us.
		for tries := 0; !s.ran(index); tries++ {
			if tries < 1000 {
				continue
			}
			select {
			case <-stop:
				return err
			case <-time.After(time.Millisecond):
			}
		}
	}
	return err
}

func (s *starter) pass(from uint32, c icr) (started []uint32, err error) {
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
			if err := s.send(icrSipi, index, c.vector()); err != nil {
				return started, err
			}
			s.waiting[i] = false
			if ch := s.started[i]; ch != nil {
				s.started[i] = nil
				close(ch)
				started = append(started, index)
			}
		}
	}
	return started, nil
}

// wait waits until vCPU index may run, and reports whether it may: false
// once stop is closed.
func (s *starter) wait(index uint32, stop <-chan struct{}) bool {
	s.mu.Lock()
	ch := s.started[index]
	s.mu.Unlock()
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	case <-stop:
		return false
	}
}
