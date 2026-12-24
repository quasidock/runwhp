package boot

import (
	"bytes"
	"debug/elf"
	"strings"
	"testing"
)

type note struct {
	name string
	kind uint32
	desc string
}

// pvhKernel is an ELF kernel of one segment, of payload at addr and size
// bytes in memory, with notes.
func pvhKernel(addr uint64, payload []byte, size uint64, notes ...note) []byte {
	var nb []byte
	pad := func() {
		for len(nb)%4 != 0 {
			nb = append(nb, 0)
		}
	}
	for _, n := range notes {
		nb = le.AppendUint32(nb, uint32(len(n.name)+1))
		nb = le.AppendUint32(nb, uint32(len(n.desc)))
		nb = le.AppendUint32(nb, n.kind)
		nb = append(append(nb, n.name...), 0)
		pad()
		nb = append(nb, n.desc...)
		pad()
	}
	const ehdr, phdr = 64, 56
	off := uint64(ehdr + 2*phdr)
	img := make([]byte, off)
	copy(img, "\x7fELF")
	img[4], img[5], img[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	le.PutUint16(img[16:], uint16(elf.ET_EXEC))
	le.PutUint16(img[18:], uint16(elf.EM_X86_64))
	le.PutUint32(img[20:], uint32(elf.EV_CURRENT))
	le.PutUint64(img[32:], ehdr)
	le.PutUint16(img[52:], ehdr)
	le.PutUint16(img[54:], phdr)
	le.PutUint16(img[56:], 2)
	segment := func(at int, kind elf.ProgType, off, addr, filesz, memsz uint64) {
		p := img[at:]
		le.PutUint32(p, uint32(kind))
		le.PutUint64(p[8:], off)
		le.PutUint64(p[24:], addr)
		le.PutUint64(p[32:], filesz)
		le.PutUint64(p[40:], memsz)
	}
	segment(ehdr, elf.PT_LOAD, off, addr, uint64(len(payload)), size)
	segment(ehdr+phdr, elf.PT_NOTE, off+uint64(len(payload)), 0, uint64(len(nb)), uint64(len(nb)))
	return append(append(img, payload...), nb...)
}

func entryNote(entry uint32) note {
	return note{"Xen", xenNotePhys32Entry, string(le.AppendUint32(nil, entry))}
}

func TestParsePVH(t *testing.T) {
	payload := bytes.Repeat([]byte{0x90}, 4096)
	good := pvhKernel(0x200000, payload, 0x8000, note{"GNU", 18, "none of Xen's"}, note{"Xen", xenNoteGuestOS, "FreeBSD\x00"},
		note{"Xen", xenNoteGuestVersion, "0x16eb30\x00"}, entryNote(0x200100))
	k, err := ParsePVH(bytes.NewReader(good))
	if err != nil {
		t.Fatal(err)
	}
	if !k.IsPVH() || k.Version != "FreeBSD-0x16eb30" || k.MinMemory() != 0x208000 || k.entry != 0x200100 {
		t.Errorf("parsed %+v", k)
	}
	if n := k.Size(); n < 4096 || n > len(good) {
		t.Errorf("Size is %d of an image of %d", n, len(good))
	}
	for name, img := range map[string][]byte{
		"no ELF file":                    []byte("not a kernel"),
		"a bzImage":                      fakeKernel(t, "6.18"),
		"no entry point":                 pvhKernel(0x200000, payload, 0x8000, note{"Xen", xenNoteGuestOS, "FreeBSD"}),
		"another's note":                 pvhKernel(0x200000, payload, 0x8000, note{"Foo", xenNotePhys32Entry, "\x00\x01\x20\x00"}),
		"an entry in no segment":         pvhKernel(0x200000, payload, 0x8000, entryNote(0x201000)),
		"a segment in low memory":        pvhKernel(0x1000, payload, 0x8000, entryNote(0x1100)),
		"a segment above 1 GiB":          pvhKernel(1<<30-0x1000, payload, 0x8000, entryNote(1<<30-0x1000)),
		"a segment that overflows":       pvhKernel(0x200000, payload, 1<<63, entryNote(0x200100)),
		"a file of more than its memory": pvhKernel(0x200000, payload, 0x800, entryNote(0x200100)),
		"a file cut short":               good[:100],
	} {
		if _, err := ParsePVH(bytes.NewReader(img)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	// A note that says it is longer than the rest is no note.
	xenNotes([]byte("\xff\xff\xff\xff\xff\xff\xff\xff\x12\x00\x00\x00Xen\x00"), func(uint32, []byte) { t.Error("a note out of bounds was read") })
}

func TestLoadPVH(t *testing.T) {
	payload := bytes.Repeat([]byte{0x90}, 4096)
	k, err := ParsePVH(bytes.NewReader(pvhKernel(0x200000, payload, 0x8000, entryNote(0x200100))))
	if err != nil {
		t.Fatal(err)
	}
	const low, high = 32 << 20, 1 << 30
	mem := make(flatMem, low)
	l, err := PlaceKernel(mem, low, k)
	if err != nil {
		t.Fatal(err)
	}
	l, err = LoadPlaced(mem, low, high, l, k, nil, "init_path=/init", []Device{{Name: "COM1", HID: "PNP0501", IOBase: 0x3f8, IOLen: 8, GSI: 4}}, []uint32{0, 1})
	if err != nil {
		t.Fatal(err)
	}
	if l.Entry != 0x200100 || l.StartInfo == 0 {
		t.Errorf("laid out as %+v", l)
	}
	if !bytes.Equal(mem[0x200000:0x201000], payload) || !bytes.Equal(mem[0x201000:0x208000], make([]byte, 0x7000)) {
		t.Error("the kernel is not where it belongs")
	}
	si := mem[l.StartInfo:]
	if le.Uint32(si) != pvhStartMagic || le.Uint32(si[4:]) != 1 || le.Uint64(si[16:]) != 0 {
		t.Errorf("hvm_start_info begins % x", si[:24])
	}
	if s := cString(mem[le.Uint64(si[24:]):][:64]); s != "init_path=/init" {
		t.Errorf("the command line is %q", s)
	}
	if rsdp := mem[le.Uint64(si[32:]):]; string(rsdp[:8]) != "RSD PTR " {
		t.Errorf("no RSDP: %q", rsdp[:8])
	}
	mm, n := mem[le.Uint64(si[40:]):], le.Uint32(si[48:])
	var ram uint64
	for i := range int(n) {
		if e := mm[i*24:]; le.Uint32(e[16:]) == 1 {
			ram += le.Uint64(e[8:])
		}
	}
	if n != 4 || ram != lowMemEnd+low-highMem+high {
		t.Errorf("a memory map of %d ranges, %d MiB of RAM", n, ram>>20)
	}
	// Memory kept from the kernel is said to be so.
	l.Reserved = 4 << 20
	if l, err = LoadPlaced(mem, low, high, l, k, nil, "", nil, []uint32{0}); err != nil {
		t.Fatal(err)
	}
	mm = mem[le.Uint64(mem[l.StartInfo:][40:]):]
	if at, size, kind := le.Uint64(mm[3*24:]), le.Uint64(mm[3*24+8:]), le.Uint32(mm[3*24+16:]); at != low-4<<20 || size != 4<<20 || kind != 2 {
		t.Errorf("4 MiB kept are %d MiB at %#x, of type %d", size>>20, at, kind)
	}
	if end := le.Uint64(mm[2*24:]) + le.Uint64(mm[2*24+8:]); end != low-4<<20 {
		t.Errorf("RAM below them ends at %#x", end)
	}
	if _, err := LoadPlaced(mem, low, high, l, k, [][]byte{{1}}, "", nil, []uint32{0}); err == nil {
		t.Error("an initramfs was taken")
	}
	if _, err := LoadPlaced(mem, low, high, l, k, nil, strings.Repeat("x", 5000), nil, []uint32{0}); err == nil {
		t.Error("a command line longer than FreeBSD's environment was taken")
	}
}
