package boot

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

type testSegment struct {
	paddr uint64
	data  string
	memsz uint64
}

// testELF makes an x86-64 ELF executable of segs, entered at entry.
func testELF(entry uint64, segs ...testSegment) []byte {
	const ehsize, phsize = 64, 56
	le := binary.LittleEndian
	b := make([]byte, ehsize+phsize*len(segs))
	copy(b, "\x7fELF\x02\x01\x01")
	le.PutUint16(b[16:], 2)  // ET_EXEC
	le.PutUint16(b[18:], 62) // EM_X86_64
	le.PutUint32(b[20:], 1)
	le.PutUint64(b[24:], entry)
	le.PutUint64(b[32:], ehsize)
	le.PutUint16(b[52:], ehsize)
	le.PutUint16(b[54:], phsize)
	le.PutUint16(b[56:], uint16(len(segs)))
	le.PutUint16(b[58:], 64)
	for i, s := range segs {
		ph := b[ehsize+phsize*i:]
		le.PutUint32(ph[0:], 1) // PT_LOAD
		le.PutUint32(ph[4:], 5)
		le.PutUint64(ph[8:], uint64(len(b)))
		le.PutUint64(ph[16:], 0xffffffff80000000+s.paddr)
		le.PutUint64(ph[24:], s.paddr)
		le.PutUint64(ph[32:], uint64(len(s.data)))
		le.PutUint64(ph[40:], max(s.memsz, uint64(len(s.data))))
		le.PutUint64(ph[48:], 0x200000)
		b = append(b, s.data...)
	}
	return b
}

// kernelWithPayload is fakeKernel with payload compressed with LZ4 as its
// payload, followed by its size, as the kernel's build appends it.
func kernelWithPayload(t *testing.T, payload []byte) []byte {
	img := fakeKernel(t, "6.18.64-runwhp")
	setup := 3 * 512
	img = img[:setup]
	stream := lz4Legacy(lz4Block([]lz4Seq{{lit: string(payload)}}))
	stream = binary.LittleEndian.AppendUint32(stream, uint32(len(payload)))
	pm := append(make([]byte, 0x300), stream...) // the decompressor, then the payload
	le.PutUint32(img[0x248:], 0x300)
	le.PutUint32(img[0x24c:], uint32(len(stream)))
	le.PutUint32(img[0x1f4:], uint32((len(pm)+15)/16))
	return append(img, pm...)
}

func TestBootVmlinux(t *testing.T) {
	vmlinux := testELF(0x1000010,
		testSegment{paddr: 0x1000000, data: "\x90\x90 text of the kernel"},
		testSegment{paddr: 0x1200000, data: "its data", memsz: 0x1000})
	img := kernelWithPayload(t, vmlinux)
	k, err := ParseKernel(img)
	if err != nil {
		t.Fatal(err)
	}
	got, err := k.Decompress()
	if err != nil || !bytes.Equal(got, vmlinux) {
		t.Fatalf("Decompress: %v; equal %v", err, bytes.Equal(got, vmlinux))
	}

	// As runwhp boots it once it has kept vmlinux: from the setup alone.
	head, err := ParseSetup(img[:min(SetupSize, len(img))])
	if err != nil {
		t.Fatal(err)
	}
	if head.Size() != k.Size() || head.Version != k.Version {
		t.Errorf("setup alone: size %d, version %q; whole image: %d, %q", head.Size(), head.Version, k.Size(), k.Version)
	}
	if _, err := head.Decompress(); err == nil {
		t.Error("decompressed without the payload")
	}
	if _, err := PlaceKernel(make(flatMem, 0x1800000), 0x1800000, head); err == nil {
		t.Error("placed a kernel with neither payload nor vmlinux")
	}
	if err := head.UseVmlinuxBytes(vmlinux); err != nil {
		t.Fatal(err)
	}
	mem := make(flatMem, 0x1800000)
	l, err := PlaceKernel(mem, uint64(len(mem)), head)
	if err != nil {
		t.Fatal(err)
	}
	if l.Entry != 0x1000010 {
		t.Errorf("entry %#x, want vmlinux's", l.Entry)
	}
	if text := "\x90\x90 text of the kernel"; string(mem[0x1000000:0x1000000+len(text)]) != text || string(mem[0x1200000:0x1200008]) != "its data" {
		t.Error("segments not at their physical addresses")
	}
	// The bzImage's own payload is not placed.
	if mem[0x1000000+0x300] != 0 {
		t.Error("payload placed too")
	}
}

func TestUseVmlinuxChecks(t *testing.T) {
	k, err := ParseKernel(fakeKernel(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, elf := range map[string][]byte{
		"segment below the kernel": testELF(0x1000000, testSegment{paddr: 0xf00000, data: "x"}),
		"segment past init_size":   testELF(0x1000000, testSegment{paddr: 0x1000000, data: "x", memsz: 0x900000}),
		"entry in no segment":      testELF(0x1100000, testSegment{paddr: 0x1000000, data: "x"}),
		"not an ELF file":          []byte("MZ not at all"),
	} {
		if err := k.UseVmlinuxBytes(elf); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDecompressOtherFormats(t *testing.T) {
	img := kernelWithPayload(t, []byte("whatever"))
	off := 3*512 + 0x300
	copy(img[off:], "\x1f\x8b\x08\x00") // gzip
	k, err := ParseKernel(img)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Decompress(); !errors.Is(err, ErrNotLZ4) {
		t.Errorf("Decompress of gzip: %v", err)
	}
}
