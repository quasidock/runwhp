// Package fstrace times the requests a bind mount's server answers and the
// Windows calls they make, for RUNWHP_TRACE=fs. Each process writes what it
// timed to PID-fs.log in RUNWHP_TRACE_DIR, or %TMP%\runwhp-trace, as its
// bind mounts close: for each request and call, how many, and their mean,
// median, 90th and 99th percentiles. Off, it costs a load and a branch
// where it is asked.
package fstrace

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// On is whether RUNWHP_TRACE names fs.
var On = slices.Contains(strings.Split(os.Getenv("RUNWHP_TRACE"), ","), "fs")

// Dir is where the trace's files go.
func Dir() string {
	return cmp.Or(os.Getenv("RUNWHP_TRACE_DIR"), filepath.Join(os.TempDir(), "runwhp-trace"))
}

// buckets holds times to the microsecond up to linear, then in steps that
// double every 64 buckets, up to about a minute.
const (
	linear  = 1024
	buckets = linear + 64*16
)

func bucket(us int64) int {
	if us < linear {
		return int(max(us, 0))
	}
	b := linear
	for lo := int64(linear); b < buckets-64; lo *= 2 {
		if us < 2*lo {
			return b + int((us-lo)*64/lo)
		}
		b += 64
	}
	return buckets - 1
}

// low is the least time bucket b holds, in microseconds.
func low(b int) int64 {
	if b < linear {
		return int64(b)
	}
	lo := int64(linear)
	for b >= linear+64 {
		b -= 64
		lo *= 2
	}
	return lo + int64(b-linear)*lo/64
}

// Hist counts the times of one request or call.
type Hist struct {
	name  string
	n     atomic.Int64
	total atomic.Int64 // ns
	b     [buckets]atomic.Int64
}

var (
	mu    sync.Mutex
	hists []*Hist
	names = map[string]*Hist{}
)

// New returns the histogram named name, making it on first use. Off, it is
// nil, and timing it does nothing.
func New(name string) *Hist {
	if !On {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	if h := names[name]; h != nil {
		return h
	}
	h := &Hist{name: name}
	names[name] = h
	hists = append(hists, h)
	return h
}

// Start is the time to give Since, or 0 when the trace is off.
func Start() int64 {
	if !On {
		return 0
	}
	return tick()
}

// Since records the time from start, which Start returned.
func (h *Hist) Since(start int64) {
	if h == nil || start == 0 {
		return
	}
	h.Add(tick() - start)
}

// Add records d nanoseconds.
func (h *Hist) Add(d int64) {
	if h == nil {
		return
	}
	h.n.Add(1)
	h.total.Add(d)
	h.b[bucket(d/1000)].Add(1)
}

// Count is a count of something, such as records a watcher received.
type Count struct {
	name string
	n    atomic.Int64
}

var counts []*Count

// NewCount returns the count named name; off, it is nil.
func NewCount(name string) *Count {
	if !On {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	c := &Count{name: name}
	counts = append(counts, c)
	return c
}

// Add adds n to c.
func (c *Count) Add(n int64) {
	if c != nil {
		c.n.Add(n)
	}
}

func (h *Hist) line() string {
	n := h.n.Load()
	var p [3]int64
	want := [3]int64{(n + 1) / 2, (n*9 + 9) / 10, (n*99 + 99) / 100}
	seen, i := int64(0), 0
	for b := range h.b {
		seen += h.b[b].Load()
		for i < 3 && seen >= want[i] {
			p[i] = low(b)
			i++
		}
	}
	return fmt.Sprintf("%-28s %9d  mean %6dus  p50 %6dus  p90 %6dus  p99 %6dus  total %v",
		h.name, n, h.total.Load()/n/1000, p[0], p[1], p[2], time.Duration(h.total.Load()).Round(time.Millisecond))
}

// Dump writes what was timed since the last Dump to the process's log,
// under heading, and starts again.
func Dump(heading string) {
	if !On {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	var lines []string
	for _, h := range hists {
		if h.n.Load() > 0 {
			lines = append(lines, h.line())
		}
	}
	slices.Sort(lines)
	for _, c := range counts {
		if n := c.n.Swap(0); n > 0 {
			lines = append(lines, fmt.Sprintf("%-28s %9d", c.name, n))
		}
	}
	for _, h := range hists {
		h.n.Store(0)
		h.total.Store(0)
		for b := range h.b {
			h.b[b].Store(0)
		}
	}
	if len(lines) == 0 {
		return
	}
	os.MkdirAll(Dir(), 0o755)
	f, err := os.OpenFile(filepath.Join(Dir(), fmt.Sprintf("%d-fs.log", os.Getpid())), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "== %s %s\n%s\n", time.Now().Format(time.RFC3339), heading, strings.Join(lines, "\n"))
}
