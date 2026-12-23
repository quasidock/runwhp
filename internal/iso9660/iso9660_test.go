package iso9660

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var when = time.Date(2026, 12, 24, 12, 30, 15, 0, time.UTC)

// read reads the files of an image's root directory, as FreeBSD's cd9660
// does: through the primary descriptor's root record alone.
func read(t *testing.T, img *Image) map[string]File {
	t.Helper()
	all, err := io.ReadAll(io.NewSectionReader(img, 0, img.Size()))
	if err != nil {
		t.Fatal(err)
	}
	d := all[pvdSector*sectorSize:]
	if string(d[:7]) != "\x01CD001\x01" {
		t.Fatalf("no primary descriptor: %q", d[:7])
	}
	if n := binary.LittleEndian.Uint32(d[80:]); int64(n)*sectorSize != img.Size() {
		t.Errorf("the descriptor says %d sectors of an image of %d bytes", n, img.Size())
	}
	entries := func(rec []byte) map[string][]byte {
		dir := all[binary.LittleEndian.Uint32(rec[2:])*sectorSize:][:binary.LittleEndian.Uint32(rec[10:])]
		out := map[string][]byte{}
		for at := 0; at < len(dir); {
			n := int(dir[at])
			if n == 0 { // the rest of the sector is empty
				at = roundUp(at + 1)
				continue
			}
			if at/sectorSize != (at+n-1)/sectorSize {
				t.Errorf("the record at %d crosses a sector", at)
			}
			r := dir[at : at+n]
			out[string(r[33:33+r[32]])] = r
			at += n
		}
		return out
	}
	got := map[string]File{}
	for id, r := range entries(d[156:190]) {
		if id == "\x00" || id == "\x01" {
			continue
		}
		name, _, _ := strings.Cut(id, ";")
		f := File{Name: strings.ToLower(strings.TrimSuffix(name, ".")), Dir: r[25]&2 != 0}
		if f.Dir {
			if sub := entries(r); len(sub) != 2 {
				t.Errorf("directory %s has %d entries", f.Name, len(sub))
			}
		} else {
			f.Data = all[binary.LittleEndian.Uint32(r[2:])*sectorSize:][:binary.LittleEndian.Uint32(r[10:])]
		}
		got[f.Name] = f
	}
	return got
}

func TestImage(t *testing.T) {
	files := []File{
		{Name: "init", Data: bytes.Repeat([]byte("runwhp!"), 3000)},
		{Name: "spec.json", Data: []byte(`{"args":["sh"]}`)},
		{Name: "dev", Dir: true},
		{Name: "empty"},
		{Name: "whole", Data: bytes.Repeat([]byte{7}, 2*sectorSize)},
	}
	for i := range 60 { // more records than one sector holds
		files = append(files, File{Name: fmt.Sprintf("a-longer-file-name-%d", i), Data: []byte{byte(i)}})
	}
	img, err := New("runwhp", files, when)
	if err != nil {
		t.Fatal(err)
	}
	got := read(t, img)
	if len(got) != len(files) {
		t.Errorf("%d files of %d are in the image", len(got), len(files))
	}
	for _, f := range files {
		if g := got[f.Name]; g.Dir != f.Dir || !bytes.Equal(g.Data, f.Data) {
			t.Errorf("%s: read %d bytes, dir %v; want %d, %v", f.Name, len(g.Data), g.Dir, len(f.Data), f.Dir)
		}
	}
	// Reads at any offset and of any length give the same bytes.
	all, _ := io.ReadAll(io.NewSectionReader(img, 0, img.Size()))
	for off := int64(0); off < img.Size(); off += 4099 {
		p := make([]byte, 5000)
		n, err := img.ReadAt(p, off)
		if want := min(int64(len(p)), img.Size()-off); int64(n) != want || (err == io.EOF) != (n < len(p)) || !bytes.Equal(p[:n], all[off:off+want]) {
			t.Fatalf("ReadAt(%d) read %d bytes, %v", off, n, err)
		}
	}
	if _, err := img.WriteAt([]byte{1}, 0); err == nil {
		t.Error("the image took a write")
	}
}

func TestBadNames(t *testing.T) {
	for _, files := range [][]File{
		{{Name: ""}}, {{Name: "UPPER"}}, {{Name: "a/b"}}, {{Name: ".x"}}, {{Name: "a.b.c"}}, {{Name: "a;1"}},
		{{Name: "a"}, {Name: "a"}}, {{Name: "d", Dir: true, Data: []byte{1}}},
	} {
		if _, err := New("x", files, when); err == nil {
			t.Errorf("New took %+v", files)
		}
	}
}

// TestLibarchive has Windows' tar, which is libarchive's, read an image.
func TestLibarchive(t *testing.T) {
	tar := filepath.Join(os.Getenv("SystemRoot"), "System32", "tar.exe")
	if _, err := os.Stat(tar); err != nil {
		t.Skip("no tar.exe of Windows'")
	}
	img, err := New("runwhp", []File{{Name: "init", Data: []byte("hello")}, {Name: "dev", Dir: true}, {Name: "spec.json", Data: []byte("{}")}}, when)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := io.ReadAll(io.NewSectionReader(img, 0, img.Size()))
	p := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(p, all, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(tar, "-tf", p).CombinedOutput()
	if err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	if got := strings.Join(strings.Fields(strings.ToLower(string(out))), " "); got != ". dev init spec.json" {
		t.Errorf("tar lists %q", got)
	}
}
