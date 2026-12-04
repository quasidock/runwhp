// Package nettrace samples a guest network's counters once a second, for
// RUNWHP_TRACE=net, and with RUNWHP_TRACE=net:pprof profiles the process's
// CPU while its network is open. Each process writes to files of its own in
// RUNWHP_TRACE_DIR, or %TMP%\runwhp-trace: PID-net.log and PID-net.pprof.
// Off, it costs a load and a branch where it is asked.
package nettrace

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// On is whether RUNWHP_TRACE names net or net:pprof.
	On = names("net") || names("net:pprof")
	// Profile is whether RUNWHP_TRACE names net:pprof.
	Profile = names("net:pprof")
)

func names(s string) bool {
	return slices.Contains(strings.Split(os.Getenv("RUNWHP_TRACE"), ","), s)
}

// Dir is where the trace's files go.
func Dir() string {
	return cmp.Or(os.Getenv("RUNWHP_TRACE_DIR"), filepath.Join(os.TempDir(), "runwhp-trace"))
}

var (
	mu    sync.Mutex
	out   *os.File
	start = time.Now()
)

// Logf writes a line to the process's trace log, opening it on first use.
func Logf(format string, a ...any) {
	if !On {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if out == nil {
		os.MkdirAll(Dir(), 0o755)
		f, err := os.OpenFile(filepath.Join(Dir(), fmt.Sprintf("%d-net.log", os.Getpid())), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		out = f
	}
	fmt.Fprintf(out, "%9.3f "+format+"\n", append([]any{time.Since(start).Seconds()}, a...)...)
}

// Sample calls sample once a second until the returned function is called,
// logging what it returns whenever that changed, and once more at the end.
// With Profile, the process's CPU is profiled meanwhile.
func Sample(sample func() []string) (stop func()) {
	if !On {
		return func() {}
	}
	stopProfile := startProfile()
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		var last string
		for {
			select {
			case <-t.C:
			case <-done:
				for _, l := range sample() {
					Logf("end %s", l)
				}
				return
			}
			lines := sample()
			if s := strings.Join(lines, "\n"); s != last {
				last = s
				for _, l := range lines {
					Logf("%s", l)
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
		stopProfile()
	}
}

var profiling atomic.Bool

func startProfile() func() {
	if !Profile || !profiling.CompareAndSwap(false, true) {
		return func() {}
	}
	os.MkdirAll(Dir(), 0o755)
	name := filepath.Join(Dir(), fmt.Sprintf("%d-net.pprof", os.Getpid()))
	f, err := os.Create(name)
	if err != nil {
		profiling.Store(false)
		return func() {}
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		f.Close()
		profiling.Store(false)
		return func() {}
	}
	Logf("profiling to %s", name)
	return func() {
		pprof.StopCPUProfile()
		f.Close()
		profiling.Store(false)
	}
}

// Max raises m to v if v is larger.
func Max(m *atomic.Int64, v int64) {
	for {
		o := m.Load()
		if v <= o || m.CompareAndSwap(o, v) {
			return
		}
	}
}
