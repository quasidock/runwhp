//go:build windows

package vmm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/kernel"
	"github.com/quasidock/runwhp/internal/vm"
)

const (
	// no5lvl: on CPUs with 5-level paging, the bzImage decompressor
	// would otherwise switch paging modes through a trampoline in low
	// memory, which runwhp's boot layout has not been tried with.
	// swiotlb=noforce: with RAM above 4 GiB, the kernel would otherwise
	// set aside and zero 64 MiB of bounce buffers for devices that cannot
	// reach it, and no runwhp device needs them.
	// page_reporting_order=9: report free RAM to the balloon in blocks of
	// 2 MiB, the unit runwhp gives back, rather than the default 4 MiB.
	// driver_async_probe, which guestCmdline adds: probe the devices on
	// the vCPUs at once, not one after another on the boot's; each takes
	// a millisecond or two of its device's register accesses, and init
	// waits for those it needs.
	baseCmdline = "console=ttyS0 nokaslr no5lvl swiotlb=noforce page_reporting.page_reporting_order=9 panic=-1 reboot=acpi"
	// virtioDrivers are the drivers of runwhp's devices, by the names
	// driver_async_probe takes.
	virtioDrivers = "virtio-pci,virtio-mmio,virtio_blk,virtio_net,virtiofs,virtio_balloon,virtio_console,vmw_vsock_virtio_transport,9pnet_virtio"
	consoleTail   = 200 // kernel console lines kept for error reports
)

// CheckDevices checks that the container's devices fit its guest, whose vCPUs
// have interrupt vectors for so many.
func CheckDevices(cfg *container.Config, volumes int) error {
	// The console, the vsock device, the balloon and the writable layer,
	// and the others named here.
	others, users := 4, []string{}
	switch {
	case len(cfg.Networks) > 1:
		others += len(cfg.Networks)
		users = append(users, fmt.Sprintf("%d networks", len(cfg.Networks)))
	case cfg.Network:
		others++
		users = append(users, "the network")
	}
	consistent, delegated := false, false
	for _, s := range cfg.Shares {
		consistent, delegated = consistent || !s.Delegated, delegated || s.Delegated
	}
	if consistent {
		others++
		users = append(users, "bind mounts")
	}
	if delegated {
		// Delegated bind mounts have a file system of their own.
		others++
		users = append(users, "delegated bind mounts")
	}
	if volumes > 0 {
		others += volumes
		users = append(users, fmt.Sprintf("%d volumes", volumes))
	}
	layers := max(len(cfg.Layers), len(cfg.LayerFiles))
	devices, what := layers, fmt.Sprintf("the image's %d layers", layers)
	if layers > 0 && LayerDisk() {
		if layers > MaxLayers {
			return fmt.Errorf("the image has %d layers, and a guest takes at most %d", layers, MaxLayers)
		}
		devices, what = 1, "the image's layers"
	}
	if n, most := others+devices, vm.MaxDevices(cfg.CPUs); n > most {
		if len(users) > 0 {
			what += ", " + strings.Join(users, ", ")
		}
		cpus := max(cfg.CPUs, 1)
		hint := ""
		for c := cpus + 1; c <= min(runtime.NumCPU(), vm.MaxCPUs); c++ {
			if n <= vm.MaxDevices(c) {
				hint = fmt.Sprintf("; --cpus %d would make room", c)
				break
			}
		}
		with := "1 vCPU"
		if cpus > 1 {
			with = fmt.Sprintf("%d vCPUs", cpus)
		}
		return fmt.Errorf("too many devices: %s, the console, the vsock device, the balloon and the writable layer make %d, and runwhp has room for %d with %s%s", what, n, most, with, hint)
	}
	return nil
}

// ExplicitKernel is the bzImage --kernel names, else the one RUNWHP_KERNEL
// names, else empty, which means runwhp's own kernel.
func ExplicitKernel(flag string) string {
	if flag != "" {
		return flag
	}
	return os.Getenv("RUNWHP_KERNEL")
}

// ResolveKernel returns the bzImage to boot: path if it is not empty, else
// runwhp's own kernel from the store, fetched first if it is missing and the
// pull policy allows.
func ResolveKernel(ctx context.Context, root, path string, policy image.Policy) (string, error) {
	if path != "" {
		return path, nil
	}
	store := kernel.Open(root)
	store.Progress = os.Stderr
	path, err := store.Ensure(ctx, kernel.Default, policy != image.PullNever)
	if errors.Is(err, kernel.ErrNotPresent) {
		return "", fmt.Errorf("%w, and --pull=never was given; run 'runwhp pull IMAGE' once to fetch it, or pass --kernel PATH", err)
	}
	return path, err
}

// readModules reads the kernel modules given with --module, for booting a
// kernel that builds drivers runwhp needs as modules. WSL's kernel, for one,
// needs its virtio_blk.ko.
func readModules(paths []string) ([]boot.File, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	files := []boot.File{{Name: "modules", Mode: boot.ModeDir | 0o755}}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		files = append(files, boot.File{Name: "modules/" + filepath.Base(p), Mode: boot.ModeFile | 0o644, Data: data})
	}
	return files, nil
}

// DefaultMemory is half this machine's memory, in whole 2 MiB pages, and
// at least 512 MiB, as WSL sizes its VM.
func DefaultMemory() uint64 {
	return max(vm.MaxMemory()/2&^(2<<20-1), 512<<20)
}

// DefaultCPUs caps the default vCPU count. Build tools size their work by
// nproc, and four jobs still fit in the default 512m.
const DefaultCPUs = 4

// eventWriter reads the Events init sends on the control port, as JSON
// lines, and keeps how the container ended.
type eventWriter struct {
	mu     sync.Mutex
	buf    []byte
	status guestspec.Status
	ok     bool
	// onReady, if set, is called when a container booted to wait for its
	// start is ready; onStarted, when the container process starts, with
	// its pid in the guest; onEnded, when its processes have ended, and
	// the last of their output is coming; onStats and onTop, with the
	// statistics or processes init was asked for; onFreeze, with init's
	// answer to a freeze or thaw, and onLimits, with that to new limits.
	// They are called with mu held, on the console's output goroutine, so
	// they must not block.
	onReady   func()
	onStarted func(pid int)
	onEnded   func()
	// onStepEnded, with a build step's Exited that is not Final: its
	// process has ended, and init serves its root.
	onStepEnded func(guestspec.Status)
	onStats     func(*guestspec.GuestStats)
	onTop       func(*guestspec.Processes)
	onFreeze    func(*guestspec.Freeze)
	onLimits    func(*guestspec.NewLimits)
	onNetwork   func(*guestspec.NetworkChange)
	onMemory    func(*guestspec.MemoryReport)
	// onFinal, when Exited says init has nothing left to do; onBooted,
	// when the guest has booted: init is ready, or has started the
	// container's process.
	onFinal  func()
	onBooted func()
	// startedAt is when Started came, for RUNWHP_TRACE=boot.
	startedAt time.Duration
}

func (w *eventWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := strings.IndexByte(string(w.buf), '\n')
		if i < 0 {
			break
		}
		var ev guestspec.Event
		if err := json.Unmarshal(w.buf[:i], &ev); err == nil {
			if boottrace.On {
				w.trace(&ev)
			}
			if (ev.Ready || ev.Started) && w.onBooted != nil {
				w.onBooted()
				w.onBooted = nil
			}
			switch {
			case ev.Exited:
				w.status, w.ok = guestspec.Status{Exit: ev.Exit, Error: ev.Error}, true
				if ev.Final && w.onFinal != nil {
					w.onFinal()
				}
				if !ev.Final && w.onStepEnded != nil {
					w.onStepEnded(w.status)
				}
			case ev.Ready && w.onReady != nil:
				w.onReady()
			case ev.Started && w.onStarted != nil:
				w.onStarted(ev.Pid)
			case ev.Ended && w.onEnded != nil:
				w.onEnded()
			case ev.Stats != nil && w.onStats != nil:
				w.onStats(ev.Stats)
			case ev.Top != nil && w.onTop != nil:
				w.onTop(ev.Top)
			case ev.Freeze != nil && w.onFreeze != nil:
				w.onFreeze(ev.Freeze)
			case ev.Limits != nil && w.onLimits != nil:
				w.onLimits(ev.Limits)
			case ev.Network != nil && w.onNetwork != nil:
				w.onNetwork(ev.Network)
			case ev.Memory != nil && w.onMemory != nil:
				w.onMemory(ev.Memory)
			}
		}
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

// trace notes init's events for RUNWHP_TRACE=boot, and places its stamps
// by when Started came.
func (w *eventWriter) trace(ev *guestspec.Event) {
	switch {
	case ev.Ready:
		boottrace.Mark("event ready")
	case ev.Started:
		w.startedAt = boottrace.Now()
		boottrace.Mark("event started")
	case ev.Ended:
		boottrace.Mark("event ended")
	case ev.Exited && !ev.Final:
		boottrace.Mark("event step ended")
	case ev.Exited:
		boottrace.Mark("event exited")
		if w.startedAt != 0 {
			boottrace.Guest(ev.Trace, w.startedAt)
		}
	}
}

// get returns how the container ended, once init has said.
func (w *eventWriter) get() (guestspec.Status, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status, w.ok
}

// bootSlow is how long after its boot began a guest that has not started
// the container has watchBoot log it, and bootSlowAgain how often after.
var (
	bootSlow      = 30 * time.Second
	bootSlowAgain = 2 * time.Minute
)

// watchBoot writes to w what the guest's vCPUs are doing and the console's
// last lines while init has not started the container, until started or
// ended is closed: a boot that stalls is rare, and leaves nothing else
// behind in a container run without --debug.
func watchBoot(began time.Time, started, ended <-chan struct{}, probe *vm.Probe, tail *ring, w io.Writer) {
	wait := bootSlow
	for {
		t := time.NewTimer(wait)
		select {
		case <-started:
			t.Stop()
			return
		case <-ended:
			t.Stop()
			return
		case <-t.C:
		}
		fmt.Fprintf(w, "[vmm] the container has not started %s after its guest began to boot\n", time.Since(began).Round(time.Second))
		for _, l := range probe.CPUs() {
			fmt.Fprintf(w, "[vmm]   %s\n", l)
		}
		tail.print(w)
		wait = bootSlowAgain
	}
}

// ring keeps the last lines of the kernel console.
type ring struct {
	mu    sync.Mutex
	max   int
	lines []string
}

func (r *ring) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) == r.max {
		r.lines = r.lines[1:]
	}
	r.lines = append(r.lines, line)
}

func (r *ring) print(w io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) == 0 {
		return
	}
	fmt.Fprintln(w, "runwhp: last kernel console lines:")
	for _, l := range r.lines {
		fmt.Fprintln(w, "  "+l)
	}
}
