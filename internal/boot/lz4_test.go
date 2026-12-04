package boot

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// lz4Seq is one sequence of an LZ4 block: literals, then a match of
// matchLen bytes offset back, unless it is the block's last.
type lz4Seq struct {
	lit      string
	offset   int
	matchLen int
}

// lz4Length appends n, less what the token holds, as LZ4 extends a length.
func lz4Length(b []byte, n int) []byte {
	for n -= 15; n >= 255; n -= 255 {
		b = append(b, 255)
	}
	return append(b, byte(n))
}

// lz4Block encodes seqs as an LZ4 block, without compressing anything.
func lz4Block(seqs []lz4Seq) []byte {
	var b []byte
	for i, s := range seqs {
		last := i == len(seqs)-1
		lit, match := len(s.lit), s.matchLen-4
		token := byte(min(lit, 15)) << 4
		if !last {
			token |= byte(min(match, 15))
		}
		b = append(b, token)
		if lit >= 15 {
			b = lz4Length(b, lit)
		}
		b = append(b, s.lit...)
		if last {
			break
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(s.offset))
		if match >= 15 {
			b = lz4Length(b, match)
		}
	}
	return b
}

// lz4Legacy frames blocks as the kernel's build does.
func lz4Legacy(blocks ...[]byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, lz4LegacyMagic)
	for _, blk := range blocks {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(blk)))
		b = append(b, blk...)
	}
	return b
}

func TestUnlz4Block(t *testing.T) {
	long := string(bytes.Repeat([]byte("0123456789"), 40))
	for _, c := range []struct {
		name string
		seqs []lz4Seq
		want string
	}{
		{"literals only", []lz4Seq{{lit: "hello"}}, "hello"},
		{"long literals", []lz4Seq{{lit: long}}, long},
		{"match", []lz4Seq{{lit: "abcdef", offset: 6, matchLen: 6}, {lit: "!"}}, "abcdefabcdef!"},
		{"overlapping match", []lz4Seq{{lit: "ab", offset: 2, matchLen: 9}, {lit: ""}}, "abababababa"},
		{"run of one byte", []lz4Seq{{lit: "x", offset: 1, matchLen: 300}, {lit: "y"}}, "x" + string(bytes.Repeat([]byte("x"), 300)) + "y"},
	} {
		got, err := unlz4Block(nil, lz4Block(c.seqs), 1<<20)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestUnlz4BlockRejectsCorruption(t *testing.T) {
	for name, src := range map[string][]byte{
		"offset 0":            lz4Block([]lz4Seq{{lit: "ab", offset: 0, matchLen: 4}, {lit: ""}}),
		"offset before start": lz4Block([]lz4Seq{{lit: "ab", offset: 3, matchLen: 4}, {lit: ""}}),
		"literals past end":   {0x50, 'a'},
		"no offset":           {0x10, 'a', 1},
	} {
		if _, err := unlz4Block(nil, src, 1<<20); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// More than the limit.
	if _, err := unlz4Block(nil, lz4Block([]lz4Seq{{lit: "x", offset: 1, matchLen: 100}, {lit: ""}}), 50); err == nil {
		t.Error("decompressed past the limit")
	}
}

func TestUnlz4Legacy(t *testing.T) {
	a := lz4Block([]lz4Seq{{lit: "first ", offset: 6, matchLen: 6}, {lit: ""}})
	b := lz4Block([]lz4Seq{{lit: "second"}})
	stream := lz4Legacy(a)
	// The magic may come again between blocks.
	stream = append(stream, lz4Legacy(b)...)
	got, err := unlz4Legacy(stream, len("first first second"))
	if err != nil || string(got) != "first first second" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := unlz4Legacy(stream, 100); err == nil {
		t.Error("no error for a stream shorter than its size")
	}
	if _, err := unlz4Legacy([]byte("not lz4 at all"), 4); err == nil {
		t.Error("no error for another format")
	}
}
