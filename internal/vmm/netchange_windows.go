//go:build windows

package vmm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// guestNetworker asks init to change the container's networks over the
// control port, one request at a time, as guestLimiter asks it to change
// its limits.
type guestNetworker struct {
	listening func() bool
	send      func(guestspec.Control) bool
	mu        sync.Mutex
	seq       uint64
	replies   chan *guestspec.NetworkChange
}

func newGuestNetworker(proxy *SignalProxy) *guestNetworker {
	return &guestNetworker{listening: proxy.listening, send: proxy.queue.send, replies: make(chan *guestspec.NetworkChange, 1)}
}

// deliver is eventWriter's onNetwork.
func (g *guestNetworker) deliver(c *guestspec.NetworkChange) {
	select {
	case g.replies <- c:
	default:
	}
}

// NetworkWait bounds how long the host waits for init to change the
// container's networks: a device takes a few milliseconds to come up, or
// seconds on a guest whose vCPUs the host is short of.
const NetworkWait = 20 * time.Second

// ask is a networkAsker: it sends c, numbered, and returns init's answer.
func (g *guestNetworker) ask(ctx context.Context, c *guestspec.NetworkChange) (*guestspec.NetworkChange, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.listening() {
		return nil, ErrNotRunning
	}
	select {
	case <-g.replies:
	default:
	}
	g.seq++
	c.Seq = g.seq
	if !g.send(guestspec.Control{Network: c}) {
		return nil, ErrNotRunning
	}
	timer := time.NewTimer(NetworkWait)
	defer timer.Stop()
	for {
		select {
		case r := <-g.replies:
			if r.Seq == g.seq {
				return r, nil
			}
		case <-timer.C:
			return nil, fmt.Errorf("init did not answer within %v", NetworkWait)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// networksLive connects the running container to a network, or
// disconnects it, as req says, through its VM h, then records the change;
// old is its configuration before. Should the record fail, the change is
// undone.
func (s *Supervisor) networksLive(req container.Request, h *vmHandles, old *container.Config) container.Reply {
	var cfg *container.Config
	var err error
	name := req.DisconnectName
	if req.Connect != nil {
		cfg, err = old.Connect(*req.Connect)
	} else {
		if name == "" {
			name = req.Disconnect
		}
		cfg, err = old.Disconnect(req.Disconnect, name)
	}
	if err == nil {
		err = CheckDevices(cfg, len(cfg.Volumes))
	}
	if err != nil {
		return container.Reply{Error: err.Error()}
	}
	start := time.Now()
	apply := func(connect *container.Attachment, id, name string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*NetworkWait)
		defer cancel()
		if connect != nil {
			return h.network.connect(ctx, *connect, h.probe, h.networker.ask)
		}
		return h.network.disconnect(ctx, id, name, h.probe, h.networker.ask)
	}
	if err := apply(req.Connect, req.Disconnect, name); err != nil {
		if errors.Is(err, errNoLiveNetworks) {
			err = fmt.Errorf("%w: %v", container.ErrNetworksRunning, err)
		}
		return container.Reply{Error: err.Error()}
	}
	h.logf("networks changed in %d ms", time.Since(start).Milliseconds())
	ports := h.network.published()
	s.mu.Lock()
	err = s.lock.WriteConfig(cfg)
	if err == nil {
		s.rec.Config = cfg
	}
	s.mu.Unlock()
	if err != nil {
		go func() {
			var undo error
			if req.Connect != nil {
				undo = apply(nil, req.Connect.Network, req.Connect.Name)
			} else {
				for _, a := range old.Networks {
					if a.Network == req.Disconnect {
						undo = apply(&a, "", "")
					}
				}
			}
			if undo != nil {
				h.logf("undoing a network change not recorded: %v", undo)
			}
		}()
		return container.Reply{Error: err.Error()}
	}
	// The ports as now bound, for runwhp port and docker port.
	s.change(func(st *container.State) { st.Ports = ports })
	s.persist()
	return s.reply()
}
