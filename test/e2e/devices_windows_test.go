//go:build windows

package e2e

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/quasidock/runwhp/internal/kernel"
)

// TestManyLayers takes an image of 126 layers through load, run, build and
// commit, each of which makes 127, Docker's most, and save. On one disk, the
// layers fit a guest of one vCPU.
func TestManyLayers(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base, _ := mirrorArchive(t, alpine)
	img, err := tarball.ImageFromPath(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	var layers []v1.Layer
	for i := range 125 {
		layers = append(layers, tarLayer(t, map[string]string{fmt.Sprintf("many/l%d", i): fmt.Sprint(i)}))
	}
	if img, err = mutate.AppendLayers(img, layers...); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "many.tar")
	tag, _ := name.NewTag("many:126")
	if err := tarball.WriteToFile(path, tag, img); err != nil {
		t.Fatal(err)
	}
	s.ok("load", "-i", path)

	count := []string{"sh", "-c", "ls /many | wc -l; cat /many/l124 /new"}
	s.ok("build", "-t", "many:built", buildDir(t, map[string]string{"Dockerfile": "FROM many:126\nRUN echo built > /new\n"}))
	if got := s.ok(append(runArgs("--cpus", "1", "many:built"), count...)...).stdout; got != "125\n124built\n" {
		t.Errorf("the image built: %q", got)
	}

	s.ok(append(keepArgs("--cpus", "1", "--name", "many", "many:126"), "sh", "-c", "echo committed > /new")...)
	s.ok("commit", "many", "many:committed")
	saved := filepath.Join(dir, "saved.tar")
	s.ok("save", "-o", saved, "many:committed")
	if img, err = tarball.ImageFromPath(saved, nil); err != nil {
		t.Fatal(err)
	}
	if ls, _ := img.Layers(); len(ls) != 127 {
		t.Errorf("the saved image has %d layers, want 127", len(ls))
	}
	if got := s.ok(append(runArgs("--cpus", "1", "many:committed"), count...)...).stdout; got != "125\n124committed\n" {
		t.Errorf("the image committed: %q", got)
	}

	// With a disk for each layer, one vCPU has too few interrupt vectors,
	// and says so before anything starts; two have enough.
	off := []string{"RUNWHP_LAYER_DISK=0"}
	r := s.cliEnv(off, runArgs("--cpus", "1", "many:126", "true")...)
	if r.code != 125 || !strings.Contains(r.stderr, "room for 100 with 1 vCPU") {
		t.Errorf("a disk for each layer, with one vCPU: exit %d, stderr %q", r.code, r.stderr)
	}
	if r := s.cliEnv(off, append(runArgs("--cpus", cpus(t, 2), "many:committed"), count...)...); r.code != 0 || r.stdout != "125\n124committed\n" {
		t.Errorf("a disk for each layer, with two vCPUs: exit %d, %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// mmioExits is how many device accesses a run with --debug reports.
func mmioExits(t *testing.T, r result) int {
	t.Helper()
	for _, line := range strings.Split(r.stderr, "\n") {
		if _, rest, ok := strings.Cut(line, "mmio accesses: "); ok {
			n, _, _ := strings.Cut(rest, ",")
			v, err := strconv.Atoi(n)
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			return v
		}
	}
	t.Fatalf("no count of device accesses in the VMM's statistics:\n%s", r.stderr)
	return 0
}

// TestInterruptExits checks that a bind mount's request costs one exit, to
// ask for it: the guest neither reads nor acknowledges an interrupt status.
func TestInterruptExits(t *testing.T) {
	parallel(t)
	dir := t.TempDir()
	exits := func(writes int) int {
		// dd's writes go to the host one by one, as the guest caches none.
		r := run(t, "--debug", "-v", dir+":/d", alpine, "dd", "if=/dev/zero", "of=/d/f", "bs=100", "count="+strconv.Itoa(writes))
		if r.code != 0 {
			t.Fatalf("%d writes: exit %d\n%s", writes, r.code, r.stderr)
		}
		return mmioExits(t, r)
	}
	const more = 20000
	few, many := exits(100), exits(100+more)
	if per := float64(many-few) / more; per > 1.5 {
		t.Errorf("%.2f exits a write, want about one (%d exits, and %d more writes made %d)", per, few, more, many)
	}
}

// TestKernelWithoutVirtioPCI boots runwhp's kernel of before virtio over PCI,
// which has no driver for any device.
func TestKernelWithoutVirtioPCI(t *testing.T) {
	parallel(t)
	ownKernel(t)
	runwhp(t)
	old := kernel.Pin{Repository: kernel.Default.Repository, Tag: "6.18.64-1",
		Digest: "sha256:99c6d3eef3ebdba359df8eeefaa8efd676d69e6f5f4b0a6f7d6bbc69bdbd2bef"}
	// Kept beside the images, so that later runs do not need ghcr.io.
	dir, err := filepath.Abs(filepath.Join("..", "..", "out", "e2e-kernels"))
	if err != nil {
		t.Fatal(err)
	}
	path, err := kernel.Open(dir).Ensure(context.Background(), old, true)
	if err != nil {
		t.Fatal(err)
	}
	r := run(t, "--kernel", path, alpine, "true")
	for _, want := range []string{"no driver for its devices", "CONFIG_VIRTIO_PCI", "CONFIG_PCI_MSI"} {
		if r.code != 125 || !strings.Contains(r.stderr, want) {
			t.Errorf("exit %d, and stderr lacks %q: %q", r.code, want, r.stderr)
		}
	}
}
