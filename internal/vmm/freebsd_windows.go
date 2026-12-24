//go:build windows

package vmm

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/bsdroot"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/ctrllink"
	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hostfs"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/iso9660"
	"github.com/quasidock/runwhp/internal/kernel"
	"github.com/quasidock/runwhp/internal/storefile"
	"github.com/quasidock/runwhp/internal/ufs"
	"github.com/quasidock/runwhp/internal/virtio"
	"github.com/quasidock/runwhp/internal/vm"
	"github.com/quasidock/runwhp/internal/volume"
)

// A FreeBSD container's guest boots FreeBSD's own kernel and an init of
// runwhp's for it. What differs from a Linux guest's is in guestspec's
// freebsd.go and link.go: here is the host's side of it.

const (
	// FreeBSDMemory is a FreeBSD container's memory without -m. The guest
	// has it all from its boot, and what it once used it never gives back.
	FreeBSDMemory        = 2 << 30
	freebsdBuilderMemory = 1 << 30
	freebsdBuilderCPUs   = 2
	// freebsdFlush is how soon what a FreeBSD guest wrote reaches the
	// host's disk: the guest has no way to ask for it.
	freebsdFlush = time.Second
	// freebsdHoldStart is more than a processor that has begun takes until it
	// has told the one that started it, which looks for that once, and then
	// every millisecond.
	freebsdHoldStart = 100 * time.Microsecond
)

// freebsdCmdline is the environment FreeBSD's kernel is started with. It has
// no loader to read it from files: the serial port is named here, and the
// keyboard controller, which there is none of, is not looked for.
func freebsdCmdline(debug, fusefs bool) string {
	line := "vfs.root.mountfrom=cd9660:/dev/vtbd0 init_path=/init" +
		" hint.uart.0.at=isa hint.uart.0.port=0x3f8 hint.uart.0.flags=0x10 hint.uart.0.irq=4 console=comconsole boot_serial=1" +
		" hint.atkbd.0.disabled=1 kern.panic_reboot_wait_time=0" +
		// The clock is Hyper-V's. To know whether the TSC could be one too,
		// the kernel would have all its processors meet 3,000 times,
		// spinning: on a host with none to spare, that takes minutes.
		" kern.timecounter.invariant_tsc=0"
	if fusefs {
		// How much of a file one request carries: 64 KiB without. More would
		// have small writes within large files read more first.
		line += " vfs.maxbcachebuf=131072"
	}
	if !debug {
		// Each byte on the serial port costs an exit. A panic is written
		// there all the same.
		line += " boot_mute=YES"
	}
	if extra := os.Getenv("RUNWHP_KERNEL_ARGS"); extra != "" && debug {
		line += " " + extra
	}
	return line
}

// ResolveFreeBSD returns FreeBSD's files, fetched first if they are missing
// and the pull policy allows.
func ResolveFreeBSD(ctx context.Context, root string, policy image.Policy) (*kernel.FreeBSD, error) {
	store := kernel.Open(root)
	store.Progress = os.Stderr
	f, err := store.EnsureFreeBSD(ctx, kernel.FreeBSDDefault, policy != image.PullNever)
	if errors.Is(err, kernel.ErrNotPresent) {
		return nil, fmt.Errorf("%w, and --pull=never was given; run 'runwhp pull IMAGE' once to fetch it", err)
	}
	return f, err
}

// FetchKernels fetches the kernels a container's guests boot, should they be
// missing, for what starts later without the network: runwhp's own, or none
// if path names another, and, for a FreeBSD container, whose image's root
// a Linux guest helps to make, FreeBSD's too.
func FetchKernels(ctx context.Context, root, path string, freebsd bool) error {
	if _, err := ResolveKernel(ctx, root, path, image.PullMissing); err != nil {
		return err
	}
	if !freebsd {
		return nil
	}
	_, err := ResolveFreeBSD(ctx, root, image.PullMissing)
	return err
}

// freebsdInit is the init of FreeBSD's guests: the one next to runwhp.exe.
func freebsdInit() string {
	exe, _ := os.Executable()
	return filepath.Join(filepath.Dir(exe), "runwhp-init-freebsd")
}

// LayerFor starts opening the writable layer of rec's container. A FreeBSD
// one's is made over its image's root as it boots.
func LayerFor(rec *container.Container) *PendingLayer {
	if rec.Config.FreeBSD() {
		l := ReadyLayer(nil, rec.Config.AutoRemove)
		l.path = rec.RW()
		return l
	}
	return StartLayer(rec.RW(), rec.Config.StorageSize, rec.Config.AutoRemove)
}

// freebsdGuest is a guest to run: what bootFreeBSD and the making of a base
// differ in.
type freebsdGuest struct {
	files       *kernel.FreeBSD
	spec        *guestspec.Spec
	memory      uint64
	cpus        int
	affinity    []int
	disks, nics []virtio.Device
	link        *ctrllink.Link
	// sessions are what init has fusefs mount, by the names of their
	// streams: the container's host folders, and volumes others serve.
	sessions map[string]freebsdSession
	probe    *vm.Probe
	status   *eventWriter
	queue    *controlQueue
	// opened is called as init opens its control stream.
	opened         func()
	stdin          io.Reader
	stdout, stderr io.Writer
	consoleLine    func(string)
	stopped        func()
	release        func(func())
	logf           func(string, ...any)

	mu sync.Mutex
	// own are the connections that end with the guest, as init does not end
	// them: its control stream, the container's input and its host folders'.
	own []ctrllink.Conn
}

// A freebsdSession answers the requests of a file system that init mounts
// through FreeBSD's fusefs: those on a stream, once serve has it, and those
// in slots.
type freebsdSession interface {
	fuse.SlotSession
	// serve answers those on c until the guest is gone.
	serve(c io.ReadWriter, logf func(string, ...any))
	// close waits for that, and lets go of the rest.
	close(logf func(string, ...any))
}

// openedStream is the part of a session that has its stream.
type openedStream struct {
	opened chan struct{} // closed once it has
	served sync.WaitGroup
}

// wait waits for the session's stream, which init opens before it uses the
// session's slots, but which the host may not have taken yet.
func (o *openedStream) wait() bool {
	select {
	case <-o.opened:
		return true
	case <-time.After(5 * time.Second):
		return false // no init of runwhp's: its request stays unanswered
	}
}

// freebsdVolume is a volume whose files another guest serves.
type freebsdVolume struct {
	openedStream
	name  string
	fwd   *fuse.Forwarder
	relay *fuse.Relay
}

func (v *freebsdVolume) serve(c io.ReadWriter, logf func(string, ...any)) {
	v.relay = fuse.NewRelay(c, v.fwd)
	v.relay.Wait = volumeAsyncWait()
	close(v.opened)
	v.served.Go(func() {
		if err := v.relay.Run(); err != nil {
			logf("volume %s: %v", v.name, err)
		}
	})
}

func (v *freebsdVolume) ServeSlot(req, reply []byte) (uint32, bool) {
	if !v.wait() {
		return 0, true
	}
	return v.relay.ServeSlot(req, reply)
}

func (v *freebsdVolume) close(logf func(string, ...any)) {
	v.served.Wait()
	logf("volume %s: %s", v.name, v.fwd.Stats())
	v.fwd.Close()
}

// freebsdShares are a FreeBSD container's host folders: one file system
// with every share, which init mounts through FreeBSD's fusefs.
type freebsdShares struct {
	openedStream
	fs     *hostfs.FS
	server *fuse.Server
	stream *fuse.StreamServer // once opened is closed
	// bound are the container's volumes that are host folders, by index.
	bound  map[int]bool
	mounts []guestspec.Mount
}

// openFreeBSDShares opens cfg's host folders, bind-backed volumes among
// them, or returns nil if it has none, and cfg's mounts as init makes them.
// A delegated share is served as the others are: it may be.
func openFreeBSDShares(root string, cfg *container.Config, logf func(string, ...any)) (*freebsdShares, error) {
	// Mounts number the delegated shares from 0 too: here they follow the
	// others.
	var group, delegated []container.Share
	for _, s := range cfg.Shares {
		if s.Delegated {
			delegated = append(delegated, s)
		} else {
			group = append(group, s)
		}
	}
	plain := len(group)
	group = append(group, delegated...)
	var st containerStorage
	s := &freebsdShares{bound: map[int]bool{}}
	s.opened = make(chan struct{})
	for i, u := range cfg.Volumes {
		v, err := volume.Open(cmp.Or(u.Root, root)).Get(u.Name)
		if err != nil || v.Kind() != volume.KindBind {
			continue // a disk, made anew if it is missing
		}
		path, ro, err := volume.BindSource(v.Name, v.Options)
		if err != nil {
			return nil, err
		}
		share := container.Share{Path: path, ReadOnly: ro, Target: volumeTarget(cfg.Mounts, i)}
		st.bound = append(st.bound, boundVolume{index: i, share: share, shareIndex: len(group)})
		group = append(group, share)
		s.bound[i] = true
	}
	s.mounts = slices.Clone(cfg.Mounts)
	for i := range s.mounts {
		if m := &s.mounts[i]; m.Kind == guestspec.MountBind && m.Delegated {
			m.Share, m.Delegated = m.Share+plain, false
		}
	}
	s.mounts = st.mounts(s.mounts)
	if len(group) == 0 {
		return s, nil
	}
	shares, err := hostShares(group)
	if err != nil {
		return nil, err
	}
	if s.fs, err = hostfs.New(shares, logf); err != nil {
		return nil, err
	}
	s.fs.FreeBSD = true
	s.server = &fuse.Server{FS: s.fs, Logf: logf, FreeBSD: true}
	return s, nil
}

func (s *freebsdShares) serve(c io.ReadWriter, logf func(string, ...any)) {
	s.served.Add(1)
	s.stream = fuse.NewStreamServer(c, s.server)
	close(s.opened)
	go func() {
		defer s.served.Done()
		if err := s.stream.Serve(nil, nil); err != nil {
			logf("the host's folders: %v", err)
		}
	}()
}

// ServeSlot is fuse.SlotSession's.
func (s *freebsdShares) ServeSlot(req, reply []byte) (uint32, bool) {
	if !s.wait() {
		return 0, true
	}
	return s.stream.ServeSlot(req, reply)
}

// close closes what the guest left open, once it has stopped.
func (s *freebsdShares) close(logf func(string, ...any)) {
	if s.fs == nil {
		return
	}
	s.served.Wait()
	logf("%s", s.server.Stats())
	s.fs.Close()
}

// readAheadConn is a connection part of which r has read ahead.
type readAheadConn struct {
	ctrllink.Conn
	r io.Reader
}

func (c *readAheadConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// rescueDisk is the disk with FreeBSD's rescue program.
func rescueDisk(path string) (virtio.Device, error) {
	data, err := storefile.Read(path)
	if err != nil {
		return nil, err
	}
	img, err := iso9660.New("rescue", []iso9660.File{{Name: guestspec.RescueFile, Data: data}}, time.Now())
	if err != nil {
		return nil, err
	}
	return &virtio.Blk{File: img, Sectors: uint64(img.Size()) / 512, ReadOnly: true, Serial: guestspec.RescueSerial}, nil
}

// run boots the guest and runs it until init is done or it stops.
func (g *freebsdGuest) run(ctx context.Context, root string) (vm.Result, error) {
	var none vm.Result
	f, err := storefile.Open(g.files.Kernel)
	if err != nil {
		return none, fmt.Errorf("FreeBSD's kernel: %w", err)
	}
	defer f.Close()
	k, err := boot.ParsePVH(f)
	if err != nil {
		return none, fmt.Errorf("%s: %w", g.files.Kernel, err)
	}
	initPath := freebsdInit()
	init, err := os.ReadFile(initPath)
	if err != nil {
		return none, fmt.Errorf("reading FreeBSD's guest init program: %w", err)
	}
	if n := g.spec.FreeBSD; n != nil && len(n.Format)+len(n.Check)+len(n.Trim) > 0 {
		d, err := rescueDisk(g.files.Rescue)
		if err != nil {
			return none, fmt.Errorf("FreeBSD's rescue program: %w", err)
		}
		g.disks = append(g.disks, d)
	}
	if g.spec.FreeBSD != nil {
		g.spec.FreeBSD.Now = time.Now().UnixNano()
	}
	bootDisk := &virtio.Blk{ReadOnly: true, Serial: guestspec.BootSerial}
	devices := []virtio.Device{bootDisk}
	devices = append(devices, g.disks...)
	devices = append(devices, g.nics...)
	devices = append(devices, g.link.Device())
	for _, d := range devices {
		if b, ok := d.(*virtio.Blk); ok && len(b.Serial) > 20 {
			return none, fmt.Errorf("a disk's serial is %q", b.Serial)
		}
	}
	if len(devices) > vm.MaxDevices(g.cpus) {
		return none, fmt.Errorf("%d devices are more than a guest can take", len(devices))
	}

	shape := GuestShape{Kernel: g.files.Kernel, Init: initPath, Memory: g.memory, CPUs: g.cpus}
	profile := openProfile(root, k, shape)
	prep, err := vm.Prepare(vm.Plan{Memory: g.memory, CPUs: g.cpus, Prefault: profile.prefault(), HoldStart: freebsdHoldStart, Logf: g.logf})
	if err != nil {
		return none, err
	}
	defer prep.Close() // if it does not run
	if err := prep.PlaceKernel(k); err != nil {
		return none, err
	}
	doorbell := g.openSlots(prep)
	// The root the kernel mounts, now that init's spec is whole.
	if bootDisk.File, err = g.bootDisk(init); err != nil {
		return none, err
	}
	bootDisk.Sectors = uint64(bootDisk.File.(*iso9660.Image).Size()) / 512

	ln, err := g.link.Listen(guestspec.StreamPort)
	if err != nil {
		return none, err
	}
	defer ln.Close()
	var outputs sync.WaitGroup // stdout's and stderr's, while they are open
	go g.streams(ln.Accept, &outputs)

	booted := false
	var mu sync.Mutex
	g.status.onBooted = func() {
		g.probe.BootDone()
		mu.Lock()
		booted = true
		mu.Unlock()
	}
	g.status.onFinal = func() { g.probe.Stop("init is done") }
	res, err := prep.Run(ctx, vm.Config{
		Kernel: k, Cmdline: freebsdCmdline(g.spec.Debug, len(g.sessions) > 0), Memory: g.memory, CPUs: g.cpus, Affinity: g.affinity,
		GiveWay: g.spec.Serve == "" && givesWay(g.logf),
		Devices: devices, Probe: g.probe, ConsoleLine: g.consoleLine, Stopped: g.stopped, Release: g.release, Logf: g.logf, Doorbell: doorbell,
	})
	mu.Lock()
	if booted {
		profile.learn(res.BootFaults, res.BootUnwritten, g.logf)
	}
	mu.Unlock()
	for _, s := range res.Stats {
		g.logf("%s", s)
		boottrace.Note(s)
	}
	g.mu.Lock()
	for _, c := range g.own {
		c.Close()
	}
	g.mu.Unlock()
	// What init said and wrote has reached the link's stack by the time it
	// ends, and is read from there. A guest that ended by itself leaves its
	// outputs open: they end with the link.
	if _, ok := g.status.get(); ok {
		done := make(chan struct{})
		go func() { outputs.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			g.logf("the container's output is still open 2 s after its guest ended")
		}
	}
	return res, err
}

// The doorbell is the guest's contract, and the machine's.
const _ = uint(guestspec.DoorbellPort-vm.DoorbellPort) + uint(vm.DoorbellPort-guestspec.DoorbellPort)

const (
	// maxShareSlots is how many of its host folders' requests a guest has
	// answered at once in slots, of its vCPUs': each holds one meanwhile.
	// maxVolumeSlots is that of each volume others serve, and maxSlots all.
	maxShareSlots  = 8
	maxVolumeSlots = 3
	maxSlots       = 32
	// slotsShare is what part of a guest's memory they may take.
	slotsShare = 16
)

// openSlots gives the guest slots for its sessions, if it has any, in memory
// its kernel is not told of, unless RUNWHP_FREEBSD_SLOTS is 0, and returns
// what answers them. A session left without uses its stream alone, as they
// all do in a guest with no memory to spare.
func (g *freebsdGuest) openSlots(prep *vm.Prepared) func(virtio.Memory, uint32) {
	spec, slots := &guestspec.Slots{Of: slotsOf(slices.Sorted(maps.Keys(g.sessions)), g.cpus, g.memory)}, &fuse.Slots{}
	if len(spec.Of) == 0 || os.Getenv("RUNWHP_FREEBSD_SLOTS") == "0" {
		return nil
	}
	for _, name := range spec.Of {
		slots.Sessions = append(slots.Sessions, g.sessions[name])
	}
	at, err := prep.Reserve((uint64(len(spec.Of))*fuse.SlotSize + vm.ChunkSize - 1) &^ (vm.ChunkSize - 1))
	if err != nil {
		g.logf("no shared memory for the requests of host folders and volumes: %v", err)
		return nil
	}
	spec.At, slots.Base, g.spec.FreeBSD.Slots = at, at, spec
	return func(mem virtio.Memory, v uint32) { slots.Ring(mem, v) }
}

// slotsOf says whose each slot is, of the sessions named, for a guest with
// that many vCPUs and that much memory. The host folders come first: they
// sort before the volumes.
func slotsOf(sessions []string, cpus int, memory uint64) (of []string) {
	most := min(maxSlots, int(memory/slotsShare/fuse.SlotSize))
	for _, name := range sessions {
		n := maxVolumeSlots
		if name == guestspec.StreamShares {
			n = maxShareSlots
		}
		for range min(n, max(cpus, 1), most-len(of)) {
			of = append(of, name)
		}
	}
	return of
}

// bootDisk is the disk the kernel mounts as its root: init, its spec, the
// modules it may load, and where it mounts the rest.
func (g *freebsdGuest) bootDisk(init []byte) (*iso9660.Image, error) {
	specJSON, err := json.Marshal(g.spec)
	if err != nil {
		return nil, err
	}
	files := []iso9660.File{{Name: "init", Data: init}, {Name: guestspec.SpecFile, Data: specJSON}}
	for _, dir := range []string{"b", "c", "dev", "r", "s", "v", "x"} {
		files = append(files, iso9660.File{Name: dir, Dir: true})
	}
	modules := map[string]string{}
	if g.spec.Serve != guestspec.ServeBase {
		modules[guestspec.NullModule] = g.files.Null // for export too
	}
	if len(g.sessions) > 0 {
		modules[guestspec.FuseModule] = g.files.Fuse
	}
	for name, path := range modules {
		data, err := storefile.Read(path)
		if err != nil {
			return nil, fmt.Errorf("FreeBSD's kernel modules: %w", err)
		}
		files = append(files, iso9660.File{Name: name, Data: data})
	}
	return iso9660.New("runwhp", files, time.Now())
}

// streams takes the connections init opens, until there are no more. Each is
// waited for by itself until it says what it is for: one that has yet to may
// need the guest's only vCPU to, which is held here with a request in a slot
// until the stream of the slot's session is there.
func (g *freebsdGuest) streams(accept func() (ctrllink.Conn, error), outputs *sync.WaitGroup) {
	var mu sync.Mutex
	seen := map[string]bool{}
	first := func(name string) bool {
		mu.Lock()
		defer mu.Unlock()
		was := seen[name]
		seen[name] = true
		return !was
	}
	for {
		c, err := accept()
		if err != nil {
			return
		}
		go g.stream(c, first, outputs)
	}
}

// stream takes a connection init opened, for the stream it names, if it is
// the first for that.
func (g *freebsdGuest) stream(c ctrllink.Conn, first func(name string) bool, outputs *sync.WaitGroup) {
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReaderSize(c, 4096)
	line, err := r.ReadSlice('\n')
	c.SetReadDeadline(time.Time{})
	var h guestspec.StreamHello
	if err == nil {
		err = json.Unmarshal(line, &h)
	}
	if err != nil || !first(h.Stream) {
		g.logf("a stream that is not one wanted (%q): %v", line, err)
		c.Close()
		return
	}
	session := g.sessions[h.Stream]
	if h.Stream == guestspec.PortControl || h.Stream == guestspec.PortStdin || session != nil {
		g.mu.Lock()
		g.own = append(g.own, c)
		g.mu.Unlock()
	}
	out := func(w io.Writer) {
		outputs.Add(1)
		go func() {
			defer outputs.Done()
			defer c.Close() // which init waits for
			copyOutput(w, r)
		}()
	}
	switch h.Stream {
	case guestspec.PortControl:
		if g.opened != nil {
			g.opened()
		}
		if g.queue != nil {
			go io.Copy(c, g.queue)
		}
		go io.Copy(g.status, r)
	case guestspec.PortStdout:
		out(cmp.Or(g.stdout, io.Discard))
	case guestspec.PortStderr:
		out(cmp.Or(g.stderr, io.Discard))
	case guestspec.PortStdin:
		go func() {
			io.Copy(c, g.stdin)
			c.CloseWrite()
		}()
	default:
		if session == nil {
			c.Close()
			return
		}
		session.serve(&readAheadConn{c, r}, g.logf)
	}
}

// EnsureFreeBSDBase makes the root file system of the image with layers
// diffIDs, bottom first, unless the store has it: a guest unpacks them, one
// over the other, over the root of as many of the lowest as there is one of.
// It takes this process's machine meanwhile. progress takes a line about it.
func EnsureFreeBSDBase(ctx context.Context, root string, diffIDs []string, policy image.Policy, debug bool, progress io.Writer) (bsdroot.ID, error) {
	id := bsdroot.Name(diffIDs)
	if bsdroot.Has(root, id) {
		return id, nil
	}
	defer boottrace.Span("make FreeBSD root")()
	unlock, err := bsdroot.Lock(ctx, bsdroot.Path(root, id))
	if err != nil {
		return id, err
	}
	defer unlock()
	if bsdroot.Has(root, id) {
		return id, nil // another runwhp made it meanwhile
	}
	files, err := ResolveFreeBSD(ctx, root, policy)
	if err != nil {
		return id, err
	}
	var below *bsdroot.Root
	for n := len(diffIDs) - 1; n > 0 && below == nil; n-- {
		if r, err := bsdroot.Open(root, bsdroot.Name(diffIDs[:n])); err == nil {
			defer r.Close()
			below, diffIDs = r, diffIDs[n:]
		}
	}
	if progress != nil {
		fmt.Fprintf(progress, "preparing the image's FreeBSD root, once\n")
	}
	fail := func(err error) (bsdroot.ID, error) {
		return id, fmt.Errorf("preparing the image's FreeBSD root: %w", err)
	}
	aside, err := bsdroot.Aside(root) // in the store's tmp, made if need be
	if err != nil {
		return fail(err)
	}
	tmp := filepath.Dir(aside)
	// The layers' tars, rebuilt from the store by a Linux guest, which ends
	// before FreeBSD's boots: a process has one at a time.
	store := image.Open(root)
	servers := NewLayerServers(ctx, root, store.Layers, diffIDs, debug)
	defer servers.Close()
	spec := &guestspec.Spec{Serve: guestspec.ServeBase, Layers: len(diffIDs), Debug: debug, FreeBSD: &guestspec.FreeBSD{}}
	if below == nil {
		spec.FreeBSD.Format = []string{guestspec.RootSerial}
	}
	g := &freebsdGuest{files: files, spec: spec, memory: freebsdBuilderMemory, cpus: freebsdBuilderCPUs, probe: &vm.Probe{}, status: &eventWriter{}}
	for i, d := range diffIDs {
		f, err := os.CreateTemp(tmp, "freebsd-layer-*.tar")
		if err != nil {
			return fail(err)
		}
		defer os.Remove(f.Name())
		n, err := image.RebuildLayer(f, store.Layers, d, servers)
		if err == nil && n%512 != 0 {
			_, err = f.Write(make([]byte, 512-n%512)) // a disk is of sectors
			n = (n + 511) &^ 511
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fail(err)
		}
		df, err := disk.Open(f.Name(), disk.ReadOnly)
		if err != nil {
			return fail(err)
		}
		defer df.Close()
		g.disks = append(g.disks, &virtio.Blk{File: df, Sectors: uint64(n) / 512, ReadOnly: true, Serial: guestspec.LayerSerial(i)})
	}
	servers.Close()

	made, base, err := bsdroot.New(aside, below)
	if err != nil {
		return fail(err)
	}
	defer os.Remove(aside)
	defer made.Close()
	g.disks = append(g.disks, &virtio.Blk{File: base, Sectors: bsdroot.Size / 512, Serial: guestspec.RootSerial})
	if g.link, err = ctrllink.New(); err != nil {
		return fail(err)
	}
	defer g.link.Close()
	tail := &ring{max: consoleTail}
	g.consoleLine, g.logf = tail.add, func(string, ...any) {}
	if debug {
		g.consoleLine = func(line string) { fmt.Fprintln(os.Stderr, line) }
		g.logf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, "[vmm] "+format+"\n", a...) }
	}
	res, err := g.run(ctx, root)
	if err == nil {
		err = ctx.Err()
	}
	st, ok := g.status.get()
	switch {
	case err != nil:
	case !ok:
		tail.print(os.Stderr)
		err = fmt.Errorf("the guest stopped without having made it (%s)", res.Reason)
	case st.Error != "":
		err = errors.New(st.Error)
	}
	if err != nil {
		return fail(err)
	}
	if err := base.Sync(); err != nil {
		return fail(err)
	}
	made.Close()
	if err := bsdroot.Keep(root, aside, below, id); err != nil {
		return fail(err)
	}
	return id, nil
}

// freebsdStep is what a build step of a FreeBSD image leaves: an overlay over
// the root it started from.
type freebsdStep struct {
	root   string
	aside  string     // the overlay's file
	below  bsdroot.ID // the root it lies over, once it is made
	layers []string   // those of the image it is the root of, if it is kept
}

// end keeps the step's overlay, if it is to be kept and its guest unmounted
// it, or removes it. That it cannot be kept only costs time later.
func (s *freebsdStep) end(clean bool, logf func(string, ...any)) {
	defer os.Remove(s.aside)
	if !clean || s.layers == nil {
		return
	}
	below, err := bsdroot.Open(s.root, s.below)
	if err == nil {
		defer below.Close()
		err = bsdroot.Keep(s.root, s.aside, below, bsdroot.Name(s.layers))
	}
	if err != nil {
		logf("keeping the step's root: %v", err)
	}
}

// bootFreeBSDStep is BootStep for a FreeBSD image.
func bootFreeBSDStep(ctx context.Context, root string, s Step) (*Guest, error) {
	layer := ReadyLayer(nil, true)
	if s.Writable {
		aside, err := bsdroot.Aside(root)
		if err != nil {
			return nil, err
		}
		layer.step = &freebsdStep{root: root, aside: aside}
	}
	cfg, what := s.Config, "the guest of a build step"
	var opts *guestOpts
	if !s.Process {
		// Nor are the files the host writes there.
		c := *cfg
		c.Hostname, c.Domainname, c.Hosts = "", "", nil
		cfg, what = &c, "the guest serving a build step's files"
		opts = &guestOpts{serve: guestspec.ServeRoot, noNIC: true, memory: freebsdBuilderMemory, cpus: freebsdBuilderCPUs}
	}
	g, err := bootGuest(ctx, root, cfg, layer, s.Process, opts, s.IO, what)
	if err != nil && layer.step != nil {
		os.Remove(layer.step.aside)
	}
	return g, err
}

// ensureRootOf returns the root that a container of the image with layers
// diffIDs lies over, made if need be. One with a writable layer has the
// root that was made over, though runwhp has made other roots since.
func ensureRootOf(ctx context.Context, root string, diffIDs []string, layer *PendingLayer, policy image.Policy, debug bool, progress io.Writer) (bsdroot.ID, error) {
	if layer != nil && layer.path != "" && !layer.scratch {
		if id, err := bsdroot.Below(layer.path); err == nil && bsdroot.Has(root, id) {
			return id, nil
		}
	}
	return EnsureFreeBSDBase(ctx, root, diffIDs, policy, debug, progress)
}

// openFreeBSDLayer opens a container's writable layer over base, made the
// first time, or for a scratch one at each boot, and reports whether its file
// system has to be checked before it is mounted.
func openFreeBSDLayer(root string, base *bsdroot.Root, layer *PendingLayer, closers *[]func()) (o *disk.Overlay, keep, unclean bool, err error) {
	const size = bsdroot.Size
	id := base.ID
	boot := disk.BootTime()
	if s := layer.step; s != nil {
		f, d, err := bsdroot.New(s.aside, base)
		if err != nil {
			return nil, false, false, err
		}
		s.below = id
		// Synced once the guest has unmounted it, before it is closed.
		*closers = append(*closers, func() { f.Close() })
		return d.(*disk.Overlay), false, false, nil
	}
	if layer == nil || layer.path == "" || layer.scratch {
		p := ScratchPath(root)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, false, false, err
		}
		f, err := disk.Create(p, disk.OverlaySize(size), disk.Scratch)
		if err != nil {
			return nil, false, false, err
		}
		*closers = append(*closers, func() { f.Close() })
		o, err = disk.NewOverlay(base, size, f, id, boot, false)
		return o, false, false, err
	}
	f, err := disk.Open(layer.path, disk.Exclusive)
	for deadline := time.Now().Add(layerHeldWait); errors.Is(err, disk.ErrInUse) && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond) // a runwhp that died, still closing it
		f, err = disk.Open(layer.path, disk.Exclusive)
	}
	switch {
	case err == nil:
		*closers = append(*closers, func() { f.Close() })
		if o, err = disk.OpenOverlay(base, size, f, id, boot); err != nil {
			return nil, true, false, err
		}
		clean, err := ufs.Clean(o)
		return o, true, !clean, err
	case !errors.Is(err, fs.ErrNotExist):
		return nil, true, false, err
	}
	// Made aside, so that a layer is never left half made.
	aside := layer.path + ".new"
	os.Remove(aside)
	if f, err = disk.Create(aside, disk.OverlaySize(size), disk.Exclusive); err != nil {
		return nil, true, false, err
	}
	_, err = disk.NewOverlay(base, size, f, id, boot, true)
	f.Close()
	if err == nil {
		err = os.Rename(aside, layer.path)
	}
	if err != nil {
		os.Remove(aside)
		return nil, true, false, fmt.Errorf("making the writable layer: %w", err)
	}
	if f, err = disk.Open(layer.path, disk.Exclusive); err != nil {
		return nil, true, false, err
	}
	*closers = append(*closers, func() { f.Close() })
	o, err = disk.OpenOverlay(base, size, f, id, boot)
	return o, true, false, err
}

// bootFreeBSD is bootContainer for a FreeBSD container.
func bootFreeBSD(ctx context.Context, root string, cfg *container.Config, layer *PendingLayer, opts guestOpts, policy image.Policy, proxy *SignalProxy, bio BootIO, hooks bootHooks, logf func(string, ...any), start time.Time) (int, error) {
	const fail = guestspec.ExitRuntime
	serving := opts.serve == guestspec.ServeRoot
	if opts.serve != "" && !serving {
		return fail, errors.New("a FreeBSD guest does not serve that")
	}
	opts.early.Close() // a Linux guest
	if layer.path == "" {
		layer.Close() // a Linux container's, made before the image was known
	}
	var closers []func()
	defer func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}()
	files, err := ResolveFreeBSD(ctx, root, policy)
	if err != nil {
		return fail, err
	}
	id, err := ensureRootOf(ctx, root, cfg.Layers, layer, policy, cfg.Debug, bio.Diag)
	if err != nil {
		return fail, err
	}
	base, err := bsdroot.Open(root, id)
	if err != nil {
		return fail, err
	}
	closers = append(closers, base.Close)
	extra, err := openExtraRoots(ctx, root, cfg, policy, bio.Diag, &closers)
	if err != nil {
		return fail, err
	}
	overlay, keep, unclean, err := openFreeBSDLayer(root, base, layer, &closers)
	if err != nil {
		return fail, fmt.Errorf("the container's writable layer: %w", err)
	}
	shares, err := openFreeBSDShares(root, cfg, logf)
	if err != nil {
		return fail, err
	}
	defer shares.close(logf)
	network, err := openNetwork(root, cfg, !opts.noNIC, hooks.creating, logf)
	if err != nil {
		return fail, err
	}
	defer network.close(logf)

	spec := &guestspec.Spec{
		Serve: opts.serve,
		Args:  cfg.Args, Env: cfg.Env, Cwd: cfg.Cwd, User: cfg.User, GroupAdd: cfg.GroupAdd,
		Hostname: cfg.Hostname, Domainname: cfg.Domainname, Hosts: cfg.Hosts, KeepLayer: keep,
		Volumes: len(cfg.Volumes), Mounts: shares.mounts, BindOwner: cfg.BindOwner, BindOwnerOptional: cfg.BindOwnerOptional,
		Debug: cfg.Debug, Stdin: cfg.Stdin && !serving, TTY: cfg.TTY && !serving, WaitStart: hooks.waitStart,
		ClockSync: clockPeriod(logf) > 0, Networks: network.specs, Resolv: network.resolv, HostnameAddrs: network.hostnameAddrs, FreeBSD: &guestspec.FreeBSD{},
		Watch: shares.fs != nil && watchEnabled() && !serving, ReadOnly: cfg.ReadOnly, Rlimits: container.Rlimits(cfg.Ulimits),
		StepEnd: hooks.stepEnded != nil && !serving, HideMountPoints: cfg.HideMountPoints,
	}
	spec.FreeBSD.Extra = len(extra)
	if spec.TTY {
		if bio.Terminal {
			spec.Rows, spec.Cols, _ = TerminalSize(os.Stdout)
		} else {
			spec.Rows, spec.Cols = DetachedRows, DetachedCols
		}
	}
	g := &freebsdGuest{files: files, spec: spec, memory: cmp.Or(opts.memory, cfg.Memory), cpus: cmp.Or(opts.cpus, cfg.VCPUs(), 1), affinity: cfg.CPUSet(),
		nics: network.devices(), sessions: map[string]freebsdSession{}, probe: &vm.Probe{}, queue: proxy.queue, stdout: bio.Stdout, stderr: bio.Stderr, stopped: hooks.stopped, logf: logf}
	if shares.fs != nil {
		g.sessions[guestspec.StreamShares] = shares
	}
	// As for a Linux guest, only a kept layer is flushed to the host's disk.
	rootDisk := &virtio.Blk{File: flushed(overlay, !keep, "the container's writable layer", &closers, logf), Sectors: uint64(overlay.Size()) / 512,
		Discard: true, Serial: guestspec.RootSerial}
	blks := []*virtio.Blk{rootDisk}
	g.disks = append(g.disks, rootDisk, &virtio.Blk{File: disk.Reading(base), Sectors: bsdroot.Size / 512, ReadOnly: true, Serial: guestspec.BaseSerial})
	g.disks = append(g.disks, extra...)
	if unclean {
		spec.FreeBSD.Check = append(spec.FreeBSD.Check, guestspec.RootSerial)
	}
	var direct, fresh []string
	for i, u := range cfg.Volumes {
		if shares.bound[i] {
			continue
		}
		if fwd, name, err := reachFreeBSDVolume(ctx, root, u, cfg, hooks.creating && !hooks.reaching, logf); err != nil {
			return fail, err
		} else if fwd != nil {
			v := &freebsdVolume{name: name, fwd: fwd}
			v.opened = make(chan struct{})
			g.sessions[guestspec.VolumeStream(i)], spec.SharedVolumes = v, append(spec.SharedVolumes, i)
			defer v.close(logf)
			continue
		}
		b, name, err := openFreeBSDVolume(root, cfg.ID, u, i, spec.FreeBSD, &closers, logf)
		if err != nil {
			return fail, err
		}
		blks, g.disks, direct = append(blks, b), append(g.disks, b), append(direct, name)
		if u.Root != "" {
			continue
		}
		if hooks.creating {
			fresh = append(fresh, name) // until it starts: see Supervisor.Start
		} else if ok, err := volume.Open(root).Use(name); err != nil || !ok {
			return fail, cmp.Or(err, fmt.Errorf("volume %s has just been made one for several containers; try again", name))
		}
	}
	if spec.Stdin {
		if g.stdin = bio.Stdin; g.stdin == nil {
			g.stdin = strings.NewReader("")
		}
	}
	if g.link, err = ctrllink.New(); err != nil {
		return fail, err
	}
	defer func() {
		// Clients of exec may still be reading what came last.
		if !g.link.Wait(2 * time.Second) {
			logf("connections to init are still open 2 s after the guest ended")
		}
		logf("%s", g.link.Stats())
		g.link.Close()
	}()

	guest, top := newGuestStats(proxy), newGuestTop(proxy)
	freezer, limiter, networker := newGuestFreezer(proxy), newGuestLimiter(proxy), newGuestNetworker(proxy)
	// Init rescans the bus only once what its kernel let go of has left it.
	g.probe.OnRemoved(func(a vm.PCIAddress) { proxy.queue.send(guestspec.Control{Unplugged: []string{a.String()}}) })
	g.status = &eventWriter{onReady: hooks.ready, onStarted: hooks.started, onEnded: hooks.ended, onStepEnded: hooks.stepEnded,
		onStats: guest.deliver, onTop: top.deliver, onFreeze: freezer.deliver, onLimits: limiter.deliver, onNetwork: networker.deliver}
	if spec.Watch {
		w := newGuestWatch(func(ctx context.Context, port uint32) (GuestConn, error) { return g.link.Dial(ctx, port) }, logf)
		w.seen = shares.server.DropListed
		defer w.follow(ctx, g.status, []*hostfs.FS{shares.fs})()
	}
	g.opened = func() { proxy.remote.Store(true) }
	defer proxy.remote.Store(false)
	handles := &vmHandles{link: g.link, network: network, blks: blks, probe: g.probe, guest: guest, top: top, freezer: freezer, limiter: limiter, networker: networker,
		logf: logf, cpus: g.cpus, directVolumes: direct, freshVolumes: fresh}
	if hooks.attached != nil {
		hooks.attached(handles)
	}

	tail := &ring{max: consoleTail}
	g.consoleLine = tail.add
	if cfg.Debug {
		g.consoleLine = func(line string) { fmt.Fprintln(bio.Diag, line) }
	}
	if opts.overlapRelease {
		g.release = func(free func()) { go free() }
	}
	var term *ConsoleState
	if spec.TTY && bio.Terminal {
		if term, err = SetupConsole(cfg.Stdin, IsTerminal(os.Stdout)); err != nil {
			return fail, fmt.Errorf("setting up the console: %w", err)
		}
		defer term.Restore()
		done := make(chan struct{})
		defer close(done)
		go watchSize(done, spec.Rows, spec.Cols, proxy.queue)
	}
	if !bio.Terminal && bio.Diag != nil && !serving {
		if !cfg.Debug {
			watch := newBootWatch(bio.Diag)
			defer watch.end()
			watch.probe.Store(g.probe)
			watch.tail.Store(tail)
			next := g.status.onStarted
			g.status.onStarted = func(pid int) {
				watch.markStarted()
				if next != nil {
					next(pid)
				}
			}
		}
		defer newStallWatch(bio.Diag, g.probe).stop()
	}
	logf("%4d ms  storage and network are ready", time.Since(start).Milliseconds())
	res, err := g.run(ctx, root)
	term.Restore() // before anything else is printed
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
	st, ok := g.status.get()
	if !ok {
		failed()
		return fail, fmt.Errorf("the guest stopped without reporting how the container ended (%s)", res.Reason)
	}
	if st.Error != "" {
		return st.Exit, errors.New(st.Error)
	}
	if layer.step != nil {
		if err := overlay.Sync(); err != nil {
			return fail, fmt.Errorf("the step's files: %w", err)
		}
	}
	return st.Exit, nil
}

// openExtraRoots opens the roots of cfg's ExtraRoots, as disks, made first
// if need be.
func openExtraRoots(ctx context.Context, root string, cfg *container.Config, policy image.Policy, progress io.Writer, closers *[]func()) ([]virtio.Device, error) {
	var disks []virtio.Device
	for i, layers := range cfg.ExtraRoots {
		id, err := EnsureFreeBSDBase(ctx, root, layers, policy, cfg.Debug, progress)
		if err != nil {
			return nil, err
		}
		r, err := bsdroot.Open(root, id)
		if err != nil {
			return nil, err
		}
		*closers = append(*closers, r.Close)
		disks = append(disks, &virtio.Blk{File: disk.Reading(r), Sectors: bsdroot.Size / 512, ReadOnly: true, Serial: guestspec.ExtraSerial(i)})
	}
	return disks, nil
}

// flushed is d, called name, flushing itself, for the last time as the guest
// has ended, and giving back what the guest frees; or if it is scratch, only
// that.
func flushed(d disk.Backing, scratch bool, name string, closers *[]func(), logf func(string, ...any)) *disk.Behind {
	failed := func(err error) { logf("flushing %s: %v", name, err) }
	b := disk.NewBehind(d, freebsdFlush, failed)
	if scratch {
		b = disk.NewScratchBehind(d, freebsdFlush, failed)
	}
	*closers = append(*closers, func() {
		if err := b.Close(); err != nil {
			failed(err)
		}
	})
	return b
}

// reachFreeBSDVolume connects container cfg to volume u, if that is one for
// Linux, or in a guest's memory, whose files others serve; or it returns no
// Forwarder: the volume is a disk of FreeBSD's.
func reachFreeBSDVolume(ctx context.Context, root string, u container.Volume, cfg *container.Config, creating bool, logf func(string, ...any)) (*fuse.Forwarder, string, error) {
	if u.Root != "" {
		return nil, "", nil // a build cache's
	}
	v, err := volume.Open(root).Get(u.Name)
	if errors.Is(err, volume.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if v.Kind() == volume.KindUFS {
		if !v.Fresh {
			return nil, "", nil
		}
		// Another container was made with it, and has its disk.
		if held, err := disk.InUse(v.Disk()); err != nil || !held {
			return nil, "", nil
		}
		if v, err = ShareFresh(ctx, root, v, cfg.ID, logf); err != nil {
			return nil, "", err
		}
		if v.Kind() == volume.KindUFS {
			return nil, "", nil
		}
	}
	v, conn, err := reachVolume(ctx, root, v, cfg, creating, logf)
	if err != nil {
		return nil, "", err
	}
	return forwardVolume(root, v, cfg, conn, logf), v.Name, nil
}

// openFreeBSDVolume opens volume u, the i-th of container id, as a disk, and
// has init make or check its file system if need be.
func openFreeBSDVolume(root, id string, u container.Volume, i int, todo *guestspec.FreeBSD, closers *[]func(), logf func(string, ...any)) (*virtio.Blk, string, error) {
	store := volume.Open(cmp.Or(u.Root, root))
	v, _, err := store.EnsureOpts(u.Name, volume.Options{Size: u.Size, Driver: map[string]string{"type": volume.KindUFS}})
	if err != nil {
		return nil, "", err
	}
	if v.Kind() != volume.KindUFS {
		return nil, "", fmt.Errorf("volume %s has just been made one for several containers; try again", v.Name)
	}
	f, err := disk.Open(v.Disk(), disk.Exclusive)
	if errors.Is(err, disk.ErrInUse) {
		return nil, "", volume.UFSInUse(v, findHolder(root, v.Name, id).Name)
	}
	if err != nil {
		return nil, "", fmt.Errorf("volume %s: %w", v.Name, err)
	}
	*closers = append(*closers, func() { f.Close() })
	size, err := f.Size()
	if err != nil {
		return nil, "", err
	}
	serial := guestspec.VolumeSerial(i)
	switch clean, err := ufs.Clean(f); {
	case errors.Is(err, ufs.ErrNotUFS):
		todo.Format = append(todo.Format, serial)
	case err != nil:
		return nil, "", fmt.Errorf("volume %s: %w", v.Name, err)
	default:
		if !clean {
			todo.Check = append(todo.Check, serial)
		}
		if trims, err := ufs.Trims(f); err == nil && !trims {
			todo.Trim = append(todo.Trim, serial) // one from before runwhp had them do so
		}
	}
	return &virtio.Blk{File: flushed(f, false, "volume "+v.Name, closers, logf), Sectors: uint64(size) / 512, Discard: true, Serial: serial}, v.Name, nil
}
