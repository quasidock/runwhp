//go:build linux

package main

import (
	"fmt"
	"sync"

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
}{served: map[int]*heldVolume{}}

type heldVolume struct {
	vol *volfs.Volume
	lfd int
}

// serveHeld answers Control.ServeVolume.
func serveHeld(req *guestspec.ServeHeld) guestspec.ServeHeld {
	reply := guestspec.ServeHeld{Seq: req.Seq, Index: req.Index}
	if err := startHeld(req.Index); err != nil {
		reply.Error = err.Error()
		logf("serving volume %d: %v", req.Index, err)
	}
	return reply
}

// startHeld serves volume i, whose disk the container has, on its port,
// if this guest does not already.
func startHeld(i int) error {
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
	held.served[i] = &heldVolume{vol: vol, lfd: lfd}
	go acceptSessions(lfd, vol, nil)
	debugf("serving volume %d to other containers", i)
	return nil
}
