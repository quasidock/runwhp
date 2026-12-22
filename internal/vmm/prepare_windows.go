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
	"github.com/quasidock/runwhp/internal/kernel"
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
	// Grow lets the guest boot on less than Memory and have the rest
	// plugged as it needs it: a container's guest may, privileged or not,
	// a volume server's or a helper's does not. A kubelet, which sizes its
	// node from MemTotal as it starts, reads the container's memory there:
	// see guest/init's meminfo view.
	Grow bool
}

// shapeOf is the shape of the guest bootContainer boots for cfg.
func shapeOf(cfg *container.Config, opts guestOpts) GuestShape {
	return GuestShape{Kernel: cfg.Kernel, Init: cfg.GuestInit, Modules: cfg.Modules,
		Memory: cmp.Or(opts.memory, cfg.Memory), CPUs: max(cmp.Or(opts.cpus, cfg.VCPUs()), 1),
		Grow: opts.serve == ""}
}

// ownKernel says whether the guest boots runwhp's own kernel: none named,
// or the pinned build named by its path in a store, as runwhp containerd
// names the user's store's to its shims.
func (s GuestShape) ownKernel() bool {
	return s.Kernel == "" || kernel.IsPath(s.Kernel, kernel.Default)
}

func (s GuestShape) equal(t GuestShape) bool {
	return s.Kernel == t.Kernel && s.Init == t.Init && slices.Equal(s.Modules, t.Modules) &&
		s.Memory == t.Memory && max(s.CPUs, 1) == max(t.CPUs, 1) && s.Grow == t.Grow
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
	k, done, err := openKernel(path, shape.ownKernel())
	if err != nil {
		return nil, nil, nil, err
	}
	defer done()
	plug := plugLayout(shape)
	plan := vm.Plan{Memory: shape.Memory, CPUs: shape.CPUs, Logf: logf}
	profShape := shape
	if plug.size > 0 {
		// The guest's boot is that of one with its base.
		plan.Memory, plan.Hotplug = plug.base, plug.size
		profShape.Memory = plug.base
	}
	prof := openProfile(root, k, profShape)
	plan.Prefault = prof.prefault()
	type prepared struct {
		p   *vm.Prepared
		err error
	}
	ch := make(chan prepared, 1)
	go func() {
		p, err := vm.Prepare(plan)
		ch <- prepared{p, err}
	}()
	g := &guestBoot{kernel: k, own: shape.ownKernel(), plug: plug}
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
// the guest. A chunk one boot faulted on is only a candidate, marked by
// profileCandidate, until the next faults on it too: a boot also touches
// chunks no other boot does, which the next would map for nothing.
type bootProfile struct {
	path  string
	addrs []uint64
}

// profileCandidate marks a candidate's address, whose low bits are free.
const profileCandidate = 1

// prefault is the chunks a boot maps ahead of the guest: all but the
// candidates.
func (p *bootProfile) prefault() []uint64 {
	var out []uint64
	for _, a := range p.addrs {
		if a&profileCandidate == 0 {
			out = append(out, a)
		}
	}
	return out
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
	return readProfile(filepath.Join(root, "boot", "prefault-"+hex.EncodeToString(sum[:8])))
}

// readProfile reads the profile at path, or starts an empty one.
func readProfile(path string) *bootProfile {
	p := &bootProfile{path: path}
	if data, err := storefile.Read(path); err == nil && len(data)%8 == 0 {
		for i := 0; i < len(data); i += 8 {
			p.addrs = append(p.addrs, binary.LittleEndian.Uint64(data[i:]))
		}
	}
	return p
}

// sibling reads the profile kept beside p for the boots of its guests that
// differ from the rest in what name says, or starts an empty one.
func (p *bootProfile) sibling(name string) *bootProfile {
	if p == nil {
		return nil
	}
	return readProfile(p.path + "-" + name)
}

// learn updates the profile from a boot: a candidate the boot faulted on
// becomes a chunk to map ahead, and one it did not goes; a chunk it mapped
// ahead that the boot left unwritten goes too, and a boot that needs it
// faults on it again; what else it faulted on becomes a candidate. Past
// maxProfile it starts again.
func (p *bootProfile) learn(faults, unwritten []uint64, logf func(string, ...any)) {
	if p == nil {
		return
	}
	faulted := make(map[uint64]bool, len(faults))
	for _, a := range faults {
		faulted[a] = true
	}
	known := make(map[uint64]bool, len(p.addrs)+len(unwritten))
	for _, a := range unwritten {
		known[a] = true
	}
	all := make([]uint64, 0, len(p.addrs)+len(faults))
	for _, a := range p.addrs {
		chunk := a &^ profileCandidate
		switch {
		case known[chunk]:
		case faulted[chunk]:
			all = append(all, chunk)
		case a&profileCandidate == 0:
			all = append(all, a)
		default:
			continue // a candidate this boot did without
		}
		known[chunk] = true
	}
	for _, a := range faults {
		if !known[a] {
			known[a] = true
			all = append(all, a|profileCandidate)
		}
	}
	if slices.Equal(all, p.addrs) {
		return
	}
	if len(all) > maxProfile {
		all = all[:0]
		for _, a := range faults[:min(len(faults), maxProfile)] {
			all = append(all, a|profileCandidate)
		}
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
