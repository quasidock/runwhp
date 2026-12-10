package guestspec

import "fmt"

// A member is a container that runs in another container's guest, its
// host's, sharing the host's network as --network container:NAME asks:
// init starts a member init for it, in mount, PID, UTS, IPC and cgroup
// namespaces of its own, on devices the host's VMM adds to the guest as it
// runs. The member init runs the member as init runs a container, but
// listens on vsock ports of the member's own, MemberPort(Index, p), and
// talks to the member's runwhp over StreamPort rather than console ports.

// MaxMembers is the most members a guest hosts at once, Index 1 to
// MaxMembers.
const MaxMembers = 255

// memberPorts sets the bit that places a member's ports apart from init's
// own, which are all below it.
const memberPorts = 0x4000_0000

// MemberPort is the vsock port of member k's that is port p of init's,
// ExecPort, RootPort and the like, StreamPort and PipePort included; k 0
// is the guest's own container, whose ports are init's.
func MemberPort(k int, p uint32) uint32 {
	if k == 0 {
		return p
	}
	return memberPorts | uint32(k)<<16 | p&0xffff
}

// PortMember is the member whose port port is, and the port of init's it
// stands for: k 0 for one of init's own.
func PortMember(port uint32) (k int, p uint32) {
	if port&memberPorts == 0 {
		return 0, port
	}
	return int(port>>16) & 0xff, port & 0xffff
}

// StreamPort is the vsock port on which a member init takes its control
// and standard streams, which init takes from console ports: one
// connection each, opened by the member's runwhp, whose first line is a
// StreamHello.
const StreamPort = 1032

// StreamHello opens a connection to a member's StreamPort: Stream is the
// console port it stands for, PortControl, PortStdout, PortStderr or
// PortStdin.
type StreamHello struct {
	Stream string `json:"stream"`
}

// MemberSerial is the serial of member k's disk that is serial s of a
// container's own guest: at most 20 bytes for k up to MaxMembers and the
// serials guestspec names.
func MemberSerial(k int, s string) string {
	if k == 0 {
		return s
	}
	return fmt.Sprintf("m%d-%s", k, s)
}

// MemberFSTag is the mount tag of member k's virtio-fs device that is tag t
// of a container's own guest.
func MemberFSTag(k int, t string) string { return MemberSerial(k, t) }

// Member asks init to start a member, or to end one, and is init's answer.
type Member struct {
	Seq   uint64 `json:"seq"`
	Index int    `json:"index"`
	// Spec, to start a member, is its spec, with Member set to Index.
	Spec *Spec `json:"spec,omitempty"`
	// PCI are the addresses of the member's devices, as 0000:00:03.0,
	// which init finds before it starts the member, and lets go of once it
	// has ended.
	PCI []string `json:"pci,omitempty"`
	// End asks init to end the member: its processes are killed, as the
	// host's container's are as it ends.
	End bool `json:"end,omitempty"`
	// Memory is the member's memory in a guest that grows, as its spec's
	// Limits have it: init holds the guest's containers, the member among
	// them, under the sum. A message with only Index and Memory changes it.
	Memory uint64 `json:"memory,omitempty"`
	// Pid, in init's answer to a start, is the member init's.
	Pid int `json:"pid,omitempty"`
	// Ended, sent by init without being asked, says the member init has
	// ended and its devices are let go of: Present are those the guest
	// still holds, which the host must not take away.
	Ended   bool     `json:"ended,omitempty"`
	Present []string `json:"present,omitempty"`
	Error   string   `json:"error,omitempty"`
}
