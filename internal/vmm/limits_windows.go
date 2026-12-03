//go:build windows

package vmm

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// guestLimiter asks init to change the limits on the container's processes
// over the control port, one request at a time, as guestFreezer asks it to
// freeze them.
type guestLimiter struct {
	listening func() bool
	send      func(guestspec.Control) bool
	mu        sync.Mutex
	seq       uint64
	replies   chan *guestspec.NewLimits
}

func newGuestLimiter(proxy *SignalProxy) *guestLimiter {
	return &guestLimiter{listening: proxy.listening, send: proxy.queue.send, replies: make(chan *guestspec.NewLimits, 1)}
}

// deliver is eventWriter's onLimits.
func (g *guestLimiter) deliver(l *guestspec.NewLimits) {
	select {
	case g.replies <- l:
	default:
	}
}

// LimitsWait bounds how long the host waits for init's answer, which a
// freeze under way holds up.
const LimitsWait = FreezeWait

// set replaces the limits with l, and returns once init says it has.
func (g *guestLimiter) set(l guestspec.Limits) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.listening() {
		return ErrNotRunning
	}
	select {
	case <-g.replies:
	default:
	}
	g.seq++
	if !g.send(guestspec.Control{Limits: &guestspec.NewLimits{Seq: g.seq, Limits: l}}) {
		return ErrNotRunning
	}
	timer := time.NewTimer(LimitsWait)
	defer timer.Stop()
	for {
		select {
		case r := <-g.replies:
			if r.Seq != g.seq {
				continue
			}
			if r.Error != "" {
				return errors.New(r.Error)
			}
			return nil
		case <-timer.C:
			return fmt.Errorf("init did not answer within %v", LimitsWait)
		}
	}
}

// UpdateResources changes the container's resources as r says, and records
// them. A running container's limits change at once, and the record once
// init has changed them. What its VM has, memory and vCPUs, cannot change
// while it runs, and asking for it changes nothing. A created container is
// booted again, ready to start, before UpdateResources returns.
func (s *Supervisor) UpdateResources(r container.Resources) container.Reply {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	s.mu.Lock()
	status, b := s.state.Status, s.cur
	if status == container.Creating {
		s.mu.Unlock()
		return container.Reply{Error: "the container is still being created; try again"}
	}
	if status == container.Running && b != nil && b.vm != nil {
		h, old := b.vm, s.rec.Config
		s.mu.Unlock()
		if err := r.CheckRunning(old, h.cpus); err != nil {
			return container.Reply{Error: err.Error()}
		}
		if err := h.limiter.set(old.With(r).Limits(h.cpus)); err != nil {
			return container.Reply{Error: fmt.Sprintf("limiting the container: %v", err)}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		// Its restart policy may have changed meanwhile.
		if err := s.recordResources(r); err != nil {
			go h.limiter.set(old.Limits(h.cpus))
			return container.Reply{Error: err.Error()}
		}
		return container.Reply{OK: true, Status: s.state.Status}
	}
	if status == container.Running {
		s.mu.Unlock()
		return container.Reply{Error: "the container is being created or stopped; try again"}
	}
	cfg := s.rec.Config.With(r)
	err := CheckDevices(cfg, len(cfg.Volumes))
	if err == nil {
		err = s.recordResources(r)
	}
	if err != nil {
		s.mu.Unlock()
		return container.Reply{Error: err.Error()}
	}
	if status != container.Created || b == nil || b.parked != nil {
		s.mu.Unlock()
		return s.reply()
	}
	return s.bootAgain(b)
}

// recordResources records the container's configuration with r. s.mu is
// held.
func (s *Supervisor) recordResources(r container.Resources) error {
	cfg := s.rec.Config.With(r)
	if err := s.lock.WriteConfig(cfg); err != nil {
		return err
	}
	s.rec.Config = cfg
	return nil
}
