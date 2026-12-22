package fuse

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// TestFiles checks Files through a Server with DirectIO: names looked up and
// listed, each open reading one content made as it opened, and nothing
// written.
func TestFiles(t *testing.T) {
	n := 0
	fs := NewFiles(map[string]func() ([]byte, error){
		"meminfo": func() ([]byte, error) {
			n++
			return []byte(strings.Repeat("x", 5000) + string(rune('0'+n))), nil
		},
		"broken": func() ([]byte, error) { return nil, EIO },
	})
	s := &Server{FS: fs, DirectIO: true}

	errno, out, _ := serve(t, s, request(opLookup, RootID, "meminfo"))
	if errno != 0 {
		t.Fatalf("lookup: %v", errno)
	}
	node := le.Uint64(out[0:])
	// A missing name is a negative entry, node 0, which the kernel caches.
	if errno, out, _ := serve(t, s, request(opLookup, RootID, "missing")); errno != 0 || le.Uint64(out[0:]) != 0 {
		t.Errorf("lookup of a missing name: %v, node %d", errno, le.Uint64(out[0:]))
	}
	a, err := fs.Getattr(Context{}, node)
	if err != nil || a.Mode != fileMode || a.Size != 0 {
		t.Errorf("getattr: %+v, %v", a, err)
	}

	open := func() uint64 {
		t.Helper()
		errno, out, _ := serve(t, s, request(opOpen, node, uint32(0), uint32(0)))
		if errno != 0 {
			t.Fatalf("open: %v", errno)
		}
		if f := le.Uint32(out[8:]); f != fopenDirectIO {
			t.Errorf("open flags %#x, want DIRECT_IO", f)
		}
		return le.Uint64(out[0:])
	}
	read := func(fh, off uint64, size uint32) []byte {
		t.Helper()
		errno, out, _ := serve(t, s, request(opRead, node, fh, off, size, uint32(0), uint64(0), uint32(0), uint32(0)))
		if errno != 0 {
			t.Fatalf("read: %v", errno)
		}
		return out
	}
	fh := open()
	var got []byte
	for off := uint64(0); ; {
		b := read(fh, off, 4096)
		if len(b) == 0 {
			break
		}
		got, off = append(got, b...), off+uint64(len(b))
	}
	if len(got) != 5001 || got[5000] != '1' {
		t.Errorf("read %d bytes ending %q", len(got), got[len(got)-1:])
	}
	// A second open makes the content again; the first handle keeps its own.
	fh2 := open()
	if b := read(fh2, 5000, 10); string(b) != "2" {
		t.Errorf("second open read %q", b)
	}
	if b := read(fh, 5000, 10); string(b) != "1" {
		t.Errorf("first open read %q after the second", b)
	}
	serve(t, s, request(opRelease, node, fh, uint32(0), uint32(0), uint64(0)))
	if _, err := fs.Read(Context{}, node, fh, 0, make([]byte, 10)); !errors.Is(err, EBADF) {
		t.Errorf("read after release: %v", err)
	}

	if errno, _, _ := serve(t, s, request(opOpen, node, uint32(1), uint32(0))); errno != EACCES {
		t.Errorf("open for writing: %v", errno)
	}
	if errno, _, _ := serve(t, s, request(opCreate, RootID, uint32(0), uint32(0o644), uint32(0), uint32(0), "new")); errno != EROFS {
		t.Errorf("create: %v", errno)
	}
	e, _ := fs.Lookup(Context{}, RootID, "broken")
	if _, err := fs.Open(Context{}, e.Node, 0); !errors.Is(err, EIO) {
		t.Errorf("open of a file whose content fails: %v", err)
	}

	var names []string
	fs.Readdir(Context{}, RootID, 0, 0, false, func(e DirEntry) bool {
		names = append(names, e.Name)
		return true
	})
	if strings.Join(names, " ") != ". .. broken meminfo" {
		t.Errorf("listing %q", names)
	}
	// A listing continued from an entry's Off.
	names = nil
	fs.Readdir(Context{}, RootID, 0, 3, false, func(e DirEntry) bool {
		names = append(names, e.Name)
		return true
	})
	if !bytes.Equal([]byte(strings.Join(names, " ")), []byte("meminfo")) {
		t.Errorf("listing from 3: %q", names)
	}
}

// TestOpenNotice checks the notification an open of a Files' file has
// written before its reply: FUSE_NOTIFY_STORE of one byte, for the opened
// node, at filesSizeHint-1; and that other requests have none.
func TestOpenNotice(t *testing.T) {
	n := OpenNotice(request(opOpen, 7, uint32(0), uint32(0)))
	want := &writer{}
	want.u32(41)
	want.u32(notifyStore)
	want.u64(0)
	want.u64(7)
	want.u64(1<<20 - 1)
	want.u32(1)
	want.u32(0)
	want.b = append(want.b, 0)
	if !bytes.Equal(n, want.b) {
		t.Errorf("notice % x\nwant   % x", n, want.b)
	}
	for _, req := range [][]byte{request(opRead, 7, uint64(1), uint64(0), uint32(4096)), request(opLookup, RootID, "meminfo"), request(opOpen, 7)[:20]} {
		if n := OpenNotice(req); n != nil {
			t.Errorf("a notice for % x", req[:8])
		}
	}
}
