package disk

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand"
	"reflect"
	"testing"
	"unicode/utf16"
)

// readGPT checks a disk's table as Linux's efi.c would, header by header,
// and returns each partition's first and last LBA and name from the
// primary.
func readGPT(t *testing.T, d io.ReaderAt, size int64) (parts [][2]uint64, names []string) {
	t.Helper()
	sec := func(lba uint64) []byte {
		b := make([]byte, sectorSize)
		if _, err := d.ReadAt(b, int64(lba)*sectorSize); err != nil {
			t.Fatalf("reading LBA %d: %v", lba, err)
		}
		return b
	}
	last := uint64(size/sectorSize) - 1
	mbr := sec(0)
	if mbr[510] != 0x55 || mbr[511] != 0xaa || mbr[446+4] != 0xee || binary.LittleEndian.Uint32(mbr[446+8:]) != 1 {
		t.Fatalf("no protective MBR: % x", mbr[446:])
	}
	if got := binary.LittleEndian.Uint32(mbr[446+12:]); uint64(got) != min(last, 0xffffffff) {
		t.Errorf("protective MBR covers %d sectors, want %d", got, last)
	}
	type hdr struct {
		my, alt, first, lastUsable, entriesAt uint64
		n, esize, ecrc                        uint32
		guid                                  []byte
		entries                               []byte
	}
	read := func(lba uint64) hdr {
		h := sec(lba)
		if string(h[:8]) != "EFI PART" {
			t.Fatalf("LBA %d: no GPT signature", lba)
		}
		hs := binary.LittleEndian.Uint32(h[12:])
		c := append([]byte(nil), h[:hs]...)
		clear(c[16:20])
		if crc32.ChecksumIEEE(c) != binary.LittleEndian.Uint32(h[16:]) {
			t.Fatalf("LBA %d: header CRC is wrong", lba)
		}
		r := hdr{
			my: binary.LittleEndian.Uint64(h[24:]), alt: binary.LittleEndian.Uint64(h[32:]),
			first: binary.LittleEndian.Uint64(h[40:]), lastUsable: binary.LittleEndian.Uint64(h[48:]),
			guid: h[56:72], entriesAt: binary.LittleEndian.Uint64(h[72:]),
			n: binary.LittleEndian.Uint32(h[80:]), esize: binary.LittleEndian.Uint32(h[84:]), ecrc: binary.LittleEndian.Uint32(h[88:]),
		}
		if r.my != lba {
			t.Fatalf("LBA %d: header says it is at %d", lba, r.my)
		}
		r.entries = make([]byte, int(r.n)*int(r.esize))
		if _, err := d.ReadAt(r.entries, int64(r.entriesAt)*sectorSize); err != nil {
			t.Fatal(err)
		}
		if crc32.ChecksumIEEE(r.entries) != r.ecrc {
			t.Fatalf("LBA %d: entries' CRC is wrong", lba)
		}
		if r.first > r.lastUsable || r.lastUsable >= last {
			t.Fatalf("LBA %d: usable %d-%d on a disk whose last LBA is %d", lba, r.first, r.lastUsable, last)
		}
		return r
	}
	p := read(1)
	if p.alt != last {
		t.Fatalf("alternate header at %d, not on the last LBA %d", p.alt, last)
	}
	b := read(p.alt)
	if b.alt != 1 || b.first != p.first || b.lastUsable != p.lastUsable || !bytes.Equal(b.guid, p.guid) ||
		b.n != p.n || b.esize != p.esize || b.ecrc != p.ecrc || !bytes.Equal(b.entries, p.entries) {
		t.Fatalf("the backup differs from the primary: %+v against %+v", b, p)
	}
	if p.entriesAt+uint64(p.n)*uint64(p.esize)/sectorSize > p.first || b.entriesAt <= p.lastUsable {
		t.Fatalf("the entries overlap the usable space")
	}
	for i := range int(p.n) {
		e := p.entries[i*int(p.esize):][:p.esize]
		if bytes.Equal(e[:16], make([]byte, 16)) {
			continue
		}
		if !bytes.Equal(e[:16], linuxFS[:]) {
			t.Errorf("entry %d: type % x", i, e[:16])
		}
		f, l := binary.LittleEndian.Uint64(e[32:]), binary.LittleEndian.Uint64(e[40:])
		if f < p.first || l > p.lastUsable || l < f {
			t.Errorf("entry %d: LBAs %d-%d outside %d-%d", i, f, l, p.first, p.lastUsable)
		}
		u := make([]uint16, 36)
		for j := range u {
			u[j] = binary.LittleEndian.Uint16(e[56+2*j:])
		}
		for len(u) > 0 && u[len(u)-1] == 0 {
			u = u[:len(u)-1]
		}
		parts = append(parts, [2]uint64{f, l})
		names = append(names, string(utf16.Decode(u)))
	}
	for i := 1; i < len(parts); i++ {
		if parts[i][0] <= parts[i-1][1] {
			t.Errorf("partitions %d and %d overlap", i, i+1)
		}
	}
	return parts, names
}

func gptFiles(sizes []int64) ([]GPTPart, [][]byte) {
	rng := rand.New(rand.NewSource(1))
	var parts []GPTPart
	var data [][]byte
	for i, n := range sizes {
		b := make([]byte, n)
		rng.Read(b)
		parts = append(parts, GPTPart{Name: fmt.Sprintf("layer%d", i), File: bytes.NewReader(b), Size: n})
		data = append(data, b)
	}
	return parts, data
}

func TestGPT(t *testing.T) {
	for _, sizes := range [][]int64{
		{4096},
		{8192, 12288, 4 << 20, 4096},
		{4096*3 + 512},            // a layer.vhd's footer: not a whole 4 KiB
		{3<<20 + 512 + 100, 4096}, // a tail that is not a whole sector is left out
	} {
		parts, data := gptFiles(sizes)
		g, err := NewGPT(parts)
		if err != nil {
			t.Fatal(err)
		}
		if g.Size()%sectorSize != 0 {
			t.Fatalf("size %d", g.Size())
		}
		got, names := readGPT(t, g, g.Size())
		if len(got) != len(sizes) {
			t.Fatalf("%d partitions, want %d", len(got), len(sizes))
		}
		for i, p := range got {
			if names[i] != fmt.Sprintf("layer%d", i) {
				t.Errorf("partition %d is named %q", i+1, names[i])
			}
			if p[0]*sectorSize%gptAlign != 0 {
				t.Errorf("partition %d starts at LBA %d, not on a MiB", i+1, p[0])
			}
			n := sizes[i] &^ (sectorSize - 1)
			if int64(p[1]-p[0]+1)*sectorSize != n {
				t.Errorf("partition %d has %d sectors, want %d", i+1, p[1]-p[0]+1, n/sectorSize)
			}
			off, size := g.Partition(i)
			if off != int64(p[0])*sectorSize || size != n {
				t.Errorf("Partition(%d) = %d, %d", i, off, size)
			}
			b := make([]byte, n)
			if _, err := g.ReadAt(b, off); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(b, data[i][:n]) {
				t.Errorf("partition %d does not read as its file", i+1)
			}
		}
	}
}

// TestGPTReadAcross reads the whole disk in pieces of every alignment and
// compares them with one read of it, built span by span.
func TestGPTReadAcross(t *testing.T) {
	parts, data := gptFiles([]int64{4096, 8192 + 512, 4096})
	g, err := NewGPT(parts)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, g.Size())
	for _, s := range g.spans {
		if s.r == nil {
			copy(want[s.off:], s.b)
		}
	}
	for i := range parts {
		off, n := g.Partition(i)
		copy(want[off:], data[i][:n])
	}
	for _, step := range []int{1, 511, 512, 4096, 1<<20 - 1, 1 << 20, 3 << 20} {
		got := make([]byte, g.Size())
		for off := 0; off < len(got); off += step {
			end := min(off+step, len(got))
			n, err := g.ReadAt(got[off:end], int64(off))
			if n != end-off || err != nil {
				t.Fatalf("step %d: ReadAt at %d gave %d, %v", step, off, n, err)
			}
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("step %d: the disk reads differently", step)
		}
	}
	b := make([]byte, 1024)
	if n, err := g.ReadAt(b, g.Size()-512); n != 512 || err != io.EOF {
		t.Errorf("reading past the end gave %d, %v", n, err)
	}
	if _, err := g.WriteAt(b, 0); err != ErrReadOnly {
		t.Errorf("WriteAt: %v", err)
	}
}

func TestGPTMany(t *testing.T) {
	sizes := make([]int64, 127)
	for i := range sizes {
		sizes[i] = 4096 * int64(1+i%3)
	}
	parts, _ := gptFiles(sizes)
	g, err := NewGPT(parts)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := readGPT(t, g, g.Size())
	if len(got) != 127 {
		t.Fatalf("%d partitions", len(got))
	}
	if GPTEntries(127) != 128 || GPTEntries(129) != 132 {
		t.Errorf("GPTEntries: %d, %d", GPTEntries(127), GPTEntries(129))
	}
	parts, _ = gptFiles(make([]int64, 200))
	for i := range parts {
		parts[i].Size = 4096
		parts[i].File = bytes.NewReader(make([]byte, 4096))
	}
	g, err = NewGPT(parts)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := readGPT(t, g, g.Size()); len(got) != 200 {
		t.Fatalf("%d partitions of 200", len(got))
	}
}

// TestGPTAligned lays out a disk whose size is a whole number of 2 MiB,
// with its backup table at the end, and lists what it is made of.
func TestGPTAligned(t *testing.T) {
	parts, data := gptFiles([]int64{4096*3 + 512, 3 << 20})
	g, err := NewGPTAligned(parts, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	if g.Size()%(2<<20) != 0 || g.Size() != 6<<20 {
		t.Fatalf("size %#x", g.Size())
	}
	if got, _ := readGPT(t, g, g.Size()); len(got) != 2 {
		t.Fatalf("%d partitions", len(got))
	}
	// The disk's bytes are its spans' and zeros.
	whole := make([]byte, g.Size())
	if _, err := g.ReadAt(whole, 0); err != nil {
		t.Fatal(err)
	}
	built := make([]byte, g.Size())
	spans := g.Spans()
	for _, s := range spans {
		if s.Part >= 0 {
			copy(built[s.Off:s.Off+s.N], data[s.Part])
		} else {
			copy(built[s.Off:], s.Data)
		}
	}
	if !bytes.Equal(whole, built) {
		t.Error("the spans do not make up the disk")
	}
	if len(spans) != 4 || spans[0].Part != -1 || spans[1].Part != 0 || spans[2].Part != 1 || spans[3].Part != -1 ||
		spans[3].Off+spans[3].N != g.Size() {
		t.Errorf("spans %+v", spans)
	}

	// Aligned to a sector, it is NewGPT's disk; a disk only laid out
	// needs no files.
	plain, _ := NewGPT(parts)
	sector, _ := NewGPTAligned(parts, sectorSize)
	if plain.Size() != sector.Size() || !reflect.DeepEqual(plain.Spans(), sector.Spans()) {
		t.Error("aligned to a sector, the disk differs from NewGPT's")
	}
	for i := range parts {
		parts[i].File = nil
	}
	if laid, err := NewGPTAligned(parts, 2<<20); err != nil || !reflect.DeepEqual(laid.Spans(), spans) {
		t.Errorf("laid out without files: %v", err)
	}
	if _, err := NewGPTAligned(parts, 100); err == nil {
		t.Error("an alignment that is not sectors was taken")
	}
}

func TestGPTRefuses(t *testing.T) {
	if _, err := NewGPT([]GPTPart{{Name: "x", File: bytes.NewReader(nil), Size: 100}}); err == nil {
		t.Error("an empty partition was taken")
	}
	long := string(make([]rune, 37))
	if _, err := NewGPT([]GPTPart{{Name: long, File: bytes.NewReader(make([]byte, 512)), Size: 512}}); err == nil {
		t.Error("a 37-unit name was taken")
	}
}
