//go:build windows

package vmm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/volume"
)

const (
	// heldBootWait bounds the wait for a holder that is booting.
	heldBootWait = 30 * time.Second
	// heldUnknownWait bounds the wait for a disk whose holder no
	// container's state names: a guest serving a stopped container's
	// files, say, or a volume's server stopping.
	heldUnknownWait = 3 * time.Second
	// heldFreshWait bounds the wait for a container just being made to say
	// that it has a volume's disk.
	heldFreshWait = time.Second
)

// forwardVolume passes container cfg's requests to v's files on over conn,
// to whatever serves them.
func forwardVolume(root string, v *volume.Volume, cfg *container.Config, conn io.ReadWriteCloser, logf func(string, ...any)) *fuse.Forwarder {
	var fwd *fuse.Forwarder
	connecting, later := conn.(*volume.Connecting)
	if later {
		fwd = fuse.NewForwarderLater()
	} else {
		fwd = fuse.NewForwarder(conn)
	}
	// A session lost is rare, and worth seeing always.
	fwd.Logf = func(format string, a ...any) {
		errorf("volume %s: "+format, append([]any{v.Name}, a...)...)
	}
	fwd.Debugf = func(format string, a ...any) {
		logf("volume %s: "+format, append([]any{v.Name}, a...)...)
	}
	// The guest serving it, a container's, hands the session on to the
	// volume's own server as its container ends.
	fwd.Resume = func(token string) (io.ReadWriteCloser, error) {
		return resumeVolume(context.Background(), root, v, cfg, token)
	}
	if later {
		// Its server says where the frames go as this boot goes on.
		go fwd.Open(func() (io.ReadWriteCloser, error) {
			return finishVolume(context.Background(), root, v, cfg, connecting, logf)
		})
	}
	return fwd
}

// reachVolume connects container cfg, whose guest cannot have v's disk, as a
// FreeBSD one reads no ext4, to whatever serves v: a running container that
// has its disk, or v's own server, which v is served by from then on until
// that stops, idle. creating is as for resolveHeld.
func reachVolume(ctx context.Context, root string, v *volume.Volume, cfg *container.Config, creating bool, logf func(string, ...any)) (*volume.Volume, io.ReadWriteCloser, error) {
	for !v.ThroughServer() {
		if !creating && v.Serving() {
			if conn, err := connectServed(ctx, v, cfg.ID); err == nil {
				return v, conn, nil
			}
		}
		f, err := disk.OpenOnce(v.Disk(), disk.Exclusive)
		switch {
		case err == nil:
			f.Close()
			store := volume.Open(root)
			if err := store.SetServed(v.Name, true); err != nil {
				return nil, nil, err
			}
			if v, err = store.Get(v.Name); err != nil {
				return nil, nil, err
			}
		case errors.Is(err, disk.ErrInUse):
			var conn io.ReadWriteCloser
			if v, conn, err = resolveHeld(ctx, root, v, cfg, creating, logf); err != nil || conn != nil {
				return v, conn, err
			}
		default:
			return nil, nil, fmt.Errorf("volume %s: %w", v.Name, err)
		}
	}
	conn, err := connectVolume(ctx, root, v, cfg, logf)
	return v, conn, err
}

// ShareFresh makes v, a disk of FreeBSD's that a container was made with, one
// that several containers use at once, for the container self to have it
// too, if no container has started with it yet. The one that has its disk
// boots again first, as Docker has the first container made fill a volume.
// It returns v as it is then, which is as it was if it has been used.
func ShareFresh(ctx context.Context, root string, v *volume.Volume, self string, logf func(string, ...any)) (*volume.Volume, error) {
	v, did, err := volume.Open(root).ShareFresh(v.Name)
	if err != nil || !did {
		return v, err
	}
	logf("volume %s: made one for several containers", v.Name)
	for start := time.Now(); ; {
		h := findHolder(root, v.Name, self)
		if action := decideHeld(h, false); h.Found && action != heldWait {
			if action == heldReprepare {
				actx, cancel := context.WithTimeout(ctx, volumeStart)
				rep, err := container.Ask(actx, root, h.ID, container.Request{Op: container.OpReprepare})
				cancel()
				if err == nil {
					err = container.ReplyError(rep)
				}
				if err != nil {
					// It boots again as it starts, then.
					logf("volume %s: booting container %s again: %v", v.Name, h.Name, err)
				}
			}
			return v, nil
		}
		// One that is just being made says what it has shortly.
		if !h.Found && time.Since(start) > heldFreshWait || time.Since(start) > heldBootWait {
			return v, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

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
