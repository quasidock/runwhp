package vm

import "fmt"

// RegionSpan is part of a read-only region of guest physical memory: N
// bytes at Off into the region, of the file at Path from its start, or of
// Data. What lies between spans reads as zeros. A file's span starts on a
// page, and its last page is the file's alone.
type RegionSpan struct {
	Off, N uint64
	Path   string
	Data   []byte
}

// regionAlign is what a region's size and its files' spans' offsets are
// multiples of: a page.
const regionAlign = 4096

// regionChunk is how much of a region the guest's first touch of it maps.
const regionChunk = 2 << 20

// RegionAlign is what a region's guest physical address is a multiple of:
// Linux maps device memory in whole sections, and a whole GiB lets its
// direct map use 1 GiB pages.
const RegionAlign = 1 << 30

// regionPiece is n bytes at off into a region: of span's file, from the
// span's start, or of the region's own memory when span is -1.
type regionPiece struct {
	off, n uint64
	span   int
}

// layoutRegion checks spans against a region of size bytes and returns the
// pieces that cover the region, in order: each file span's, and the
// region's own memory for the rest, the other spans' bytes and the zeros
// between them.
func layoutRegion(size uint64, spans []RegionSpan) ([]regionPiece, error) {
	if size == 0 || size%regionAlign != 0 {
		return nil, fmt.Errorf("a region of %#x bytes is not a whole number of pages", size)
	}
	var pieces []regionPiece
	own := func(off, n uint64) {
		if n == 0 {
			return
		}
		if k := len(pieces) - 1; k >= 0 && pieces[k].span < 0 {
			pieces[k].n += n
			return
		}
		pieces = append(pieces, regionPiece{off, n, -1})
	}
	at := uint64(0)
	for i, s := range spans {
		if s.Path != "" && s.Off%regionAlign != 0 || s.Off < at || s.N == 0 || s.N > size-s.Off {
			return nil, fmt.Errorf("a span of %#x bytes at %#x does not fit a region of %#x bytes after %#x", s.N, s.Off, size, at)
		}
		if s.Path != "" && s.Data != nil {
			return nil, fmt.Errorf("a span at %#x is both a file's and bytes", s.Off)
		}
		if uint64(len(s.Data)) > s.N {
			return nil, fmt.Errorf("a span of %#x bytes at %#x holds %#x", s.N, s.Off, len(s.Data))
		}
		own(at, s.Off-at)
		if s.Path == "" {
			own(s.Off, s.N)
			at = s.Off + s.N
			continue
		}
		n := (s.N + regionAlign - 1) &^ (regionAlign - 1)
		pieces = append(pieces, regionPiece{s.Off, n, i})
		at = s.Off + n
	}
	own(at, size-at)
	return pieces, nil
}

// chunkPieces returns the parts of pieces, a region of size bytes, that
// its chunk i covers.
func chunkPieces(pieces []regionPiece, size, i uint64) []regionPiece {
	start := i * regionChunk
	end := min(start+regionChunk, size)
	var out []regionPiece
	for _, p := range pieces {
		lo, hi := max(start, p.off), min(end, p.off+p.n)
		if lo < hi {
			out = append(out, regionPiece{lo, hi - lo, p.span})
		}
	}
	return out
}
