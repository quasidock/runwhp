package dirwatch

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/quasidock/runwhp/internal/hosttest"
)

// testDir is a new empty directory, under RUNWHP_TEST_DIR when it is set, so
// the tests can run on another volume, such as one formatted with ReFS.
func testDir(t testing.TB) string {
	t.Helper()
	base := os.Getenv("RUNWHP_TEST_DIR")
	if base == "" {
		return t.TempDir()
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "dirwatch")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

const quiet = 50 * time.Millisecond

// watching watches roots until the test ends, and returns its batches.
func watching(t *testing.T, roots ...string) <-chan []Event {
	t.Helper()
	ch := make(chan []Event, 64)
	ctx, cancel := context.WithCancel(context.Background())
	done, armed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		Watch(ctx, roots, quiet, func() { close(armed) }, func(evs []Event) { ch <- evs })
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-armed:
	case <-time.After(5 * time.Second):
		t.Fatal("the watches not up in 5 s")
	}
	return ch
}

// next is the next batch, as "op rel" lines relative to dir.
func next(t *testing.T, ch <-chan []Event, dir string) []string {
	t.Helper()
	select {
	case evs := <-ch:
		var out []string
		for _, e := range evs {
			rel, err := filepath.Rel(dir, e.Path)
			if err != nil {
				rel = e.Path
			}
			out = append(out, e.Op.String()+" "+filepath.ToSlash(rel))
		}
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("no batch in 5 s")
		return nil
	}
}

// none checks that no batch comes for a while.
func none(t *testing.T, ch <-chan []Event) {
	t.Helper()
	select {
	case evs := <-ch:
		t.Errorf("unexpected batch %v", evs)
	case <-time.After(300 * time.Millisecond):
	}
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("batch\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWatchDirectory(t *testing.T) {
	dir := testDir(t)
	src := filepath.Join(dir, "src")
	write(t, filepath.Join(src, "a.txt"), "one")
	ch := watching(t, src)

	write(t, filepath.Join(src, "a.txt"), "two")
	eq(t, next(t, ch, dir), "changed src/a.txt")

	// An editor's save: a new file renamed over the old.
	write(t, filepath.Join(src, "a.txt.tmp"), "three")
	if err := os.Rename(filepath.Join(src, "a.txt.tmp"), filepath.Join(src, "a.txt")); err != nil {
		t.Fatal(err)
	}
	eq(t, next(t, ch, dir), "changed src/a.txt", "removed src/a.txt.tmp")

	hosttest.Remove(t, filepath.Join(src, "a.txt"))
	eq(t, next(t, ch, dir), "removed src/a.txt")

	write(t, filepath.Join(src, "new", "d", "f1.txt"), "f1")
	write(t, filepath.Join(src, "new", "d", "f2.txt"), "f2")
	got := next(t, ch, dir)
	for _, w := range []string{"changed src/new", "changed src/new/d", "changed src/new/d/f1.txt", "changed src/new/d/f2.txt"} {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("batch %v lacks %q", got, w)
		}
	}

	// A directory moved out.
	if err := os.Rename(filepath.Join(src, "new"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	eq(t, next(t, ch, dir), "removed src/new")

	// Outside the root: nothing.
	write(t, filepath.Join(dir, "other.txt"), "o")
	none(t, ch)
}

func TestWatchFile(t *testing.T) {
	dir := testDir(t)
	f := filepath.Join(dir, "Dockerfile")
	write(t, f, "FROM a")
	ch := watching(t, f)
	write(t, filepath.Join(dir, "sibling"), "s")
	none(t, ch)
	write(t, f, "FROM b")
	eq(t, next(t, ch, dir), "changed Dockerfile")
	write(t, f+".swp", "x")
	if err := os.Rename(f+".swp", f); err != nil {
		t.Fatal(err)
	}
	eq(t, next(t, ch, dir), "changed Dockerfile")
}

func TestWatchMissingRoot(t *testing.T) {
	dir := testDir(t)
	root := filepath.Join(dir, "later", "src")
	ch := watching(t, root)
	write(t, filepath.Join(dir, "unrelated.txt"), "u")
	none(t, ch)
	write(t, filepath.Join(root, "a.txt"), "a")
	got := next(t, ch, dir)
	if len(got) == 0 || got[0] != "changed later/src" && got[0] != "changed later" {
		t.Errorf("first batch %v, want later/src made", got)
	}
	// Watched from itself now.
	time.Sleep(200 * time.Millisecond)
	for len(ch) > 0 {
		<-ch
	}
	write(t, filepath.Join(root, "a.txt"), "b")
	eq(t, next(t, ch, dir), "changed later/src/a.txt")
}

func TestWatchOverflow(t *testing.T) {
	old := bufferSize
	bufferSize = 512
	afterRead = func() { time.Sleep(200 * time.Millisecond) }
	defer func() { bufferSize, afterRead = old, nil }()
	dir := testDir(t)
	ch := watching(t, dir)
	for i := range 300 {
		write(t, filepath.Join(dir, fmt.Sprintf("file-with-a-long-name-%03d.txt", i)), "x")
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case evs := <-ch:
			for _, e := range evs {
				if e.Op == Rescan && e.Path == dir {
					return
				}
			}
		case <-deadline:
			t.Fatal("no rescan after 300 files with a 512-byte buffer")
		}
	}
}

// TestWatchStackMoves has the goroutine that watches grow its stack once
// Windows has its read, which moves what is on it: Windows writes how much
// it read later, and must find the OVERLAPPED where it was.
func TestWatchStackMoves(t *testing.T) {
	dir := testDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan []Event, 16)
	done := make(chan error, 1)
	armed := make(chan struct{}, 1)
	go func() {
		done <- watchDir(ctx, dir, target{dir: dir, subtree: true}, func() {
			growStack(200)
			select {
			case armed <- struct{}{}:
			default:
			}
		}, func(evs []Event) { got <- evs })
	}()
	<-armed
	write(t, filepath.Join(dir, "a"), "one")
	select {
	case evs := <-got:
		if len(evs) == 0 || evs[0].Op != Changed || evs[0].Path != filepath.Join(dir, "a") {
			t.Errorf("events %v", evs)
		}
	case <-time.After(5 * time.Second):
		t.Error("no events in 5 s")
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// TestWatchEndsBeforeRead ends a watch between its look at the context and
// its read, which Windows then had to be told of again: the cancel had
// come before there was a read, and the watch waited for good.
func TestWatchEndsBeforeRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	beforeRead = func() {
		cancel()
		time.Sleep(50 * time.Millisecond) // for the cancel to reach Windows
	}
	defer func() { beforeRead = nil }()
	dir := testDir(t)
	done := make(chan error, 1)
	go func() { done <- watchDir(ctx, dir, target{dir: dir, subtree: true}, func() {}, func([]Event) {}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still watching 5 s after its context ended")
	}
}

// growStack takes at least n KiB of stack.
//
//go:noinline
func growStack(n int) byte {
	var b [1024]byte
	if n > 0 {
		b[n%len(b)] = growStack(n - 1)
	}
	return b[(n+1)%len(b)]
}

func TestDecode(t *testing.T) {
	rec := func(next, action uint32, name string) []byte {
		u := utf16.Encode([]rune(name))
		b := make([]byte, (12+2*len(u)+3)&^3)
		binary.LittleEndian.PutUint32(b[0:], next)
		binary.LittleEndian.PutUint32(b[4:], action)
		binary.LittleEndian.PutUint32(b[8:], uint32(2*len(u)))
		for i, c := range u {
			binary.LittleEndian.PutUint16(b[12+2*i:], c)
		}
		return b
	}
	a := rec(0, actionRenamedOld, `d\old`)
	binary.LittleEndian.PutUint32(a[0:], uint32(len(a)))
	b := append(a, rec(0, actionRenamedNew, `d\néw`)...)
	got, err := decode(b)
	if err != nil || len(got) != 2 || got[0] != (record{actionRenamedOld, `d\old`}) || got[1] != (record{actionRenamedNew, `d\néw`}) {
		t.Errorf("decode = %v, %v", got, err)
	}
	if _, err := decode(b[:10]); err == nil {
		t.Error("decode of a short buffer: no error")
	}
}

// TestWatchRemovedAfterHeld removes a file that something else has open
// for a moment. On ReFS, a removal made meanwhile is never told of, so
// tests that wait for one remove files with hosttest.Remove.
func TestWatchRemovedAfterHeld(t *testing.T) {
	dir := testDir(t)
	p := filepath.Join(dir, "a.txt")
	write(t, p, "one")
	ch := watching(t, dir)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { f.Close() })
	hosttest.Remove(t, p)
	eq(t, next(t, ch, dir), "removed a.txt")
}
