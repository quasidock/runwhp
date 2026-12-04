package boot

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"io"
)

// ErrNotLZ4 says a bzImage's payload is compressed with something other
// than LZ4, which Decompress does not decompress.
var ErrNotLZ4 = errors.New("the kernel's payload is not compressed with LZ4")

// segment is a part of vmlinux to load at a guest physical address: size
// bytes at off in the file.
type segment struct {
	addr, off, size uint64
}

// Decompress returns the vmlinux the bzImage's payload holds, an ELF file,
// for UseVmlinux: decompressing it on the host once spares every boot the
// decompressor, which runs in the guest before the kernel.
func (k *Kernel) Decompress() ([]byte, error) {
	if k.payload == nil {
		return nil, errors.New("only the kernel's setup was read")
	}
	off, n := uint64(le.Uint32(k.image[0x248:])), uint64(le.Uint32(k.image[0x24c:]))
	if off+n > uint64(len(k.payload)) || n < 8 {
		return nil, fmt.Errorf("the kernel's payload (%d bytes at %#x) is out of its image", n, off)
	}
	data := k.payload[off : off+n]
	if le.Uint32(data) != lz4LegacyMagic {
		return nil, ErrNotLZ4
	}
	// The build appends the decompressed size.
	size := le.Uint32(data[len(data)-4:])
	if uint64(size) > uint64(k.initSize) {
		return nil, fmt.Errorf("the kernel's payload says it decompresses to %d bytes, more than its %d", size, k.initSize)
	}
	return unlz4Legacy(data[:len(data)-4], int(size))
}

// UseVmlinux has the guest boot vmlinux, as Decompress returned it, at its
// own 64-bit entry point, not the bzImage's decompressor. PlaceKernel reads
// its segments from r straight into guest memory, at their physical
// addresses: it must be the kernel the bzImage was built from, which is not
// relocated.
func (k *Kernel) UseVmlinux(r io.ReaderAt) error {
	f, err := elf.NewFile(r)
	if err != nil {
		return fmt.Errorf("vmlinux: %w", err)
	}
	if f.Class != elf.ELFCLASS64 || f.Machine != elf.EM_X86_64 {
		return errors.New("vmlinux is not an x86-64 kernel")
	}
	end := k.prefAddress + uint64(k.initSize)
	var segs []segment
	entryIn := false
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD {
			continue
		}
		if p.Paddr < k.prefAddress || p.Paddr+p.Memsz > end || p.Filesz > p.Memsz {
			return fmt.Errorf("vmlinux's segment at %#x (%d bytes) is not within the kernel's %#x to %#x", p.Paddr, p.Memsz, k.prefAddress, end)
		}
		segs = append(segs, segment{addr: p.Paddr, off: p.Off, size: p.Filesz})
		entryIn = entryIn || f.Entry >= p.Paddr && f.Entry < p.Paddr+p.Filesz
	}
	if !entryIn {
		return fmt.Errorf("vmlinux's entry point %#x is in none of its segments", f.Entry)
	}
	k.vmlinux, k.segments, k.entry = r, segs, f.Entry
	return nil
}

// UseVmlinuxBytes is UseVmlinux for a vmlinux in memory.
func (k *Kernel) UseVmlinuxBytes(vmlinux []byte) error {
	return k.UseVmlinux(bytes.NewReader(vmlinux))
}

// placeVmlinux reads vmlinux's segments into guest memory.
func (k *Kernel) placeVmlinux(mem Memory) error {
	for _, s := range k.segments {
		b, err := region(mem, s.addr, s.size)
		if err != nil {
			return err
		}
		if _, err := k.vmlinux.ReadAt(b, int64(s.off)); err != nil {
			return fmt.Errorf("reading vmlinux: %w", err)
		}
	}
	return nil
}
