package disk

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sort"
	"unicode/utf16"
)

// A GPT is a read-only disk made of files: each file is a partition of its
// own, behind a GUID partition table made up for them, which Linux reads as
// it reads any disk's. A guest gets an image's layers on one device this
// way, rather than a device each.
//
// The table is laid out as a partitioning tool would: a protective MBR,
// the header and its entries at the start, each partition starting on a
// MiB boundary, and the entries and the header again at the end, the
// header on the last sector. Nothing but the partitions is read from a
// file; the rest is the table's bytes or zeros. The bytes depend only on
// the partitions' sizes, so a disk of the same files reads the same.
type GPT struct {
	size  int64
	spans []span // in order, not overlapping; what lies between reads as zeros
}

// GPTPart is a partition: Size bytes of File, rounded down to whole
// sectors. File may be nil for a disk that is only laid out, not read.
type GPTPart struct {
	Name string // at most 36 UTF-16 units
	File io.ReaderAt
	Size int64
}

// A span is n bytes at off, read from r at 0, or from b when r is nil.
type span struct {
	off, n int64
	r      io.ReaderAt
	b      []byte
}

const (
	sectorSize   = 512
	gptEntrySize = 128
	gptAlign     = 1 << 20
)

// linuxFS is the partition type GUID of a Linux file system,
// 0FC63DAF-8483-4772-8E79-3D69D8477DE4, as the table stores it.
var linuxFS = [16]byte{0xaf, 0x3d, 0xc6, 0x0f, 0x83, 0x84, 0x72, 0x47, 0x8e, 0x79, 0x3d, 0x69, 0xd8, 0x47, 0x7d, 0xe4}

// ErrReadOnly is what writing to a read-only disk gives.
var ErrReadOnly = errors.New("the disk is read-only")

// GPTEntries is how many entries a table for n partitions has: 128, as
// partitioning tools make, or more, a multiple of four so that they fill
// whole sectors.
func GPTEntries(n int) int { return max(128, (n+3)/4*4) }

// NewGPT lays out a disk of parts, partition i+1 being parts[i].
func NewGPT(parts []GPTPart) (*GPT, error) { return NewGPTAligned(parts, sectorSize) }

// NewGPTAligned lays out a disk of parts as NewGPT does, its size a
// multiple of align, a multiple of a sector, with the backup table at its
// end: one that is memory, which comes in pages, and whose last sector a
// partitioning tool looks for the backup header on.
func NewGPTAligned(parts []GPTPart, align int64) (*GPT, error) {
	if align <= 0 || align%sectorSize != 0 {
		return nil, fmt.Errorf("a disk cannot be aligned to %d bytes", align)
	}
	entries := GPTEntries(len(parts))
	entryBytes := int64(entries * gptEntrySize)
	entrySectors := entryBytes / sectorSize

	g := &GPT{}
	table := make([]byte, entryBytes)
	off := int64(gptAlign)
	for i, p := range parts {
		n := p.Size &^ (sectorSize - 1)
		if n <= 0 {
			return nil, fmt.Errorf("partition %d (%s) is empty", i+1, p.Name)
		}
		name := utf16.Encode([]rune(p.Name))
		if len(name) > 36 {
			return nil, fmt.Errorf("partition %d's name %q is too long", i+1, p.Name)
		}
		e := table[i*gptEntrySize:][:gptEntrySize]
		copy(e[0:16], linuxFS[:])
		copy(e[16:32], guid(uint32(i+1)))
		binary.LittleEndian.PutUint64(e[32:], uint64(off/sectorSize))
		binary.LittleEndian.PutUint64(e[40:], uint64((off+n)/sectorSize-1))
		for j, u := range name {
			binary.LittleEndian.PutUint16(e[56+2*j:], u)
		}
		g.spans = append(g.spans, span{off: off, n: n, r: p.File})
		off = alignUp(off+n, gptAlign)
	}

	// The end: the backup entries, then the backup header on the last
	// sector.
	g.size = alignUp(off+entryBytes+sectorSize, align)
	last := g.size/sectorSize - 1
	backupEntries := last - entrySectors
	firstUsable := 2 + entrySectors
	lastUsable := backupEntries - 1
	entriesCRC := crc32.ChecksumIEEE(table)
	header := func(my, alternate, entriesAt int64) []byte {
		h := make([]byte, sectorSize)
		copy(h, "EFI PART")
		binary.LittleEndian.PutUint32(h[8:], 0x00010000)
		binary.LittleEndian.PutUint32(h[12:], 92)
		binary.LittleEndian.PutUint64(h[24:], uint64(my))
		binary.LittleEndian.PutUint64(h[32:], uint64(alternate))
		binary.LittleEndian.PutUint64(h[40:], uint64(firstUsable))
		binary.LittleEndian.PutUint64(h[48:], uint64(lastUsable))
		copy(h[56:72], guid(0))
		binary.LittleEndian.PutUint64(h[72:], uint64(entriesAt))
		binary.LittleEndian.PutUint32(h[80:], uint32(entries))
		binary.LittleEndian.PutUint32(h[84:], gptEntrySize)
		binary.LittleEndian.PutUint32(h[88:], entriesCRC)
		binary.LittleEndian.PutUint32(h[16:], crc32.ChecksumIEEE(h[:92]))
		return h
	}

	// The start: the protective MBR, whose one partition, of type 0xEE,
	// covers the disk, then the header and the entries.
	head := make([]byte, (2+entrySectors)*sectorSize)
	mbr := head[446:]
	mbr[1], mbr[2], mbr[3] = 0x00, 0x02, 0x00 // CHS of LBA 1
	mbr[4] = 0xee
	mbr[5], mbr[6], mbr[7] = 0xff, 0xff, 0xff
	binary.LittleEndian.PutUint32(mbr[8:], 1)
	binary.LittleEndian.PutUint32(mbr[12:], uint32(min(last, 0xffffffff)))
	head[510], head[511] = 0x55, 0xaa
	copy(head[sectorSize:], header(1, last, 2))
	copy(head[2*sectorSize:], table)

	tail := make([]byte, (entrySectors+1)*sectorSize)
	copy(tail, table)
	copy(tail[entryBytes:], header(last, 1, backupEntries))

	g.spans = append([]span{{off: 0, n: int64(len(head)), b: head}}, g.spans...)
	g.spans = append(g.spans, span{off: backupEntries * sectorSize, n: int64(len(tail)), b: tail})
	return g, nil
}

// guid is a partition's unique GUID, or the disk's for 0: fixed, so that
// the table's bytes are; Linux needs them only to differ.
func guid(n uint32) []byte {
	g := []byte{'r', 'u', 'n', 'w', 'h', 'p', 0x00, 0x40, 0x80, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(g[12:], n)
	return g
}

func alignUp(n, a int64) int64 { return (n + a - 1) / a * a }

// Size is the disk's size in bytes, a whole number of sectors.
func (g *GPT) Size() int64 { return g.size }

// GPTSpan is where part of a GPT disk lies: N bytes at Off, of partition
// Part+1's file from its start, or the table's bytes, Data, when Part is
// -1.
type GPTSpan struct {
	Off, N int64
	Part   int
	Data   []byte
}

// Spans lists what the disk is made of, in order: what lies between reads
// as zeros.
func (g *GPT) Spans() []GPTSpan {
	out := make([]GPTSpan, len(g.spans))
	for i, s := range g.spans {
		out[i] = GPTSpan{Off: s.off, N: s.n, Part: i - 1, Data: s.b}
		if s.b != nil {
			out[i].Part = -1
		}
	}
	return out
}

// Partition returns where partition i+1 lies on the disk.
func (g *GPT) Partition(i int) (off, n int64) {
	s := g.spans[i+1]
	return s.off, s.n
}

// ReadAt reads the disk: the table's bytes, the partitions' files, and
// zeros between them. Several goroutines may read at once, as the files
// can be.
func (g *GPT) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	done := 0
	for len(p) > 0 {
		if off >= g.size {
			return done, io.EOF
		}
		p0 := p[:min(int64(len(p)), g.size-off)]
		// The first span ending after off.
		i := sort.Search(len(g.spans), func(i int) bool { return g.spans[i].off+g.spans[i].n > off })
		var n int
		if i == len(g.spans) || off < g.spans[i].off {
			// Zeros up to the next span.
			end := g.size
			if i < len(g.spans) {
				end = g.spans[i].off
			}
			n = int(min(int64(len(p0)), end-off))
			clear(p0[:n])
		} else {
			s := g.spans[i]
			at := off - s.off
			q := p0[:min(int64(len(p0)), s.n-at)]
			if s.r == nil {
				n = copy(q, s.b[at:])
			} else {
				var err error
				n, err = s.r.ReadAt(q, at)
				if n < len(q) {
					if err == nil || err == io.EOF {
						err = io.ErrUnexpectedEOF
					}
					return done + n, err
				}
			}
		}
		done += n
		off += int64(n)
		p = p[n:]
	}
	return done, nil
}

// WriteAt refuses: the disk is read-only.
func (g *GPT) WriteAt(p []byte, off int64) (int, error) { return 0, ErrReadOnly }

// Sync has nothing to do.
func (g *GPT) Sync() error { return nil }
