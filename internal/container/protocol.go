package container

import (
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// The runwhp that runs a container serves requests from other runwhps on a
// named pipe of the container's own: JSON lines, one request and one reply
// per connection, except that a connect request is followed by the bytes
// of a vsock connection to the guest.

// ProtocolVersion is the version of Request this runwhp sends. A running
// container may have been started by an older or newer runwhp.
const ProtocolVersion = 1

// Request operations.
const (
	// OpStart starts the process of a created container, and replies once
	// it runs or failed to.
	OpStart = "start"
	// OpKill sends Signal to the container's process, or to every process
	// in the container with All.
	OpKill = "kill"
	// OpStop sends Signal, or the container's stop signal if it is 0,
	// then SIGKILL after Timeout seconds, and replies once the container
	// has stopped.
	OpStop = "stop"
	// OpWait replies once the container has stopped.
	OpWait = "wait"
	// OpConnect connects to vsock port Port in the guest, and after the
	// reply carries that connection's bytes both ways.
	OpConnect = "connect"
	// OpStats replies with what the running container uses, in Stats.
	OpStats = "stats"
	// OpAttach attaches to the container's standard streams; after the
	// reply, frames go both ways, as Attach* describes.
	OpAttach = "attach"
	// OpPause freezes the running container's processes, and OpUnpause
	// thaws them; each replies once that is done.
	OpPause   = "pause"
	OpUnpause = "unpause"
	// OpNetworks connects a created or restarting container to the network
	// Connect names, or disconnects it from the network with the ID
	// Disconnect: a created one boots again, ready to start, before the
	// reply; a running one's guest takes or gives up the network at once.
	OpNetworks = "networks"
	// OpControl passes Control to the container as an attached runwhp's
	// control frames do: a terminal size, or a signal to its process.
	OpControl = "control"
	// OpTop replies with the running container's processes, in Top.
	OpTop = "top"
	// OpReprepare boots a created container's VM again, ready to start,
	// before the reply: so that it takes a volume that was its own alone
	// through the volume's server, now that the volume is shared. Any
	// other container is refused.
	OpReprepare = "reprepare"
	// OpUpdate changes the container's restart policy to Restart, from the
	// end of the run under way, or its resources as Resources says, at
	// once, and records it. A request has one or the other: a runwhp from
	// before Resources refuses one without Restart, and would otherwise
	// have passed Resources over.
	OpUpdate = "update"
	// OpShutdown stops the container as OpStop does, but not as by hand, as
	// Windows ends its session: with its own stop signal and timeout, at most
	// Timeout seconds, and only if it runs in session Session, when given.
	OpShutdown = "shutdown"
	// OpJoin, to a running container's runwhp, runs the container Join
	// names in its guest, as a member: once it has started the member's
	// init, it replies with JoinReply, and the connection then stays open
	// while the member runs, carrying JoinEvent lines. The joining runwhp
	// sends a line on it, or closes it, to end the member.
	OpJoin = "join"
	// OpMember, to the runwhp of a container a member runs in, is the
	// member's runwhp's: it changes the member's memory, if Member says,
	// and answers with the member's share of what the guest's devices
	// moved.
	OpMember = "member"
	// OpServeVolume, to the runwhp of a running container whose VM has the
	// disk of the volume Volume names, has its guest serve the volume to
	// other containers, on the volume's pipe, as a volume's own server
	// would, until the container's guest stops. It replies once the pipe
	// serves.
	OpServeVolume = "serve-volume"
)

// MemberRequest is OpMember's.
type MemberRequest struct {
	Index int `json:"index"`
	// Memory, if set, is the member's memory now, in a guest that grows.
	Memory *uint64 `json:"memory,omitempty"`
}

// MemberReply answers OpMember: the network's bytes are the guest's,
// which the member shares, and the disks' the member's own.
type MemberReply struct {
	CPUs       int    `json:"cpus"`
	NetRx      uint64 `json:"netRx"`
	NetTx      uint64 `json:"netTx"`
	BlockRead  uint64 `json:"blockRead"`
	BlockWrite uint64 `json:"blockWrite"`
	// MaxMemory, in a guest that grows, is the most memory the member can
	// have: its own and what the guest has room for.
	MaxMemory uint64 `json:"maxMemory,omitempty"`
	// HostMemory, in a guest that grows, is the host container's limit,
	// which a member without a limit of its own shares.
	HostMemory uint64 `json:"hostMemory,omitempty"`
}

// JoinRequest is OpJoin's.
type JoinRequest struct {
	// Member is the joining container's ID: its runwhp holds its lock.
	Member string `json:"member"`
	// WaitStart prepares the member without starting its process, as
	// guestspec.Spec.WaitStart does.
	WaitStart bool `json:"waitStart,omitempty"`
	// Rows and Cols size the member's terminal, if it has one.
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	// Trace has the member's init note when it reaches each step.
	Trace bool `json:"trace,omitempty"`
}

// JoinReply answers OpJoin.
type JoinReply struct {
	// Index is the member's in the guest: its streams are on
	// guestspec.MemberPort(Index, guestspec.StreamPort).
	Index int `json:"index"`
	// DirectVolumes are the volumes whose disks the member has.
	DirectVolumes []string `json:"directVolumes,omitempty"`
	// Grows says the guest grows, so the member's memory can change while
	// it runs.
	Grows bool `json:"grows,omitempty"`
}

// JoinEvent is a line the host's runwhp sends on an OpJoin connection.
type JoinEvent struct {
	// Left says the member has left the guest: its init has ended and the
	// host's runwhp has let go of its storage. Reason says why, if the
	// member did not end of itself.
	Left   bool   `json:"left,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// After the reply to OpAttach, both ends send frames in the log's framing
// (see AppendFrame): the container's runwhp sends output as it comes, as
// AttachStdout and AttachStderr, and AttachExit once the container has
// stopped, last; the attached runwhp sends AttachStdin, which goes to the
// container's input if the reply's Stdin says it may, and AttachControl.
// An attached runwhp that closes its connection detaches.
const (
	// AttachStdin carries input. An empty one ends it, for a container
	// that takes input once (Config.StdinOnce); others ignore that.
	AttachStdin = 0
	// AttachStdout and AttachStderr carry output. With a terminal, all of
	// it comes as AttachStdout.
	AttachStdout = Stdout
	AttachStderr = Stderr
	// AttachExit holds a Reply, as JSON: how the container ended.
	AttachExit = 3
	// AttachControl holds a guestspec.Control, as JSON, of which only a
	// terminal size and a signal are taken.
	AttachControl = 4
)

// Request is a request to a container's runwhp.
type Request struct {
	V       int     `json:"v"`
	Op      string  `json:"op"`
	Signal  int     `json:"signal,omitempty"`
	All     bool    `json:"all,omitempty"`
	Timeout float64 `json:"timeout,omitempty"` // seconds
	Port    uint32  `json:"port,omitempty"`
	// Stdin asks OpAttach to pass on the attached runwhp's input.
	Stdin bool `json:"stdin,omitempty"`
	// Connect and Disconnect are OpNetworks's.
	Connect    *Attachment `json:"connect,omitempty"`
	Disconnect string      `json:"disconnect,omitempty"`
	// DisconnectName is the name of the network Disconnect is the ID of,
	// for errors.
	DisconnectName string `json:"disconnectName,omitempty"`
	// Control is OpControl's.
	Control *guestspec.Control `json:"control,omitempty"`
	// Restart and Resources are OpUpdate's.
	Restart   *RestartPolicy `json:"restart,omitempty"`
	Resources *Resources     `json:"resources,omitempty"`
	// Session is OpShutdown's, a Windows session's number.
	Session *uint32 `json:"session,omitempty"`
	// Join is OpJoin's, and Member OpMember's.
	Join   *JoinRequest   `json:"join,omitempty"`
	Member *MemberRequest `json:"member,omitempty"`
	// Volume is OpServeVolume's, a volume's name.
	Volume string `json:"volume,omitempty"`
}

// Reply is a container's runwhp's answer to a Request.
type Reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Status and ExitCode are the container's state when the reply was
	// made: after a start, stop or wait, how it stands or ended.
	Status   Status `json:"status,omitempty"`
	ExitCode int    `json:"exitCode,omitempty"`
	// Console holds the last kernel console lines, when a start failed.
	Console []string `json:"console,omitempty"`
	// Stats answers OpStats.
	Stats *Stats `json:"stats,omitempty"`
	// Top answers OpTop.
	Top *guestspec.Processes `json:"top,omitempty"`
	// Stdin, in answer to OpAttach, says that the container's input is
	// open to attached runwhps: it was run in the background with -i and
	// neither a file nor a pipe for input.
	Stdin bool `json:"stdin,omitempty"`
	// Join answers OpJoin, and Member OpMember.
	Join   *JoinReply   `json:"join,omitempty"`
	Member *MemberReply `json:"member,omitempty"`
}

// Stats is what a running container uses, as its runwhp sees it.
type Stats struct {
	Time time.Time `json:"time"`
	CPUs int       `json:"cpus"`
	// CPUTime is how long the container's vCPUs have run, all together.
	CPUTime time.Duration `json:"cpuTime"`
	// MemLimit is the guest's RAM, and Committed how much of it Windows
	// has committed to it now.
	MemLimit  uint64 `json:"memLimit"`
	Committed uint64 `json:"committed"`
	// VMMemory, in a guest that grows, is the RAM it has now: what it
	// booted with and what is plugged.
	VMMemory uint64 `json:"vmMemory,omitempty"`
	// HostCommit and HostWorkingSet are what Windows holds for the
	// container's runwhp process, guest RAM included: its commit and its
	// private working set.
	HostCommit     uint64 `json:"hostCommit"`
	HostWorkingSet uint64 `json:"hostWorkingSet"`
	// Network bytes the container received and sent, and disk bytes it
	// read and wrote.
	NetRx      uint64 `json:"netRx"`
	NetTx      uint64 `json:"netTx"`
	BlockRead  uint64 `json:"blockRead"`
	BlockWrite uint64 `json:"blockWrite"`
	// Guest is what init reported of the guest, or nil if it did not
	// answer in time.
	Guest *guestspec.GuestStats `json:"guest,omitempty"`
}
