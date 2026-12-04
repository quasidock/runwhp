//go:build windows

package vmm

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBootProfileLearns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "boot", "prefault-test")
	p := &bootProfile{path: path}
	logf := func(f string, a ...any) { t.Errorf("logf: "+f, a...) }

	p.learn([]uint64{3 << 21, 1 << 21}, logf)
	again := &bootProfile{path: path}
	readProfile(t, again)
	if !slices.Equal(again.addrs, []uint64{3 << 21, 1 << 21}) {
		t.Fatalf("read back %#x", again.addrs)
	}

	// What it lacks is added, after what it has; nothing new writes
	// nothing.
	again.learn([]uint64{1 << 21, 5 << 21}, logf)
	if !slices.Equal(again.addrs, []uint64{3 << 21, 1 << 21, 5 << 21}) {
		t.Errorf("learned %#x", again.addrs)
	}
	before, _ := os.Stat(path)
	os.Chtimes(path, before.ModTime().Add(-3600e9), before.ModTime().Add(-3600e9))
	again.learn([]uint64{5 << 21}, logf)
	if after, _ := os.Stat(path); !after.ModTime().Before(before.ModTime()) {
		t.Error("rewritten with nothing new")
	}

	// Past maxProfile it starts again, from this boot's.
	var many []uint64
	for i := range maxProfile {
		many = append(many, uint64(i+16)<<21)
	}
	again.learn(many, logf)
	if len(again.addrs) != maxProfile || again.addrs[0] != 16<<21 {
		t.Errorf("profile of %d chunks from %#x", len(again.addrs), again.addrs[0])
	}
}

// readProfile reads p as openProfile does.
func readProfile(t *testing.T, p *bootProfile) {
	t.Helper()
	data, err := os.ReadFile(p.path)
	if err != nil || len(data)%8 != 0 {
		t.Fatalf("profile: %d bytes, %v", len(data), err)
	}
	for i := 0; i < len(data); i += 8 {
		var a uint64
		for j := 7; j >= 0; j-- {
			a = a<<8 | uint64(data[i+j])
		}
		p.addrs = append(p.addrs, a)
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

func TestEarlyGuestNil(t *testing.T) {
	var e *EarlyGuest
	if g, p, prof := e.take(GuestShape{}); g != nil || p != nil || prof != nil {
		t.Error("a nil early guest gave a guest")
	}
	e.Close()
}
