package vm

import (
	"reflect"
	"testing"
)

func TestLayoutRegion(t *testing.T) {
	const mib = 1 << 20
	table := make([]byte, 17*1024)
	spans := []RegionSpan{
		{Off: 0, N: uint64(len(table)), Data: table},
		{Off: mib, N: 3*mib + 100, Path: "a"},
		{Off: 5 * mib, N: 2 * mib, Path: "b"},
		{Off: 8*mib - 16*1024 - 512, N: 16*1024 + 512, Data: make([]byte, 100)}, // as a GPT's backup
	}
	got, err := layoutRegion(8*mib, spans)
	if err != nil {
		t.Fatal(err)
	}
	want := []regionPiece{
		{0, mib, -1},                   // the table and the zeros after it
		{mib, 3*mib + 4096, 1},         // a, its last page whole
		{4*mib + 4096, mib - 4096, -1}, // zeros
		{5 * mib, 2 * mib, 2},          // b
		{7 * mib, mib, -1},             // zeros and the backup table
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pieces:\n got %v\nwant %v", got, want)
	}

	// Chunk 1 (2-4 MiB) is a's; chunk 2 (4-6 MiB) the end of a, zeros and
	// the start of b.
	if c := chunkPieces(got, 8*mib, 1); !reflect.DeepEqual(c, []regionPiece{{2 * mib, 2 * mib, 1}}) {
		t.Errorf("chunk 1: %v", c)
	}
	want2 := []regionPiece{{4 * mib, 4096, 1}, {4*mib + 4096, mib - 4096, -1}, {5 * mib, mib, 2}}
	if c := chunkPieces(got, 8*mib, 2); !reflect.DeepEqual(c, want2) {
		t.Errorf("chunk 2:\n got %v\nwant %v", c, want2)
	}
	// A region whose last chunk is short.
	if c := chunkPieces([]regionPiece{{0, 3 * mib, -1}}, 3*mib, 1); !reflect.DeepEqual(c, []regionPiece{{2 * mib, mib, -1}}) {
		t.Errorf("short chunk: %v", c)
	}
}

func TestLayoutRegionRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		size  uint64
		spans []RegionSpan
	}{
		"size not pages":              {4097, nil},
		"empty":                       {0, nil},
		"span unaligned":              {1 << 20, []RegionSpan{{Off: 512, N: 512, Path: "a"}}},
		"bytes in a file's last page": {1 << 20, []RegionSpan{{Off: 0, N: 100, Path: "a"}, {Off: 512, N: 512, Data: []byte{1}}}},
		"bytes overlap":               {1 << 20, []RegionSpan{{Off: 0, N: 600, Data: []byte{1}}, {Off: 512, N: 512, Data: []byte{1}}}},
		"span overlaps":               {1 << 20, []RegionSpan{{Off: 0, N: 8192, Path: "a"}, {Off: 4096, N: 4096, Path: "b"}}},
		"span past end":               {1 << 20, []RegionSpan{{Off: 1<<20 - 4096, N: 8192, Path: "a"}}},
		"span empty":                  {1 << 20, []RegionSpan{{Off: 0, N: 0, Path: "a"}}},
		"file and bytes":              {1 << 20, []RegionSpan{{Off: 0, N: 4096, Path: "a", Data: []byte{1}}}},
		"bytes past span":             {1 << 20, []RegionSpan{{Off: 0, N: 1, Data: []byte{1, 2}}}},
	} {
		if _, err := layoutRegion(c.size, c.spans); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if p, err := layoutRegion(1<<20, nil); err != nil || !reflect.DeepEqual(p, []regionPiece{{0, 1 << 20, -1}}) {
		t.Errorf("no spans: %v, %v", p, err)
	}
}
