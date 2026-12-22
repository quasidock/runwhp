//go:build windows

package vmm

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/vm"
)

// What a stallWatch takes for a stall, and how often it looks; variables
// for tests. It logs stallTimes at most, as each record holds every
// goroutine's stack.
var (
	stallTick  = 5 * time.Second
	stallExit  = 5 * time.Second  // a vCPU's exit still being handled
	stallQueue = 10 * time.Second // requests out, and none coming back
	stallLate  = 2 * time.Second  // its own look, which the host held up
	stallTimes = 3
)

// stallWatch looks at a guest in the background for as long as it runs,
// and logs where everything stood when something is stuck: a guest's own
// processor, waiting for runwhp; runwhp, or Windows under it, with a
// device's requests; or the whole host, with no processor for runwhp. The
// stalls of a minute and more seen now and then under load left nothing to
// tell those apart.
//
// A device counts as stuck when it has requests out and has answered none
// for stallQueue: looking costs the device nothing. A lock some process
// waits for is no stall, but a cloud file Windows is fetching looks like
// one.
type stallWatch struct {
	w     io.Writer
	probe guestProbe
	end   chan struct{}
	done  chan struct{}

	devices map[string]*deviceProgress
	records int
	host    hostTimes
}

// guestProbe is what a stallWatch asks of the guest: a *vm.Probe.
type guestProbe interface {
	CPUs() []string
	LongExits(d time.Duration) []string
	Loads() []vm.Load
}

// deviceProgress is how a device was when it last answered a request, or
// had none out.
type deviceProgress struct {
	answered uint64
	since    time.Duration // on awakeTime's clock
	logged   bool
}

func newStallWatch(w io.Writer, probe guestProbe) *stallWatch {
	s := &stallWatch{w: w, probe: probe, end: make(chan struct{}), done: make(chan struct{}), devices: map[string]*deviceProgress{}, host: readHostTimes()}
	go s.run()
	return s
}

// stop ends the watch, and returns once it writes no more.
func (s *stallWatch) stop() {
	close(s.end)
	<-s.done
}

func (s *stallWatch) run() {
	defer close(s.done)
	tick := time.NewTicker(stallTick)
	defer tick.Stop()
	last := awakeTime()
	for s.records < stallTimes {
		select {
		case <-s.end:
			return
		case <-tick.C:
		}
		now := awakeTime()
		if what := s.look(now, now-last); len(what) > 0 {
			s.records++
			s.log(what)
			now = awakeTime() // the log's own time is no stall
		}
		last = now
	}
}

// look returns what is stuck, that no record tells of yet; now is the time,
// and passed how long ago it looked last.
func (s *stallWatch) look(now, passed time.Duration) []string {
	var what []string
	if late := passed - stallTick; late > stallLate {
		what = append(what, fmt.Sprintf("the host gave runwhp no processor for %s", late.Round(100*time.Millisecond)))
	}
	seen := map[string]bool{}
	stuck := func(name string, answered uint64, busy bool, limit time.Duration, say string) {
		seen[name] = true
		p := s.devices[name]
		if p == nil || p.answered != answered || !busy {
			s.devices[name] = &deviceProgress{answered: answered, since: now}
			return
		}
		if now-p.since >= limit && !p.logged {
			p.logged = true
			what = append(what, say)
		}
	}
	for _, l := range s.probe.Loads() {
		stuck(l.Device, l.Answered, l.Waiting > 0, stallQueue,
			fmt.Sprintf("%s has %d requests out and has answered none for %s", l.Device, l.Waiting, stallQueue))
	}
	// LongExits says how long itself: one look is enough.
	for _, e := range s.probe.LongExits(stallExit) {
		cpu, _, _ := strings.Cut(e, ":")
		stuck("exit "+cpu, 0, true, 0, e)
	}
	for name := range s.devices {
		if !seen[name] {
			delete(s.devices, name)
		}
	}
	return what
}

// log writes a record to the container's log, and to a file of its own in
// RUNWHP_STALL_DIR, if that is set, which outlasts the container.
func (s *stallWatch) log(what []string) {
	w := s.w
	if dir := os.Getenv("RUNWHP_STALL_DIR"); dir != "" {
		name := fmt.Sprintf("stall-%d-%s.txt", os.Getpid(), time.Now().Format("20060102-150405.000"))
		if f, err := os.Create(filepath.Join(dir, name)); err == nil {
			defer f.Close()
			w = io.MultiWriter(w, f)
		}
	}
	fmt.Fprintf(w, "[vmm] %s stalled: %s\n", time.Now().Format(time.RFC3339), strings.Join(what, "; "))
	times := readHostTimes()
	fmt.Fprintf(w, "[vmm]   the host: %s, %s\n", times.since(s.host), hostMemory())
	s.host = times
	for _, l := range s.probe.CPUs() {
		fmt.Fprintf(w, "[vmm]   %s\n", l)
	}
	for _, l := range s.probe.Loads() {
		fmt.Fprintf(w, "[vmm]   %s: %d requests out, %d answered\n", l.Device, l.Waiting, l.Answered)
	}
	writeStacks(w)
}

// writeStacks writes every goroutine's stack.
func writeStacks(w io.Writer) {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) || len(buf) >= 16<<20 {
			fmt.Fprintf(w, "[vmm] runwhp's goroutines:\n%s\n", buf[:n])
			return
		}
		buf = make([]byte, 2*len(buf))
	}
}

var (
	stallKernel32         = windows.NewLazySystemDLL("kernel32.dll")
	procUnbiasedInterrupt = stallKernel32.NewProc("QueryUnbiasedInterruptTime")
	procGetSystemTimes    = stallKernel32.NewProc("GetSystemTimes")
	procMemoryStatus      = stallKernel32.NewProc("GlobalMemoryStatusEx")
)

// awakeTime is a clock that stops while Windows sleeps, as a laptop's does
// for hours: waking up is no stall.
func awakeTime() time.Duration {
	var t uint64 // 100 ns
	procUnbiasedInterrupt.Call(uintptr(unsafe.Pointer(&t)))
	return time.Duration(t) * 100
}

// hostTimes are how long the host's processors have been idle, and been
// there, all together.
type hostTimes struct{ idle, all uint64 }

func readHostTimes() hostTimes {
	var idle, kernel, user windows.Filetime
	procGetSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	n := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return hostTimes{idle: n(idle), all: n(kernel) + n(user)} // the kernel's holds the idle
}

// since says how busy the host has been since then.
func (t hostTimes) since(then hostTimes) string {
	if t.all <= then.all {
		return "processors' use unknown"
	}
	return fmt.Sprintf("processors %d%% busy", 100-100*(t.idle-then.idle)/(t.all-then.all))
}

func hostMemory() string {
	// MEMORYSTATUSEX
	var m struct {
		length, load                                                                uint32
		totalPhys, availPhys, totalCommit, availCommit, totalVirt, availVirt, extra uint64
	}
	m.length = uint32(unsafe.Sizeof(m))
	if r, _, err := procMemoryStatus.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return fmt.Sprintf("memory unknown: %v", err)
	}
	return fmt.Sprintf("%d MiB of %d available, %d MiB of %d left to commit", m.availPhys>>20, m.totalPhys>>20, m.availCommit>>20, m.totalCommit>>20)
}
