// Package container keeps runwhp's containers in the store: each one's
// configuration, resolved once when it is created, its state, its writable
// layer and its log.
package container

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
)

// ConfigVersion is the version of Config this runwhp writes.
const ConfigVersion = 1

// BindOwnerLabel is the label, the container's or its image's, that names
// the user host files in bind mounts belong to when they have no owner of
// their own, as --user names one. Its value empty, they belong to the
// container's user, as without it.
const BindOwnerLabel = "io.runwhp.bind-owner"

// Config is everything needed to boot a container, resolved when it is
// created, so that starting it again does not depend on who starts it: its
// working directory, environment or flags.
type Config struct {
	Version int       `json:"version"`
	ID      string    `json:"id"`
	Created time.Time `json:"created"`

	// Image is the reference as given; ImageName the normalized one, as in
	// index.docker.io/library/alpine:3.20; ImageDigest the manifest's.
	Image       string `json:"image"`
	ImageName   string `json:"imageName,omitempty"`
	ImageDigest string `json:"imageDigest,omitempty"`
	// ImageID is the image's ID, its configuration's digest, which commit
	// builds on, and which keeps that configuration in the store.
	ImageID string `json:"imageID,omitempty"`
	// Platform is the image's platform, os/arch[/variant], as its
	// configuration names it; empty for linux/amd64.
	Platform string `json:"platform,omitempty"`
	// Layers are the image's layers by diff ID, bottom first. LayerFiles
	// are ext4 files instead: given with --layer, for development, or a
	// containerd snapshot's.
	Layers     []string `json:"layers,omitempty"`
	LayerFiles []string `json:"layerFiles,omitempty"`
	// ExtraLayers are more layers by diff ID, after Layers on the same
	// disk, which are no part of the root: what a build step's mounts
	// from= a stage or an image take.
	ExtraLayers []string `json:"extraLayers,omitempty"`
	// ExtraRoots are the layers of other images, whose files a FreeBSD
	// container mounts some of: a MountLayers mount's Layers has one's
	// number.
	ExtraRoots [][]string `json:"extraRoots,omitempty"`
	// RWPath is the writable layer, when it is not the container's own
	// rw.ext4: a containerd snapshot's, kept with it rather than with the
	// container.
	RWPath string `json:"rwPath,omitempty"`
	// Containerd names the containerd task the container runs, for one a
	// containerd shim made.
	Containerd *ContainerdTask `json:"containerd,omitempty"`

	// The process. Entrypoint and Cmd are Args, split as Docker keeps
	// them, for commit; containers made before iteration 15 lack them.
	Args       []string `json:"args"`
	Entrypoint []string `json:"entrypoint,omitempty"`
	Cmd        []string `json:"cmd,omitempty"`
	Env        []string `json:"env,omitempty"`
	Cwd        string   `json:"cwd,omitempty"`
	User       string   `json:"user,omitempty"`
	// GroupAdd are --group-add's groups, names or gids.
	GroupAdd   []string `json:"groupAdd,omitempty"`
	StopSignal string   `json:"stopSignal,omitempty"` // --stop-signal, or the image's STOPSIGNAL
	// StopTimeout is how many seconds stop waits after the stop signal
	// before SIGKILL, when it is not told: --stop-timeout's. Nil means 10.
	StopTimeout *int `json:"stopTimeout,omitempty"`
	// Healthcheck is the check the container's runwhp runs while it runs,
	// or nil.
	Healthcheck *Healthcheck `json:"healthcheck,omitempty"`
	Stdin       bool         `json:"stdin,omitempty"`
	// StdinOnce, for a container in the background whose input is open to
	// attached runwhps, ends that input when the first of them ends its
	// own, as docker create -i does. Without it, the input stays open.
	StdinOnce bool `json:"stdinOnce,omitempty"`
	TTY       bool `json:"tty,omitempty"`

	// Labels are the image's labels, with --label-file's and --label's over
	// them, as Docker keeps a container's.
	Labels map[string]string `json:"labels,omitempty"`

	Hostname string `json:"hostname"`
	// Domainname is --domainname: the UTS domain name, and the FQDN's in
	// /etc/hosts.
	Domainname string `json:"domainname,omitempty"`
	// Hosts are extra /etc/hosts lines, "ADDRESS NAME".
	Hosts []string `json:"hosts,omitempty"`
	// Network says the container has a network device: on the default
	// network, or on each of Networks.
	Network bool `json:"network"`
	// NetworkMode is the network --network named first: user, none, host,
	// container:ID or a network's name, as Docker's HostConfig keeps it.
	// A container on host has Network, the default network's link, which
	// takes it beyond the host. Empty, as in
	// containers made before iteration 18, means user or none, as Network
	// says.
	NetworkMode string `json:"networkMode,omitempty"`
	// Networks are the user-defined networks the container is on, by name:
	// the first is its primary, with the default route, as Docker routes
	// through the network whose name sorts first. With any, the container
	// is not on the default network.
	Networks []Attachment `json:"networks,omitempty"`
	// Publish are the ports published on the host, as asked for: a random
	// host port is 0, and State.Ports has what each boot bound.
	Publish     []netstack.Port `json:"publish,omitempty"`
	HostGateway bool            `json:"hostGateway,omitempty"`
	// DNS, DNSSearch and DNSOptions are --dns, --dns-search and
	// --dns-option's, as Docker's HostConfig keeps them: on the default
	// network resolv.conf's servers, search domains and options; on a
	// user-defined one, where the embedded server answers, the servers it
	// passes other names to. A search domain of "." means none.
	DNS        []string `json:"dns,omitempty"`
	DNSSearch  []string `json:"dnsSearch,omitempty"`
	DNSOptions []string `json:"dnsOptions,omitempty"`
	// Expose are the ports the container says it listens on, "80/tcp", as
	// Docker's ExposedPorts: its image's, --expose's and the published
	// ones. Containers made before iteration 21 have none.
	Expose []string `json:"expose,omitempty"`
	// PublishAll says -P published the exposed ports, among Publish.
	PublishAll bool `json:"publishAll,omitempty"`
	// MacAddress is the MAC --mac-address asked for on runwhp's default
	// network; empty is netstack.GuestMAC. A user-defined network's is its
	// Attachment's.
	MacAddress string `json:"macAddress,omitempty"`

	// Shares are the host directories and files bound into the container,
	// numbered as Mounts number them; Volumes the named volumes, one disk
	// each; Mounts every mount init makes, parents first.
	Shares  []Share           `json:"shares,omitempty"`
	Volumes []Volume          `json:"volumes,omitempty"`
	Mounts  []guestspec.Mount `json:"mounts,omitempty"`
	// VolumesFrom are --volumes-from's sources, SRC[:ro|:rw], as given:
	// their mounts are among Mounts, copied when the container was made.
	VolumesFrom []string `json:"volumesFrom,omitempty"`
	// BindOwner is the user, as User names one, that the Shares' files
	// without an owner of their own belong to: BindOwnerLabel's, or a dev
	// container's remoteUser. Empty means the container's user, as does one
	// the image lacks if BindOwnerOptional is set.
	BindOwner         string `json:"bindOwner,omitempty"`
	BindOwnerOptional bool   `json:"bindOwnerOptional,omitempty"`

	Memory      uint64 `json:"memory"`
	CPUs        int    `json:"cpus"`
	StorageSize int64  `json:"storageSize"`

	// Kernel is the bzImage --kernel or RUNWHP_KERNEL named. Empty means
	// runwhp's own kernel, whichever runwhp boots it.
	Kernel string `json:"kernel,omitempty"`
	// Emulator is the ext4 image of the QEMU emulators, in the store, for
	// a container of a platform the host does not run natively; empty for
	// one it does.
	Emulator string `json:"emulator,omitempty"`
	// Development flags: the guest init and kernel modules to use.
	GuestInit string   `json:"init,omitempty"`
	Modules   []string `json:"modules,omitempty"`
	Debug     bool     `json:"debug,omitempty"`

	// HideMountPoints keeps the mount points of Mounts out of the writable
	// layer, as a build step's are.
	HideMountPoints bool `json:"hideMountPoints,omitempty"`
	// Privileged is --privileged: the container's cgroup read-write, with
	// controllers to delegate, /sys read-write, and more devices.
	Privileged bool `json:"privileged,omitempty"`
	// Confined says the container has Docker's default capabilities, with
	// CapAdd's and without CapDrop's, unless it is Privileged. One made
	// before iteration 33 is not, and has every capability.
	Confined bool `json:"confined,omitempty"`
	// CapAdd and CapDrop are --cap-add's and --cap-drop's capabilities, as
	// Docker keeps them: CAP_NET_ADMIN, say, or ALL.
	CapAdd  []string `json:"capAdd,omitempty"`
	CapDrop []string `json:"capDrop,omitempty"`
	// DeviceCgroupRules are --device-cgroup-rule's, "c 1:3 rwm" say: what
	// the container may open beyond Docker's devices.
	DeviceCgroupRules []string `json:"deviceCgroupRules,omitempty"`
	// SpecSeccomp and SpecDevices are what a containerd client's Linux spec
	// gives the shim, as runc takes them: a seccomp profile its client
	// resolved, and device rules, in place of Docker's.
	SpecSeccomp *specs.LinuxSeccomp       `json:"specSeccomp,omitempty"`
	SpecDevices []specs.LinuxDeviceCgroup `json:"specDevices,omitempty"`
	// Init is --init: a small init is the container's PID 1, which runs
	// its command, passes it signals and reaps what is left to it, as
	// Docker's docker-init.
	Init bool `json:"dockerInit,omitempty"`
	// SecurityOpt are --security-opt's options, and NoNewPrivileges what
	// they say of it.
	SecurityOpt     []string `json:"securityOpt,omitempty"`
	NoNewPrivileges bool     `json:"noNewPrivileges,omitempty"`
	// MaskedPaths are hidden from the container, and ReadonlyPaths
	// read-only to it.
	MaskedPaths   []string `json:"maskedPaths,omitempty"`
	ReadonlyPaths []string `json:"readonlyPaths,omitempty"`
	// ReadOnly is --read-only, ShmSize --shm-size's bytes, 0 for the
	// default, and Sysctls --sysctl's kernel parameters, by name.
	ReadOnly bool              `json:"readOnly,omitempty"`
	ShmSize  int64             `json:"shmSize,omitempty"`
	Sysctls  map[string]string `json:"sysctls,omitempty"`
	// NanoCPUs is --cpus in billionths of a CPU, unless it is the whole
	// number CPUs: the quota the container's processes have of their VM's
	// vCPUs. PidsLimit is how many processes and threads they may be; 0
	// is no limit.
	NanoCPUs  int64 `json:"nanoCPUs,omitempty"`
	PidsLimit int64 `json:"pidsLimit,omitempty"`
	// CpusetCpus is --cpuset-cpus, as given: the host CPUs the VM's vCPUs
	// run on, which VCPUs are no more than. CpusetMems is --cpuset-mems,
	// checked and kept.
	CpusetCpus string `json:"cpusetCpus,omitempty"`
	CpusetMems string `json:"cpusetMems,omitempty"`
	// Ulimits are --ulimit's.
	Ulimits []Ulimit `json:"ulimits,omitempty"`

	// AutoRemove removes the container when it stops, as --rm asks.
	AutoRemove bool `json:"autoRemove,omitempty"`
	// Restart is when the runwhp running the container starts it again.
	Restart RestartPolicy `json:"restart,omitzero"`

	// The log: LogDriver is LogDriverLocal, runwhp's own, or LogDriverNone;
	// empty means local. LogDriverJSONFile is runwhp's own too, under the
	// name it was asked for by, which Docker's clients look for. LogMaxSize and LogMaxFiles bound it, 0 meaning
	// the defaults and a negative LogMaxSize no bound.
	LogDriver   string `json:"logDriver,omitempty"`
	LogMaxSize  int64  `json:"logMaxSize,omitempty"`
	LogMaxFiles int    `json:"logMaxFiles,omitempty"`
}

// Attachment is a container's place on a user-defined network.
type Attachment struct {
	// Network is the network's ID, and Name its name.
	Network string `json:"network"`
	Name    string `json:"name"`
	// Aliases are further names the container has on the network.
	Aliases []string `json:"aliases,omitempty"`
	// IPv4 is the address --ip asked for, and IPv6 the one --ip6 asked
	// for; empty means any.
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
	// MAC is the MAC address --mac-address asked for on the network, as
	// 02:00:00:aa:bb:cc; empty is runwhp's, from the container's address.
	MAC string `json:"mac,omitempty"`
	// Links are --link's on the network, NAME:ALIAS: ALIAS names, for this
	// container alone, whichever container on the network NAME names then,
	// as Docker's links on a user-defined network. Nothing checks NAME.
	Links []string `json:"links,omitempty"`
}

// DefaultNetworkMAC is the container's MAC on runwhp's default network.
func (c *Config) DefaultNetworkMAC() [6]byte {
	if hw, err := net.ParseMAC(c.MacAddress); err == nil && len(hw) == 6 {
		return [6]byte(hw)
	}
	return netstack.GuestMAC
}

// Confine gives the container Docker's default confinement, as one that
// asks for nothing has it.
func (c *Config) Confine() {
	c.Confined = true
	c.MaskedPaths, c.ReadonlyPaths = guestspec.DefaultMaskedPaths, guestspec.DefaultReadonlyPaths
}

// Caps bounds the capabilities of the container's processes; nil means
// every one.
func (c *Config) Caps() *guestspec.Caps {
	if !c.Confined || c.Privileged {
		return nil
	}
	caps := guestspec.ContainerCaps(c.CapAdd, c.CapDrop)
	return &caps
}

// Mode is the container's network mode, as NetworkMode keeps it.
func (c *Config) Mode() string {
	switch {
	case c.NetworkMode != "":
		return c.NetworkMode
	case len(c.Networks) > 0:
		return c.Networks[0].Name
	case c.Network:
		return "user"
	}
	return "none"
}

// ErrNetworksRunning refuses to connect or disconnect a running container
// whose guest cannot take or give up a network as it runs.
var ErrNetworksRunning = errors.New("cannot change the networks of this running container")

// NetworkContainerPrefix starts the NetworkMode of a container made with
// --network container:NAME, before the ID of the container whose network
// it shares.
const NetworkContainerPrefix = "container:"

// NetworkContainer is the ID of the container whose network this one
// shares, if it was made with --network container:NAME: it runs in that
// container's guest.
func (c *Config) NetworkContainer() (string, bool) {
	if id, ok := strings.CutPrefix(c.NetworkMode, NetworkContainerPrefix); ok {
		return id, true
	}
	return "", false
}

// NetworkHost is the NetworkMode of a container on the host's network,
// made with --network host.
const NetworkHost = "host"

// HostNetwork reports whether the container is on the host's network: the
// ports it listens on are the host's, and its localhost reaches the host's.
func (c *Config) HostNetwork() bool { return c.NetworkMode == NetworkHost }

// ErrSharedNetwork refuses to connect a container that shares another's
// network, or the host's, to a network, in Docker's words.
var ErrSharedNetwork = errors.New("container sharing network namespace with another container or host cannot be connected to any other network")

// Refusals to connect a container to the host's network, or to take one
// off it, in Docker's words: a container is on it from its making to its
// end.
var (
	ErrConnectHost    = errors.New("cannot connect container to host network - container must be created in host network mode")
	ErrDisconnectHost = errors.New("cannot disconnect container from host network - container was created in host network mode")
)

// Connect is the configuration with the container on network a too, which
// it must not be on yet. A container on none cannot join another, nor can
// one that shares another's network or the host's. One on runwhp's default
// network moves to a, where Docker's would be on both: the default network
// keeps every container alone, and gives it nothing a user-defined network
// does not, the host, the outside and published ports. Only one that is not
// running can move: see DefaultNetworkRunning.
func (c *Config) Connect(a Attachment) (*Config, error) {
	if _, ok := c.NetworkContainer(); ok || c.HostNetwork() {
		return nil, ErrSharedNetwork
	}
	switch c.Mode() {
	case "none":
		return nil, errors.New("container cannot be connected to multiple networks with one of the networks in private (none) mode")
	case "user":
		n := *c
		n.NetworkMode = a.Name
		n.Networks = []Attachment{a}
		n.Network = true
		return &n, nil
	}
	for _, x := range c.Networks {
		if x.Network == a.Network {
			return nil, fmt.Errorf("endpoint with name %s already exists in network %s", c.ID[:12], a.Name)
		}
	}
	n := *c
	n.Networks = append(append([]Attachment(nil), c.Networks...), a)
	SortNetworks(n.Networks)
	n.Network = true
	return &n, nil
}

// DefaultNetworkRunning refuses to connect a running container on runwhp's
// default network to network name: its guest cannot leave the default
// network as it runs.
func DefaultNetworkRunning(id, name string) error {
	return fmt.Errorf("container %s runs on runwhp's default network, which it cannot leave as it runs: stop it first, or make it with --network %s", id, name)
}

// Disconnect is the configuration with the container off the network with
// the ID id, called name. Off its last network, it has loopback alone, as
// with Docker.
func (c *Config) Disconnect(id, name string) (*Config, error) {
	if c.HostNetwork() && name == NetworkHost {
		return nil, ErrDisconnectHost
	}
	n := *c
	n.Networks = nil
	for _, x := range c.Networks {
		if x.Network != id {
			n.Networks = append(n.Networks, x)
		}
	}
	if len(n.Networks) == len(c.Networks) {
		return nil, fmt.Errorf("container %s is not connected to network %s", c.ID, name)
	}
	n.Network = len(n.Networks) > 0
	return &n, nil
}

// SortNetworks puts the attachments in the order the guest is given them:
// by name, the primary first.
func SortNetworks(as []Attachment) {
	sort.SliceStable(as, func(i, j int) bool { return as[i].Name < as[j].Name })
}

// ContainerdTask is the containerd namespace and container ID of a
// container a containerd shim runs.
type ContainerdTask struct {
	Namespace string `json:"namespace"`
	ID        string `json:"id"`
}

// Log drivers.
const (
	LogDriverLocal    = "local"
	LogDriverNone     = "none"
	LogDriverJSONFile = "json-file"
)

// KeepsLog reports whether the container keeps a log.
func (c *Config) KeepsLog() bool { return c.LogDriver != LogDriverNone }

// LogOptions are the bounds of the container's log.
func (c *Config) LogOptions() LogOptions {
	o := LogOptions{MaxSize: c.LogMaxSize, MaxFiles: c.LogMaxFiles}
	if o.MaxSize == 0 {
		o.MaxSize = DefaultLogMaxSize
	}
	if o.MaxFiles == 0 {
		o.MaxFiles = DefaultLogMaxFiles
	}
	return o
}

// Share is a host directory or file bound into the container.
type Share struct {
	Path     string `json:"path"` // absolute
	File     bool   `json:"file,omitempty"`
	ReadOnly bool   `json:"readonly,omitempty"`
	Target   string `json:"target"`
	// Create makes a missing directory at Path again, as -v does.
	Create bool `json:"create,omitempty"`
	// Delegated lets the guest cache writes, which reach the host later:
	// such shares are served by a file system of their own.
	Delegated bool `json:"delegated,omitempty"`
}

// Volume is a named volume the container mounts.
type Volume struct {
	Name string `json:"name"`
	// Size is the size to make it with, should it be missing.
	Size int64 `json:"size"`
	// Root, if set, is the store the volume is in, instead of the
	// container's: a build cache mount's are in the build cache's.
	Root string `json:"root,omitempty"`
	// Exclusive says the container has the volume's disk itself, shared
	// or not, and never shares it: a volume's server's own, and the
	// BuildKit builder's, whose overlayfs cannot have its upper layer on
	// FUSE.
	Exclusive bool `json:"exclusive,omitempty"`
	// Anonymous says the container mounts it without having named it: it
	// was made for the container, or carried over from the one it replaces,
	// and goes with it when its volumes are to.
	Anonymous bool `json:"anonymous,omitempty"`
}
