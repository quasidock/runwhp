//go:build windows

package vmm

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/ctrllink"
	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/emulator"
	"github.com/quasidock/runwhp/internal/fstrace"
	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hostfs"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
	"github.com/quasidock/runwhp/internal/volume"
)

// BootIO is where a container's streams go.
type BootIO struct {
	// Stdin is the container's standard input, when its config asks for
	// one; nil gives it end of file at once.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Terminal says this process's console is the container's: with -t it
	// is put in raw mode and its size followed.
	Terminal bool
	// Diag takes runwhp's own diagnostics: the kernel console with
	// --debug, and its last lines when something fails.
	Diag io.Writer
}

// ForegroundIO is a foreground run's: this process's standard streams.
func ForegroundIO(cfg *container.Config) BootIO {
	bio := BootIO{Stdout: os.Stdout, Stderr: os.Stderr, Terminal: true, Diag: os.Stderr}
	if cfg.Stdin {
		bio.Stdin = os.Stdin
		if IsTerminal(os.Stdin) {
			bio.Stdin = &ConsoleReader{h: windows.Handle(os.Stdin.Fd()), lines: !cfg.TTY}
		}
	}
	return bio
}

// bootHooks tell bootContainer's caller how the container is doing.
type bootHooks struct {
	// waitStart boots the container without starting its process: ready
	// is called once it is prepared, and the process starts when the
	// caller sends a Control with Start.
	waitStart bool
	ready     func()
	// creating says nobody has asked for the container's start yet: it can
	// wait for a volume a running container holds, and for its ports.
	// reaching says a cp asks for its files meanwhile: a running container
	// that has a volume's disk serves it the volume then.
	creating, reaching bool
	// started, if set, is called when the container process has started,
	// with its pid in the guest.
	started func(pid int)
	// failed, if set, is given the last kernel console lines when the VM
	// failed, or stopped without saying how the container ended.
	failed func(console []string)
	// attached, if set, is given what reaches into the VM before it boots.
	attached func(*vmHandles)
	// ended, if set, is called once the container's processes have ended,
	// when the last of their output is still coming.
	ended func()
	// stepEnded, if set, boots the guest as a build step's
	// (Spec.StepEnd): it is called with how the process ended, and init
	// serves the root until asked to end.
	stepEnded func(guestspec.Status)
	// stopped, if set, is called once the guest has stopped, before its
	// devices drain.
	stopped func()
	// handover, if set, is called with the sessions of the volumes the
	// guest served that it handed on as it ended.
	handover func(*guestspec.Handover)
}

// vmHandles are what the runwhp running a container reaches its VM
// through while it runs.
type vmHandles struct {
	vsock *virtio.Vsock
	// link is the control link, of a guest without vsock: FreeBSD's.
	link    *ctrllink.Link
	network *guestNetwork
	blks    []*virtio.Blk
	probe   *vm.Probe
	guest   *guestStats
	top     *guestTop
	freezer *guestFreezer
	limiter *guestLimiter
	// networker asks init to change the container's networks.
	networker *guestNetworker
	// volumes asks init to serve a volume whose disk the VM has.
	volumes *guestVolumes
	// logf is the VM's debug log.
	logf func(string, ...any)
	// plug, in a guest that grows, plugs its memory.
	plug *memPlug
	cpus int // its vCPUs
	// directVolumes are the volumes whose disks the VM has.
	directVolumes []string
	// members are the containers that run in the guest, sharing its
	// network.
	members *memberHost
	// joined, set for a member, which has no VM of its own, reaches its
	// member init in its host's guest.
	joined *joinedGuest
}

// dial connects to init's server on vsock port p, the member init's for a
// member.
func (h *vmHandles) dial(ctx context.Context, p uint32) (GuestConn, error) {
	if h.joined != nil {
		return h.joined.dial(ctx, p)
	}
	if h.link != nil {
		return h.link.Dial(ctx, p)
	}
	return h.vsock.Dial(ctx, p)
}

// givesWay says whether a container's guest gives way to others while it
// keeps the host's processors busy: unless RUNWHP_CPU_PRIORITY is normal.
func givesWay(logf func(string, ...any)) bool {
	switch v := os.Getenv("RUNWHP_CPU_PRIORITY"); v {
	case "", "auto":
		return true
	case "normal":
		return false
	default:
		logf("RUNWHP_CPU_PRIORITY=%q is neither auto nor normal; ignored", v)
		return true
	}
}

// Page cache reclaim: once the guest has been idle for reclaimIdle, init
// gives back some of its page cache every reclaimInterval.
const (
	reclaimIdle     = 30 * time.Second
	reclaimInterval = 5 * time.Second
)

// reclaimPolicy is when init reclaims the guest's page cache:
// RUNWHP_RECLAIM_IDLE, in seconds, overrides reclaimIdle, and 0 turns
// reclaiming off.
func reclaimPolicy(logf func(string, ...any)) guestspec.Reclaim {
	r := guestspec.Reclaim{IdleSeconds: int(reclaimIdle / time.Second), IntervalSeconds: int(reclaimInterval / time.Second)}
	if v, ok := os.LookupEnv("RUNWHP_RECLAIM_IDLE"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			logf("RUNWHP_RECLAIM_IDLE=%q is not a number of seconds; ignored", v)
			return r
		}
		r.IdleSeconds = n
		r.IntervalSeconds = min(r.IntervalSeconds, max(n, 1))
	}
	return r
}

// clockSync is how often the host sends the guest its time, besides once
// as init starts listening and whenever Windows resumes from sleep.
const clockSync = 60 * time.Second

// clockPeriod is how often the guest's clock is set from the host's:
// RUNWHP_CLOCK_SYNC, in seconds, overrides clockSync, and 0 turns setting
// it off altogether, leaving the guest with the clock it booted with.
func clockPeriod(logf func(string, ...any)) time.Duration {
	v, ok := os.LookupEnv("RUNWHP_CLOCK_SYNC")
	if !ok {
		return clockSync
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		logf("RUNWHP_CLOCK_SYNC=%q is not a number of seconds; ignored", v)
		return clockSync
	}
	return time.Duration(n) * time.Second
}

// DetachedRows and DetachedCols size the terminal of a container run with
// -t but no console of runwhp's own.
const DetachedRows, DetachedCols = 24, 80

// guestOpts shape a guest booted from a container's config for something
// other than running its process.
type guestOpts struct {
	// serve, if set, boots the container's root with no process: init
	// serves it as guestspec.Spec.Serve says until the host sends
	// Shutdown.
	serve string
	// tmpfs, with serve ServeVolume, serves a tmpfs volume's tmpfs rather
	// than the config's one volume.
	tmpfs *guestspec.VolumeTmpfs
	// shared, with serve ServeVolume, is memory the guest shares with the
	// runwhps of the containers it serves, for their requests.
	shared *volumeMemoryMap
	// noNIC leaves the network device out, though init names the network
	// as the config says; noBalloon leaves the balloon out.
	noNIC, noBalloon bool
	// memory and cpus, if set, size the guest instead of the config.
	memory uint64
	cpus   int
	// overlapRelease frees what the VM held of the host on a goroutine of
	// its own as bootContainer returns, so that the caller's clean-up
	// overlaps it; the caller waits for it with vm.WaitReleased before it
	// exits.
	overlapRelease bool
	// early, if set, is the guest made ready for this boot; bootContainer
	// takes it, or closes it if it does not fit. Without it, bootContainer
	// makes the guest ready itself, as it opens the container's storage.
	early *EarlyGuest
}

// bootContainer runs the VM of a container, configured by cfg, until it
// stops, and returns the container's exit code. layer is its writable
// layer, being opened; the caller closes it, and holds whatever lock the
// container's storage needs.
func bootContainer(ctx context.Context, root string, cfg *container.Config, layer *PendingLayer, opts guestOpts, policy image.Policy, proxy *SignalProxy, bio BootIO, hooks bootHooks, logf func(string, ...any), start time.Time) (int, error) {
	const fail = guestspec.ExitRuntime
	if cfg.FreeBSD() {
		return bootFreeBSD(ctx, root, cfg, layer, opts, policy, proxy, bio, hooks, logf, start)
	}

	// A container in the background that is slow to start logs where
	// runwhp is.
	var watch *bootWatch
	if !cfg.Debug && !bio.Terminal && bio.Diag != nil && opts.serve == "" {
		watch = newBootWatch(bio.Diag)
		defer watch.end()
	}

	shape := shapeOf(cfg, opts)
	early := opts.early
	if early == nil {
		early = PrepareGuest(root, shape)
	}
	defer early.Close()

	done := boottrace.Span("open storage")
	storage, err := openStorage(ctx, root, cfg, hooks.creating && !hooks.reaching, shape.ownKernel(), logf)
	done()
	if err != nil {
		return fail, err
	}
	defer func() {
		defer boottrace.Span("close storage")()
		storage.close()
	}()

	done = boottrace.Span("wait for guest")
	guestFiles, prep, profile := early.take(shape)
	done()
	if guestFiles == nil {
		// Its kernel had to be fetched, say: the guest is made ready now.
		if guestFiles, prep, profile, err = prepareGuest(ctx, root, shape, policy, logf); err != nil {
			return fail, err
		}
	}
	defer prep.Close() // if it does not run
	done = boottrace.Span("wait for writable layer")
	lr := layer.get()
	done()
	if lr.err != nil {
		return fail, lr.err
	}
	keep := lr.file != nil && !layer.scratch
	var layerSize int64
	if lr.file != nil {
		if layerSize, err = lr.file.Size(); err != nil {
			return fail, err
		}
		logf("%4d ms  writable layer ready: %d GiB, kept %v, opened in %d ms", time.Since(start).Milliseconds(), layerSize>>30, keep, lr.took.Milliseconds())
	}

	done = boottrace.Span("open network")
	network, err := openNetwork(root, cfg, !opts.noNIC, hooks.creating, logf)
	done()
	if err != nil {
		return fail, err
	}
	defer func() {
		defer boottrace.Span("close network")()
		network.close(logf)
	}()

	if err := storage.mapLayers(root, prep, profile); err != nil {
		return fail, err
	}
	if opts.shared != nil {
		if err := opts.shared.place(prep.MapShared); err != nil {
			return fail, err
		}
	}
	var growTo uint64
	if guestFiles.plug.size > 0 {
		growTo = shape.Memory
	}
	spec := containerSpec(cfg, storage, lr.file != nil, keep, network, hooks, opts, growTo, logf)
	spec.MemInfo = growTo > 0 && opts.serve == "" && memInfoView()
	if cfg.TTY {
		if bio.Terminal {
			spec.Rows, spec.Cols, _ = TerminalSize(os.Stdout)
		} else {
			spec.Rows, spec.Cols = DetachedRows, DetachedCols
		}
	}
	done = boottrace.Span("make initramfs")
	initrd, err := guestFiles.initramfs(&spec)
	done()
	if err != nil {
		return fail, err
	}

	// Devices: the console, the vsock device and the balloon first, then
	// the network device and the shares' file systems if any, the delegated
	// shares' second, then one disk per layer, bottom first, then the
	// writable layer, then the volumes.
	var stdin io.Reader
	if cfg.Stdin {
		stdin = bio.Stdin
		if stdin == nil {
			stdin = strings.NewReader("")
		}
	}
	stdout, stderr := bio.Stdout, bio.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	guest, top := newGuestStats(proxy), newGuestTop(proxy)
	freezer, limiter, networker := newGuestFreezer(proxy), newGuestLimiter(proxy), newGuestNetworker(proxy)
	volumes := newGuestVolumes(proxy)
	status := &eventWriter{onReady: hooks.ready, onStarted: hooks.started, onEnded: hooks.ended, onStepEnded: hooks.stepEnded, onStats: guest.deliver, onTop: top.deliver, onFreeze: freezer.deliver, onLimits: limiter.deliver, onNetwork: networker.deliver,
		onServeVolume: volumes.deliver, onHandover: hooks.handover}
	var plug *memPlug
	if p := guestFiles.plug; p.size > 0 {
		plug = newMemPlug(p, shape.Memory, logf)
		status.onMemory = plug.deliver
		defer func() { logf("%s", plug.dev.Stats()) }()
		// A guest whose driver never took the device stays on its base:
		// say so.
		started := status.onStarted
		status.onStarted = func(pid int) {
			if !plug.dev.Driven() {
				logf("error: the guest's virtio-mem driver did not set the device up; it has %d MiB of the container's %d MiB", p.base>>20, shape.Memory>>20)
			}
			if started != nil {
				started(pid)
			}
		}
	}
	console := &virtio.Console{
		Ports: []virtio.Port{
			{Name: guestspec.PortStdout, Out: stdout},
			{Name: guestspec.PortStderr, Out: stderr},
			{Name: guestspec.PortControl, Out: status, In: proxy.queue},
			{Name: guestspec.PortStdin, In: stdin},
		},
		Logf: logf,
	}
	proxy.console.Store(console)
	// The vsock device carries runwhp exec's connections to init.
	vsock := &virtio.Vsock{CID: guestspec.GuestCID, Logf: logf, TraceTx: fuse.Tracing && opts.serve == guestspec.ServeVolume}
	defer func() { logf("%s", vsock.Stats()) }()
	stopServices, err := startServices(ctx, guestVsock{Vsock: vsock}, &spec, storage, status, logf)
	if err != nil {
		return fail, err
	}
	if spec.SocketToken != "" {
		// The machine drains its devices as it stops; this ends the pipe
		// forwarder's listener too if it never ran.
		defer vsock.Drain(context.Background())
	}
	defer stopServices()
	members := newMemberHost(proxy, logf)
	status.onMember = members.deliver
	if network.host != nil {
		status.onListen = network.host.deliver
		diag := cmp.Or[io.Writer](bio.Diag, Diag)
		network.host.warnf = func(format string, a ...any) {
			fmt.Fprintf(diag, "runwhp: "+format+"\n", a...)
		}
	}
	ended := status.onEnded
	status.onEnded = func() {
		members.containerEnded()
		if ended != nil {
			ended()
		}
	}
	// Once the guest has stopped, its members have left it.
	defer members.closeAll("the container it shares a network with stopped")
	handles := &vmHandles{vsock: vsock, probe: &vm.Probe{}, guest: guest, top: top, freezer: freezer, limiter: limiter, networker: networker, volumes: volumes, logf: logf, plug: plug, cpus: cfg.VCPUs(), directVolumes: storage.direct, members: members}
	// Init says when it has nothing left to do: what the container wrote
	// has reached the host, and the rest is the kernel's reset.
	status.onFinal = func() { handles.probe.Stop("init is done") }
	// Init rescans the bus only once what its kernel let go of has left it.
	handles.probe.OnRemoved(func(a vm.PCIAddress) {
		if !proxy.queue.send(guestspec.Control{Unplugged: []string{a.String()}}) {
			logf("telling init the device at %s left the bus: its control queue is full", a)
		}
	})
	booted := false
	status.onBooted = func() {
		handles.probe.BootDone()
		booted = true
	}
	// The balloon gives back to Windows the memory the guest reports free.
	devices := []virtio.Device{console, vsock}
	if !opts.noBalloon {
		devices = append(devices, &virtio.Balloon{})
	}
	if plug != nil {
		devices = append(devices, plug.dev)
	}
	handles.network = network
	devices = append(devices, network.devices()...)
	if lr.file != nil {
		// A kept layer offers FLUSH, so fsync in the container reaches the
		// host's disk, as it would under Docker. A scratch disk does not:
		// it is thrown away after the run, so the guest need never wait for
		// the host's disk.
		storage.setScratch(lr.file, layerSize, keep)
	}
	devices = append(devices, storage.devices()...)
	if opts.shared != nil {
		devices = append(devices, opts.shared.dev)
	}
	spreadQueues(devices, cmp.Or(opts.cpus, cfg.VCPUs()))
	for _, d := range devices {
		if b, ok := d.(*virtio.Blk); ok {
			handles.blks = append(handles.blks, b)
		}
	}
	if len(devices) > vm.MaxDevices(cmp.Or(opts.cpus, cfg.VCPUs())) {
		return fail, fmt.Errorf("%d devices are more than a guest can take", len(devices))
	}
	if hooks.attached != nil {
		hooks.attached(handles)
	}

	tail := &ring{max: consoleTail}
	consoleLine := tail.add
	if cfg.Debug {
		consoleLine = func(line string) { fmt.Fprintln(bio.Diag, line) }
	}

	var release func(free func())
	if opts.overlapRelease {
		release = func(free func()) { go free() }
	}

	var term *ConsoleState
	if cfg.TTY && bio.Terminal {
		term, err = SetupConsole(cfg.Stdin, IsTerminal(os.Stdout))
		if err != nil {
			return fail, fmt.Errorf("setting up the console: %w", err)
		}
		defer term.Restore()
		done := make(chan struct{})
		defer close(done)
		go watchSize(done, spec.Rows, spec.Cols, proxy.queue)
	}
	cmdline, memory := guestCmdline(cfg.Debug, guestFiles.own), shape.Memory
	if plug != nil {
		cmdline, memory = cmdline+hotplugCmdline, plug.base
		if !cfg.Debug && !bio.Terminal && bio.Diag != nil {
			// A container in the background logs an OOM kill in its guest
			// without --debug, with what led to it and the kernel's report,
			// as that is rare and hard to make happen again.
			plug.onOOM = func(line string, history []string) {
				// The kernel's report reaches the console a moment after
				// init's.
				time.Sleep(200 * time.Millisecond)
				fmt.Fprintf(bio.Diag, "[vmm] %s\n", line)
				for _, h := range history {
					fmt.Fprintf(bio.Diag, "[vmm]   %s\n", h)
				}
				tail.print(bio.Diag)
			}
		}
		plug.onShrink = func() { proxy.queue.send(guestspec.Control{MemoryShrink: true}) }
		stopPlug := make(chan struct{})
		defer close(stopPlug)
		go plug.run(stopPlug)
	}
	if watch != nil {
		watch.probe.Store(handles.probe)
		watch.tail.Store(tail)
		next := status.onStarted
		status.onStarted = func(pid int) {
			watch.markStarted()
			if next != nil {
				next(pid)
			}
		}
	}
	if !bio.Terminal && bio.Diag != nil {
		defer newStallWatch(bio.Diag, handles.probe).stop()
	}
	res, err := prep.Run(ctx, vm.Config{
		Kernel:      guestFiles.kernel,
		Initrd:      initrd,
		Cmdline:     cmdline,
		Memory:      memory,
		CPUs:        shape.CPUs,
		Affinity:    cfg.CPUSet(),
		GiveWay:     opts.serve == "" && givesWay(logf),
		Devices:     devices,
		Probe:       handles.probe,
		ConsoleLine: consoleLine,
		Stopped:     hooks.stopped,
		Release:     release,
		Logf:        logf,
	})
	term.Restore() // before anything else is printed
	// booted is set on the console's goroutine.
	status.mu.Lock()
	learn := booted
	status.mu.Unlock()
	if learn {
		profile.learn(res.BootFaults, res.BootUnwritten, logf)
		storage.layerRegion.learn(res, logf)
	}
	for _, s := range res.Stats {
		logf("%s", s)
		boottrace.Note(s)
	}
	failed := func() {
		tail.print(bio.Diag)
		if hooks.failed != nil {
			hooks.failed(tail.lines)
		}
	}
	if err != nil {
		failed()
		return fail, err
	}
	if ctx.Err() != nil {
		return 130, ctx.Err()
	}
	st, ok := status.get()
	if !ok {
		failed()
		return fail, fmt.Errorf("the guest stopped without reporting how the container ended (%s)", res.Reason)
	}
	if st.Error != "" {
		return st.Exit, errors.New(st.Error)
	}
	return st.Exit, nil
}

// containerSpec is the guest spec of the container cfg configures, with
// storage, a writable layer if scratch, kept if keep, and network's
// interfaces, or none if network is nil; growTo, if set, is its memory in
// a guest that grows. The terminal's size is the caller's.
func containerSpec(cfg *container.Config, storage *containerStorage, scratch, keep bool, network *guestNetwork, hooks bootHooks, opts guestOpts, growTo uint64, logf func(string, ...any)) guestspec.Spec {
	spec := guestspec.Spec{
		Args: cfg.Args, Env: cfg.Env, Cwd: cfg.Cwd, User: cfg.User, GroupAdd: cfg.GroupAdd,
		Hostname: cfg.Hostname, Domainname: cfg.Domainname, Hosts: cfg.Hosts, Layers: storage.layerCount, ExtraLayers: storage.extraLayers, LayerDisk: storage.layerDisk, LayerDAX: storage.layerRegion != nil, Scratch: scratch, KeepLayer: keep,
		Volumes: len(storage.volumes) + len(storage.bound), SharedVolumes: storage.shared, BoundVolumes: storage.boundIndexes(), Debug: cfg.Debug, Trace: boottrace.On, Stdin: cfg.Stdin, TTY: cfg.TTY,
		Mounts: storage.mounts(cfg.Mounts), BindOwner: cfg.BindOwner, BindOwnerOptional: cfg.BindOwnerOptional,
		WaitStart: hooks.waitStart, StepEnd: hooks.stepEnded != nil && opts.serve == "", Serve: opts.serve, HideMountPoints: cfg.HideMountPoints,
		Privileged: cfg.Privileged, Caps: cfg.Caps(), NoNewPrivileges: cfg.NoNewPrivileges, Init: cfg.Init,
		Seccomp: cfg.Seccomp(), Devices: cfg.Devices(),
		MaskedPaths: cfg.MaskedPaths, ReadonlyPaths: cfg.ReadonlyPaths,
		ReadOnly: cfg.ReadOnly, ShmSize: cfg.ShmSize, Sysctls: cfg.Sysctls, Rlimits: container.Rlimits(cfg.Ulimits),
	}
	if network != nil {
		spec.Networks, spec.Resolv, spec.HostnameAddrs = network.specs, network.resolv, network.hostnameAddrs
		if network.host != nil {
			// A build step's loopback reaches the host's too, but it
			// publishes nothing, and its hosts file is BuildKit's.
			spec.HostNetwork = &guestspec.HostNetwork{Redirect: true, Publish: !spec.StepEnd}
			if spec.StepEnd {
				spec.HostnameAddrs = nil
			}
		}
	}
	if storage.emulator {
		spec.Emulator = &guestspec.Emulator{Layer: storage.layerCount + storage.extraLayers - 1, Handlers: emulator.Binfmts(nil)}
	}
	l := cfg.Limits(cfg.VCPUs())
	if growTo > 0 {
		l.Memory = growTo
	}
	if opts.serve == "" && l != (guestspec.Limits{}) {
		spec.Limits = &l
	}
	if opts.serve == "" {
		spec.Reclaim = reclaimPolicy(logf)
		spec.ClockSync = clockPeriod(logf) > 0
		spec.Watch = (len(storage.watched) > 0 || len(storage.forwarders) > 0) && watchEnabled()
		spec.VolumeCache = len(storage.forwarders) > 0
		if hasSockets(cfg.Mounts) {
			spec.SocketToken = socketToken()
		}
	}
	if opts.serve == guestspec.ServeVolume {
		// A volume's server runs as long as containers use the volume:
		// it gives back the cache they leave behind, and its clock sets
		// the times of what they write.
		spec.Reclaim = reclaimPolicy(logf)
		spec.ClockSync = clockPeriod(logf) > 0
		spec.ServeSpin = int(volumeSpin() / time.Microsecond)
		spec.ServeCache = int(envMillis("RUNWHP_VOLUME_CACHE_MS", volumeCache) / time.Millisecond)
		spec.ServeCacheMargin = int(envMillis("RUNWHP_VOLUME_MARGIN_MS", volumeCacheMargin) / time.Millisecond)
		spec.ServeTmpfs = opts.tmpfs
		spec.ServeMemory = opts.shared != nil
	}
	return spec
}

// startServices starts the host's side of what a container's init serves
// it with, on gv, as spec asks: the pipes its sockets reach, the host's
// changes to its shares and other containers' to its shared volumes, and
// the recalls of its shared volumes' servers. Those that wait for init to
// listen start once status reports it ready or started. stop ends them.
func startServices(ctx context.Context, gv guestVsock, spec *guestspec.Spec, storage *containerStorage, status *eventWriter, logf func(string, ...any)) (stop func(), err error) {
	var stops []func()
	stop = func() {
		for i := len(stops) - 1; i >= 0; i-- {
			stops[i]()
		}
	}
	if spec.SocketToken != "" {
		// Sockets in the container reach the host's pipes through it too,
		// in connections init opens.
		l, err := newPipeForwarder(spec.SocketToken, spec.Mounts, logf).listen(gv)
		if err != nil {
			return stop, err
		}
		stops = append(stops, func() { l.Close() })
	}
	if spec.Watch {
		// Host changes to the shares, and other containers' to the shared
		// volumes, reach init once it listens, which it does before it
		// says it is ready or started.
		w := newGuestWatch(func(ctx context.Context, port uint32) (GuestConn, error) { return gv.Dial(ctx, port) }, logf)
		for i, f := range storage.forwarders {
			f.SetNotify(func(note []byte) { w.postVolume(i, note) })
		}
		stops = append(stops, w.follow(ctx, status, storage.watched))
	}
	if spec.VolumeCache {
		// The shared volumes' servers' recalls reach init once it
		// listens, which it does before it says it is ready or started.
		r := newBreakRelay(gv, storage.forwarders, logf)
		ready, started := status.onReady, status.onStarted
		status.onReady = func() {
			r.listening()
			if ready != nil {
				ready()
			}
		}
		status.onStarted = func(pid int) {
			r.listening()
			if started != nil {
				started(pid)
			}
		}
		rctx, rcancel := context.WithCancel(ctx)
		rdone := make(chan struct{})
		go func() {
			defer close(rdone)
			r.run(rctx)
		}()
		stops = append(stops, func() {
			rcancel()
			<-rdone
		})
	}
	return stop, nil
}

// guestVsock is a guest's vsock device as one of its containers has it:
// the guest's own container's ports are init's, and member k's are
// guestspec.MemberPort(k, p).
type guestVsock struct {
	*virtio.Vsock
	member int
}

func (g guestVsock) Dial(ctx context.Context, port uint32) (*virtio.VsockConn, error) {
	return g.Vsock.Dial(ctx, guestspec.MemberPort(g.member, port))
}

func (g guestVsock) Listen(port uint32) (*virtio.VsockListener, error) {
	return g.Vsock.Listen(guestspec.MemberPort(g.member, port))
}

// maxQueues is the most queues a device gets: with more vCPUs, some share one.
const maxQueues = 16

// spreadQueues gives the file systems, and the disks a guest writes to, a
// queue for each vCPU. A layer keeps one: it is mostly read once, through the
// guest's page cache, and setting up more for every layer slows the boot.
func spreadQueues(devices []virtio.Device, cpus int) {
	for _, d := range devices {
		switch d := d.(type) {
		case *virtio.Blk:
			// The layers' disk too: one device, whose reads then go as
			// fast again, where a queue for each vCPU on each of 50 layers'
			// disks cost boots 100 ms.
			if !d.ReadOnly || d.Serial == guestspec.LayersSerial {
				d.Queues = min(cpus, maxQueues)
			}
		case *virtio.Fs:
			d.RequestQueues = min(cpus, maxQueues)
		}
	}
}

// containerStorage is what a container's guest stores its files on, as
// devices, in the order it numbers them: the shares' file systems, the
// delegated shares' second, the layers' disk, or with LayerDisk off one disk
// per layer, bottom first, the writable layer, and the volumes.
type containerStorage struct {
	fs     []virtio.Device
	layers []virtio.Device
	// layerCount is how many layers there are, and extraLayers how many
	// more after them a build step's mounts and the emulators take; with
	// layerDisk, they are partitions of the one disk in layers.
	layerCount  int
	extraLayers int
	layerDisk   bool
	// emulator says the last of the extra layers is the emulators'.
	emulator bool
	scratch  virtio.Device
	volumes  []virtio.Device
	// shared lists the volumes served by their servers, whose devices are
	// virtio-fs rather than disks; direct names those whose disks the
	// container has.
	shared []int
	direct []string
	// bound are the bind-backed volumes, host folders, each a share of
	// the bind mounts' file system, after cfg's own.
	bound []boundVolume
	// watched are the shares' file systems, whose host changes reach init.
	watched []*hostfs.FS
	// forwarders are the shared volumes' streams to their servers, by
	// volume index, whose servers tell of the changes other containers make.
	forwarders map[int]*fuse.Forwarder
	closers    []func()
	// layerRegion, if set, is the layers' disk laid out as read-only
	// memory, which mapLayers maps into the guest as their device.
	layerRegion *layerRegion
}

// openStorage opens a container's storage but its writable layer: its
// layers, read-only, its volumes, and its shares' file systems. A volume
// that is not shared has its disk opened exclusively, as one container
// has it; a shared one is reached through its server, started if none
// runs. creating is bootHooks's. daxKernel says the guest's kernel can
// read layers in place, as runwhp's own can: see layerDAX.
func openStorage(ctx context.Context, root string, cfg *container.Config, creating, daxKernel bool, logf func(string, ...any)) (_ *containerStorage, err error) {
	s := &containerStorage{}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	layerFiles, err := layerPaths(root, cfg)
	if err != nil {
		return nil, err
	}
	extraFiles, err := storePaths(root, cfg.ExtraLayers, cfg.Image)
	if err != nil {
		return nil, err
	}
	if cfg.Emulator != "" {
		if _, err := os.Stat(cfg.Emulator); err != nil {
			return nil, fmt.Errorf("the emulators for %s are missing from the store (%w); create the container again", cfg.Platform, err)
		}
		extraFiles = append(extraFiles, cfg.Emulator)
		s.emulator = true
	}
	for i, u := range cfg.Volumes {
		store := volume.Open(cmp.Or(u.Root, root))
		v, _, err := store.Ensure(u.Name, u.Size)
		if err != nil {
			return nil, err
		}
		if v.Kind() == volume.KindUFS {
			return nil, volume.WrongSystem(v, false)
		}
		if v.Kind() == volume.KindBind {
			path, ro, err := volume.BindSource(v.Name, v.Options)
			if err != nil {
				return nil, err
			}
			s.bound = append(s.bound, boundVolume{index: i, share: container.Share{Path: path, ReadOnly: ro, Target: volumeTarget(cfg.Mounts, i)}})
			continue
		}
		// A volume can be shared unless the container needs its disk to
		// itself, or it is a build cache's.
		sharable := u.Root == "" && !u.Exclusive
		var f *disk.File
		var conn io.ReadWriteCloser // to the guest serving it, a holder's
		for !(v.ThroughServer() && sharable) && conn == nil {
			// A running container that has the disk serves it already: the
			// open would only fail, after its retries for a scanner.
			if sharable && !creating && v.Serving() {
				if conn, err = connectServed(ctx, v, cfg.ID); err == nil {
					break
				}
			}
			// A container that has the disk keeps it: only another holder,
			// such as a scanner, is given time to let it go.
			f, err = disk.OpenOnce(v.Disk(), disk.Exclusive)
			if errors.Is(err, disk.ErrInUse) && !findHolder(root, v.Name, cfg.ID).Found {
				f, err = disk.Open(v.Disk(), disk.Exclusive)
			}
			if !errors.Is(err, disk.ErrInUse) {
				break
			}
			if !sharable {
				return nil, &volume.InUseError{Name: v.Name}
			}
			// Another container has it: it serves the volume, or the
			// volume becomes shared, if it can be.
			if v, conn, err = resolveHeld(ctx, root, v, cfg, creating, logf); err != nil {
				return nil, err
			}
		}
		if conn != nil || v.ThroughServer() && sharable {
			if conn == nil {
				if conn, err = connectVolume(ctx, root, v, cfg, logf); err != nil {
					return nil, err
				}
			}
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
			// The guest serving it, a container's, hands the session on to
			// the volume's own server as its container ends.
			fwd.Resume = func(token string) (io.ReadWriteCloser, error) {
				return resumeVolume(context.Background(), root, v, cfg, token)
			}
			if later {
				// Its server says where the frames go as this boot goes on.
				go fwd.Open(func() (io.ReadWriteCloser, error) {
					return finishVolume(context.Background(), root, v, cfg, connecting, logf)
				})
			}
			s.closers = append(s.closers, func() {
				logf("volume %s: %s", v.Name, fwd.Stats())
				fwd.Close()
			})
			s.volumes = append(s.volumes, &virtio.Fs{Tag: guestspec.VolumeFSTag(i), Handler: fwd, AsyncWait: volumeAsyncWait()})
			s.shared = append(s.shared, i)
			if s.forwarders == nil {
				s.forwarders = map[int]*fuse.Forwarder{}
			}
			s.forwarders[i] = fwd
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("volume %s: %w", v.Name, err)
		}
		s.closers = append(s.closers, func() { f.Close() })
		if u.Root == "" {
			s.direct = append(s.direct, v.Name)
		}
		fsize, err := f.Size()
		if err != nil {
			return nil, err
		}
		s.volumes = append(s.volumes, &virtio.Blk{File: f, Sectors: uint64(fsize) / 512, Flush: true, Discard: true,
			Serial: guestspec.VolumeSerial(i)})
	}
	// Delegated shares get a file system of their own, since a FUSE
	// connection takes the writeback cache, or not, as a whole.
	for _, delegated := range []bool{false, true} {
		var group []container.Share
		for _, sh := range cfg.Shares {
			if sh.Delegated == delegated {
				group = append(group, sh)
			}
		}
		if !delegated {
			for k := range s.bound {
				s.bound[k].shareIndex = len(group)
				group = append(group, s.bound[k].share)
			}
		}
		if len(group) == 0 {
			continue
		}
		shares, err := hostShares(group)
		if err != nil {
			return nil, err
		}
		fsys, err := hostfs.New(shares, logf)
		if err != nil {
			return nil, err
		}
		fsys.Writeback = delegated
		s.watched = append(s.watched, fsys)
		server := &fuse.Server{FS: fsys, Logf: logf, Writeback: delegated}
		s.closers = append(s.closers, func() {
			logf("%s", server.Stats())
			fstrace.Dump(fmt.Sprintf("bind mounts, delegated %v: %s", delegated, server.Stats()))
			fsys.Close()
		})
		tag := guestspec.FSTag
		if delegated {
			tag = guestspec.FSTagDelegated
		}
		s.fs = append(s.fs, &virtio.Fs{Tag: tag, Handler: server})
	}
	layers, one, region, err := openLayers(append(slices.Clip(layerFiles), extraFiles...), daxKernel, &s.closers)
	if err != nil {
		return nil, err
	}
	s.layers, s.layerCount, s.extraLayers, s.layerDisk, s.layerRegion = layers, len(layerFiles), len(extraFiles), one, region
	return s, nil
}

// LayerDisk says whether a guest's layers go on one disk, each a partition
// of it, rather than on a disk each: unless RUNWHP_LAYER_DISK is 0.
func LayerDisk() bool { return os.Getenv("RUNWHP_LAYER_DISK") != "0" }

// MaxLayers is the most layers the layers' disk takes: Linux reads at most
// 255 partitions of a disk.
const MaxLayers = 255

// layerDAXMax is the most bytes of layers a guest reads in place: Linux
// gives the memory they are read from page structures, which cost the
// guest 1/64 of it, 32 MiB for 2 GiB, and its boot some 4 ms a GiB.
const layerDAXMax = 2 << 30

// layerDAX says whether a guest reads its layers, total bytes of them, in
// place, from the host's cache of their files, rather than from a disk:
// with a kernel that can, daxKernel, if they come to at most layerDAXMax.
// RUNWHP_LAYER_DAX=0 says never, and 1 always, whatever the kernel.
func layerDAX(total int64, daxKernel bool) bool {
	switch os.Getenv("RUNWHP_LAYER_DAX") {
	case "0":
		return false
	case "1":
		return true
	}
	return daxKernel && total <= layerDAXMax
}

// layerRegion is the layers' disk laid out as read-only memory: its size,
// and what makes it up, for vm.Prepared.MapRegion.
type layerRegion struct {
	size  uint64
	spans []vm.RegionSpan
	// profile is what boots read of the memory, which mapInto maps
	// ahead; ram, if set, the profile of the guest RAM their boots fault
	// on, as their page structures take more of it than other boots'.
	profile, ram *bootProfile
}

// daxProfileStep is how much of the layers' memory takes one more 2 MiB
// chunk of the guest's RAM for its page structures. Boots of guests whose
// layers differ by a step fault on different chunks of RAM, and from one
// step up keep a profile of their own beside their shape's.
const daxProfileStep = 128 << 20

// maxRegionProfiles bounds the profiles of the layers' memory the store
// keeps, one for each image run: past it, the oldest go.
const maxRegionProfiles = 256

// layerRegionAlign is what the layers' memory's size is a multiple of:
// Linux gives persistent memory page structures, which reading it in
// place needs, only in whole 2 MiB sections.
const layerRegionAlign = 2 << 20

// openLayers opens the layers' files, bottom first, read-only, and returns
// their devices: one disk, with one partition for each layer, or with
// LayerDisk off, a disk each; and whether they are on one. If layerDAX
// says the guest reads them in place, it returns no devices, but the disk
// laid out as read-only memory, which mapLayers makes their device. What
// it opened goes on closers.
func openLayers(paths []string, daxKernel bool, closers *[]func()) ([]virtio.Device, bool, *layerRegion, error) {
	if len(paths) == 0 {
		return nil, false, nil, nil
	}
	one := LayerDisk()
	if one {
		if r, err := layersInPlace(paths, daxKernel); r != nil || err != nil {
			return nil, true, r, err
		}
	}
	var devices []virtio.Device
	var parts []disk.GPTPart
	for i, path := range paths {
		f, err := disk.Open(path, disk.ReadOnly)
		if err != nil {
			return nil, false, nil, err
		}
		*closers = append(*closers, func() { f.Close() })
		size, err := f.Size()
		if err != nil {
			return nil, false, nil, err
		}
		if one {
			parts = append(parts, disk.GPTPart{Name: guestspec.LayerSerial(i), File: f, Size: size})
			continue
		}
		devices = append(devices, &virtio.Blk{File: f, Sectors: uint64(size) / 512, ReadOnly: true,
			Serial: guestspec.LayerSerial(i)})
	}
	if !one {
		return devices, false, nil, nil
	}
	g, err := disk.NewGPT(parts)
	if err != nil {
		return nil, false, nil, fmt.Errorf("the layers' disk: %w", err)
	}
	return []virtio.Device{&virtio.Blk{File: g, Sectors: uint64(g.Size()) / 512, ReadOnly: true,
		Serial: guestspec.LayersSerial}}, true, nil, nil
}

// layersInPlace lays out the layers' disk, its table and a partition for
// each layer's file, as read-only memory, if layerDAX says the guest reads
// them in place; else it returns nil.
func layersInPlace(paths []string, daxKernel bool) (*layerRegion, error) {
	parts := make([]disk.GPTPart, len(paths))
	var total int64
	for i, path := range paths {
		st, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		parts[i] = disk.GPTPart{Name: guestspec.LayerSerial(i), Size: st.Size()}
		total += st.Size()
	}
	if !layerDAX(total, daxKernel) {
		return nil, nil
	}
	g, err := disk.NewGPTAligned(parts, layerRegionAlign)
	if err != nil {
		return nil, fmt.Errorf("the layers' disk: %w", err)
	}
	r := &layerRegion{size: uint64(g.Size())}
	for _, s := range g.Spans() {
		span := vm.RegionSpan{Off: uint64(s.Off), N: uint64(s.N), Data: s.Data}
		if s.Part >= 0 {
			span.Path, span.Data = paths[s.Part], nil
		}
		r.spans = append(r.spans, span)
	}
	return r, nil
}

// mapLayers maps the layers' memory into the guest, if it reads them in
// place, and makes it their device, with what earlier boots of a guest
// with the same layers and of the same shape, ram, read of them and
// faulted on of its RAM mapped ahead.
func (s *containerStorage) mapLayers(root string, prep *vm.Prepared, ram *bootProfile) error {
	r := s.layerRegion
	if r == nil {
		return nil
	}
	r.profile = openRegionProfile(root, r)
	if step := r.size / daxProfileStep; step > 0 {
		r.ram = ram.sibling(fmt.Sprintf("dax%d", step))
		prep.Prefault(r.ram.prefault())
	}
	d, err := r.mapInto(prep, r.profile.prefault())
	if err != nil {
		return err
	}
	s.layers = []virtio.Device{d}
	return nil
}

// mapInto maps the layers' memory into the guest, the chunks at the
// offsets in ahead first, and returns its device: persistent memory, which
// the guest's kernel reads as a disk, and maps into its file systems'
// readers.
func (r *layerRegion) mapInto(prep *vm.Prepared, ahead []uint64) (virtio.Device, error) {
	gpa, err := prep.MapRegion(r.size, r.spans, ahead)
	if err != nil {
		return nil, fmt.Errorf("mapping the layers into the guest: %w", err)
	}
	return &virtio.Pmem{Start: gpa, Size: r.size}, nil
}

// openRegionProfile reads the profile of the boots that read the layers'
// memory r: the chunks of it, by offset, they read before their process
// started. It is keyed by r's layout: each span's place and file.
func openRegionProfile(root string, r *layerRegion) *bootProfile {
	h := sha256.New()
	fmt.Fprintf(h, "%d", r.size)
	for _, s := range r.spans {
		fmt.Fprintf(h, "\x00%d\x00%d\x00%s", s.Off, s.N, s.Path)
	}
	return readProfile(filepath.Join(root, "boot", regionProfilePrefix+hex.EncodeToString(h.Sum(nil)[:8])))
}

const regionProfilePrefix = "region-"

// learn updates the layers' memory's profiles from a boot that read it.
func (r *layerRegion) learn(res vm.Result, logf func(string, ...any)) {
	if r == nil || r.profile == nil || len(res.RegionFaults) == 0 {
		return
	}
	r.ram.learn(res.BootFaults, res.BootUnwritten, logf)
	fresh := len(r.profile.addrs) == 0
	r.profile.learn(res.RegionFaults[0], nil, logf)
	if fresh && len(r.profile.addrs) > 0 {
		pruneProfiles(filepath.Dir(r.profile.path), regionProfilePrefix, maxRegionProfiles)
	}
}

// pruneProfiles removes the profiles in dir whose names start with prefix,
// the least lately written first, until keep are left.
func pruneProfiles(dir, prefix string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type profile struct {
		name string
		mod  time.Time
	}
	var all []profile
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			all = append(all, profile{e.Name(), fi.ModTime()})
		}
	}
	if len(all) <= keep {
		return
	}
	slices.SortFunc(all, func(a, b profile) int { return a.mod.Compare(b.mod) })
	for _, p := range all[:len(all)-keep] {
		os.Remove(filepath.Join(dir, p.name))
	}
}

// setScratch adds the writable layer, f, of size bytes; flush offers the
// guest FLUSH.
func (s *containerStorage) setScratch(f *disk.File, size int64, flush bool) {
	s.scratch = &virtio.Blk{File: f, Sectors: uint64(size) / 512, Discard: true, Flush: flush, Serial: guestspec.ScratchSerial}
}

// devices lists the storage's devices in the guest's order.
// renameFor names the storage's disks and file systems as member k's, as
// its member init looks them up; k 0, the guest's own container, keeps
// their names.
func (s *containerStorage) renameFor(k int) {
	if k == 0 {
		return
	}
	for _, d := range s.devices() {
		switch d := d.(type) {
		case *virtio.Blk:
			d.Serial = guestspec.MemberSerial(k, d.Serial)
		case *virtio.Fs:
			d.Tag = guestspec.MemberFSTag(k, d.Tag)
		}
	}
}

func (s *containerStorage) devices() []virtio.Device {
	out := append(append([]virtio.Device(nil), s.fs...), s.layers...)
	if s.scratch != nil {
		out = append(out, s.scratch)
	}
	return append(out, s.volumes...)
}

// close lets go of what openStorage opened, last first; not the writable
// layer.
func (s *containerStorage) close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

// layerPaths returns the ext4 files of a container's layers, bottom first.
func layerPaths(root string, cfg *container.Config) ([]string, error) {
	if len(cfg.LayerFiles) > 0 {
		return cfg.LayerFiles, nil
	}
	return storePaths(root, cfg.Layers, cfg.Image)
}

// storePaths returns the ext4 files of the store's layers diffIDs, of the
// image ref, bottom first.
func storePaths(root string, diffIDs []string, ref string) ([]string, error) {
	if len(diffIDs) == 0 {
		return nil, nil
	}
	store := image.Open(root)
	var paths []string
	for _, d := range diffIDs {
		p, err := store.Layers.Path(d)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("layer %s of %s is missing from the store; pull the image again", d, ref)
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// initFile is the runwhp-init readInit reads.
func initFile(path string) string {
	if path != "" {
		return path
	}
	exe, _ := os.Executable() // then the one in the working directory
	return filepath.Join(filepath.Dir(exe), "runwhp-init")
}

// readInit reads runwhp-init: the one path names, for development, else the
// one next to runwhp.exe.
func readInit(path string) ([]byte, error) {
	data, err := os.ReadFile(initFile(path))
	if err != nil {
		return nil, fmt.Errorf("reading the guest init program: %w", err)
	}
	return data, nil
}

// boundVolume is a bind-backed volume a container mounts: its index among
// the container's volumes, and its folder, the bind mounts' share
// shareIndex.
type boundVolume struct {
	index      int
	share      container.Share
	shareIndex int
}

// volumeTarget is where mounts first mount volume i, for messages.
func volumeTarget(mounts []guestspec.Mount, i int) string {
	for _, m := range mounts {
		if m.Kind == guestspec.MountVolume && m.Volume == i {
			return m.Target
		}
	}
	return ""
}

// boundIndexes lists the indexes of the bind-backed volumes.
func (s *containerStorage) boundIndexes() []int {
	var out []int
	for _, b := range s.bound {
		out = append(out, b.index)
	}
	return out
}

// mounts are mounts as the guest makes them: a bind-backed volume's are
// bind mounts of its share, filled from the image while it is empty, as
// Docker fills the folder, and read-only if the volume is.
func (s *containerStorage) mounts(mounts []guestspec.Mount) []guestspec.Mount {
	if len(s.bound) == 0 {
		return mounts
	}
	out := slices.Clone(mounts)
	for j, m := range out {
		if m.Kind != guestspec.MountVolume {
			continue
		}
		for _, b := range s.bound {
			if b.index == m.Volume {
				m.Kind, m.Share, m.Delegated, m.File = guestspec.MountBind, b.shareIndex, false, false
				m.ReadOnly = m.ReadOnly || b.share.ReadOnly
				m.CopyUp = !m.NoCopy
				out[j] = m
				break
			}
		}
	}
	return out
}

// hostShares returns the shares for hostfs, first making again any missing
// directory -v made when the container was created.
func hostShares(shares []container.Share) ([]hostfs.Share, error) {
	out := make([]hostfs.Share, len(shares))
	for i, s := range shares {
		if s.Create && !s.File {
			if _, err := os.Stat(s.Path); os.IsNotExist(err) {
				if err := os.MkdirAll(s.Path, 0o755); err != nil {
					return nil, err
				}
			}
		}
		out[i] = hostfs.Share{Path: s.Path, File: s.File, ReadOnly: s.ReadOnly, Target: s.Target}
	}
	return out, nil
}
