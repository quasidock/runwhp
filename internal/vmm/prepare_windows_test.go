//go:build windows

package vmm

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
)

func TestBootProfileLearns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "boot", "prefault-test")
	p := &bootProfile{path: path}
	logf := func(f string, a ...any) { t.Errorf("logf: "+f, a...) }
	const c = profileCandidate
	check := func(b *bootProfile, what string, want ...uint64) {
		t.Helper()
		if !slices.Equal(b.addrs, want) {
			t.Errorf("%s: %#x, want %#x", what, b.addrs, want)
		}
	}

	// A first boot's chunks are candidates, to be mapped ahead of no boot.
	p.learn([]uint64{3 << 21, 1 << 21}, nil, logf)
	again := readProfile(path)
	check(again, "read back", 3<<21|c, 1<<21|c)
	if got := again.prefault(); len(got) != 0 {
		t.Errorf("prefaults candidates %#x", got)
	}

	// A candidate faulted on again is mapped ahead, in its place; one not
	// is dropped; the rest is new candidates, after.
	again.learn([]uint64{5 << 21, 1 << 21}, nil, logf)
	check(again, "second boot", 1<<21, 5<<21|c)
	if got := again.prefault(); !slices.Equal(got, []uint64{1 << 21}) {
		t.Errorf("prefaults %#x", got)
	}

	// Nothing new writes nothing.
	again.learn([]uint64{5 << 21}, nil, logf)
	check(again, "third boot", 1<<21, 5<<21)
	before, _ := os.Stat(path)
	os.Chtimes(path, before.ModTime().Add(-3600e9), before.ModTime().Add(-3600e9))
	again.learn(nil, nil, logf)
	if after, _ := os.Stat(path); !after.ModTime().Before(before.ModTime()) {
		t.Error("rewritten with nothing new")
	}

	// What the boot left unwritten goes, and the rest keeps its order.
	again.learn([]uint64{7 << 21}, []uint64{1 << 21}, logf)
	check(again, "after dropping the unwritten", 5<<21, 7<<21|c)
	fresh := readProfile(path)
	check(fresh, "read back after dropping the unwritten", 5<<21, 7<<21|c)
	if sib := fresh.sibling("dax1"); sib.path != path+"-dax1" || len(sib.addrs) != 0 {
		t.Errorf("sibling: %+v", sib)
	}
	if (*bootProfile)(nil).sibling("dax1") != nil {
		t.Error("no profile has a sibling")
	}

	// A profile of before candidates is all chunks to map ahead.
	old := &bootProfile{path: path, addrs: []uint64{9 << 21, 11 << 21}}
	if got := old.prefault(); !slices.Equal(got, old.addrs) {
		t.Errorf("an old profile prefaults %#x", got)
	}

	// Past maxProfile it starts again, from this boot's, as candidates.
	var many []uint64
	for i := range maxProfile + 1 {
		many = append(many, uint64(i+16)<<21)
	}
	again.learn(many, nil, logf)
	if len(again.addrs) != maxProfile || again.addrs[0] != 16<<21|c {
		t.Errorf("profile of %d chunks from %#x", len(again.addrs), again.addrs[0])
	}
}

func TestGuestShapeEqual(t *testing.T) {
	a := GuestShape{Kernel: "", Memory: 512 << 20, CPUs: 0, Modules: []string{}}
	b := GuestShape{Memory: 512 << 20, CPUs: 1}
	if !a.equal(b) {
		t.Error("no vCPUs and one differ")
	}
	for _, c := range []GuestShape{
		{Memory: 1 << 30, CPUs: 1},
		{Memory: 512 << 20, CPUs: 2},
		{Kernel: `C:\k\bzImage`, Memory: 512 << 20, CPUs: 1},
		{Init: `C:\init`, Memory: 512 << 20, CPUs: 1},
		{Modules: []string{`C:\m.ko`}, Memory: 512 << 20, CPUs: 1},
	} {
		if b.equal(c) {
			t.Errorf("%+v equals %+v", c, b)
		}
	}
}

// TestShapeOfGrow checks which guests may grow: a container's, privileged
// or not, and never a volume server's.
func TestShapeOfGrow(t *testing.T) {
	for _, c := range []struct {
		cfg  container.Config
		opts guestOpts
		grow bool
	}{
		{container.Config{Memory: 1 << 30}, guestOpts{}, true},
		{container.Config{Memory: 1 << 30, Privileged: true}, guestOpts{}, true},
		{container.Config{Memory: 1 << 30}, guestOpts{serve: "volume"}, false},
		{container.Config{Memory: 1 << 30, Privileged: true}, guestOpts{serve: "root"}, false},
	} {
		if got := shapeOf(&c.cfg, c.opts).Grow; got != c.grow {
			t.Errorf("shapeOf(privileged %v, serve %q).Grow = %v", c.cfg.Privileged, c.opts.serve, got)
		}
	}
}

func TestEarlyGuestNil(t *testing.T) {
	var e *EarlyGuest
	if g, p, prof := e.take(GuestShape{}); g != nil || p != nil || prof != nil {
		t.Error("a nil early guest gave a guest")
	}
	e.Close()
}

func TestGuestCmdlineAsyncProbe(t *testing.T) {
	own, other := guestCmdline(false, true), guestCmdline(false, false)
	if !strings.Contains(own, " driver_async_probe=* ") {
		t.Errorf("runwhp's kernel: %q", own)
	}
	if !strings.Contains(other, " driver_async_probe=virtio-pci,") || strings.Contains(other, "probe=*") {
		t.Errorf("another kernel: %q", other)
	}
	if !strings.HasSuffix(guestCmdline(true, true), " loglevel=7") || !strings.HasSuffix(own, " quiet loglevel=3") {
		t.Errorf("log levels: %q, %q", guestCmdline(true, true), own)
	}
	// Processors started together spin until the first has seen to each,
	// and so held up every other guest starting then, for a minute at
	// worst.
	for _, line := range []string{own, other} {
		if !strings.Contains(line, " cpuhp.parallel=0 ") {
			t.Errorf("the guest starts its processors at once: %q", line)
		}
	}
}
