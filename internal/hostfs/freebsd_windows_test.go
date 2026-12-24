//go:build windows

package hostfs

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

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
