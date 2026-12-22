//go:build linux

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volfs"
)

// Volumes the container has the disk of, which this guest serves to other
// containers once the host asks, as a volume's own guest serves its one:
// see guestspec.HeldVolumePort. The container's processes change the files
// beside the sessions, which hear nothing of it, so the sessions grant no
// leases: the containers they serve cache nothing past an open.

// heldCreators is how many threads of its own a served volume makes files
// on: the container's processes keep init's umask.
const heldCreators = 4

var held = struct {
	mu     sync.Mutex
	served map[int]*heldVolume // by index in Spec's volumes
	// spin keeps the vCPUs from halting while the volumes are asked, as
	// a volume's own guest's do: made with the first volume served.
	spin *spinner
}{served: map[int]*heldVolume{}}

type heldVolume struct {
	vol *volfs.Volume
	lfd int

	mu        sync.Mutex
	sessions  map[*heldSession]bool
	exporting bool
}

// heldSession is a session of a volume the container has the disk of.
type heldSession struct {
	token string
	s     *volfs.Session
	srv   *fuse.Server
	move  *fuse.Move
	// moved is closed once its stream has stopped, the session idle, and
	// release once it has been exported, for the stream to end.
	moved, release chan struct{}
}

// add counts hs in, unless the volume's sessions are being handed on.
func (hv *heldVolume) add(hs *heldSession) bool {
	hv.mu.Lock()
	defer hv.mu.Unlock()
	if hv.exporting {
		return false
	}
	hv.sessions[hs] = true
	return true
}

func (hv *heldVolume) remove(hs *heldSession) {
	hv.mu.Lock()
	delete(hv.sessions, hs)
	hv.mu.Unlock()
}

// stop takes no session more, and returns those there are.
func (hv *heldVolume) stop() []*heldSession {
	hv.mu.Lock()
	defer hv.mu.Unlock()
	hv.exporting = true
	unix.Shutdown(hv.lfd, unix.SHUT_RDWR) // wakes the accept
	var out []*heldSession
	for hs := range hv.sessions {
		out = append(out, hs)
	}
	return out
}

// handoverLimit bounds how long init waits for the sessions it serves to
// stop, as it ends: past it, a session is not handed on, and its container
// gets I/O errors.
const handoverLimit = 2 * time.Second

// exportHeld stops the sessions of the volumes this guest serves, and
// exports them, for the volumes' own servers to take up: nil if it serves
// none. Each session's stream then ends, its guest's side told where it
// went.
func exportHeld() *guestspec.Handover {
	held.mu.Lock()
	served := make(map[int]*heldVolume, len(held.served))
	for i, hv := range held.served {
		served[i] = hv
	}
	held.mu.Unlock()
	var out guestspec.Handover
	deadline := time.Now().Add(handoverLimit)
	for i, hv := range served {
		sessions := hv.stop()
		if len(sessions) == 0 {
			continue
		}
		for _, hs := range sessions {
			hs.move.Ask(hs.token)
		}
		var states []volfs.SessionState
		for _, hs := range sessions {
			select {
			case <-hs.moved:
			case <-time.After(time.Until(deadline)):
				logf("volume %d: a session did not stop within %v; its container gets I/O errors", i, handoverLimit)
				continue
			}
			st, err := hs.s.Export(hs.token, hs.srv.StreamState())
			if err != nil {
				logf("volume %d: exporting a session: %v; its container gets I/O errors", i, err)
				continue
			}
			states = append(states, st)
		}
		for _, hs := range sessions {
			close(hs.release)
		}
		data, err := json.Marshal(states)
		if err != nil {
			logf("volume %d: %v", i, err)
			continue
		}
		out.Volumes = append(out.Volumes, guestspec.HandoverVolume{Index: i, Sessions: data})
		debugf("volume %d: handing on %d sessions", i, len(states))
	}
	if len(out.Volumes) == 0 {
		return nil
	}
	return &out
}

// newToken names a session handed on.
func newToken() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// serveHeld answers Control.ServeVolume.
func serveHeld(req *guestspec.ServeHeld) guestspec.ServeHeld {
	reply := guestspec.ServeHeld{Seq: req.Seq, Index: req.Index}
	if req.Memory {
		// The kernel takes some 10 ms to set it up, which only a session
		// that asks for some of it waits for.
		plugOnce.Do(func() {
			go func() {
				defer close(plugged)
				// Without it, the sessions go over vsock.
				if err := findPluggedMemory(); err != nil {
					logf("%v", err)
				}
			}()
		})
	}
	if err := startHeld(req.Index, time.Duration(req.Spin)*time.Microsecond); err != nil {
		reply.Error = err.Error()
		logf("serving volume %d: %v", req.Index, err)
	}
	return reply
}

// startHeld serves volume i, whose disk the container has, on its port,
// if this guest does not already, spinning for spin after each request.
func startHeld(i int, spin time.Duration) error {
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.served[i] != nil {
		return nil
	}
	fd := -1
	for k, idx := range storage.volumeIndex {
		if idx == i {
			fd = storage.volumes[k]
		}
	}
	if fd < 0 {
		return fmt.Errorf("the container has no disk of volume %d", i)
	}
	// The volume's mount is out of init's reach by path, once enterRoot
	// has moved the container's root over the initramfs: but not
	// through the descriptor init keeps of it.
	vol, err := volfs.Open(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return err
	}
	vol.SetCache(0, 0)
	if err := vol.KeepUmask(heldCreators); err != nil {
		vol.Close()
		return err
	}
	lfd, err := listenVsock(guestspec.HeldVolumePort(i))
	if err != nil {
		vol.Close()
		return fmt.Errorf("vsock: %w", err)
	}
	hv := &heldVolume{vol: vol, lfd: lfd, sessions: map[*heldSession]bool{}}
	held.served[i] = hv
	if held.spin == nil && spin > 0 {
		held.spin = newSpinner(spin)
	}
	go acceptSessions(lfd, vol, held.spin, hv)
	debugf("serving volume %d to other containers", i)
	return nil
}
