//go:build windows

package build

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"

	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/buildtrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/emulator"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/layer"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/rootfs"
	"github.com/quasidock/runwhp/internal/vmm"
)

// cacheVolumeSize is a RUN --mount=type=cache volume's, as a named
// volume's: sparse, so it takes only what is written.
const cacheVolumeSize = 64 << 30

// VM is the Worker that runs a build's steps in guests, on the store at
// Root.
type VM struct {
	Root   string
	Images *image.Store
	Policy image.Policy
	// Memory, CPUs and StorageSize size each RUN step's guest and its
	// writable layer. A FreeBSD guest, which has all its memory from its
	// boot, has FreeBSDMemory, or vmm's own default if that is 0.
	Memory        uint64
	FreeBSDMemory uint64
	CPUs          int
	StorageSize   int64
	// Kernel is the kernel to boot, if not runwhp's own.
	Kernel string
	Debug  bool
	// Spawn, if set, starts a worker process, whose guests run beside
	// this process's: Fork's.
	Spawn func(ctx context.Context) (GuestHost, error)

	host GuestHost // where the guests boot; nil for this process

	// pending are the images Image left without layers, by reference and
	// platform, under pendingMu.
	pending   map[string]*image.Pending
	pendingMu sync.Mutex
}

// GuestHost boots a VM's guests in a process of its own: a process runs
// one guest at a time.
type GuestHost interface {
	Boot(ctx context.Context, s vmm.Step) (StepGuest, error)
	Close() error
}

// StepGuest is a guest a step boots, as vmm.Guest is.
type StepGuest interface {
	// Dial connects to the guest's root server.
	Dial(ctx context.Context) (io.ReadWriteCloser, error)
	// Run runs the guest's process, and returns its exit code.
	Run(ctx context.Context) (int, error)
	// Keep has what a FreeBSD guest's step made kept as the root of an
	// image with layers, once Close has stopped it.
	Keep(layers []string)
	// Close stops the guest.
	Close()
}

// boot boots s, on v's host.
func (v *VM) boot(ctx context.Context, s vmm.Step) (StepGuest, error) {
	if v.host != nil {
		return v.host.Boot(ctx, s)
	}
	g, err := vmm.BootStep(ctx, v.Root, s)
	if err != nil {
		return nil, err
	}
	return g, nil
}

// Fork is Forker's: a VM whose guests boot in a worker process Spawn
// starts.
func (v *VM) Fork(ctx context.Context) (Worker, error) {
	if v.Spawn == nil {
		return nil, errors.New("this build cannot start worker processes")
	}
	h, err := v.Spawn(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting a build worker: %w", err)
	}
	return &VM{Root: v.Root, Images: v.Images, Policy: v.Policy, Memory: v.Memory, FreeBSDMemory: v.FreeBSDMemory, CPUs: v.CPUs, StorageSize: v.StorageSize,
		Kernel: v.Kernel, Debug: v.Debug, Spawn: v.Spawn, host: h}, nil
}

// Close ends a forked VM's worker process.
func (v *VM) Close() error {
	if v.host != nil {
		return v.host.Close()
	}
	return nil
}

// pulling holds a chan struct{} for each image and platform builds of this
// process have asked for, by store: builds at once pull it once.
var pulling sync.Map

func (v *VM) lockImage(ctx context.Context, key string) (release func(), err error) {
	return lockIn(ctx, &pulling, v.Root+"|"+key)
}

// Image is Worker's: the tag's image, if it is of platform p; else a base
// record of p's, so that the tag stays as it is.
func (v *VM) Image(ctx context.Context, ref string, p ocispecs.Platform, lazy bool) (string, []byte, error) {
	key := ref + "|" + platform.Format(p)
	release, err := v.lockImage(ctx, key)
	if err != nil {
		return "", nil, err
	}
	img, pending, err := v.base(ctx, key, ref, p, lazy)
	release()
	if err != nil {
		return "", nil, err
	}
	if pending != nil {
		return img.ID(), img.Config, nil
	}
	raw, err := v.Images.RawConfig(img)
	if errors.Is(err, image.ErrNoBlob) {
		// A record from before the store kept configuration blobs: its
		// own copy says the same, if not in the same bytes.
		raw, err = img.Config, nil
	}
	if err != nil {
		return "", nil, err
	}
	return img.ID(), raw, nil
}

// base is the image Image returns, and if it is to be completed, that.
func (v *VM) base(ctx context.Context, key, ref string, p ocispecs.Platform, lazy bool) (*image.Image, *image.Pending, error) {
	if !lazy {
		img, err := v.Images.EnsureBase(ctx, ref, v.Policy, p)
		return img, nil, err
	}
	v.pendingMu.Lock()
	pending := v.pending[key]
	v.pendingMu.Unlock()
	if pending != nil {
		return pending.Image, pending, nil
	}
	img, pending, err := v.Images.ResolveBase(ctx, ref, v.Policy, p)
	if err != nil || pending == nil {
		return img, nil, err
	}
	v.pendingMu.Lock()
	defer v.pendingMu.Unlock()
	if v.pending == nil {
		v.pending = map[string]*image.Pending{}
	}
	v.pending[key] = pending
	return img, pending, nil
}

// Need is Worker's: it completes the pull of each image with a layer among
// diffIDs, with its other layers, as an image is in the store whole.
func (v *VM) Need(ctx context.Context, diffIDs []string) error {
	type image struct {
		key string
		p   interface{ Complete(context.Context) error }
	}
	var pull []image
	v.pendingMu.Lock()
	for key, p := range v.pending {
		layers, err := p.Layers()
		if err == nil && slices.ContainsFunc(layers, func(d string) bool { return slices.Contains(diffIDs, d) }) {
			pull = append(pull, image{key, p})
		}
	}
	v.pendingMu.Unlock()
	for _, i := range pull {
		release, err := v.lockImage(ctx, i.key)
		if err != nil {
			return err
		}
		err = i.p.Complete(ctx)
		release()
		if err != nil {
			return err
		}
	}
	return nil
}

// HasLayer is Worker's.
func (v *VM) HasLayer(diffID string) bool { return v.Images.Layers.Has(diffID) }

// Import is Worker's.
func (v *VM) Import(r io.Reader) (Layer, error) {
	d, empty, err := v.Images.ImportDiff(r)
	return Layer{DiffID: d, Empty: empty}, err
}

// config is a guest's on layers. An empty layer, as an image's history
// may list one, is no file in the store, and no disk in the guest.
func (v *VM) config(layers []string) *container.Config {
	layers = slices.DeleteFunc(slices.Clone(layers), func(d string) bool { return d == layer.EmptyDiffID })
	return &container.Config{
		ID: container.NewID(), Layers: layers, Hostname: Hostname,
		Memory: v.Memory, CPUs: v.CPUs, StorageSize: v.StorageSize,
		Kernel: v.Kernel, Debug: v.Debug,
	}
}

// Open is Worker's: a guest serving layers, with no writable layer of its
// own.
func (v *VM) Open(ctx context.Context, layers []string) (SourceRoot, error) {
	cfg := v.config(layers)
	if err := vmm.CheckDevices(cfg, 0); err != nil {
		return nil, err
	}
	end := buildtrace.From(ctx).Span("open-boot")
	g, err := v.boot(ctx, vmm.Step{Config: cfg})
	end()
	if err != nil {
		return nil, err
	}
	return &guestRoot{client(g, "the stage copied from"), g}, nil
}

// guestRoot is a guest's root, closed with its guest.
type guestRoot struct {
	*rootfs.Client
	g StepGuest
}

func (r *guestRoot) Close() error {
	r.g.Close()
	return nil
}

// client reaches g's root.
func client(g StepGuest, name string) *rootfs.Client {
	return &rootfs.Client{Name: name, Dial: func(ctx context.Context) (io.ReadWriteCloser, *bufio.Reader, error) {
		conn, err := g.Dial(ctx)
		if err != nil {
			return nil, nil, err
		}
		return conn, bufio.NewReader(conn), nil
	}}
}

// Step is Worker's: a guest on s.Layers with a writable layer of its own,
// which Fill puts files into and Run's process changes, and then the
// changes read back as a layer, by the same guest.
func (v *VM) Step(ctx context.Context, s *Step) (Layer, error) {
	cfg := v.config(s.Layers)
	bsd := s.Platform.OS == "freebsd"
	if bsd {
		cfg.Platform = platform.Format(s.Platform)
		cfg.Memory = cmp.Or(v.FreeBSDMemory, vmm.FreeBSDMemory)
	}
	if s.Run != nil {
		if err := v.process(cfg, s.Run); err != nil {
			return Layer{}, err
		}
		if err := v.emulate(ctx, cfg, s.Platform); err != nil {
			return Layer{}, err
		}
	}
	if err := vmm.CheckDevices(cfg, len(cfg.Volumes)); err != nil {
		return Layer{}, err
	}
	rec := buildtrace.From(ctx)
	step := vmm.Step{Config: cfg, Process: s.Run != nil, Writable: true}
	if s.Run != nil {
		step.IO = vmm.BootIO{Stdout: s.Run.Output, Stderr: s.Run.Output}
	}
	end := rec.Span("boot")
	g, err := v.boot(ctx, step)
	end()
	if err != nil {
		return Layer{}, err
	}
	defer func() {
		end := rec.Span("close")
		g.Close()
		end()
	}()
	if s.Fill != nil {
		end := rec.Span("fill")
		err := s.Fill(ctx, client(g, "the build step"))
		end()
		if err != nil {
			return Layer{}, err
		}
	}
	if s.Run != nil {
		end := rec.Span("run")
		code, err := g.Run(ctx)
		end()
		if err != nil {
			return Layer{}, err
		}
		if code != 0 {
			return Layer{}, &ExitError{Code: code}
		}
	}
	end = rec.Span("import")
	defer func() { end() }()
	diff, err := client(g, "the build step").Tar(ctx, guestspec.RootDiff)
	if err != nil {
		return Layer{}, err
	}
	defer diff.Close()
	d, empty, err := v.Images.ImportDiff(rec.Reader(diff, "diff-wait"))
	if err != nil {
		return Layer{}, fmt.Errorf("storing the step's layer: %w", err)
	}
	if bsd && !empty {
		g.Keep(append(cfg.Layers[:len(cfg.Layers):len(cfg.Layers)], d))
	}
	end()
	end = func() {}
	return Layer{DiffID: d, Empty: empty}, nil
}

// emulatorMu has stages that build at once fetch the emulators once.
var emulatorMu sync.Mutex

// emulate gives cfg the emulators, fetched if need be, if p is a platform
// the host does not run natively.
func (v *VM) emulate(ctx context.Context, cfg *container.Config, p ocispecs.Platform) error {
	if p.Architecture == "" || !emulator.Needed(p) {
		return nil
	}
	pin, err := emulator.FromEnv()
	if err != nil {
		return err
	}
	es := emulator.Open(v.Root)
	es.Progress = v.Images.Progress
	emulatorMu.Lock()
	path, err := es.Ensure(ctx, pin, v.Policy != image.PullNever)
	emulatorMu.Unlock()
	if err != nil {
		return err
	}
	cfg.Emulator, cfg.Platform = path, platform.Format(p)
	return nil
}

// process sets cfg up to run p.
func (v *VM) process(cfg *container.Config, p *Process) error {
	cfg.Args, cfg.Env, cfg.Cwd, cfg.User = p.Args, p.Env, p.Cwd, p.User
	if p.Hostname != "" {
		cfg.Hostname = p.Hostname
	}
	cfg.Network = p.Network
	if p.Network && p.HostNetwork {
		cfg.NetworkMode = container.NetworkHost
	}
	cfg.HideMountPoints = true
	cfg.Confine() // as BuildKit runs a step
	for _, h := range p.Hosts {
		line, gateway, err := netstack.HostsLine(h)
		if err != nil {
			return err
		}
		if gateway && !p.Network {
			return errors.New("--network none cannot be combined with --add-host NAME:host-gateway")
		}
		cfg.Hosts = append(cfg.Hosts, line)
		cfg.HostGateway = cfg.HostGateway || gateway
	}
	cacheRoot := buildcache.Open(v.Root).VolumeRoot()
	for _, m := range p.Mounts {
		gm := guestspec.Mount{Target: m.Target, ReadOnly: m.ReadOnly}
		switch m.Kind {
		case "cache":
			gm.Kind, gm.Volume, gm.Name, gm.NoCopy = guestspec.MountVolume, len(cfg.Volumes), m.ID, true
			root := cacheRoot
			if m.VolumeRoot != "" {
				root = m.VolumeRoot
			}
			if m.Seed != nil {
				seed, err := sourceMount(cfg, *m.Seed)
				if err != nil {
					return err
				}
				gm.Init = &guestspec.MountInit{Seed: &seed}
			} else if m.UID != nil || m.GID != nil || m.Mode != nil {
				in := &guestspec.MountInit{Mode: 0o755}
				if m.UID != nil {
					in.UID = int(*m.UID)
				}
				if m.GID != nil {
					in.GID = int(*m.GID)
				}
				if m.Mode != nil {
					in.Mode = uint32(*m.Mode)
				}
				gm.Init = in
			}
			cfg.Volumes = append(cfg.Volumes, container.Volume{Name: m.ID, Size: cacheVolumeSize, Root: root})
		case "tmpfs":
			gm.Kind = guestspec.MountTmpfs
		case "ssh":
			// A socket init makes, whose connections reach the agent's pipe.
			gm.Kind, gm.File, gm.Pipe, gm.ReadOnly = guestspec.MountSocket, true, m.Source, false
			in := &guestspec.MountInit{Mode: 0o600}
			if m.UID != nil {
				in.UID = int(*m.UID)
			}
			if m.GID != nil {
				in.GID = int(*m.GID)
			}
			if m.Mode != nil {
				in.Mode = uint32(*m.Mode)
			}
			gm.Init = in
		case "bind", "layers", "secret":
			sm, err := sourceMount(cfg, m)
			if err != nil {
				return err
			}
			sm.Target = m.Target
			gm = sm
		default:
			return fmt.Errorf("a mount of kind %q", m.Kind)
		}
		cfg.Mounts = append(cfg.Mounts, gm)
	}
	sort.SliceStable(cfg.Mounts, func(i, j int) bool {
		return strings.Count(cfg.Mounts[i].Target, "/") < strings.Count(cfg.Mounts[j].Target, "/")
	})
	return nil
}

// sourceMount is the guest's mount of a bind, layers or secret mount's
// source, with no target yet. A layers mount's layers are numbered among
// the guest's: the root's, or after them, cfg's ExtraLayers.
func sourceMount(cfg *container.Config, m Mount) (guestspec.Mount, error) {
	if m.Kind == "layers" && cfg.FreeBSD() {
		cfg.ExtraRoots = append(cfg.ExtraRoots, m.Layers)
		return guestspec.Mount{Kind: guestspec.MountLayers, Path: m.Source, ReadOnly: true, Layers: []int{len(cfg.ExtraRoots) - 1}}, nil
	}
	if m.Kind == "layers" {
		gm := guestspec.Mount{Kind: guestspec.MountLayers, Path: m.Source, ReadOnly: m.ReadOnly, Discard: !m.ReadOnly}
		for _, d := range m.Layers {
			// A layer twice over changes nothing the second time.
			if n := layerIndex(cfg, d); !slices.Contains(gm.Layers, n) {
				gm.Layers = append(gm.Layers, n)
			}
		}
		return gm, nil
	}
	fi, err := os.Stat(m.Source)
	if err != nil {
		return guestspec.Mount{}, err
	}
	gm := guestspec.Mount{Kind: guestspec.MountBind, Share: len(cfg.Shares), File: !fi.IsDir(), ReadOnly: m.ReadOnly, Discard: !m.ReadOnly}
	// The host's files are never written: writes stay in the guest.
	cfg.Shares = append(cfg.Shares, container.Share{Path: m.Source, File: gm.File, ReadOnly: true, Target: m.Target})
	return gm, nil
}

// layerIndex is the number of the layer diffID among the guest's: one of
// the root's, or of the extra layers, which it joins if need be.
func layerIndex(cfg *container.Config, diffID string) int {
	if i := slices.Index(cfg.Layers, diffID); i >= 0 {
		return i
	}
	if i := slices.Index(cfg.ExtraLayers, diffID); i >= 0 {
		return len(cfg.Layers) + i
	}
	cfg.ExtraLayers = append(cfg.ExtraLayers, diffID)
	return len(cfg.Layers) + len(cfg.ExtraLayers) - 1
}
