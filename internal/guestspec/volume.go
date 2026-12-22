package guestspec

import (
	"encoding/json"
	"fmt"
)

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

// VolumeTmpfs is a tmpfs volume a guest serves: Options are the o option
// of Docker's local driver, which tmpfs takes as mount options, as Docker
// mounts it; mode, uid and gid are those of the volume's _data directory,
// which containers see.
type VolumeTmpfs struct {
	Options string `json:"options,omitempty"`
}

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
	// Spin, in microseconds, is Spec.ServeSpin for the guest serving it.
	Spin int `json:"spin,omitempty"`
	// Memory says the guest's bus has memory to serve through, as
	// Spec.ServeMemory does for a volume's own guest, once rescanned.
	Memory bool   `json:"memory,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Each connection to VolumePort or HeldVolumePort opens with a
// SessionHello, a JSON line the host writes, then carries FUSE frames.
type SessionHello struct {
	// Resume, if set, takes up the session another guest handed on with
	// this token, rather than starting one.
	Resume string `json:"resume,omitempty"`
	// Memory asks for a part of the memory the guest shares, for the
	// session's frames to go through, as package shmstream carries them.
	// The guest answers with a SessionMemory line, and if it has given
	// some, the connection is then the stream's bell alone.
	Memory bool `json:"memory,omitempty"`
}

// SessionMemory answers a SessionHello that asks for memory: Size bytes at
// Offset of the persistent memory, or none, with why.
type SessionMemory struct {
	Offset uint64 `json:"offset,omitempty"`
	Size   uint64 `json:"size,omitempty"`
	Error  string `json:"error,omitempty"`
}

// VolumeMemoryLabel labels the ext4 file system on the persistent memory a
// serving guest shares with the runwhps of the containers it serves. Init
// mounts it with DAX, and gives each session that asks for one a file of
// it, whose blocks both sides then map: the session's frames go through it
// rather than through vsock and a pipe.
const VolumeMemoryLabel = "runwhp-volmem"

// When a container whose guest serves its volume to others ends, init
// stops each session, exports it, and hands them all to the host in an
// Event's Handover, before it lets go of the disks; the host has a guest
// of the volume's own take them up. That guest, booted with ServeVolume,
// reads them on ImportPort before it serves: one connection, carrying a
// volume's Sessions, answered by an ImportReply line.

// ImportPort is the vsock port on which a guest booted with ServeVolume
// takes the sessions handed on to it.
const ImportPort = 1033

// Handover is the sessions a container's guest hands on as it ends.
type Handover struct {
	Volumes []HandoverVolume `json:"volumes"`
}

// HandoverVolume is one volume's sessions, as package volfs exports them.
type HandoverVolume struct {
	Index    int             `json:"index"`
	Sessions json.RawMessage `json:"sessions"`
}

// ImportReply answers the sessions sent on ImportPort: how many were
// taken, and what of them could not be found again.
type ImportReply struct {
	Sessions int      `json:"sessions"`
	Lost     []string `json:"lost,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// VolumeFSTag is the mount tag of the virtio-fs device carrying volume i,
// when it is shared.
func VolumeFSTag(i int) string { return fmt.Sprintf("runwhp-vol%d", i) }
