//go:build windows

package hostfs

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
