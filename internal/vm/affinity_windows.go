//go:build windows

package vm

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadGroupAffinity   = kernel32.NewProc("SetThreadGroupAffinity")
	procGetThreadGroupAffinity   = kernel32.NewProc("GetThreadGroupAffinity")
	procGetNumaHighestNodeNumber = kernel32.NewProc("GetNumaHighestNodeNumber")
	procGetActiveGroupCount      = kernel32.NewProc("GetActiveProcessorGroupCount")
	procSetThreadPriority        = kernel32.NewProc("SetThreadPriority")
)

// Priorities of a thread, against its process's.
const (
	priorityNormal      = 0
	priorityBelowNormal = -1
)

func setThreadPriority(h windows.Handle, priority int) error {
	if r, _, err := procSetThreadPriority.Call(uintptr(h), uintptr(priority)); r == 0 {
		return err
	}
	return nil
}

// groupSizes are how many CPUs each of the host's processor groups has.
func groupSizes() []int {
	n, _, _ := procGetActiveGroupCount.Call()
	sizes := make([]int, uint16(n))
	for g := range sizes {
		sizes[g] = int(windows.GetActiveProcessorCount(uint16(g)))
	}
	return sizes
}

// HostCPUs is how many CPUs the host has, in all its processor groups:
// --cpuset-cpus may name 0 to one less.
func HostCPUs() int {
	return int(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS))
}

// HostNUMANodes is how many NUMA nodes the host has: --cpuset-mems may
// name 0 to one less.
func HostNUMANodes() int {
	var highest uint32
	if r, _, _ := procGetNumaHighestNodeNumber.Call(uintptr(unsafe.Pointer(&highest))); r == 0 {
		return 1
	}
	return int(highest) + 1
}

// CheckAffinity checks that a guest of so many vCPUs can run on the host
// CPUs set.
func CheckAffinity(set []int, vcpus int) error {
	_, err := affinities(set, groupSizes(), vcpus)
	return err
}

func setThreadGroupAffinity(h windows.Handle, a, prev *groupAffinity) error {
	if r, _, err := procSetThreadGroupAffinity.Call(uintptr(h), uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(prev))); r == 0 {
		return err
	}
	return nil
}

func getThreadGroupAffinity(h windows.Handle, a *groupAffinity) error {
	if r, _, err := procGetThreadGroupAffinity.Call(uintptr(h), uintptr(unsafe.Pointer(a))); r == 0 {
		return err
	}
	return nil
}

// pinning is the affinity of a machine's vCPU threads: Config.Affinity's,
// and then Probe.SetAffinity's.
type pinning struct {
	mu sync.Mutex
	// affs are the vCPUs' affinities, or nil while they have the thread's
	// own.
	affs    []groupAffinity
	threads []pinnedThread
	// low says the threads run one priority step below the usual.
	low bool
}

// setLow has every vCPU thread run at the usual priority, or one step below
// it.
func (p *pinning) setLow(low bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.low == low {
		return nil
	}
	p.low = low
	priority := priorityNormal
	if low {
		priority = priorityBelowNormal
	}
	var errs []error
	for i := range p.threads {
		if t := &p.threads[i]; t.h != 0 {
			if err := setThreadPriority(t.h, priority); err != nil {
				errs = append(errs, fmt.Errorf("vCPU %d: %w", i, err))
			}
		}
	}
	return errors.Join(errs...)
}

// pinnedThread is the thread a vCPU runs on, while it does.
type pinnedThread struct {
	h windows.Handle
	// own is the affinity the thread had before the vCPU's, which it has
	// again before Go has it run other goroutines.
	own    groupAffinity
	pinned bool
}

// pin is called by the thread that is to run vCPU i, locked to it, before
// it does: the thread takes the vCPU's affinity, now and as SetAffinity
// changes it. The function pin returns gives the thread its own affinity
// again; it is called before the thread is unlocked.
func (p *pinning) pin(i int, logf func(string, ...any)) func() {
	h, err := windows.OpenThread(windows.THREAD_SET_INFORMATION|windows.THREAD_QUERY_INFORMATION, false, windows.GetCurrentThreadId())
	if err != nil {
		logf("vCPU %d: opening its thread: %v", i, err)
		return func() {}
	}
	p.mu.Lock()
	t := &p.threads[i]
	t.h = h
	if p.affs != nil {
		if err := setThreadGroupAffinity(h, &p.affs[i], &t.own); err != nil {
			logf("vCPU %d: pinning its thread: %v", i, err)
		} else {
			t.pinned = true
		}
	} else if err := getThreadGroupAffinity(h, &t.own); err != nil {
		logf("vCPU %d: reading its thread's affinity: %v", i, err)
	}
	if p.low {
		if err := setThreadPriority(h, priorityBelowNormal); err != nil {
			logf("vCPU %d: lowering its thread: %v", i, err)
		}
	}
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.low {
			if err := setThreadPriority(h, priorityNormal); err != nil {
				logf("vCPU %d: giving its thread its priority back: %v", i, err)
			}
		}
		if t.pinned {
			if err := setThreadGroupAffinity(h, &t.own, nil); err != nil {
				logf("vCPU %d: giving its thread its affinity back: %v", i, err)
			}
		}
		windows.CloseHandle(h)
		*t = pinnedThread{}
	}
}

// set gives every vCPU thread its affinity in affs, those running now
// included.
func (p *pinning) set(affs []groupAffinity) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for i := range p.threads {
		t := &p.threads[i]
		if t.h == 0 {
			continue
		}
		a := &t.own
		if affs != nil {
			a = &affs[i]
		}
		if err := setThreadGroupAffinity(t.h, a, nil); err != nil {
			errs = append(errs, fmt.Errorf("vCPU %d: %w", i, err))
			continue
		}
		t.pinned = affs != nil
	}
	p.affs = affs
	return errors.Join(errs...)
}

// SetAffinity has the running guest's vCPUs run on the host CPUs set, or
// anywhere, as before, if set is empty.
func (p *Probe) SetAffinity(set []int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.m
	if m == nil {
		return errors.New("the guest is not running")
	}
	affs, err := affinities(set, groupSizes(), len(m.cpus))
	if err != nil {
		return err
	}
	return m.pins.set(affs)
}
