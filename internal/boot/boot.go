// Package boot lays out a guest for direct Linux boot: the 64-bit boot
// protocol, identity page tables, hardware-reduced ACPI tables and a newc
// initramfs; or for a kernel that starts by PVH, as FreeBSD's does. It only
// writes bytes into guest memory it is handed, so it builds and tests on any
// operating system.
package boot

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
)

var le = binary.LittleEndian

// Guest physical layout. Everything below 1 MiB except the tables is free RAM.
const (
	GDTAddr     = 0x1000
	ZeroPage    = 0x7000
	PML4Addr    = 0x9000 // PML4, PDPT, then four page directories
	cmdlineAddr = 0x20000
	lowMemEnd   = 0x9fc00
	acpiAddr    = 0xe0000
	acpiEnd     = 0x100000
	highMem     = 0x100000

	// ECAMBase is where the configuration space of PCI bus 0 lies, 4 KiB
	// for each of its 256 functions.
	ECAMBase = 0xe0000000
	ECAMSize = 1 << 20

	IOAPICBase = 0xfec00000
	LAPICBase  = 0xfee00000
	// IOAPICID is the I/O APIC's ID, which the MADT gives and its register
	// must read as.
	IOAPICID = 1

	// HighMemoryBase is where guest RAM resumes above the 32-bit hole that
	// holds the devices.
	HighMemoryBase = 1 << 32
)

// Memory is guest RAM as Load writes it. Slice returns the n bytes at guest
// physical address addr, or false if they are not all RAM.
type Memory interface {
	Slice(addr, n uint64) ([]byte, bool)
}

// Segment selectors and attributes (G | D/L | P | S | type) the boot protocol
// expects: __BOOT_CS and __BOOT_DS.
const (
	SelCode    = 0x10
	SelData    = 0x18
	AttrCode64 = 0xa09b
	AttrData   = 0xc093
)

// Kernel is a parsed bzImage, or a kernel that starts by PVH.
type Kernel struct {
	// Version is the first word of the image's version string, which is
	// what uname -r reports in the guest; of a PVH kernel, the system and
	// version its notes name.
	Version  string
	Protocol uint16

	image       []byte
	payload     []byte
	prefAddress uint64
	initSize    uint32
	cmdlineMax  uint32
	initrdMax   uint32
	size        int
	// pvh says the kernel starts by PVH: it is all in vmlinux.
	pvh bool
	// vmlinux, its segments and its entry point, if set, are what the
	// guest boots instead of the decompressor.
	vmlinux  io.ReaderAt
	segments []segment
	entry    uint64
}

// Size is the bzImage's size in bytes, as its setup header gives it, or a
// PVH kernel's, as far as it is loaded.
func (k *Kernel) Size() int { return k.size }

// SetupSize is how many bytes at the start of a bzImage hold its setup
// header and version string, which is all ParseSetup needs: it reads at
// most so many.
const SetupSize = 64 << 10

// ParseKernel validates a bzImage and reads its setup header.
func ParseKernel(image []byte) (*Kernel, error) {
	k, err := ParseSetup(image)
	if err != nil {
		return nil, err
	}
	setup := len(k.image)
	if setup >= len(image) {
		return nil, fmt.Errorf("bzImage is truncated")
	}
	k.image, k.payload = image, image[setup:]
	return k, nil
}

// ParseSetup reads a bzImage's setup header from what precedes its payload,
// the first SetupSize bytes of it or fewer. The guest cannot boot the
// Kernel it returns but through UseVmlinux.
func ParseSetup(image []byte) (*Kernel, error) {
	if len(image) < 0x268 || le.Uint16(image[0x1fe:]) != 0xaa55 || string(image[0x202:0x206]) != "HdrS" {
		return nil, fmt.Errorf("not a bzImage (missing boot signature)")
	}
	k := &Kernel{Protocol: le.Uint16(image[0x206:])}
	if k.Protocol < 0x020c || le.Uint16(image[0x236:])&1 == 0 {
		return nil, fmt.Errorf("kernel has no 64-bit entry point (boot protocol %#x)", k.Protocol)
	}
	setupSects := int(image[0x1f1])
	if setupSects == 0 {
		setupSects = 4
	}
	setup := (setupSects + 1) * 512
	if setup > len(image) {
		return nil, fmt.Errorf("bzImage is truncated")
	}
	k.image = image[:setup]
	k.size = setup + 16*int(le.Uint32(image[0x1f4:])) // syssize, in paragraphs
	k.prefAddress = le.Uint64(image[0x258:])
	k.initSize = le.Uint32(image[0x260:])
	k.cmdlineMax = le.Uint32(image[0x238:])
	k.initrdMax = le.Uint32(image[0x22c:])
	if off := int(le.Uint16(image[0x20e:])); off != 0 && off+0x200 < setup {
		s := image[off+0x200 : setup]
		if i := bytes.IndexByte(s, 0); i >= 0 {
			s = s[:i]
		}
		if f := strings.Fields(string(s)); len(f) > 0 {
			k.Version = f[0]
		}
	}
	return k, nil
}

// MinMemory is the smallest guest RAM the kernel can decompress into.
func (k *Kernel) MinMemory() uint64 { return k.prefAddress + uint64(k.initSize) }

// Layout records where Load placed things.
type Layout struct {
	Entry    uint64
	KernelAt uint64
	InitSize uint32
	InitrdAt uint64
	// StartInfo is where a PVH kernel's hvm_start_info is; 0 for Linux.
	StartInfo uint64
	// Reserved is how many bytes at the end of low RAM the memory map keeps
	// from the kernel, which LoadPlaced is told.
	Reserved uint64
}

// Load places the kernel, an optional initramfs, the command line,
// boot_params, page tables, a GDT and the ACPI tables into guest memory. The
// guest has low bytes of RAM from address 0 and high bytes more from
// HighMemoryBase; everything Load writes goes in low RAM. apicIDs are the
// local APIC ids of the guest's processors, the boot processor first.
func Load(mem Memory, low, high uint64, k *Kernel, initrd []byte, cmdline string, devices []Device, apicIDs []uint32) (Layout, error) {
	l, err := PlaceKernel(mem, low, k)
	if err != nil {
		return l, err
	}
	return LoadPlaced(mem, low, high, l, k, [][]byte{initrd}, cmdline, devices, apicIDs)
}

func region(mem Memory, addr, n uint64) ([]byte, error) {
	b, ok := mem.Slice(addr, n)
	if !ok {
		return nil, fmt.Errorf("guest memory at %#x (%d bytes) is not RAM", addr, n)
	}
	return b, nil
}

// PlaceKernel copies the kernel's protected-mode code into guest memory,
// the larger part of what Load writes, which needs to know nothing of the
// guest but its RAM: a caller can do it early, and LoadPlaced the rest.
func PlaceKernel(mem Memory, low uint64, k *Kernel) (Layout, error) {
	var l Layout
	l.KernelAt, l.InitSize = k.prefAddress, k.initSize
	if l.KernelAt+uint64(l.InitSize) > low || uint64(len(k.payload)) > uint64(l.InitSize) {
		return l, fmt.Errorf("kernel needs %d MiB at %#x; guest has %d MiB", l.InitSize>>20, l.KernelAt, low>>20)
	}
	if k.segments != nil {
		if err := k.placeVmlinux(mem); err != nil {
			return l, err
		}
		l.Entry = k.entry // vmlinux's startup_64
		return l, nil
	}
	if k.payload == nil {
		return l, fmt.Errorf("only the kernel's setup was read")
	}
	payload, err := region(mem, l.KernelAt, uint64(len(k.payload)))
	if err != nil {
		return l, err
	}
	copy(payload, k.payload)
	l.Entry = l.KernelAt + 0x200 // the decompressor's startup_64
	return l, nil
}

// InitrdSize is the size of an initramfs in parts.
func InitrdSize(initrd [][]byte) uint64 {
	var n uint64
	for _, part := range initrd {
		n += uint64(len(part))
	}
	return n
}

// LoadPlaced does what Load does but for what PlaceKernel did, which
// returned l. The initramfs is the parts of initrd, one after another, as
// Linux takes several archives.
func LoadPlaced(mem Memory, low, high uint64, l Layout, k *Kernel, initrd [][]byte, cmdline string, devices []Device, apicIDs []uint32) (Layout, error) {
	region := func(addr, n uint64) ([]byte, error) { return region(mem, addr, n) }
	// The first MiB holds the tables, boot_params and the command line.
	first, err := region(0, highMem)
	if err != nil {
		return l, err
	}
	if k.pvh {
		if InitrdSize(initrd) > 0 {
			return l, fmt.Errorf("a kernel that starts by PVH takes no initramfs")
		}
		return loadPVH(first, low, high, l, k, cmdline, devices, apicIDs)
	}

	// boot_params: copy the setup header, then fill in loader fields.
	zp := first[ZeroPage : ZeroPage+0x1000]
	clear(zp)
	hdrEnd := 0x202 + int(k.image[0x201])
	copy(zp[0x1f1:hdrEnd], k.image[0x1f1:hdrEnd])
	zp[0x210] = 0xff  // type_of_loader: undefined
	zp[0x211] |= 0x01 // loadflags: LOADED_HIGH
	if len(cmdline)+1 > int(k.cmdlineMax) || cmdlineAddr+len(cmdline)+1 > lowMemEnd {
		return l, fmt.Errorf("kernel command line too long (%d bytes)", len(cmdline))
	}
	copy(first[cmdlineAddr:], cmdline)
	first[cmdlineAddr+len(cmdline)] = 0
	le.PutUint32(zp[0x228:], cmdlineAddr)

	if size := InitrdSize(initrd); size > 0 {
		top := min(low, uint64(k.initrdMax)+1)
		if size > top {
			return l, fmt.Errorf("initramfs (%d MiB) does not fit in guest memory", size>>20)
		}
		l.InitrdAt = (top - size) &^ 0xfff
		if l.InitrdAt < l.KernelAt+uint64(l.InitSize) {
			return l, fmt.Errorf("initramfs (%d MiB) does not fit above the kernel", size>>20)
		}
		dst, err := region(l.InitrdAt, size)
		if err != nil {
			return l, err
		}
		for _, part := range initrd {
			dst = dst[copy(dst, part):]
		}
		le.PutUint32(zp[0x218:], uint32(l.InitrdAt))
		le.PutUint32(zp[0x21c:], uint32(size))
	}

	// e820 memory map.
	entries := memoryMap(low, high, l.Reserved)
	for i, e := range entries {
		p := zp[0x2d0+i*20:]
		le.PutUint64(p[0:], e.addr)
		le.PutUint64(p[8:], e.size)
		le.PutUint32(p[16:], e.kind)
	}
	zp[0x1e8] = byte(len(entries))

	rsdp, err := writeACPI(first[acpiAddr:acpiEnd], acpiAddr, devices, apicIDs)
	if err != nil {
		return l, err
	}
	le.PutUint64(zp[0x70:], rsdp) // acpi_rsdp_addr

	// Identity-map the first 4 GiB with 2 MiB pages: enough for the
	// kernel, boot_params and the command line, which is all the boot
	// protocol asks; the kernel builds its own tables for the rest.
	const present, writable, huge = 1, 2, 0x80
	pdpt, pd := uint64(PML4Addr+0x1000), uint64(PML4Addr+0x2000)
	le.PutUint64(first[PML4Addr:], pdpt|present|writable)
	for i := uint64(0); i < 4; i++ {
		le.PutUint64(first[pdpt+i*8:], (pd+i*0x1000)|present|writable)
		for j := uint64(0); j < 512; j++ {
			le.PutUint64(first[pd+i*0x1000+j*8:], (i<<30|j<<21)|present|writable|huge)
		}
	}

	// GDT: null, null, __BOOT_CS (0x10), __BOOT_DS (0x18).
	le.PutUint64(first[GDTAddr+SelCode:], 0x00af9b000000ffff)
	le.PutUint64(first[GDTAddr+SelData:], 0x00cf93000000ffff)
	return l, nil
}

// memoryRange is a range of the guest's memory map, of a type e820 and PVH
// give the same numbers.
type memoryRange struct {
	addr, size uint64
	kind       uint32
}

// memoryMap is the memory of a guest with low bytes of RAM from address 0,
// the last kept of which are not its kernel's, and high bytes more from
// HighMemoryBase.
func memoryMap(low, high, kept uint64) []memoryRange {
	const ram, reserved = 1, 2
	m := []memoryRange{
		{0, lowMemEnd, ram},
		{lowMemEnd, highMem - lowMemEnd, reserved},
		{highMem, low - kept - highMem, ram},
	}
	if kept > 0 {
		m = append(m, memoryRange{low - kept, kept, reserved})
	}
	if high > 0 {
		m = append(m, memoryRange{HighMemoryBase, high, ram})
	}
	return m
}

// Control register values for the 64-bit entry point.
const (
	CR0  = 0x80050033 // PG WP NE ET MP PE
	CR4  = 0x20       // PAE
	EFER = 0x500      // LME | LMA
)
