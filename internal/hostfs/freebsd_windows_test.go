//go:build windows

package hostfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/fuse"
)

// TestFreeBSDCreateKeeps has a FreeBSD guest create a file the host has made
// meanwhile, which its kernel does not know of: its O_CREAT is the bit
// Linux's O_TRUNC is, and what the host wrote has to stay.
func TestFreeBSDCreateKeeps(t *testing.T) {
	const opCreate, bsdCreatWronly = 35, 0x201
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	share := walk(t, fs, "0").Node
	s := &fuse.Server{FS: fs, Logf: t.Logf, FreeBSD: true}

	path := filepath.Join(dir, "f")
	write(t, path, "the host's")
	le := binary.LittleEndian
	req := make([]byte, 40, 80)
	le.PutUint32(req[4:], opCreate)
	le.PutUint64(req[8:], 1)
	le.PutUint64(req[16:], share)
	for _, v := range []uint32{bsdCreatWronly, 0o644, 0, 0} {
		req = le.AppendUint32(req, v)
	}
	req = append(req, "f\x00"...)
	le.PutUint32(req, uint32(len(req)))
	reply := make([]byte, 4096)
	if n := s.Serve(req, [][]byte{reply}); n < 16+144 || le.Uint32(reply[4:]) != 0 {
		t.Fatalf("create: %d bytes, error %d", n, int32(le.Uint32(reply[4:])))
	}
	if b, err := os.ReadFile(path); string(b) != "the host's" || err != nil {
		t.Errorf("the host's file has %q, %v", b, err)
	}
}

// TestFreeBSDListed has a FreeBSD guest list a directory and look up what is
// in it: the look-ups give what they would have without the listing, and
// what the host changes shows once it is seen.
func TestFreeBSDListed(t *testing.T) {
	const opLookup, opForget, opReaddir = 1, 2, 28
	dir := testDir(t)
	fs := newFS(t, Share{Path: dir})
	fs.FreeBSD = true
	share := walk(t, fs, "0").Node
	s := &fuse.Server{FS: fs, Logf: t.Logf, FreeBSD: true}
	le := binary.LittleEndian
	reply := make([]byte, 32<<10)
	do := func(op uint32, node uint64, body ...byte) []byte {
		t.Helper()
		req := make([]byte, 40, 40+len(body))
		le.PutUint32(req, uint32(40+len(body)))
		le.PutUint32(req[4:], op)
		le.PutUint64(req[16:], node)
		n := s.Serve(append(req, body...), [][]byte{reply})
		if op != opForget && (n < 16 || le.Uint32(reply[4:]) != 0) {
			t.Fatalf("operation %d: %d bytes, error %d", op, n, int32(le.Uint32(reply[4:])))
		}
		return bytes.Clone(reply[min(n, 16):n])
	}
	// The attributes of an entry, past how long they hold.
	lookup := func(name string) []byte { return do(opLookup, share, append([]byte(name), 0)...)[40:] }
	list := func() {
		fh, err := fs.Opendir(ctx, share)
		if err != nil {
			t.Fatal(err)
		}
		body := le.AppendUint64(nil, fh)
		body = le.AppendUint32(le.AppendUint64(body, 0), 16<<10)
		do(opReaddir, share, append(body, make([]byte, 20)...)...)
		fs.Releasedir(share, fh)
	}
	names := []string{"empty", "file", "read-only", "directory"}
	write(t, filepath.Join(dir, "empty"), "")
	write(t, filepath.Join(dir, "file"), "contents")
	write(t, filepath.Join(dir, "read-only"), "x")
	os.Chmod(filepath.Join(dir, "read-only"), 0o444)
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "read-only"), 0o644) })
	os.Mkdir(filepath.Join(dir, "directory"), 0o755)
	want := map[string][]byte{}
	for _, n := range names {
		want[n] = lookup(n)
	}
	list()
	for _, n := range names {
		if got := lookup(n); !bytes.Equal(got, want[n]) {
			t.Errorf("%s, listed: % x\nwant % x", n, got, want[n])
		}
	}
	list()
	write(t, filepath.Join(dir, "file"), "longer contents")
	s.DropListed()
	if size := le.Uint64(lookup("file")[8:]); size != 15 {
		t.Errorf("the host's change: %d bytes", size)
	}
}

// TestPark has a FreeBSD guest keep a file open as a watcher does, and as
// its kernel does for a program that has closed it: Windows programs replace
// the file all the same, and the guest reads and writes it as before.
func TestPark(t *testing.T) {
	dir := testDir(t)
	path, tmp := filepath.Join(dir, "f"), filepath.Join(dir, "tmp")
	write(t, path, "one")
	fs := newFS(t, Share{Path: dir})
	fs.FreeBSD = true
	replace := func(what, content string) {
		t.Helper()
		write(t, tmp, content)
		fs.drainCloses()
		if err := os.Rename(tmp, path); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	open := func(flags uint32) (uint64, uint64) {
		t.Helper()
		n := walk(t, fs, "0/f").Node
		fh, err := fs.Open(ctx, n, flags)
		if err != nil {
			t.Fatal(err)
		}
		return n, fh
	}
	buf := make([]byte, 100)
	read := func(what string, n, fh uint64, want string) {
		t.Helper()
		if k, err := fs.Read(ctx, n, fh, 0, buf); err != nil || string(buf[:k]) != want {
			t.Errorf("%s: %q, %v, want %q", what, buf[:k], err, want)
		}
	}

	// Opened, and never read: a watcher's.
	n, watch := open(fuse.ORdonly)
	time.Sleep(parkAfter + 200*time.Millisecond)
	read("a parked file", n, watch, "one")
	fs.Release(n, watch)
	n, watch = open(fuse.ORdonly)
	time.Sleep(parkAfter + 200*time.Millisecond)
	replace("a file watched", "two")
	if k, err := fs.Read(ctx, n, watch, 0, buf); !errors.Is(err, fuse.ESTALE) {
		t.Errorf("a file replaced reads %q, %v", buf[:k], err)
	}
	fs.Release(n, watch)

	// Read, and in use: it stays the file it was.
	n, fh := open(fuse.ORdonly)
	read("a file read", n, fh, "two")
	time.Sleep(parkAfter + 200*time.Millisecond)
	os.Remove(path)
	read("a file removed as it is read", n, fh, "two")
	write(t, path, "three")
	// Closed by who read it, but kept by the kernel.
	fs.Flush(ctx, n, fh)
	replace("a file read and closed", "four")
	fs.Release(n, fh)

	// Written, and closed, by one program, as another reads and writes
	// through the same handle.
	n, fh = open(fuse.OWronly)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			buf := make([]byte, 1)
			for range 200 {
				if _, err := fs.Write(ctx, n, fh, int64(4+i), []byte{byte('a' + i)}); err != nil {
					t.Error(err)
				}
				if k, err := fs.Read(ctx, n, fh, 0, buf); err != nil || string(buf[:k]) != "f" {
					t.Errorf("read %q, %v", buf[:k], err)
				}
			}
		})
	}
	for range 50 {
		fs.Flush(ctx, n, fh)
	}
	wg.Wait()
	fs.Flush(ctx, n, fh)
	fs.drainCloses()
	if b, err := os.ReadFile(path); string(b) != "fourabcd" || err != nil {
		t.Errorf("the file has %q, %v", b, err)
	}
	if len(fs.opens) != 0 {
		t.Errorf("left open: %v", fs.opens)
	}
	fs.Release(n, fh)
}

// TestReplayStandIn has other processes use what the replayer opened, as
// FreeBSD's kernel has them: they read and write the file, though a Windows
// program kept it to itself as the replayer opened it.
func TestReplayStandIn(t *testing.T) {
	dir := testDir(t)
	path := filepath.Join(dir, "f")
	write(t, path, "content")
	fs := newFS(t, Share{Path: dir}, Share{Path: dir, ReadOnly: true})
	n := walk(t, fs, "0/f").Node

	name, _ := windows.UTF16PtrFromString(path)
	alone, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	fh, err := fs.Open(replayer, n, fuse.OWronly)
	if err != nil {
		t.Fatalf("the replayer's open of a file another has to itself: %v", err)
	}
	buf := make([]byte, 100)
	if _, err := fs.Read(ctx, n, fh, 0, buf); err == nil {
		t.Error("read a file another has to itself")
	}
	windows.CloseHandle(alone)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			buf := make([]byte, 100)
			if k, err := fs.Read(ctx, n, fh, 0, buf); err != nil || string(buf[:k]) != "content" {
				t.Errorf("read %q, %v", buf[:k], err)
			}
		})
	}
	wg.Wait()
	if _, err := fs.Write(ctx, n, fh, 0, []byte("CON")); err != nil {
		t.Error(err)
	}
	fs.Release(n, fh)
	fs.drainCloses()
	if b, err := os.ReadFile(path); string(b) != "CONtent" || err != nil {
		t.Errorf("the file has %q, %v", b, err)
	}
	if len(fs.opens) != 0 || len(fs.handles) != 0 {
		t.Errorf("left open: %v, %v", fs.opens, fs.handles)
	}

	// Read alone on a read-only share, and not another file of its name.
	ro := walk(t, fs, "1/f").Node
	if fh, err = fs.Open(replayer, ro, fuse.OWronly); err != nil {
		t.Fatal(err)
	}
	if k, err := fs.Read(ctx, ro, fh, 0, buf); err != nil || string(buf[:k]) != "CONtent" {
		t.Errorf("read %q, %v", buf[:k], err)
	}
	if _, err := fs.Write(ctx, ro, fh, 0, []byte("x")); err == nil {
		t.Error("wrote to a read-only share")
	}
	fs.Release(ro, fh)
	fs.drainCloses()
	if fh, err = fs.Open(replayer, n, fuse.OWronly); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "g"), "another")
	if err := os.Rename(filepath.Join(dir, "g"), path); err != nil {
		t.Fatal(err)
	}
	if k, err := fs.Read(ctx, n, fh, 0, buf); err == nil {
		t.Errorf("read %q of another file", buf[:k])
	}
	fs.Release(n, fh)
}
