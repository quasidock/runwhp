package bsdroot

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
)

const cluster = 64 << 10

// makeRoot makes the root of layers over the root of the first n of them, or
// over none, with b at each of the offsets given.
func makeRoot(t *testing.T, root string, layers []string, n int, b byte, at ...int64) {
	t.Helper()
	var below *Root
	if n > 0 {
		r, err := Open(root, Name(layers[:n]))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		below = r
	}
	aside, err := Aside(root)
	if err != nil {
		t.Fatal(err)
	}
	f, d, err := New(aside, below)
	if err != nil {
		t.Fatal(err)
	}
	for _, off := range at {
		if _, err := d.WriteAt(bytes.Repeat([]byte{b}, 4096), off); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Sync(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := Keep(root, aside, below, Name(layers)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(aside); err == nil {
		t.Error("what was made aside is still there")
	}
}

func byteAt(t *testing.T, r *Root, off int64) byte {
	t.Helper()
	b := make([]byte, 1)
	if _, err := r.ReadAt(b, off); err != nil {
		t.Fatal(err)
	}
	return b[0]
}

// A root over another reads as both, however many there are, and is worth
// nothing without those below it.
func TestRootsOverRoots(t *testing.T) {
	root := t.TempDir()
	var layers []string
	// Each layer writes to a place of its own, and to one they all do.
	const all = 40 << 30
	own := func(i int) int64 { return int64(i) * 3 * cluster }
	for i := range 40 {
		layers = append(layers, fmt.Sprintf("sha256:%d", i))
		makeRoot(t, root, layers, i, byte(i+1), own(i), all)
		paths, ok := Chain(root, Name(layers))
		if !ok || len(paths) > maxOver+1 || paths[0] != Path(root, Name(layers)) && paths[0] != OverPath(root, Name(layers)) {
			t.Fatalf("the root of %d layers is %d files, %v", i+1, len(paths), ok)
		}
	}
	for _, n := range []int{1, 2, 17, 18, 19, 40} {
		r, err := Open(root, Name(layers[:n]))
		if err != nil {
			t.Fatal(err)
		}
		for i := range n + 1 {
			want := byte(i + 1)
			if i == n {
				want = 0
			}
			if got := byteAt(t, r, own(i)); got != want {
				t.Errorf("of %d layers, the place of the %dth has %d, want %d", n, i+1, got, want)
			}
		}
		if got := byteAt(t, r, all); got != byte(n) {
			t.Errorf("of %d layers, the place of all has %d", n, got)
		}
		r.Close()
	}

	// One made again changes nothing.
	was, _ := os.Stat(OverPath(root, Name(layers[:3])))
	makeRoot(t, root, layers[:3], 2, 99, own(2))
	if is, err := os.Stat(OverPath(root, Name(layers[:3]))); err != nil || !os.SameFile(was, is) {
		t.Errorf("a root there already was replaced, %v", err)
	}

	paths, _ := Chain(root, Name(layers[:3]))
	if below, err := Below(paths[0]); err != nil || below != Name(layers[:2]) {
		t.Errorf("below the root of 3 layers: %x, %v", below, err)
	}
	r, err := Open(root, Name(layers[:3]))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if os.Remove(p) == nil {
			t.Errorf("%s was removed while it is read", p)
		}
	}
	r.Close()
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root, Name(layers[:3])); !errors.Is(err, ErrNone) || Has(root, Name(layers[:3])) {
		t.Errorf("a root over one that is gone: %v", err)
	}
	// And is replaced as it is made again.
	makeRoot(t, root, layers[:2], 1, 2, own(1), all)
	makeRoot(t, root, layers[:3], 2, 3, own(2), all)
	if got, err := List(root); err != nil || len(got) != 40 || !slices.ContainsFunc(got, func(p string) bool { return p == Path(root, Name(layers[:1])) }) {
		t.Errorf("%d roots, %v", len(got), err)
	}
}
