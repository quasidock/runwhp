package guestfiles

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// describe says all of a tree that a layer keeps, but for times.
func describe(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	inodes := map[uint64]int{}
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		s := rel + " " + fi.Mode().String()
		if st := fi.Sys().(*syscall.Stat_t); !fi.IsDir() && st.Nlink > 1 {
			if inodes[st.Ino] == 0 {
				inodes[st.Ino] = len(inodes) + 1
			}
			s += fmt.Sprint(" #", inodes[st.Ino])
		}
		switch fi.Mode().Type() {
		case 0:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s += " " + string(b)
		case fs.ModeSymlink:
			l, _ := os.Readlink(p)
			s += " -> " + l
		}
		out = append(out, s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// apply unpacks a layer's tar over dir.
func apply(t *testing.T, r io.Reader, dir string) {
	t.Helper()
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, h.Name)
		if gone, ok := strings.CutPrefix(path.Base(h.Name), whiteoutPrefix); ok {
			p = filepath.Join(filepath.Dir(p), gone)
			if _, err := os.Lstat(p); err != nil {
				t.Errorf("a whiteout of %s, which is not there", h.Name)
			}
			os.RemoveAll(p)
			continue
		}
		if fi, err := os.Lstat(p); err == nil && !(fi.IsDir() && h.Typeflag == tar.TypeDir) {
			os.RemoveAll(p)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err = os.Mkdir(p, 0o700); errors.Is(err, fs.ErrExist) {
				err = nil
			}
		case tar.TypeReg:
			var b []byte
			if b, err = io.ReadAll(tr); err == nil {
				err = os.WriteFile(p, b, 0o600)
			}
		case tar.TypeSymlink:
			err = os.Symlink(h.Linkname, p)
		case tar.TypeLink:
			err = os.Link(filepath.Join(dir, h.Linkname), p)
		default:
			t.Fatalf("%s is of type %q", h.Name, h.Typeflag)
		}
		if err == nil && h.Typeflag != tar.TypeSymlink {
			err = os.Chmod(p, h.FileInfo().Mode())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestCompare changes trees at random. What the comparison finds, laid over
// the tree as it was, makes the tree as it is, and it finds each change as
// docker diff names it.
func TestCompare(t *testing.T) {
	for seed := range uint64(40) {
		rng := rand.New(rand.NewPCG(seed, 62))
		was, now := t.TempDir(), t.TempDir()
		names := []string{"a", "b", "c", "d"}
		some := func() string {
			p := names[rng.IntN(4)]
			for range rng.IntN(3) {
				p += "/" + names[rng.IntN(4)]
			}
			return p
		}
		step := func(dir string, i int) {
			p, q := filepath.Join(dir, some()), filepath.Join(dir, some())
			// What cannot be done is not.
			switch rng.IntN(9) {
			case 0, 1:
				os.WriteFile(p, []byte(fmt.Sprint(i)), 0o644)
			case 2, 3:
				os.Mkdir(p, 0o755)
			case 4:
				os.RemoveAll(p)
			case 5:
				os.Rename(p, q)
			case 6:
				os.Link(p, q)
			case 7:
				os.Symlink("x", p)
			case 8:
				if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
					os.Chmod(p, 0o700)
				}
			}
		}
		for i := range 60 {
			step(was, i)
		}
		// A copy of each file, whose number and change time then stand for
		// those of the file it was copied from.
		type mark struct {
			ino  uint64
			ctim syscall.Timespec
		}
		copies := map[mark]uint64{}
		inodes := map[uint64]string{}
		err := filepath.WalkDir(was, func(p string, _ fs.DirEntry, _ error) error {
			rel, _ := filepath.Rel(was, p)
			to := filepath.Join(now, rel)
			fi, err := os.Lstat(p)
			if err != nil || rel == "." {
				return err
			}
			st := fi.Sys().(*syscall.Stat_t)
			switch {
			case fi.IsDir():
				os.Mkdir(to, 0o755)
			case inodes[st.Ino] != "":
				return os.Link(inodes[st.Ino], to)
			case fi.Mode()&fs.ModeSymlink != 0:
				l, _ := os.Readlink(p)
				inodes[st.Ino] = to
				return os.Symlink(l, to)
			default:
				b, _ := os.ReadFile(p)
				os.WriteFile(to, b, 0o600)
				inodes[st.Ino] = to
			}
			return os.Chmod(to, fi.Mode())
		})
		if err != nil {
			t.Fatal(err)
		}
		for ino, p := range inodes {
			fi, err := os.Lstat(p)
			if err != nil {
				t.Fatal(err)
			}
			st := fi.Sys().(*syscall.Stat_t)
			copies[mark{st.Ino, st.Ctim}] = ino
		}
		time.Sleep(20 * time.Millisecond) // a change time's grain
		before := describe(t, was)
		for i := range rng.IntN(30) {
			step(now, 100+i)
		}

		c := &comparison{same: func(a, b *unix.Stat_t) bool { return copies[mark{a.Ino, syscall.Timespec(a.Ctim)}] == b.Ino }}
		if c.now, err = os.OpenRoot(now); err != nil {
			t.Fatal(err)
		}
		if c.was, err = os.OpenRoot(was); err != nil {
			t.Fatal(err)
		}
		changes, err := c.changes()
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range changes {
			_, errWas := os.Lstat(filepath.Join(was, ch.Path))
			_, errNow := os.Lstat(filepath.Join(now, ch.Path))
			want := guestspec.ChangeModify
			switch {
			case errWas != nil:
				want = guestspec.ChangeAdd
			case errNow != nil:
				want = guestspec.ChangeDelete
			}
			if ch.Kind != want {
				t.Errorf("seed %d: %s is change %d, want %d", seed, ch.Path, ch.Kind, want)
			}
		}
		var b bytes.Buffer
		if err := c.tar(&b, changes); err != nil {
			t.Fatal(err)
		}
		if got := describe(t, was); !slices.Equal(got, before) {
			t.Fatalf("seed %d: the tree as it was has changed", seed)
		}
		if slices.Equal(before, describe(t, now)) && len(inodes) == 0 && len(changes) != 0 {
			t.Errorf("seed %d: nothing changed, but %v", seed, changes)
		}
		apply(t, &b, was)
		if got, want := describe(t, was), describe(t, now); !slices.Equal(got, want) {
			t.Fatalf("seed %d: the layer over the old tree gives\n%s\nwant\n%s\nchanges %v", seed, strings.Join(got, "\n"), strings.Join(want, "\n"), changes)
		}
		c.now.Close()
		c.was.Close()
	}
}

// TestCompareSkips leaves out what is the host's, anonymous volumes'
// contents, and sockets.
func TestCompareSkips(t *testing.T) {
	was, now := t.TempDir(), t.TempDir()
	for _, d := range []string{was, now} {
		os.Mkdir(filepath.Join(d, "etc"), 0o755)
		os.WriteFile(filepath.Join(d, "etc/hosts"), []byte(d), 0o644)
	}
	os.WriteFile(filepath.Join(was, "etc/resolv.conf"), nil, 0o644)
	os.Mkdir(filepath.Join(now, "anon"), 0o755)
	os.WriteFile(filepath.Join(now, "anon/f"), nil, 0o644)
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(now, "sock")}); err != nil {
		t.Fatal(err)
	}
	// Mount points, one of them for a mount in another, and one whose
	// directory something else was put in.
	os.MkdirAll(filepath.Join(now, "m/n/o"), 0o755)
	os.MkdirAll(filepath.Join(now, "used/point"), 0o755)
	os.WriteFile(filepath.Join(now, "used/f"), nil, 0o644)
	c := &comparison{same: func(a, b *unix.Stat_t) bool { return false }, skip: []string{"etc/hosts", "etc/resolv.conf"}, exclude: []string{"anon"},
		hidden: []string{"m", "m/n", "m/n/o", "used", "used/point", "etc"}}
	c.now, _ = os.OpenRoot(now)
	c.was, _ = os.OpenRoot(was)
	changes, err := c.changes()
	if want := []guestspec.Change{{Path: "/anon", Kind: guestspec.ChangeAdd}, {Path: "/sock", Kind: guestspec.ChangeAdd},
		{Path: "/used", Kind: guestspec.ChangeAdd}, {Path: "/used/f", Kind: guestspec.ChangeAdd}}; err != nil || !slices.Equal(changes, want) {
		t.Errorf("changes %v, %v, want %v", changes, err, want)
	}
	var b bytes.Buffer
	if err := c.tar(&b, changes[:2]); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&b)
	if h, err := tr.Next(); err != nil || h.Name != "anon/" {
		t.Errorf("the layer begins with %+v, %v", h, err)
	}
	if h, err := tr.Next(); err != io.EOF {
		t.Errorf("and goes on with %+v, %v", h, err)
	}
}
