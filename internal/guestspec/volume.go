package guestspec

import "fmt"

// Shared volumes.
//
// A volume several containers use at once is served by a guest of its own:
// one booted with Spec.Serve set to ServeVolume and one volume disk, whose
// init mounts the disk's file system and serves it over FUSE on
// VolumePort, each connection a session of its own carrying frames as
// package fuse's ServeStream reads them, until the host sends
// Control.Shutdown. A container using the volume gets, instead of the
// disk, a virtio-fs device with the tag VolumeFSTag(i), whose requests its
// runwhp passes on to the serving guest; Spec.SharedVolumes lists those
// volumes.

// ServeVolume is Spec.Serve for a guest that serves a shared volume.
const ServeVolume = "volume"

// VolumePort is the vsock port on which a guest booted with ServeVolume
// serves its volume.
const VolumePort = 1029

// A volume a running container has the disk of is served to other
// containers by that container's guest, as a volume's own guest serves
// it: once the host sends Control.ServeVolume, init serves volume i's file
// system on HeldVolumePort(i). It grants no leases, so the containers it
// serves cache nothing past an open, as the container's own processes
// change the files without telling them.

// HeldVolumePort is the vsock port on which a container's guest serves
// volume i, whose disk it has, once asked to.
func HeldVolumePort(i int) uint32 { return heldVolumePorts | uint32(i) }

// heldVolumePorts sets the bit that places the ports of volumes a
// container's guest serves apart from init's others, and members'.
const heldVolumePorts = 0x2000_0000

// ServeHeld asks init to serve volume Index, whose disk the container has,
// on HeldVolumePort(Index), and is init's answer, with Error if it cannot.
type ServeHeld struct {
	Seq   uint64 `json:"seq"`
	Index int    `json:"index"`
	Error string `json:"error,omitempty"`
}

// VolumeFSTag is the mount tag of the virtio-fs device carrying volume i,
// when it is shared.
func VolumeFSTag(i int) string { return fmt.Sprintf("runwhp-vol%d", i) }
