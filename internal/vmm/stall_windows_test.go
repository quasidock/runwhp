//go:build windows

package vmm

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/vm"
)

// stuckGuest is a guest whose devices are as the test says.
type stuckGuest struct {
	mu    sync.Mutex
	loads []vm.Load
	exits []string
	step  uint64 // added to Answered at each look
}

func (p *stuckGuest) CPUs() []string { return []string{"CPU 0: 7 exits"} }
func (p *stuckGuest) LongExits(time.Duration) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exits
}
func (p *stuckGuest) Loads() []vm.Load {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.loads {
		p.loads[i].Answered += p.step
	}
	return append([]vm.Load(nil), p.loads...)
}

// TestStallRecorded has a guest's disk answer nothing for a while, twice,
// and a vCPU stay in an exit: each leaves one record, and a guest that is
// idle, or busy, none.
func TestStallRecorded(t *testing.T) {
	tick, queue, late := stallTick, stallQueue, stallLate
	stallTick, stallQueue, stallLate = 5*time.Millisecond, 40*time.Millisecond, time.Hour
	defer func() { stallTick, stallQueue, stallLate = tick, queue, late }()

	run := func(p *stuckGuest, during func()) string {
		var mu sync.Mutex
		var b bytes.Buffer
		s := newStallWatch(writerFunc(func(d []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return b.Write(d)
		}), p)
		time.Sleep(150 * time.Millisecond)
		if during != nil {
			during()
			time.Sleep(150 * time.Millisecond)
		}
		s.stop()
		return b.String()
	}
	idle := run(&stuckGuest{loads: []vm.Load{{Device: "disk", Answered: 9}}}, nil)
	busy := run(&stuckGuest{loads: []vm.Load{{Device: "disk", Waiting: 3}}, step: 1}, nil)
	if idle != "" || busy != "" {
		t.Errorf("an idle guest logged %q, a busy one %q", idle, busy)
	}

	dir := t.TempDir()
	t.Setenv("RUNWHP_STALL_DIR", dir)
	p := &stuckGuest{loads: []vm.Load{{Device: "disk", Waiting: 2, Answered: 5}, {Device: "share", Answered: 1}}}
	out := run(p, func() { // it goes on, and stalls again
		p.mu.Lock()
		p.loads[0].Answered++
		p.mu.Unlock()
	})
	if n := strings.Count(out, " stalled: "); n != 2 {
		t.Errorf("%d records, want 2:\n%s", n, out)
	}
	if files, _ := os.ReadDir(dir); len(files) != 2 {
		t.Errorf("%d files of records, want 2", len(files))
	}
	for _, want := range []string{"disk has 2 requests out and has answered none", "% busy", "left to commit", "CPU 0: 7 exits", "share: 0 requests out, 1 answered", "TestStallRecorded"} {
		if !strings.Contains(out, want) {
			t.Errorf("the record lacks %q:\n%.2000s", want, out)
		}
	}

	out = run(&stuckGuest{exits: []string{"CPU 3: in an MMIO exit at 0xd0000000 for 6.0 s"}}, nil)
	if n := strings.Count(out, "CPU 3: in an MMIO exit"); n != 1 {
		t.Errorf("the long exit was logged %d times:\n%.500s", n, out)
	}
}

// TestStallHostLate has the watch's own look come late.
func TestStallHostLate(t *testing.T) {
	s := &stallWatch{probe: &stuckGuest{}, devices: map[string]*deviceProgress{}}
	if what := s.look(time.Minute, stallTick+stallLate/2); len(what) != 0 {
		t.Errorf("a little late: %q", what)
	}
	if what := s.look(time.Minute, stallTick+9*time.Second); len(what) != 1 || !strings.Contains(what[0], "no processor for 9s") {
		t.Errorf("9 s late: %q", what)
	}
	a := awakeTime()
	time.Sleep(20 * time.Millisecond)
	if d := awakeTime() - a; d < 10*time.Millisecond || d > 2*time.Second {
		t.Errorf("20 ms took %v", d)
	}
}
