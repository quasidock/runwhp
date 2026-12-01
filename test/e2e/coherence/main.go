//go:build linux

// Command coherence checks, for the end-to-end tests, that one container
// sees another's changes to a shared volume at once, though it caches what
// it was given of the volume: run "coherence b DIR ROUNDS" in one container
// and "coherence a DIR ROUNDS" in another, on the same volume.
//
// Each round, B looks at what A is about to change, so that its kernel
// caches it, and makes DIR/sync/ready.N; A waits for that, makes its
// change, and makes DIR/sync/done.N, holding what B should now see; B then
// looks again, at once, and prints any difference. Names are never cached
// as missing, so each sees the other's markers as soon as they are made.
//
// The changes, in turn: a write, seen by read(2) and by a mapping made
// before it; a file removed and made again, as SQLite's journal is; an
// editor's save, a new file renamed over the old; a chmod; a directory
// removed and made again; and a rename of the directory B's working
// directory is in.
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) != 4 {
		fail("usage: coherence a|b DIR ROUNDS")
	}
	dir := os.Args[2]
	rounds, err := strconv.Atoi(os.Args[3])
	if err != nil {
		fail(err.Error())
	}
	switch os.Args[1] {
	case "a":
		a(dir, rounds)
	case "b":
		b(dir, rounds)
	default:
		fail("usage: coherence a|b DIR ROUNDS")
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "coherence:", msg)
	os.Exit(2)
}

const kinds = 6

// waitFor waits up to 30 s for path, and returns what it holds.
func waitFor(path string) string {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			return string(b)
		}
		time.Sleep(time.Millisecond)
	}
	fail("gave up waiting for " + path)
	return ""
}

// mark makes path holding s, all at once: written aside, then renamed.
func mark(path, s string) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(s), 0o644); err != nil {
		fail(err.Error())
	}
	if err := os.Rename(tmp, path); err != nil {
		fail(err.Error())
	}
}

func a(dir string, rounds int) {
	sync := filepath.Join(dir, "sync")
	for k := range rounds {
		waitFor(filepath.Join(sync, fmt.Sprintf("ready.%d", k)))
		var want string
		switch k % kinds {
		case 0: // a write, the same size each time
			v := fmt.Sprintf("%08d", k)
			f, err := os.OpenFile(filepath.Join(dir, "f"), os.O_WRONLY, 0)
			if err != nil {
				fail(err.Error())
			}
			f.WriteAt([]byte(v), 0)
			f.Close()
			want = v
		case 1: // removed and made again
			p := filepath.Join(dir, "j")
			os.Remove(p)
			v := fmt.Sprintf("journal%d", k)
			if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
				fail(err.Error())
			}
			want = fmt.Sprintf("%s %d", v, ino(p))
		case 2: // an editor's save
			tmp := filepath.Join(dir, "e.new")
			v := fmt.Sprintf("saved%d", k)
			os.WriteFile(tmp, []byte(v), 0o644)
			if err := os.Rename(tmp, filepath.Join(dir, "e")); err != nil {
				fail(err.Error())
			}
			want = v
		case 3: // a chmod
			mode := os.FileMode(0o600)
			if k/kinds%2 == 1 {
				mode = 0o644
			}
			if err := os.Chmod(filepath.Join(dir, "c"), mode); err != nil {
				fail(err.Error())
			}
			want = fmt.Sprintf("%o", mode)
		case 4: // a directory removed and made again
			p := filepath.Join(dir, "dd")
			os.Remove(p)
			if err := os.Mkdir(p, 0o755); err != nil {
				fail(err.Error())
			}
			want = strconv.FormatUint(ino(p), 10)
		case 5: // the directory holding B's working directory renamed
			from, to := filepath.Join(dir, "w0"), filepath.Join(dir, "w1")
			if k/kinds%2 == 1 {
				from, to = to, from
			}
			if err := os.Rename(from, to); err != nil {
				fail(err.Error())
			}
			want = filepath.Base(to)
		}
		mark(filepath.Join(sync, fmt.Sprintf("done.%d", k)), want)
	}
}

func ino(p string) uint64 {
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		fail(err.Error())
	}
	return st.Ino
}

func b(dir string, rounds int) {
	sync := filepath.Join(dir, "sync")
	os.MkdirAll(sync, 0o755)
	os.WriteFile(filepath.Join(dir, "f"), []byte("00000000"), 0o644)
	os.WriteFile(filepath.Join(dir, "j"), []byte("journal"), 0o644)
	os.WriteFile(filepath.Join(dir, "e"), []byte("saved"), 0o644)
	os.WriteFile(filepath.Join(dir, "c"), nil, 0o644)
	os.Mkdir(filepath.Join(dir, "dd"), 0o755)
	os.MkdirAll(filepath.Join(dir, "w0", "in"), 0o755)
	os.WriteFile(filepath.Join(dir, "w0", "in", "x"), []byte("x"), 0o644)
	// A mapping of f made once, before any write.
	ff, err := os.Open(filepath.Join(dir, "f"))
	if err != nil {
		fail(err.Error())
	}
	m, err := unix.Mmap(int(ff.Fd()), 0, 8, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		fail(err.Error())
	}
	// B's working directory, in the directory A renames.
	if err := os.Chdir(filepath.Join(dir, "w0", "in")); err != nil {
		fail(err.Error())
	}
	bad := 0
	report := func(k int, what, got, want string) {
		if got != want {
			bad++
			fmt.Printf("round %d: %s: saw %q, want %q\n", k, what, got, want)
		}
	}
	for k := range rounds {
		// Look first, so the kernel caches what A changes next.
		switch k % kinds {
		case 0:
			os.ReadFile(filepath.Join(dir, "f"))
			_ = bytes.Clone(m)
		case 1:
			os.ReadFile(filepath.Join(dir, "j"))
			ino(filepath.Join(dir, "j"))
		case 2:
			os.ReadFile(filepath.Join(dir, "e"))
		case 3:
			os.Stat(filepath.Join(dir, "c"))
		case 4:
			os.Stat(filepath.Join(dir, "dd"))
		case 5:
			os.ReadFile("x")
		}
		mark(filepath.Join(sync, fmt.Sprintf("ready.%d", k)), "")
		want := waitFor(filepath.Join(sync, fmt.Sprintf("done.%d", k)))
		switch k % kinds {
		case 0:
			b, _ := os.ReadFile(filepath.Join(dir, "f"))
			report(k, "read after a write", string(b), want)
			report(k, "mapping after a write", string(m), want)
		case 1:
			p := filepath.Join(dir, "j")
			b, err := os.ReadFile(p)
			got := string(b)
			if err != nil {
				got = err.Error()
			} else {
				got = fmt.Sprintf("%s %d", got, ino(p))
			}
			report(k, "a file made again", got, want)
		case 2:
			b, _ := os.ReadFile(filepath.Join(dir, "e"))
			report(k, "an editor's save", string(b), want)
		case 3:
			st, err := os.Stat(filepath.Join(dir, "c"))
			got := "missing"
			if err == nil {
				got = fmt.Sprintf("%o", st.Mode().Perm())
			}
			report(k, "a chmod", got, want)
		case 4:
			report(k, "a directory made again", strconv.FormatUint(ino(filepath.Join(dir, "dd")), 10), want)
		case 5:
			for _, w := range []string{"w0", "w1"} {
				_, err := os.Stat(filepath.Join(dir, w))
				exists := err == nil
				if exists != (w == want) {
					report(k, "a renamed directory's names", fmt.Sprintf("%s there: %v", w, exists), fmt.Sprintf("%s there: %v", w, w == want))
				}
			}
			wd, _ := os.Getwd()
			report(k, "the working directory after its parent's rename", filepath.Base(filepath.Dir(wd)), want)
			b, _ := os.ReadFile("x")
			report(k, "a file in the working directory", string(b), "x")
		}
	}
	fmt.Printf("%d rounds, %d differences\n", rounds, bad)
	if bad > 0 {
		os.Exit(1)
	}
}
