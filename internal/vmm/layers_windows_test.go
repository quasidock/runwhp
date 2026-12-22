//go:build windows

package vmm

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/vm"
)

func TestLayerDAX(t *testing.T) {
	for _, c := range []struct {
		env       string
		total     int64
		daxKernel bool
		want      bool
	}{
		{"", 100 << 20, true, true},
		{"", layerDAXMax, true, true},
		{"", layerDAXMax + 1, true, false},
		{"", 100 << 20, false, false},
		{"0", 100 << 20, true, false},
		{"1", 100 << 20, false, true},
		{"1", layerDAXMax + 1, true, true},
		{"yes", 100 << 20, true, true},
		{"yes", 100 << 20, false, false},
	} {
		t.Setenv("RUNWHP_LAYER_DAX", c.env)
		if got := layerDAX(c.total, c.daxKernel); got != c.want {
			t.Errorf("RUNWHP_LAYER_DAX=%q layerDAX(%d, %v) = %v, want %v", c.env, c.total, c.daxKernel, got, c.want)
		}
	}
}

func TestLayersInPlace(t *testing.T) {
	t.Setenv("RUNWHP_LAYER_DAX", "")
	dir := t.TempDir()
	var paths []string
	for i, size := range []int{3 << 20, 4096*5 + 512} {
		path := filepath.Join(dir, string(rune('a'+i))+".ext4")
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	if r, err := layersInPlace(paths, false); r != nil || err != nil {
		t.Fatalf("without a kernel that reads layers in place: %+v, %v", r, err)
	}
	r, err := layersInPlace(paths, true)
	if err != nil || r == nil {
		t.Fatalf("layersInPlace: %+v, %v", r, err)
	}
	if r.size%layerRegionAlign != 0 {
		t.Errorf("size %#x is not a multiple of %#x", r.size, layerRegionAlign)
	}
	var files []string
	var end uint64
	for _, s := range r.spans {
		if s.Off < end {
			t.Errorf("span at %#x overlaps the one before, which ends at %#x", s.Off, end)
		}
		end = s.Off + s.N
		if s.Path != "" {
			if s.Data != nil {
				t.Errorf("span at %#x has both a file and bytes", s.Off)
			}
			files = append(files, s.Path)
		}
	}
	if end > r.size {
		t.Errorf("spans end at %#x, past the region's %#x", end, r.size)
	}
	if len(files) != 2 || files[0] != paths[0] || files[1] != paths[1] {
		t.Errorf("file spans %q, want %q", files, paths)
	}
	t.Setenv("RUNWHP_LAYER_DAX", "0")
	if r, err := layersInPlace(paths, true); r != nil || err != nil {
		t.Errorf("with RUNWHP_LAYER_DAX=0: %+v, %v", r, err)
	}
}

func TestRegionProfile(t *testing.T) {
	root := t.TempDir()
	logf := func(f string, a ...any) { t.Errorf("logf: "+f, a...) }
	r := &layerRegion{size: 8 << 20, spans: []vm.RegionSpan{{Off: 2 << 20, N: 4 << 20, Path: `C:\l\a.ext4`}}}
	r.profile = openRegionProfile(root, r)
	if dir := filepath.Join(root, "boot"); filepath.Dir(r.profile.path) != dir {
		t.Errorf("profile at %s, not in %s", r.profile.path, dir)
	}
	other := &layerRegion{size: 8 << 20, spans: []vm.RegionSpan{{Off: 2 << 20, N: 4 << 20, Path: `C:\l\b.ext4`}}}
	if p := openRegionProfile(root, other); p.path == r.profile.path {
		t.Error("two layouts share a profile")
	}
	// A chunk two boots read is mapped ahead; one only the first read is
	// not.
	res := vm.Result{RegionFaults: [][]uint64{{0, 6 << 20}}}
	r.learn(res, logf)
	if got := r.profile.prefault(); len(got) != 0 {
		t.Errorf("after one boot, maps ahead %#x", got)
	}
	res.RegionFaults[0] = []uint64{0, 4 << 20}
	r.learn(res, logf)
	again := openRegionProfile(root, r)
	if got := again.prefault(); !slices.Equal(got, []uint64{0}) {
		t.Errorf("after two boots, maps ahead %#x, want 0", got)
	}
	// A boot of no region, or of guests that do not read their layers in
	// place, learns nothing.
	(*layerRegion)(nil).learn(res, logf)
	r.learn(vm.Result{}, logf)
}

func TestPruneProfiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := range 5 {
		path := filepath.Join(dir, fmt.Sprintf("region-%d", i))
		if err := os.WriteFile(path, []byte{1}, 0o644); err != nil {
			t.Fatal(err)
		}
		at := now.Add(time.Duration(i-10) * time.Hour)
		os.Chtimes(path, at, at)
	}
	os.WriteFile(filepath.Join(dir, "prefault-0"), []byte{1}, 0o644)
	os.Chtimes(filepath.Join(dir, "prefault-0"), now.Add(-100*time.Hour), now.Add(-100*time.Hour))
	pruneProfiles(dir, regionProfilePrefix, 3)
	var left []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if want := []string{"prefault-0", "region-2", "region-3", "region-4"}; !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
}
