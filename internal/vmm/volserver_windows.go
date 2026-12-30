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
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/selfexe"
	"github.com/quasidock/runwhp/internal/volume"
	"github.com/quasidock/runwhp/internal/winpipe"
)

// A shared volume's server: a runwhp of its own, `runwhp __volume NAME`,
// whose guest has the volume's disk and serves its file system to the
// containers using it, each connection to its pipe one container's guest.
// The first container to need it starts it; it stops volumeGrace after the
// last container's guest stops.

const (
	// volumeGrace is how long a server serving no container waits for
	// another before it stops: RUNWHP_VOLUME_GRACE, in seconds, overrides
	// it.
	volumeGrace = 10 * time.Second
	// volumeMemory is a server's guest's memory, which it takes from
	// Windows only as it uses it, chiefly for the volume's page cache:
	// RUNWHP_VOLUME_MEMORY, in MiB, overrides it.
	volumeMemory = 1 << 30
	volumeCPUs   = 2
	// volumeHeldWait is how long a server starting waits for whoever has
	// the volume's disk to let go of it.
	volumeHeldWait = 2 * time.Second
	// volumeStart bounds how long a container waits for a server to start
	// serving the volume, its kernel fetched first if need be.
	volumeStart = 60 * time.Second
	// frameSplice carries a READ's or WRITE's frame in one piece.
	frameSplice = 576 << 10
)

// Process creation flags a runwhp in the background is started with.
const (
	detachedProcess  = 0x00000008 // DETACHED_PROCESS
	breakawayFromJob = 0x01000000 // CREATE_BREAKAWAY_FROM_JOB
)

func envSeconds(name string, def time.Duration) time.Duration {
	if v, ok := os.LookupEnv(name); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
	}
	return def
}

// connectVolume connects container cfg's guest to the server of the shared
// volume v, starting the server if none runs.
func connectVolume(ctx context.Context, root string, v *volume.Volume, cfg *container.Config, logf func(string, ...any)) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, volumeStart)
	defer cancel()
	for {
		c, err := v.Connect(ctx, cfg.ID)
		if err == nil {
			return c, nil
		}
		if !errors.Is(err, volume.ErrNoServer) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("volume %s's server did not start serving in %v", v.Name, volumeStart)
		}
		rep, err := spawnVolumeServer(ctx, root, v.Name, cfg)
		if err != nil {
			return nil, err
		}
		switch {
		case rep.Held:
			// A container has the disk to itself. Made as this one was,
			// before the volume was shared, it may have opened the disk
			// as the one that had it let go, to be booted again onto
			// the server: boot it again too, as a container whose open
			// of the disk fails would, or wait while it is being made.
			h := findHolder(root, v.Name, cfg.ID)
			switch decideHeld(h, false) {
			case heldReprepare:
				logf("volume %s: booting created container %s again, which has its disk, to share it", v.Name, h.Name)
				actx, acancel := context.WithTimeout(ctx, volumeStart)
				rep, err := container.Ask(actx, root, h.ID, container.Request{Op: container.OpReprepare})
				acancel()
				if err == nil {
					err = container.ReplyError(rep)
				}
				if err == nil {
					continue
				}
				logf("volume %s: booting container %s again: %v", v.Name, h.Name, err)
			case heldServe:
				// It runs: its guest serves the volume, which the next
				// connect reaches.
				actx, acancel := context.WithTimeout(ctx, volumeStart)
				rep, err := container.Ask(actx, root, h.ID, container.Request{Op: container.OpServeVolume, Volume: v.Name})
				acancel()
				if err == nil {
					err = container.ReplyError(rep)
				}
				if err == nil {
					continue
				}
				logf("volume %s: asking container %s to serve it: %v", v.Name, h.Name, err)
			case heldWait:
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			if h.Found {
				return nil, &volume.InUseError{Name: v.Name, Holder: h.Name, Hint: "it has the volume's disk to itself, and is running"}
			}
			return nil, &volume.InUseError{Name: v.Name, Hint: "a container that has its disk to itself is running"}
		case rep.Busy:
			// Another server is starting, or stopping: try again.
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}
		case !rep.OK:
			return nil, fmt.Errorf("volume %s's server: %s", v.Name, rep.Error)
		}
	}
}

// finishVolume finishes connecting container cfg's guest to v's server or
// holder. If that ends meanwhile, as a holder's container may, it connects
// to the volume's own server, starting it if need be.
func finishVolume(ctx context.Context, root string, v *volume.Volume, cfg *container.Config, p *volume.Connecting, logf func(string, ...any)) (io.ReadWriteCloser, error) {
	for try := 0; ; try++ {
		c, err := p.Finish()
		if err == nil || try == 3 {
			return c, err
		}
		logf("volume %s: %v; connecting again", v.Name, err)
		if err := volume.Open(root).SetServed(v.Name, true); err != nil {
			return nil, err
		}
		if c, err = connectVolume(ctx, root, v, cfg, logf); err != nil {
			return nil, err
		}
		var ok bool
		if p, ok = c.(*volume.Connecting); !ok {
			return c, nil
		}
	}
}

// resumeSpawnAfter is how long a container taking up a session handed on
// waits for the server, which the container that handed it on starts,
// before it starts one itself.
const resumeSpawnAfter = 2 * time.Second

// resumeVolume connects container cfg's guest to the server of v, to take
// up its session token, which the guest that served v handed on as its
// container ended: the server starts once that container has let go of
// the disk.
func resumeVolume(ctx context.Context, root string, v *volume.Volume, cfg *container.Config, token string) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, volumeStart)
	defer cancel()
	start := time.Now()
	for {
		c, err := v.Resume(ctx, cfg.ID, token)
		if err == nil {
			return c, nil
		}
		// Any failure may pass: the holder's pipe closing between the dial
		// and its answer, or the server between its import and its pipe.
		if ctx.Err() != nil {
			if errors.Is(err, volume.ErrNoServer) || errors.Is(err, context.DeadlineExceeded) {
				return nil, fmt.Errorf("volume %s's server did not take the session up in %v", v.Name, volumeStart)
			}
			return nil, fmt.Errorf("volume %s's server did not take the session up in %v: %w", v.Name, volumeStart, err)
		}
		if time.Since(start) > resumeSpawnAfter {
			rep, err := spawnVolumeServer(ctx, root, v.Name, cfg)
			if err != nil {
				return nil, err
			}
			if !rep.OK && !rep.Busy && !rep.Held {
				return nil, fmt.Errorf("volume %s's server: %s", v.Name, rep.Error)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// spawnVolumeServer starts `runwhp __volume` for the volume called name,
// with the kernel, modules and init cfg boots, and returns what it says as
// it starts serving, or why it cannot.
func spawnVolumeServer(ctx context.Context, root, name string, cfg *container.Config) (volume.ServerReply, error) {
	cmd, readR, err := startVolumeServer(root, name, cfg)
	if err != nil {
		return volume.ServerReply{}, err
	}
	return waitVolumeServer(ctx, name, cmd, readR)
}

// startVolumeServer starts `runwhp __volume` for the volume called name,
// and returns it, with the pipe it says on as it starts serving.
func startVolumeServer(root, name string, cfg *container.Config) (*exec.Cmd, *os.File, error) {
	// runwhp-compose.exe and the containerd shim run containers too; the
	// server is runwhp.exe, which starts faster.
	exe, err := selfexe.File("runwhp.exe")
	if err != nil {
		return nil, nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, err
	}
	readR, readW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	args := []string{"__volume", "--ready", strconv.FormatUint(uint64(readW.Fd()), 10)}
	if cfg.Kernel != "" {
		args = append(args, "--kernel", cfg.Kernel)
	}
	for _, m := range cfg.Modules {
		args = append(args, "--module", m)
	}
	if cfg.GuestInit != "" {
		args = append(args, "--init", cfg.GuestInit)
	}
	if cfg.Debug {
		args = append(args, "--debug")
	}
	cmd := exec.Command(exe, append(args, name)...)
	cmd.Dir = abs
	cmd.Env = append(os.Environ(), "RUNWHP_ROOT="+abs)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:              detachedProcess | windows.CREATE_NEW_PROCESS_GROUP | breakawayFromJob,
		AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(readW.Fd())},
	}
	err = cmd.Start()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// This process is in a job its children cannot leave: the
		// server ends with it, as the container does. A command is
		// started once, even if starting it failed.
		again := exec.Command(cmd.Path, cmd.Args[1:]...)
		again.Dir, again.Env = cmd.Dir, cmd.Env
		again.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags:              detachedProcess | windows.CREATE_NEW_PROCESS_GROUP,
			AdditionalInheritedHandles: cmd.SysProcAttr.AdditionalInheritedHandles,
		}
		cmd = again
		err = cmd.Start()
	}
	readW.Close()
	if err != nil {
		readR.Close()
		return nil, nil, fmt.Errorf("starting volume %s's server: %w", name, err)
	}
	return cmd, readR, nil
}

// waitVolumeServer waits for the server cmd, started by startVolumeServer,
// to say it serves, on readR, or why it cannot.
func waitVolumeServer(ctx context.Context, name string, cmd *exec.Cmd, readR *os.File) (volume.ServerReply, error) {
	defer readR.Close()
	type result struct {
		rep volume.ServerReply
		err error
	}
	got := make(chan result, 1)
	go func() {
		rep, err := volume.ReadReply(bufio.NewReader(readR))
		got <- result{rep, err}
	}()
	select {
	case <-ctx.Done():
		cmd.Process.Kill()
		cmd.Wait()
		return volume.ServerReply{}, fmt.Errorf("volume %s's server did not start serving: %w", name, ctx.Err())
	case r := <-got:
		if r.err != nil {
			werr := cmd.Wait()
			return volume.ServerReply{}, fmt.Errorf("volume %s's server ended at once (%v); see its server.log", name, werr)
		}
		cmd.Process.Release()
		return r.rep, nil
	}
}

// VolumeServer serves a shared volume, as `runwhp __volume` does.
type VolumeServer struct {
	Root, Name string
	// Kernel, Modules and Init are what the guest boots, as a container's
	// config has them.
	Kernel  string
	Modules []string
	Init    string
	Debug   bool
	// Log takes the server's diagnostics and its guest's console.
	Log io.Writer

	relay *volumeRelay
}

func (s *VolumeServer) logf(format string, a ...any) {
	fmt.Fprintf(s.Log, time.Now().Format("2006-01-02T15:04:05.000Z07:00")+" "+format+"\n", a...)
}

// Run serves the volume until it has served no container for its grace,
// or is asked to stop. It writes a volume.ServerReply line on ready once
// it serves, or cannot, and returns the process's exit code.
func (s *VolumeServer) Run(ready io.Writer) int {
	if s.Log == nil {
		s.Log = io.Discard
	}
	answered := false
	answer := func(rep volume.ServerReply) {
		if !answered && ready != nil {
			volume.WriteReply(ready, rep)
			answered = true
		}
	}
	fail := func(err error) int {
		s.logf("%v", err)
		answer(volume.ServerReply{Error: err.Error()})
		return 1
	}
	v, err := volume.Open(s.Root).Get(s.Name)
	if err != nil {
		return fail(err)
	}
	// Told of the session's end after the containers, whichever process
	// started it.
	setShutdownLevel(defaultShutdownLevel)
	lock, err := s.lock(v)
	if errors.Is(err, volume.ErrServerBusy) {
		answer(volume.ServerReply{Busy: true})
		return 0
	}
	if err != nil {
		return fail(err)
	}
	defer lock.Close()

	memory := uint64(volumeMemory)
	opts := &guestOpts{serve: guestspec.ServeVolume, noNIC: true}
	volumes := []container.Volume{{Name: v.Name, Exclusive: true}}
	// What it serves once no container uses it: a tmpfs volume's files go
	// as its last container stops, as Docker unmounts it.
	idleGrace := envSeconds("RUNWHP_VOLUME_GRACE", volumeGrace)
	if v.Kind() == volume.KindTmpfs {
		o := v.Options["o"]
		opts.tmpfs, volumes, memory, idleGrace = &guestspec.VolumeTmpfs{Options: o}, nil, tmpfsServerMemory(o), 0
	}
	if mib := envSeconds("RUNWHP_VOLUME_MEMORY", 0); mib > 0 {
		memory = uint64(mib/time.Second) << 20
	}
	cfg := &container.Config{
		ID:      "volume-" + v.Name,
		Volumes: volumes,
		Memory:  memory,
		CPUs:    min(int(cmp.Or(envSeconds("RUNWHP_VOLUME_CPUS", 0)/time.Second, volumeCPUs)), runtime.NumCPU()),
		Kernel:  s.Kernel, Modules: s.Modules, GuestInit: s.Init, Debug: s.Debug,
	}
	if volume.UseMemory() && shapeOf(cfg, *opts).ownKernel() {
		if opts.shared, err = newVolumeMemory(); err != nil {
			s.logf("serving through pipes alone: %v", err)
		}
		defer opts.shared.close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), volumeStart)
	var g *Guest
	// A container letting go of the disk, as one that had it alone does
	// as it is booted again onto this server, may hold it a moment more:
	// wait that out, a while, before saying it is held. One that handed
	// its sessions on to this server is stopping: wait for it longer, and
	// look more often, as its containers wait.
	heldUntil, every := time.Now().Add(volumeHeldWait), 100*time.Millisecond
	handover := readHandover(v)
	if handover != nil {
		heldUntil, every = time.Now().Add(handoverHeldWait), 10*time.Millisecond
	}
	for {
		g, err = bootGuest(ctx, s.Root, cfg, ReadyLayer(nil, false), false, opts, BootIO{Diag: s.Log}, "the guest serving volume "+v.Name)
		if !errors.Is(err, volume.ErrInUse) || time.Now().After(heldUntil) {
			break
		}
		time.Sleep(every)
	}
	cancel()
	if errors.Is(err, volume.ErrInUse) {
		s.logf("%v", err)
		answer(volume.ServerReply{Held: true, Error: err.Error()})
		return 0
	}
	if err != nil {
		return fail(err)
	}
	go keepClock(g.queue, g.exited, clockPeriod(s.logf), s.logf)
	// The guest has the disk: the sessions handed on are the last its
	// holder had, which wrote the file before it let go.
	if handover = readHandover(v); handover != nil {
		s.importHandover(v, g, handover)
	}
	sddl, err := container.PipeSecurity()
	if err != nil {
		g.Close()
		return fail(err)
	}
	// winpipe's connections read and write on the goroutine asking,
	// where go-winio's hand each result over from a goroutine of its own.
	l, err := winpipe.Listen(v.PipeName(), sddl, 256<<10)
	if err != nil {
		g.Close()
		s.logf("serving %s: %v", v.PipeName(), err)
		answer(volume.ServerReply{Busy: true})
		return 0
	}
	s.relay = newVolumeRelay(func(ctx context.Context) (io.ReadWriteCloser, error) {
		return g.DialPort(ctx, guestspec.VolumePort)
	}, s.logf, s.Debug)
	s.relay.stops = make(chan net.Conn)
	s.relay.shared = opts.shared
	go s.relay.accept(l)
	s.logf("serving volume %s, pid %d", v.Name, os.Getpid())
	answer(volume.ServerReply{OK: true, PID: os.Getpid()})

	// Until its first container comes, it waits as long as any.
	grace := envSeconds("RUNWHP_VOLUME_GRACE", volumeGrace)
	timer := time.NewTimer(grace)
	var stopConn net.Conn
	code := 0
loop:
	for {
		select {
		case <-timer.C:
			if s.relay.beginStop() {
				s.logf("no container has used the volume for %v; stopping", grace)
				break loop
			}
		case <-s.relay.idle:
			grace = idleGrace
			timer.Reset(grace)
		case c := <-s.relay.stops:
			if s.relay.beginStop() {
				s.logf("asked to stop")
				stopConn = c
				break loop
			}
			volume.WriteReply(c, volume.ServerReply{Clients: s.relay.count()})
			c.Close()
		case <-g.Exited():
			s.logf("the guest serving the volume stopped unasked; its containers get I/O errors until they start again")
			s.relay.beginStop()
			code = 1
			break loop
		}
	}
	timer.Stop()
	l.Close()
	s.relay.closeClients()
	g.Close()
	// Served only while it runs: the next container alone has the disk.
	if cur, err := volume.Open(s.Root).Get(s.Name); err == nil && cur.Served {
		if err := volume.Open(s.Root).SetServed(s.Name, false); err != nil {
			s.logf("%v", err)
		}
	}
	lock.Close()
	if stopConn != nil {
		volume.WriteReply(stopConn, volume.ServerReply{OK: true})
		stopConn.Close()
	}
	s.logf("stopped")
	return code
}

// tmpfsServerMemory is the memory of the guest serving a tmpfs volume
// mounted with options: its size, and what serving takes, or a volume
// server's usual memory if they give no size in bytes, of which tmpfs
// takes up to half.
func tmpfsServerMemory(options string) uint64 {
	for _, o := range strings.Split(options, ",") {
		v, ok := strings.CutPrefix(o, "size=")
		if !ok || v == "" {
			continue
		}
		shift := 0
		switch v[len(v)-1] {
		case 'k', 'K':
			shift = 10
		case 'm', 'M':
			shift = 20
		case 'g', 'G':
			shift = 30
		}
		if shift > 0 {
			v = v[:len(v)-1]
		}
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil || n == 0 || n > 1<<50>>shift {
			break // a percentage, of the guest's memory
		}
		return (n<<shift + tmpfsServerSpare + 1<<20 - 1) &^ (1<<20 - 1)
	}
	return volumeMemory
}

// tmpfsServerSpare is the memory a tmpfs volume's guest has beside its
// tmpfs: what init, the kernel and serving take.
const tmpfsServerSpare = 256 << 20

// handoverHeldWait is how long a server waits for a container that handed
// it its sessions to let go of the disk.
const handoverHeldWait = 15 * time.Second

// handoverFresh bounds the age of a handover a server takes up: an older
// one's sessions were given up for lost.
const handoverFresh = 2 * time.Minute

// volumeHandover is the file a container's runwhp leaves for the volume's
// server: the sessions its guest handed on.
type volumeHandover struct {
	At       time.Time       `json:"at"`
	From     string          `json:"from"` // the container
	Sessions json.RawMessage `json:"sessions"`
}

// readHandover reads the sessions handed on to v's server, if there are
// any, fresh.
func readHandover(v *volume.Volume) *volumeHandover {
	data, err := os.ReadFile(v.HandoverPath())
	if err != nil {
		return nil
	}
	var h volumeHandover
	if json.Unmarshal(data, &h) != nil || time.Since(h.At) > handoverFresh {
		return nil
	}
	return &h
}

// importHandover gives the guest the sessions handed on, for their
// containers to take up, and removes the file.
func (s *VolumeServer) importHandover(v *volume.Volume, g *Guest, h *volumeHandover) {
	defer os.Remove(v.HandoverPath())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := g.DialPort(ctx, guestspec.ImportPort)
	if err != nil {
		s.logf("taking up the sessions container %s handed on: %v", h.From, err)
		return
	}
	defer c.Close()
	if _, err := c.Write(h.Sessions); err != nil {
		s.logf("taking up the sessions container %s handed on: %v", h.From, err)
		return
	}
	var reply guestspec.ImportReply
	if err := guestspec.ReadMessage(bufio.NewReader(c), &reply); err != nil {
		s.logf("taking up the sessions container %s handed on: %v", h.From, err)
		return
	}
	if reply.Error != "" {
		s.logf("taking up the sessions container %s handed on: %s", h.From, reply.Error)
		return
	}
	s.logf("took up %d sessions container %s handed on", reply.Sessions, h.From)
	for _, l := range reply.Lost {
		s.logf("lost, as it was not found again: %s", l)
	}
}

// lock takes the volume's server lock. If another server holds it, it
// waits for that one to serve, or to stop, for a while.
func (s *VolumeServer) lock(v *volume.Volume) (io.Closer, error) {
	deadline := time.Now().Add(20 * time.Second)
	for {
		l, err := v.LockServer()
		if !errors.Is(err, volume.ErrServerBusy) {
			return l, err
		}
		if _, err := v.ServerStatus(); err == nil || time.Now().After(deadline) {
			return nil, volume.ErrServerBusy
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// volumeAsyncWait is how long a vCPU waits for a shared volume's reply
// before it goes back to its guest: RUNWHP_VOLUME_WAIT_US, in
// microseconds, overrides it.
func volumeAsyncWait() time.Duration {
	if v, ok := os.LookupEnv("RUNWHP_VOLUME_WAIT_US"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Microsecond
		}
	}
	return time.Millisecond
}

// traced marks a trace stage after each read or write that moves bytes,
// for RUNWHP_FUSE_TRACE.
type tracedReader struct {
	io.Reader
	stage fuse.TraceStage
}

func (r tracedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		fuse.Mark(r.stage, 0)
	}
	return n, err
}

type tracedWriter struct {
	io.Writer
	stage fuse.TraceStage
}

func (w tracedWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if n > 0 {
		fuse.Mark(w.stage, 0)
	}
	return n, err
}

// volumeSpin is how long a server's guest keeps its vCPU from halting
// after each request: RUNWHP_VOLUME_SPIN_US, in microseconds, overrides
// it, and 0 turns it off.
func volumeSpin() time.Duration {
	if v, ok := os.LookupEnv("RUNWHP_VOLUME_SPIN_US"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Microsecond
		}
	}
	return 500 * time.Microsecond
}
