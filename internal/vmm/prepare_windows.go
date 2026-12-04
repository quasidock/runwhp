//go:build windows

package vmm

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/storefile"
	"github.com/quasidock/runwhp/internal/vm"
)

// GuestShape is what a guest's machine is made ready for before its boot:
// what of a container's config the machine depends on.
type GuestShape struct {
	// Kernel, Init and Modules are as container.Config has them: Kernel
	// empty for runwhp's own.
	Kernel  string
	Init    string
	Modules []string
	Memory  uint64
	CPUs    int
}

// shapeOf is the shape of the guest bootContainer boots for cfg.
func shapeOf(cfg *container.Config, opts guestOpts) GuestShape {
	return GuestShape{Kernel: cfg.Kernel, Init: cfg.Init, Modules: cfg.Modules,
		Memory: cmp.Or(opts.memory, cfg.Memory), CPUs: max(cmp.Or(opts.cpus, cfg.CPUs), 1)}
}

func (s GuestShape) equal(t GuestShape) bool {
	return s.Kernel == t.Kernel && s.Init == t.Init && slices.Equal(s.Modules, t.Modules) &&
		s.Memory == t.Memory && max(s.CPUs, 1) == max(t.CPUs, 1)
}

// EarlyGuest is a guest being made ready while the host does other work
// before its boot: its kernel, init and modules read, and its machine
// prepared, as vm.Prepare does, with what the last boot of its shape
// faulted on mapped ahead of it.
type EarlyGuest struct {
	shape GuestShape
	done  chan struct{}
	files *guestBoot
	prep  *vm.Prepared
	prof  *bootProfile
	err   error
	taken bool
}

// PrepareGuest starts making a guest of the given shape ready, on a
// goroutine of its own. Only a kernel already in the store is used: none is
// fetched. The caller hands it to the boot, or closes it.
func PrepareGuest(root string, shape GuestShape) *EarlyGuest {
	e := &EarlyGuest{shape: shape, done: make(chan struct{})}
	go func() {
		defer close(e.done)
		e.files, e.prep, e.prof, e.err = prepareGuest(context.Background(), root, shape, image.PullNever, nil)
	}()
	return e
}

// prepareGuest makes a guest of shape ready: it reads its kernel, init and
// modules while it prepares its machine, and then places the kernel in it.
// The caller runs the machine, or closes it.
func prepareGuest(ctx context.Context, root string, shape GuestShape, policy image.Policy, logf func(string, ...any)) (*guestBoot, *vm.Prepared, *bootProfile, error) {
	defer boottrace.Span("prepare guest")()
	path, err := ResolveKernel(ctx, root, shape.Kernel, policy)
	if err != nil {
		return nil, nil, nil, err
	}
	k, done, err := openKernel(path, shape.Kernel == "")
	if err != nil {
		return nil, nil, nil, err
	}
	defer done()
	prof := openProfile(root, k, shape)
	type prepared struct {
		p   *vm.Prepared
		err error
	}
	ch := make(chan prepared, 1)
	go func() {
		p, err := vm.Prepare(vm.Plan{Memory: shape.Memory, CPUs: shape.CPUs, Prefault: prof.addrs, Logf: logf})
		ch <- prepared{p, err}
	}()
	g := &guestBoot{kernel: k}
	g.modules, err = readModules(shape.Modules)
	if err == nil {
		g.init, err = readInit(shape.Init)
	}
	if err == nil {
		g.makeBase()
	}
	r := <-ch
	if err == nil {
		err = r.err
	}
	if err == nil {
		err = r.p.PlaceKernel(k)
	}
	if err != nil {
		r.p.Close()
		return nil, nil, nil, err
	}
	return g, r.p, prof, nil
}

// take waits until the guest is ready and returns it, if it was made ready
// for shape: the caller then owns its machine. Otherwise it closes it and
// returns nil.
func (e *EarlyGuest) take(shape GuestShape) (*guestBoot, *vm.Prepared, *bootProfile) {
	if e == nil {
		return nil, nil, nil
	}
	<-e.done
	if e.taken || e.err != nil || !e.shape.equal(shape) {
		e.Close()
		return nil, nil, nil
	}
	e.taken = true
	return e.files, e.prep, e.prof
}

// Close frees the guest's machine, unless the boot took it.
func (e *EarlyGuest) Close() {
	if e == nil {
		return
	}
	<-e.done
	if !e.taken {
		e.taken = true
		e.prep.Close()
	}
}

// maxProfile bounds a boot profile, in chunks: 2 GiB of them.
const maxProfile = 1024

// bootProfile is what the boots of a guest of one shape fault on before
// init has started their process, in the order they first did: 2 MiB chunks
// of guest RAM, by guest physical address. The next boot maps them ahead of
// the guest.
type bootProfile struct {
	path  string
	addrs []uint64
}

// openProfile reads the profile of guests of shape that boot k, or starts
// an empty one. It is keyed by what decides where the guest's memory goes:
// its kernel, the size of its initramfs, its memory and its vCPUs.
func openProfile(root string, k *boot.Kernel, shape GuestShape) *bootProfile {
	var initrd int64
	for _, p := range append([]string{initFile(shape.Init)}, shape.Modules...) {
		if fi, err := os.Stat(p); err == nil {
			initrd += fi.Size()
		}
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d\x00%d\x00%d", k.Version, k.Size(), initrd, shape.Memory, max(shape.CPUs, 1)))
	p := &bootProfile{path: filepath.Join(root, "boot", "prefault-"+hex.EncodeToString(sum[:8]))}
	if data, err := storefile.Read(p.path); err == nil && len(data)%8 == 0 {
		for i := 0; i < len(data); i += 8 {
			p.addrs = append(p.addrs, binary.LittleEndian.Uint64(data[i:]))
		}
	}
	return p
}

// learn adds to the profile what a boot faulted on that it lacks. A boot
// does not see the chunks mapped ahead of it, so what it no longer needs
// stays, until the profile outgrows maxProfile and starts again.
func (p *bootProfile) learn(faults []uint64, logf func(string, ...any)) {
	if p == nil || len(faults) == 0 {
		return
	}
	known := make(map[uint64]bool, len(p.addrs))
	for _, a := range p.addrs {
		known[a] = true
	}
	all := slices.Clone(p.addrs)
	for _, a := range faults {
		if !known[a] {
			known[a] = true
			all = append(all, a)
		}
	}
	if len(all) == len(p.addrs) {
		return
	}
	if len(all) > maxProfile {
		all = faults[:min(len(faults), maxProfile)]
	}
	data := make([]byte, 0, 8*len(all))
	for _, a := range all {
		data = binary.LittleEndian.AppendUint64(data, a)
	}
	err := os.MkdirAll(filepath.Dir(p.path), 0o755)
	if err == nil {
		err = storefile.Replace(p.path, data)
	}
	if err != nil {
		logf("saving the boot profile: %v", err)
		return
	}
	p.addrs = all
}
