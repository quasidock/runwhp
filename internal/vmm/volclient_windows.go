//go:build windows

package vmm

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/volume"
)

const (
	// heldBootWait bounds the wait for a holder that is booting.
	heldBootWait = 30 * time.Second
	// heldUnknownWait bounds the wait for a disk whose holder no
	// container's state names: a guest serving a stopped container's
	// files, say, or a volume's server stopping.
	heldUnknownWait = 3 * time.Second
)

// resolveHeld is called when the disk of v, which is not shared, is
// another's, and container cfg needs v too. If the holder runs, its guest
// serves v, and resolveHeld returns a connection to it. If the holder is
// created, v becomes served, the holder boots again onto v's server, and
// resolveHeld returns v, served, for cfg to reach through it. Or it returns
// why cfg cannot have v now. While the container is only being created, a
// running holder serves nothing: it may well have stopped by the time the
// container is started, as when Docker Compose replaces a service's
// container, and the container then has the disk to itself.
func resolveHeld(ctx context.Context, root string, v *volume.Volume, cfg *container.Config, creating bool, logf func(string, ...any)) (*volume.Volume, io.ReadWriteCloser, error) {
	store := volume.Open(root)
	start := time.Now()
	for {
		// Another container may have shared it meanwhile.
		cur, err := store.Get(v.Name)
		if err != nil {
			return nil, nil, err
		}
		if cur.ThroughServer() {
			return cur, nil, nil
		}
		// Or its holder serves it already.
		if !creating {
			if c, err := connectServed(ctx, cur, cfg.ID); err == nil {
				return cur, c, nil
			}
		}
		h := findHolder(root, v.Name, cfg.ID)
		switch decideHeld(h, creating) {
		case heldRefuse:
			if creating && !h.Exclusive {
				return nil, nil, &volume.InUseError{Name: v.Name, Holder: h.Name}
			}
			return nil, nil, &volume.InUseError{Name: v.Name, Holder: h.Name, Hint: "it needs the volume to itself"}
		case heldServe:
			actx, cancel := context.WithTimeout(ctx, volumeStart)
			rep, err := container.Ask(actx, root, h.ID, container.Request{Op: container.OpServeVolume, Volume: v.Name})
			cancel()
			if err == nil {
				err = container.ReplyError(rep)
			}
			if err == nil {
				c, err := connectServed(ctx, cur, cfg.ID)
				if err == nil {
					logf("volume %s: served by container %s, which has its disk", v.Name, h.Name)
					return cur, c, nil
				}
				logf("volume %s: connecting to container %s, which serves it: %v", v.Name, h.Name, err)
				break
			}
			if !strings.Contains(err.Error(), "does not know the request") {
				// It may be stopping: look again shortly.
				logf("volume %s: asking container %s to serve it: %v", v.Name, h.Name, err)
				break
			}
			// A runwhp from before serving: share the volume from its
			// next start.
			if _, err := store.SetShared(v.Name); err != nil {
				return nil, nil, err
			}
			logf("volume %s: shared from now on, as container %s holds it", v.Name, h.Name)
			return nil, nil, &volume.InUseError{Name: v.Name, Holder: h.Name,
				Hint: "the volume is shared from now on, so that containers can use it at once, from the next time " + h.Name + " starts: restart it, then try again"}
		case heldReprepare:
			// Served until its server, idle, stops: then the next
			// container alone on it has the disk again.
			if err := store.SetServed(v.Name, true); err != nil {
				return nil, nil, err
			}
			logf("volume %s: served while containers share it; booting created container %s again to share it", v.Name, h.Name)
			actx, cancel := context.WithTimeout(ctx, volumeStart)
			rep, err := container.Ask(actx, root, h.ID, container.Request{Op: container.OpReprepare})
			cancel()
			if err == nil {
				err = container.ReplyError(rep)
			}
			if err == nil {
				cur, err := store.Get(v.Name)
				return cur, nil, err
			}
			logf("volume %s: booting container %s again: %v", v.Name, h.Name, err)
		}
		limit := heldBootWait
		if !h.Found {
			limit = heldUnknownWait
		}
		if time.Since(start) > limit {
			if h.Found {
				return nil, nil, &volume.InUseError{Name: v.Name, Holder: h.Name}
			}
			return nil, nil, &volume.InUseError{Name: v.Name}
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// connectServed connects container id to whatever serves v now, if
// anything does: a container's guest that has its disk, or a server
// starting or stopping.
func connectServed(ctx context.Context, v *volume.Volume, id string) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return v.Connect(ctx, id)
}

// findHolder finds the container, other than self, whose VM has the disk
// of the volume called name.
func findHolder(root, name, self string) holder {
	cs, err := container.Open(root).Referencing(name)
	if err != nil {
		return holder{}
	}
	for _, c := range cs {
		if c.ID == self || !c.State.Active() {
			continue
		}
		for _, d := range c.State.DirectVolumes {
			if !strings.EqualFold(d, name) {
				continue
			}
			h := holder{Found: true, ID: c.ID, Name: c.Name, Status: c.State.Status}
			if h.Name == "" {
				h.Name = c.Short()
			}
			for _, u := range c.Config.Volumes {
				if strings.EqualFold(u.Name, name) && u.Exclusive {
					h.Exclusive = true
				}
			}
			return h
		}
	}
	return holder{}
}
