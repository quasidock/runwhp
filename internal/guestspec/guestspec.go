// Package guestspec is the contract between the runwhp host process and the
// init program inside the guest.
//
// The host writes a Spec into the initramfs at SpecPath. The guest gets a
// multiport virtio console with the ports named below; then a virtio socket
// device, which gives the guest the context ID GuestCID; then a virtio
// memory balloon, which only takes free page reporting; then one virtio
// network device for each of Spec.Networks, with its MAC, in order; then,
// when any Mount binds a share, a virtio-fs device tagged FSTag, and when any
// binds a delegated share, one tagged FSTagDelegated; then, with
// Spec.LayerDisk, one read-only virtio block device holding every image
// layer, with the serial LayersSerial, whose GUID partition table makes
// partition i+1 layer i, or else one read-only virtio block device per
// image layer, bottom layer first, each with the serial LayerSerial(i);
// then, when Spec.Scratch is set, the
// writable scratch disk, with the serial ScratchSerial; then one writable
// disk per named volume, with the serial VolumeSerial(i). Init finds disks
// by serial, not by the order they appear in.
//
// The scratch disk holds the container's writable layer: an ext4 file
// system on which init puts the overlay's upper and work directories.
// Without it, they go on a tmpfs. With Spec.KeepLayer, the disk is kept
// after the run and booted again: it has a journal, and init freezes its
// file system before resetting the machine, as it does each volume's.
// Otherwise it was made for this run and is thrown away after it.
//
// A virtio-fs device's root holds its shares as entries named "0", "1", and
// so on. Init mounts it, sets OwnerXattr on its root, and binds each share
// onto its Mount.Target. The FSTagDelegated device's FUSE connection takes
// the kernel's writeback cache, so writes reach the host when files are
// closed or synced, or the kernel writes back, rather than as they are made.
//
// A volume's disk holds a journaled ext4 file system, whose directory _data
// is what the container sees. Init fills an empty _data from the image
// before mounting anything, as Docker does, and freezes each volume's file
// system before resetting the machine, which leaves it clean.
//
// Init makes /etc/hostname, /etc/hosts and, with Spec.Resolv,
// /etc/resolv.conf, and binds them over the image's after the other mounts,
// unless one of those mounts is at that path or binds host files above it.
//
// The control port carries JSON lines both ways. The host sends Control
// messages: signals for the container process, terminal sizes, requests
// for statistics and, with Spec.WaitStart, when to start the process. Init
// sends Events: when the container is ready to start, when the process has
// started, the statistics asked for, and when the process has exited,
// after which init resets the machine.
package guestspec

import (
	"fmt"
	"slices"
	"strings"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// SpecPath is where the Spec sits in the initramfs, without a leading slash.
const SpecPath = "runwhp/spec.json"

// Console port names. All four ports are always there; init opens stdin
// only when Spec.Stdin is set, and the host feeds it only once it is open.
const (
	PortStdout  = "stdout"
	PortStderr  = "stderr"
	PortControl = "control"
	PortStdin   = "stdin"
)

// LayerSerial is the virtio-blk serial of layer i (0 is the bottom layer).
func LayerSerial(i int) string { return fmt.Sprintf("layer%d", i) }

// LayersSerial is the virtio-blk serial of the disk that holds every
// layer, with Spec.LayerDisk: partition i+1 is layer i.
const LayersSerial = "layers"

// ScratchSerial is the virtio-blk serial of the scratch disk.
const ScratchSerial = "scratch"

// VolumeSerial is the virtio-blk serial of volume disk i.
func VolumeSerial(i int) string { return fmt.Sprintf("vol%d", i) }

// VolumeData is the directory of a volume's file system that is mounted
// into the container.
const VolumeData = "_data"

// GuestCID is the guest's vsock context ID.
const GuestCID = 3

// FSTag is the mount tag of the virtio-fs device that carries the shares,
// and FSTagDelegated that of the one carrying delegated shares, whose writes
// the guest caches.
const (
	FSTag          = "runwhp"
	FSTagDelegated = "runwhp-delegated"
)

// OwnerXattr is the extended attribute init sets on the root of the shares,
// to "UID:GID" of Spec.BindOwner, or of the container's user, before
// anything else reads them. Host files without an owner of their own then
// belong to that user.
const OwnerXattr = "trusted.runwhp.owner"

// Spec describes the container process.
type Spec struct {
	Args []string `json:"args"`
	Env  []string `json:"env,omitempty"`
	Cwd  string   `json:"cwd,omitempty"`
	User string   `json:"user,omitempty"` // name, uid, name:group or uid:gid; empty means root
	// GroupAdd are more groups, names or gids, of the container's process
	// and of every exec, whoever its user.
	GroupAdd []string `json:"groupAdd,omitempty"`
	Hostname string   `json:"hostname,omitempty"`
	// Domainname is the UTS domain name; /etc/hosts gives the hostname
	// with it, as Docker's does.
	Domainname string `json:"domainname,omitempty"`
	// Hosts are extra /etc/hosts lines, "ADDRESS NAME".
	Hosts  []string `json:"hosts,omitempty"`
	Layers int      `json:"layers"`
	// ExtraLayers are more layers after Layers, numbered on from them,
	// which are no part of the root: a MountLayers mount's.
	ExtraLayers int `json:"extraLayers,omitempty"`
	// Emulator, for a container of a platform the host does not run, is
	// the QEMU emulators init registers before the container starts. Their
	// layer is the last of ExtraLayers.
	Emulator *Emulator `json:"emulator,omitempty"`
	// LayerDisk says the layers are partitions of one disk, LayersSerial,
	// rather than a disk each.
	LayerDisk bool `json:"layerDisk,omitempty"`
	// LayerDAX, with LayerDisk, says the layers' disk is the persistent
	// memory disk pmem0, which the host maps from the layers' files, and
	// that each layer is to be read in place (DAX).
	LayerDAX bool `json:"layerDAX,omitempty"`
	// Scratch says the writable layer goes on the scratch disk.
	Scratch bool `json:"scratch,omitempty"`
	// KeepLayer says the scratch disk outlives the run: what is written to
	// it must reach the host before the guest resets.
	KeepLayer bool `json:"keepLayer,omitempty"`
	// WaitStart has init prepare the container, send an Event with Ready,
	// and wait for a Control with Start before it starts the process. A
	// signal that arrives first ends the container without starting it, as
	// if the process had been killed by it.
	WaitStart bool `json:"waitStart,omitempty"`
	// StepEnd has init, once the process has ended, send Exited without
	// Final and go on serving the root on RootPort until Control.Shutdown,
	// so that a build step reads its changes from the guest that made
	// them.
	StepEnd bool `json:"stepEnd,omitempty"`
	// HideMountPoints puts the mount points of Mounts in the init layer
	// too, not only init's own, so they are no part of the writable
	// layer's changes: a build step's, as BuildKit leaves a RUN step's
	// mounts out of its layer.
	HideMountPoints bool `json:"hideMountPoints,omitempty"`
	// Privileged gives the container what Docker's --privileged gives one
	// that a guest of its own can: its cgroup, read-write, with the
	// controllers enabled for it to delegate, a read-write /sys, and the
	// devices of FUSE, TUN and the kernel log, and every capability.
	Privileged bool `json:"privileged,omitempty"`
	// Caps bounds the capabilities of the container's process and of every
	// exec that is not privileged. nil leaves them all, as a privileged
	// container's, and one's made before iteration 33.
	Caps *Caps `json:"caps,omitempty"`
	// NoNewPrivileges sets no_new_privs on the container's process and on
	// every exec, privileged or not.
	NoNewPrivileges bool `json:"noNewPrivileges,omitempty"`
	// Init is --init: the container's PID 1 is init's own binary, bound
	// read-only at /sbin/docker-init, which runs Args, passes them the
	// signals it gets and reaps what is left to it, as Docker's tini.
	Init bool `json:"init,omitempty"`
	// Seccomp is the seccomp profile of the container's process and of
	// every exec; nil is none.
	Seccomp *Seccomp `json:"seccomp,omitempty"`
	// Devices are the rules of the container's device cgroup, which init
	// holds its processes to, as runc does; nil is none, every device.
	Devices []specs.LinuxDeviceCgroup `json:"devices,omitempty"`
	// MaskedPaths are hidden from the container, and ReadonlyPaths made
	// read-only, those that exist.
	MaskedPaths   []string `json:"maskedPaths,omitempty"`
	ReadonlyPaths []string `json:"readonlyPaths,omitempty"`
	// ReadOnly makes the container's root read-only, /etc/hosts and the
	// like included, as its process starts, and refuses to copy files into
	// it. What is mounted in it is as it was.
	ReadOnly bool `json:"readOnly,omitempty"`
	// ShmSize is /dev/shm's size in bytes; 0 means 64 MiB.
	ShmSize int64 `json:"shmSize,omitempty"`
	// Sysctls are kernel parameters to set, by name, before the process
	// starts. Init fails if it cannot.
	Sysctls map[string]string `json:"sysctls,omitempty"`
	// Limits are what the container's processes may use together, if
	// anything is limited.
	Limits *Limits `json:"limits,omitempty"`
	// MemInfo says the guest grows: the container's /proc/meminfo is to
	// give its memory, Limits.Memory, as MemTotal, and its cgroup's use,
	// rather than what the guest has now.
	MemInfo bool `json:"memInfo,omitempty"`
	// Rlimits are --ulimit's limits on the container's process and on every
	// exec, over init's own.
	Rlimits []Rlimit `json:"rlimits,omitempty"`
	// ClockSync says the host sends its time as init opens the control
	// port: init sets the clock from it before it starts the process, which
	// would otherwise see the CMOS stub's whole seconds.
	ClockSync bool `json:"clockSync,omitempty"`
	// Watch says the host sends the changes it makes to the shares, and to
	// shared volumes, on WatchPort, for init to replay.
	Watch bool `json:"watch,omitempty"`
	// VolumeCache says init's breakers recall, as the shared volumes'
	// servers ask on BreakPort, what the container caches of changes other
	// containers made to them, so that the servers may let it cache.
	VolumeCache bool `json:"volumeCache,omitempty"`
	// Volumes is how many volumes there are, each a disk with the serial
	// VolumeSerial(i), unless SharedVolumes or BoundVolumes lists it.
	Volumes int `json:"volumes,omitempty"`
	// BoundVolumes lists the volumes that are host folders, bind-backed
	// volumes: they have no device, and their mounts are bind mounts of
	// shares.
	BoundVolumes []int `json:"boundVolumes,omitempty"`
	// SharedVolumes lists the volumes that other containers use too: each
	// is a virtio-fs device tagged VolumeFSTag(i), served by the volume's
	// own guest, rather than a disk.
	SharedVolumes []int `json:"sharedVolumes,omitempty"`
	// Networks configures the network interfaces, one for each network
	// device, in the devices' order, which is the order the kernel names
	// them eth0, eth1 and so on. None means the guest has only loopback.
	Networks []Network `json:"networks,omitempty"`
	// Resolv is the container's /etc/resolv.conf. nil leaves the image's.
	Resolv *Resolv `json:"resolv,omitempty"`
	// HostnameAddrs, if set, are the container's addresses, which
	// /etc/hosts gives its hostname after Hosts, as Docker's does on a
	// user-defined network. Without them the hostname is 127.0.0.1's.
	HostnameAddrs []string `json:"hostnameAddrs,omitempty"`
	// HostNetwork, for a container on the host's network or a build step
	// run on it, has the guest's loopback reach the host's, and with
	// Publish its listening sockets reported, as Event.Listen.
	HostNetwork *HostNetwork `json:"hostNetwork,omitempty"`
	// Mounts are the bind mounts, volumes and tmpfs mounts, in the order to
	// mount them: parents before what is mounted inside them.
	Mounts []Mount `json:"mounts,omitempty"`
	// BindOwner is the user, as User names one, that host files without an
	// owner of their own belong to. Empty means the container's user, as
	// does one the image lacks if BindOwnerOptional is set; init fails on
	// such a one otherwise.
	BindOwner         string `json:"bindOwner,omitempty"`
	BindOwnerOptional bool   `json:"bindOwnerOptional,omitempty"`
	// Stdin connects the process's standard input to the stdin port, which
	// reaches end of file when the host's input does. Without it the process
	// reads /dev/null.
	Stdin bool `json:"stdin,omitempty"`
	// TTY puts the process on a pseudo-terminal of Rows by Cols, with all of
	// its output on the stdout port. Zero sizes leave the kernel's default.
	TTY  bool   `json:"tty,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	// Reclaim says when init gives the guest's page cache back.
	Reclaim Reclaim `json:"reclaim,omitzero"`
	// Debug makes init describe what it does on the kernel console.
	Debug bool `json:"debug,omitempty"`
	// Trace has init note when it reaches each step of a boot, and send
	// the notes with Exited, for RUNWHP_TRACE=boot.
	Trace bool `json:"trace,omitempty"`
	// SocketToken, made anew for each boot, opens each of init's
	// connections to PipePort, so that the host takes them from init alone
	// and not from the container's own processes, which cannot read the
	// spec.
	SocketToken string `json:"socketToken,omitempty"`
	// Serve, when not empty, boots the guest for runwhp itself rather than
	// for a container: with ServeLayers, init mounts the Layers disks
	// read-only, each on its own, serves their files on ArchivePort, sends
	// an Event with Ready, and waits for the host to stop the machine; with
	// ServeRoot, init prepares a stopped container's root and mounts as
	// for a run and serves them on RootPort; with ServeVolume, init mounts
	// its one volume disk and serves it on VolumePort. Either way it runs
	// no process.
	Serve string `json:"serve,omitempty"`
	// ServeSpin, in microseconds, is how long a guest serving a volume
	// keeps a vCPU from halting after each request it reads, busy at the
	// lowest priority: a halted vCPU costs more to wake than most
	// requests take to come. 0 lets it halt at once.
	ServeSpin int `json:"serveSpin,omitempty"`
	// ServeCache, in milliseconds, is how long a guest serving a volume
	// lets the containers whose breakers recall what they cache cache
	// names, attributes and pages; ServeCacheMargin is how much longer it
	// takes what it lets them cache to last, for the time a reply takes to
	// reach their kernels. 0 lets them cache nothing.
	ServeCache       int `json:"serveCache,omitempty"`
	ServeCacheMargin int `json:"serveCacheMargin,omitempty"`
	// ServeTmpfs, with ServeVolume, has init serve a tmpfs rather than a
	// volume disk: a tmpfs volume's, whose files are in the guest's memory.
	ServeTmpfs *VolumeTmpfs `json:"serveTmpfs,omitempty"`
	// ServeMemory, with ServeVolume, says the guest has the persistent
	// memory labelled VolumeMemoryLabel, which it shares with the runwhps
	// of the containers it serves; see SessionHello.Memory.
	ServeMemory bool `json:"serveMemory,omitempty"`
	// Member, when not 0, is the member's index, for a member init: its
	// disks and file systems are MemberSerial's and MemberFSTag's, its
	// ports MemberPort's, and its hostname and the files of /etc runwhp
	// writes the host container's.
	Member int `json:"member,omitempty"`
	// FreeBSD is set for a FreeBSD guest.
	FreeBSD *FreeBSD `json:"freebsd,omitempty"`
}

// ServeLayers is Spec.Serve for a guest that serves image layers' files,
// for runwhp save.
const ServeLayers = "layers"

// Limits are limits on the container's cgroup.
type Limits struct {
	// NanoCPUs is the CPU time the container may use, in billionths of a
	// CPU, and PidsLimit how many processes and threads it may have. 0 is
	// no limit.
	NanoCPUs  int64 `json:"nanoCPUs,omitempty"`
	PidsLimit int64 `json:"pidsLimit,omitempty"`
	// CPUs, if set, are the vCPUs the container's processes may run on,
	// as cpuset.cpus takes them: fewer than the guest has.
	CPUs string `json:"cpus,omitempty"`
	// Memory, if set, is the container's memory in a guest that boots on
	// less and has the rest plugged as it needs it: init holds the
	// container to it with memory.max, holds memory.high under what the
	// guest has, and sends Event.Memory as the container crosses it.
	Memory uint64 `json:"memory,omitempty"`
}

// NewLimits asks init to set the limits it holds, in place of those there
// were, and is its answer, with Error if it could not.
type NewLimits struct {
	Seq uint64 `json:"seq"`
	Limits
	Error string `json:"error,omitempty"`
}

// Rlimit is one of Linux's resource limits, by its number, RLIMIT_NOFILE's
// say. The largest uint64 is no limit.
type Rlimit struct {
	Type int    `json:"type"`
	Soft uint64 `json:"soft"`
	Hard uint64 `json:"hard"`
}

// Reclaim has init reclaim the guest's page cache once the guest has kept
// its processors idle for IdleSeconds, a step every IntervalSeconds, so
// that the memory goes back to the host through free page reporting. Zero
// IdleSeconds turns it off.
type Reclaim struct {
	IdleSeconds     int `json:"idleSeconds,omitempty"`
	IntervalSeconds int `json:"intervalSeconds,omitempty"`
}

// Network is the static configuration of one of the guest's network
// interfaces.
type Network struct {
	MAC string `json:"mac"` // identifies the interface, as in 02:00:00:00:00:0f
	// Address is the guest's IPv4 address and prefix, as in 10.0.2.15/24,
	// and Address6 its IPv6 one, as in fd2b:e712:a82f::2/64, as the network
	// has them: one of the two at least. An interface without Address6 has
	// IPv6 turned off, as Docker turns it off on networks without.
	Address  string `json:"address"`
	Address6 string `json:"address6,omitempty"`
	// Gateway, if set, is the default route's, and Gateway6 the default
	// IPv6 route's; one interface has each, not always the same.
	Gateway  string `json:"gateway,omitempty"`
	Gateway6 string `json:"gateway6,omitempty"`
	MTU      int    `json:"mtu,omitempty"`
	// Name is the interface's name; empty means eth and its place among
	// the interfaces, as before names could be given.
	Name string `json:"name,omitempty"`
	// PCI is where the interface's device lies on the guest's PCI bus, as
	// Linux names it, 0000:00:03.0 say: set for a network added or taken
	// away while the container runs.
	PCI string `json:"pci,omitempty"`
}

// NetworkChange asks init to give the container a network while it runs,
// or to take one away, and is init's answer, with the same Seq. Docker
// connects and disconnects a running container so.
type NetworkChange struct {
	Seq uint64 `json:"seq"`
	// Add is a network to give the container: its device, at Add.PCI, is on
	// the bus for init to find as it rescans it, and Add.Name names its
	// interface.
	Add *Network `json:"add,omitempty"`
	// Remove is a network to take away: the interface with Remove.MAC, whose
	// device is at Remove.PCI. Init has the kernel let go of the device.
	Remove *Network `json:"remove,omitempty"`
	// Route, if set, is the default routes after the change: IPv4's
	// through Gateway out of the interface with MAC, or none if Gateway is
	// empty, and IPv6's through Gateway6 out of the one with MAC6, or none.
	Route *Route `json:"route,omitempty"`
	// Embedded, if set, is where the embedded DNS server sends queries
	// after the change.
	Embedded string `json:"embedded,omitempty"`

	// In init's answer: Error says what failed, Present whether the device
	// is still the guest's after all, and Name what the interface is called.
	Error   string `json:"error,omitempty"`
	Present bool   `json:"present,omitempty"`
	Name    string `json:"name,omitempty"`
}

// Route is the default routes, IPv4's and IPv6's.
type Route struct {
	MAC      string `json:"mac"`
	Gateway  string `json:"gateway,omitempty"`
	MAC6     string `json:"mac6,omitempty"`
	Gateway6 string `json:"gateway6,omitempty"`
}

// EditHosts is a container's /etc/hosts with the lines naming hostname at
// the addresses remove lists taken out, and lines naming it at those add
// lists put at the end, as Docker edits the file as a running container
// joins and leaves networks. Other lines, the container's own edits among
// them, stay.
func EditHosts(content, hostname string, add, remove []string) string {
	var b strings.Builder
	for line := range strings.Lines(content) {
		if slices.ContainsFunc(remove, func(a string) bool { return strings.TrimRight(line, "\r\n") == a+"\t"+hostname }) {
			continue
		}
		b.WriteString(line)
	}
	for _, a := range add {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(a + "\t" + hostname + "\n")
	}
	return b.String()
}

// Resolv is what /etc/resolv.conf says.
type Resolv struct {
	Nameservers []string `json:"nameservers,omitempty"`
	Search      []string `json:"search,omitempty"`
	Options     []string `json:"options,omitempty"`
	// Embedded, if set, is the address init's embedded DNS server passes
	// queries on to: init serves DNS at 127.0.0.11, as Docker's embedded
	// server answers on a user-defined network, and resolv.conf names it in
	// place of Nameservers. Should init fail to serve it, Nameservers stand.
	Embedded string `json:"embedded,omitempty"`
}

// EmbeddedDNS is where init serves DNS for a container whose Resolv has
// Embedded, as Docker's embedded server does.
const EmbeddedDNS = "127.0.0.11"

// Mount kinds.
const (
	MountBind   = ""       // share Share of the virtio-fs device
	MountVolume = "volume" // the _data directory of volume disk Volume
	MountAnon   = "anon"   // an anonymous volume: a directory of this run's own
	MountTmpfs  = "tmpfs"  // a new tmpfs, mounted with Options
	// MountSocket is a Unix socket, at a File mount point, whose
	// connections reach the host's named pipe Pipe: init listens on it and
	// carries each connection to the host over vsock; see PipePort.
	MountSocket = "socket"
	// MountModules is Path, /lib/modules or below it, in the guest
	// kernel's modules, read-only, as a bind of the host's /lib/modules
	// gives a container its kernel's: the guest has no module files
	// (runwhp's kernel has no modules; another's come with --module), so
	// it is an empty /lib/modules/RELEASE, or an empty directory below it.
	MountModules = "modules"
	// MountCgroup is the container's cgroup, as at /sys/fs/cgroup, the
	// root of its cgroup namespace, as a bind of the host's /sys/fs/cgroup
	// gives with --cgroupns host: the container's namespace is always its
	// own here.
	MountCgroup = "cgroup"
	// MountLayers is Path in the files of the guest's layers Layers,
	// stacked as an image's are: a RUN --mount from= a stage or an image.
	// Init finds whether it is a file.
	MountLayers = "layers"
)

// Emulator is the QEMU emulators' layer and their binfmt_misc handlers.
type Emulator struct {
	// Layer is the layer's number among Layers and then ExtraLayers.
	Layer    int      `json:"layer"`
	Handlers []Binfmt `json:"handlers"`
	// Copy has init copy each emulator to memory, unless its handler is
	// registered already, and register the copy: a member's, whose layer
	// leaves the guest when it ends, while handlers stay the guest's.
	Copy bool `json:"copy,omitempty"`
}

// Binfmt is one binfmt_misc handler: the ELF files whose first bytes,
// masked, are Magic run with Interpreter.
type Binfmt struct {
	Name        string `json:"name"`
	Magic       string `json:"magic"` // hex
	Mask        string `json:"mask"`  // hex
	Interpreter string `json:"interpreter"`
	Flags       string `json:"flags"`
}

// Register is the line that registers b with binfmt_misc, its interpreter
// at path: name, type M, offset 0, magic and mask as \x escapes, the path
// and the flags.
func (b Binfmt) Register(path string) string {
	return ":" + b.Name + ":M::" + escapeHex(b.Magic) + ":" + escapeHex(b.Mask) + ":" + path + ":" + b.Flags
}

func escapeHex(h string) string {
	var sb strings.Builder
	for i := 0; i+1 < len(h); i += 2 {
		sb.WriteString(`\x`)
		sb.WriteString(h[i : i+2])
	}
	return sb.String()
}

// Mount is one mount in the container, at Target.
type Mount struct {
	Kind     string `json:"kind,omitempty"`
	Target   string `json:"target"`
	Share    int    `json:"share"`
	Volume   int    `json:"volume,omitempty"`
	Name     string `json:"name,omitempty"` // the volume's name, for messages
	File     bool   `json:"file,omitempty"` // the share is a file, not a directory
	ReadOnly bool   `json:"readonly,omitempty"`
	// Delegated says the share is on the virtio-fs device tagged
	// FSTagDelegated, whose FUSE connection caches writes, instead of the
	// one tagged FSTag. Each device numbers its shares from 0.
	Delegated bool `json:"delegated,omitempty"`
	// NoCopy leaves a new volume empty, instead of filling it with what the
	// image has at Target.
	NoCopy bool `json:"nocopy,omitempty"`
	// CopyUp fills an empty bind mount's share with what the image has at
	// Target, as a new volume is filled: containerd's volumes are host
	// directories, which nerdctl cannot fill, since runwhp's snapshotter
	// shows it no image files.
	CopyUp bool `json:"copyUp,omitempty"`
	// Options are a tmpfs's mount options: noexec, nosuid, nodev, ro, and
	// size, mode, uid, gid and nr_inodes as tmpfs takes them.
	Options string `json:"options,omitempty"`
	// Init, if set, gives a volume's _data directory this owner and mode
	// when init makes it, as a new RUN --mount=type=cache volume's, or a
	// socket its owner and mode, as a RUN --mount=type=ssh's, in place of
	// root's 0660.
	Init *MountInit `json:"init,omitempty"`
	// Pipe is a socket's named pipe on the host, as in
	// \\.\pipe\runwhp_engine, for the host's side; Source is what the
	// mount was asked for with, as in /var/run/docker.sock, for inspect.
	Pipe   string `json:"pipe,omitempty"`
	Source string `json:"source,omitempty"`
	// Layers are a MountLayers mount's layers, bottom first: their
	// numbers among the guest's, Layers and then ExtraLayers.
	Layers []int `json:"layerList,omitempty"`
	// Path is the absolute path in a MountLayers mount's files it mounts,
	// or the one a MountModules mount gives.
	Path string `json:"path,omitempty"`
	// Discard keeps what is written to a bind or MountLayers mount in the
	// guest's memory, and throws it away with the guest: a RUN
	// --mount=type=bind,rw's. The source is never written.
	Discard bool `json:"discard,omitempty"`
}

// MountInit is the owner and mode of a new volume's _data directory.
type MountInit struct {
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
	Mode uint32 `json:"mode"`
	// Seed, if set, fills a new volume with its files before anything
	// else, and gives _data its root's owner and mode in place of UID, GID
	// and Mode: a RUN --mount=type=cache,from='s. It is a bind or a
	// MountLayers mount, of a directory, with no Target.
	Seed *Mount `json:"seed,omitempty"`
}

// Control is a message from the host to init.
type Control struct {
	// Signal, when not zero, is sent to the container process, or with
	// Group to its whole process group, as a terminal's Ctrl+C would be, or
	// with All to every process in the container.
	Signal int  `json:"signal,omitempty"`
	Group  bool `json:"group,omitempty"`
	All    bool `json:"all,omitempty"`
	// Start starts the process of a container booted with Spec.WaitStart.
	Start bool `json:"start,omitempty"`
	// Rows and Cols, when both are set, are the terminal's new size.
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	// Stats, when not zero, asks init for the guest's statistics, which
	// it sends back in an Event with GuestStats.Seq set to Stats.
	Stats uint64 `json:"stats,omitempty"`
	// Top, when not zero, asks init for the container's processes, which
	// it sends back in an Event with Processes.Seq set to Top.
	Top uint64 `json:"top,omitempty"`
	// Time, when not zero, is the host's wall clock as the message left
	// it, in nanoseconds since the Unix epoch. Init brings the guest's
	// clock to it: gradually when it is close, at once when not.
	Time int64 `json:"time,omitempty"`
	// Shutdown ends a guest booted with Spec.Serve set to ServeRoot: init
	// freezes its file systems and resets the machine, as after a
	// container's process.
	Shutdown bool `json:"shutdown,omitempty"`
	// Limits, when set, replaces the limits on the container's processes.
	// Init answers with an Event whose Limits has the same Seq.
	Limits *NewLimits `json:"limits,omitempty"`
	// Freeze, when set, freezes the container's processes, or with Frozen
	// false thaws them, as docker pause and unpause do. Init answers with
	// an Event whose Freeze has the same Seq, once they are, or with Error.
	Freeze *Freeze `json:"freeze,omitempty"`
	// Network, when set, gives the container a network or takes one away.
	// Init answers with an Event whose Network has the same Seq.
	Network *NetworkChange `json:"network,omitempty"`
	// MemoryShrink says the host has asked the guest's virtio-mem driver
	// to give memory back: init follows MemTotal closely while it falls, so
	// that the container's memory.high stays under it.
	MemoryShrink bool `json:"memoryShrink,omitempty"`
	// Member, when set, starts or ends a member. Init answers a start
	// with an Event whose Member has the same Seq, and says when a member
	// has ended in an Event of its own.
	Member *Member `json:"member,omitempty"`
	// Unplugged says the host has taken the devices at these PCI addresses
	// off the bus, which init's kernel let go of: init rescans the bus only
	// once those it let go of have left it.
	Unplugged []string `json:"unplugged,omitempty"`
	// ServeVolume, when set, has init serve a volume whose disk the
	// container has to other containers. Init answers with an Event whose
	// ServeVolume has the same Seq.
	ServeVolume *ServeHeld `json:"serveVolume,omitempty"`
}

// Freeze asks init to freeze or thaw the container's processes, and is
// init's answer. Init itself, and so the clock, statistics and the file
// server, are not frozen.
type Freeze struct {
	Seq    uint64 `json:"seq"`
	Frozen bool   `json:"frozen"`
	Error  string `json:"error,omitempty"`
}

// Event is a message from init to the host.
type Event struct {
	// Ready: with Spec.WaitStart, the container is prepared, and init waits
	// for Control.Start.
	Ready bool `json:"ready,omitempty"`
	// Started: the container process runs, as Pid.
	Started bool `json:"started,omitempty"`
	Pid     int  `json:"pid,omitempty"`
	// Ended: the container's processes have all ended, and what is left of
	// their output is on its way: Exited follows once the host has it.
	Ended bool `json:"ended,omitempty"`
	// Exited: the process has ended with Exit, or could not be started, as
	// Error says. Init sends it once, last, just before it resets the
	// machine; with Spec.StepEnd, also once before, without Final, as the
	// process ends.
	Exited bool   `json:"exited,omitempty"`
	Exit   int    `json:"exit,omitempty"`
	Error  string `json:"error,omitempty"`
	// Final, with Exited: what the container wrote that is meant to last
	// has reached the host, and init has nothing left to do but reset the
	// machine, which the host may as well stop now.
	Final bool `json:"final,omitempty"`
	// Trace, with Exited and Spec.Trace, is when init reached each step.
	Trace []Stamp `json:"trace,omitempty"`
	// Stats answers Control.Stats.
	Stats *GuestStats `json:"stats,omitempty"`
	// Top answers Control.Top.
	Top *Processes `json:"top,omitempty"`
	// Freeze answers Control.Freeze.
	Freeze *Freeze `json:"freeze,omitempty"`
	// Limits answers Control.Limits.
	Limits *NewLimits `json:"limits,omitempty"`
	// Memory reports the guest's memory, in a guest that grows: at once
	// as the container crosses memory.high, and every MemoryReportPeriod
	// besides.
	Memory *MemoryReport `json:"memory,omitempty"`
	// Network answers Control.Network.
	Network *NetworkChange `json:"network,omitempty"`
	// Member answers Control.Member, or says a member has ended.
	Member *Member `json:"member,omitempty"`
	// Listen, with Spec.HostNetwork.Publish, says which ports the
	// container has started and stopped listening on.
	Listen *ListenChange `json:"listen,omitempty"`
	// ServeVolume answers Control.ServeVolume.
	ServeVolume *ServeHeld `json:"serveVolume,omitempty"`
	// Handover, sent as init ends, before Exited, is the sessions of the
	// volumes it served, handed on.
	Handover *Handover `json:"handover,omitempty"`
}

// HostNetwork is how a guest takes part in the host's network, on its
// first network, the default one, whose gateway reaches the host's
// loopback.
type HostNetwork struct {
	// Redirect sends what the container sends to loopback, 127.0.0.0/8
	// and ::1, to the gateway instead, on the same port, when no socket
	// of the guest's is there to take it.
	Redirect bool `json:"redirect,omitempty"`
	// Publish has init report the ports the container listens on, for
	// the host to publish on the same ports, and take what the host sends
	// a port the container listens on at loopback alone to that address.
	Publish bool `json:"publish,omitempty"`
}

// ListenChange is a change to the ports the container listens on: TCP
// ports with a listening socket, and UDP ports a socket is bound to
// outside the ephemeral range.
type ListenChange struct {
	Add    []Listener `json:"add,omitempty"`
	Remove []Listener `json:"remove,omitempty"`
}

// Listener is a port the container listens on.
type Listener struct {
	Proto string `json:"proto"` // "tcp" or "udp"
	Port  uint16 `json:"port"`
}

// MemoryReport is the guest's memory as /proc/meminfo gives it, and how
// many times the container has crossed memory.high.
type MemoryReport struct {
	MemTotal     uint64 `json:"memTotal"`
	MemAvailable uint64 `json:"memAvailable"`
	High         uint64 `json:"high"`
	// Thrash is how many of the container's pages it has read back after
	// they were reclaimed: its cgroup's workingset_refault_file and
	// _anon. At is when init read that, in nanoseconds of the guest's
	// monotonic clock.
	Thrash uint64 `json:"thrash,omitempty"`
	At     int64  `json:"at,omitempty"`
	// OOM, in a report sent as the OOM killer killed one of the
	// container's processes, describes the guest's memory then.
	OOM string `json:"oom,omitempty"`
}

// MemoryReportPeriod is how often a guest that grows reports its memory
// when the container crosses nothing.
const MemoryReportPeriod = 10 * time.Second

// Stamp is when init reached a step of a boot, on the guest's monotonic
// clock. The step named StampStarted is when it sent Started, which the host
// notes as it reads it, and so places the others on its own clock.
type Stamp struct {
	Name string `json:"name"`
	NS   int64  `json:"ns"`
}

// StampStarted names the Stamp init takes as it sends Started.
const StampStarted = "started"

// Processes is init's list of the container's processes: every process
// in the guest but init itself and the kernel's own, as ps would show
// them in the container's PID namespace.
type Processes struct {
	Seq   uint64    `json:"seq"`
	Procs []Process `json:"procs"`
	// MemTotal is the guest's RAM, in bytes, for each process's share.
	MemTotal uint64 `json:"memTotal"`
	// Now is the guest's clock as init listed the processes.
	Now   time.Time `json:"now"`
	Error string    `json:"error,omitempty"`
}

// Process is one process, from /proc/PID/stat, status and cmdline.
type Process struct {
	PID     int    `json:"pid"`
	PPID    int    `json:"ppid"`
	PGID    int    `json:"pgid"`
	SID     int    `json:"sid"`
	TPGID   int    `json:"tpgid"` // the terminal's foreground process group
	UID     uint32 `json:"uid"`
	User    string `json:"user,omitempty"` // in the container's /etc/passwd
	State   string `json:"state"`          // R, S, D, Z, T...
	TTY     uint32 `json:"tty,omitempty"`  // the terminal's device number
	Nice    int    `json:"nice,omitempty"`
	Threads int    `json:"threads"`
	// Start is when it started; CPU the processor time it has used.
	Start time.Time     `json:"start"`
	CPU   time.Duration `json:"cpu"`
	// VSZ and RSS are its virtual and resident memory, in bytes.
	VSZ  uint64   `json:"vsz"`
	RSS  uint64   `json:"rss"`
	Comm string   `json:"comm"`
	Args []string `json:"args,omitempty"`
}

// GuestStats is what init reports of the guest when the host asks.
type GuestStats struct {
	Seq uint64 `json:"seq"`
	// MemTotal, MemFree, MemAvailable and Cached are /proc/meminfo's, in
	// bytes.
	MemTotal     uint64 `json:"memTotal"`
	MemFree      uint64 `json:"memFree,omitempty"`
	MemAvailable uint64 `json:"memAvailable"`
	Cached       uint64 `json:"cached"`
	// Tasks counts the threads of every process in the guest but init and
	// the kernel's own, as a container's pids.current would.
	Tasks int `json:"tasks"`
	// A member init reports its container's own, of its cgroup: MemTotal
	// less MemAvailable is the cgroup's memory.current, and CPUTime its
	// processor time, in microseconds.
	CPUTime uint64 `json:"cpuTime,omitempty"`
}

// Status is how the container ended.
type Status struct {
	Exit  int    `json:"exit"`
	Error string `json:"error,omitempty"` // set when the process could not be started
}

// Exit codes, as Docker uses them.
const (
	ExitRuntime      = 125 // runwhp itself failed
	ExitCannotInvoke = 126 // the command exists but cannot be executed
	ExitNotFound     = 127 // the command does not exist
	ExitSignalBase   = 128 // plus the signal number that killed the process
)

// ExecPort is the vsock port on which init serves runwhp exec, once the
// container's process has started.
//
// runwhp exec opens a control connection and sends an ExecHello with Exec.
// Init answers with an ExecEvent naming the session and the streams it
// wants, or saying why it cannot run the command. The host opens one more
// connection per stream, each starting with an ExecHello that attaches it,
// followed by the stream's bytes: stdin from the host, stdout and stderr
// to it, or with a terminal stdout alone. Once every stream is attached,
// init starts the process and sends an ExecEvent with its pid. On the
// control connection the host then sends Control messages, signals and
// terminal sizes, and init sends a last ExecEvent when the process has
// exited and its output has been sent. A process started with Detach gets
// /dev/null and no streams, and goes on if the host closes the session
// once it has started; init reports its end to a host that did not.
//
// When the container's process exits, init kills every process left,
// those of runwhp exec included.
const ExecPort = 1024

// PipePort is the host's vsock port for MountSocket mounts. For each
// connection made to a socket, init connects to it and sends a
// SocketHello line; the host answers with one byte, SocketOK once it has
// connected to the mount's pipe, anything else if it could not, and then
// carries bytes both ways, each side's half-close included.
const PipePort = 1027

// SocketHello opens a connection to PipePort.
type SocketHello struct {
	Token string `json:"token"`
	Mount int    `json:"mount"` // the socket's index in Spec.Mounts
}

// SocketOK is the host's answer to a SocketHello it has connected.
const SocketOK = 0

// Exec describes a process for runwhp exec.
type Exec struct {
	Args []string `json:"args"`
	// Env is added to the container's environment.
	Env []string `json:"env,omitempty"`
	// Cwd defaults to the container's working directory, and must exist.
	Cwd string `json:"cwd,omitempty"`
	// User defaults to the container's user.
	User   string `json:"user,omitempty"`
	Stdin  bool   `json:"stdin,omitempty"`
	TTY    bool   `json:"tty,omitempty"`
	Rows   uint16 `json:"rows,omitempty"`
	Cols   uint16 `json:"cols,omitempty"`
	Detach bool   `json:"detach,omitempty"`
	// Privileged gives the command every capability, whatever the
	// container's are, or Caps.
	Privileged bool `json:"privileged,omitempty"`
	// Caps and NoNewPrivileges, if set, are the command's instead of the
	// container's: an OCI exec's process says them, as runc takes them.
	Caps            *Caps `json:"caps,omitempty"`
	NoNewPrivileges *bool `json:"noNewPrivileges,omitempty"`
}

// ExecHello is the first line on each runwhp exec connection.
type ExecHello struct {
	Exec *Exec `json:"exec,omitempty"`
	// Attach and Stream attach a connection to a session's stream.
	Attach string `json:"attach,omitempty"`
	Stream string `json:"stream,omitempty"`
}

// ExecEvent is a message from init on a runwhp exec control connection.
type ExecEvent struct {
	ID      string   `json:"id,omitempty"`
	Streams []string `json:"streams,omitempty"`
	Started bool     `json:"started,omitempty"`
	Pid     int      `json:"pid,omitempty"`
	Exited  bool     `json:"exited,omitempty"`
	Exit    int      `json:"exit,omitempty"`
	Error   string   `json:"error,omitempty"`
}
