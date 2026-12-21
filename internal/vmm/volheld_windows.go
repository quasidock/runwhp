//go:build windows

package vmm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volume"
	"github.com/quasidock/runwhp/internal/winpipe"
)

// A running container whose VM has a volume's disk serves the volume to
// other containers that need it, as a volume's own server would: its guest
// serves the file system (guestspec.HeldVolumePort), and its runwhp the
// volume's pipe, until the guest stops. The containers it serves cache
// nothing past an open: the container's own processes change the files
// beside them, and nothing tells them.

// guestVolumes asks init to serve a volume over the control port, one
// request at a time, as guestNetworker asks it to change the networks.
type guestVolumes struct {
	listening func() bool
	send      func(guestspec.Control) bool
	mu        sync.Mutex
	seq       uint64
	replies   chan *guestspec.ServeHeld
}

func newGuestVolumes(proxy *SignalProxy) *guestVolumes {
	return &guestVolumes{listening: proxy.listening, send: proxy.queue.send, replies: make(chan *guestspec.ServeHeld, 1)}
}

// deliver is eventWriter's onServeVolume.
func (g *guestVolumes) deliver(r *guestspec.ServeHeld) {
	select {
	case g.replies <- r:
	default:
	}
}

// serveWait bounds how long the host waits for init to serve a volume.
const serveWait = 20 * time.Second

// serve has init serve volume i, and returns once it does.
func (g *guestVolumes) serve(ctx context.Context, i int) error {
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
	if !g.send(guestspec.Control{ServeVolume: &guestspec.ServeHeld{Seq: g.seq, Index: i}}) {
		return ErrNotRunning
	}
	timer := time.NewTimer(serveWait)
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
			return fmt.Errorf("init did not answer within %v", serveWait)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// heldServing is a volume a container's guest serves, and its pipe.
type heldServing struct {
	relay *volumeRelay
	l     net.Listener
	lock  io.Closer // the volume's server lock
}

func (hs *heldServing) close() {
	hs.l.Close()
	hs.relay.closeClients()
	hs.lock.Close()
}

// serveVolume answers OpServeVolume.
func (s *Supervisor) serveVolume(req container.Request) container.Reply {
	b := s.current()
	if b == nil {
		return container.Reply{Error: ErrNotRunning.Error()}
	}
	b.serveMu.Lock()
	defer b.serveMu.Unlock()
	s.mu.Lock()
	h, status := b.vm, s.state.Status
	_, served := b.served[strings.ToLower(req.Volume)]
	s.mu.Unlock()
	if h == nil || status != container.Running {
		return container.Reply{Error: ErrNotRunning.Error()}
	}
	if served {
		return container.Reply{OK: true}
	}
	if h.joined != nil || h.volumes == nil {
		return container.Reply{Error: fmt.Sprintf("container %s runs in another's guest, and cannot serve volume %s", s.rec.Short(), req.Volume)}
	}
	index := -1
	for i, u := range s.rec.Config.Volumes {
		if strings.EqualFold(u.Name, req.Volume) && u.Root == "" && !u.Exclusive {
			index = i
		}
	}
	direct := false
	for _, d := range h.directVolumes {
		direct = direct || strings.EqualFold(d, req.Volume)
	}
	if index < 0 || !direct {
		return container.Reply{Error: fmt.Sprintf("container %s does not have volume %s's disk", s.rec.Short(), req.Volume)}
	}
	v, err := volume.Open(s.root).Get(req.Volume)
	if err != nil {
		return container.Reply{Error: err.Error()}
	}
	lock, err := v.LockServer()
	if err != nil {
		return container.Reply{Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), serveWait)
	err = h.volumes.serve(ctx, index)
	cancel()
	if err != nil {
		lock.Close()
		return container.Reply{Error: fmt.Sprintf("serving volume %s: %v", v.Name, err)}
	}
	sddl, err := container.PipeSecurity()
	if err != nil {
		lock.Close()
		return container.Reply{Error: err.Error()}
	}
	l, err := winpipe.Listen(v.PipeName(), sddl, 256<<10)
	if err != nil {
		lock.Close()
		return container.Reply{Error: fmt.Sprintf("serving volume %s: %v", v.Name, err)}
	}
	logf := func(format string, a ...any) { b.proxy.logf("volume %s: "+format, append([]any{v.Name}, a...)...) }
	relay := newVolumeRelay(func(ctx context.Context) (io.ReadWriteCloser, error) {
		return h.vsock.Dial(ctx, guestspec.HeldVolumePort(index))
	}, logf, s.rec.Config.Debug)
	relay.holder = cmpName(s.rec)
	go relay.accept(l)
	s.mu.Lock()
	if b.vm == nil {
		// The guest stopped meanwhile.
		s.mu.Unlock()
		l.Close()
		lock.Close()
		return container.Reply{Error: ErrNotRunning.Error()}
	}
	if b.served == nil {
		b.served = map[string]*heldServing{}
	}
	b.served[strings.ToLower(v.Name)] = &heldServing{relay: relay, l: l, lock: lock}
	s.mu.Unlock()
	logf("serving it to other containers, as this container has its disk")
	return container.Reply{OK: true}
}

// unserveVolumes stops serving boot b's volumes, as its guest has stopped.
func (s *Supervisor) unserveVolumes(b *vmBoot) {
	s.mu.Lock()
	served := b.served
	b.served = nil
	s.mu.Unlock()
	for _, hs := range served {
		hs.close()
	}
}

// cmpName is the container's name, or its short ID.
func cmpName(c *container.Container) string {
	if c.Name != "" {
		return c.Name
	}
	return c.Short()
}
