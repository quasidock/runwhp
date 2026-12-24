package boot

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"strings"
)

// PVH is Xen's way to start a kernel directly, which FreeBSD's stock kernel
// takes: an ELF file whose note names a 32-bit entry point, entered with
// paging off and EBX at an hvm_start_info, which says where the command
// line, the memory map and ACPI's tables are.

// The Xen ELF notes ParsePVH reads (xen/include/public/elfnote.h).
const (
	xenNoteGuestOS      = 6
	xenNoteGuestVersion = 7
	xenNotePhys32Entry  = 18
)

const (
	pvhStartMagic = 0x336ec578 // XEN_HVM_START_MAGIC_VALUE
	pvhStartInfo  = ZeroPage
	pvhMemmap     = ZeroPage + 0x100
	// pvhMaxEnd is how far FreeBSD's entry point maps memory: what it is
	// started with has to lie below.
	pvhMaxEnd = 1 << 30
	// maxNotes bounds what is read of a note segment.
	maxNotes = 1 << 20
)

// The boot processor's state at a PVH kernel's entry point: 32-bit
// protected mode, flat, with paging off.
const (
	PVHAttrCode = 0xc09b // G=1, D=1, L=0, P=1, S=1, exec/read/accessed
	PVHAttrData = 0xc093
	PVHCR0      = 0x00000011 // ET, PE
)

// IsPVH reports whether the kernel starts by PVH.
func (k *Kernel) IsPVH() bool { return k.pvh }

// ParsePVH reads an x86-64 ELF kernel that starts by PVH. PlaceKernel reads
// its segments from r, so r must stay open until then.
func ParsePVH(r io.ReaderAt) (*Kernel, error) {
	f, err := elf.NewFile(r)
	if err != nil {
		return nil, fmt.Errorf("not an ELF kernel: %w", err)
	}
	if f.Class != elf.ELFCLASS64 || f.Machine != elf.EM_X86_64 {
		return nil, errors.New("not an x86-64 kernel")
	}
	k := &Kernel{pvh: true, vmlinux: r, prefAddress: highMem, cmdlineMax: 4095}
	end := uint64(0)
	var osName, osVersion string
	entry := uint32(0)
	for _, p := range f.Progs {
		switch p.Type {
		case elf.PT_LOAD:
			if p.Memsz == 0 {
				continue
			}
			if p.Filesz > p.Memsz || p.Paddr < highMem || p.Memsz > pvhMaxEnd || p.Paddr > pvhMaxEnd-p.Memsz {
				return nil, fmt.Errorf("the kernel's segment at %#x (%d bytes) is not within 1 MiB to 1 GiB", p.Paddr, p.Memsz)
			}
			k.segments = append(k.segments, segment{addr: p.Paddr, off: p.Off, size: p.Filesz})
			end = max(end, p.Paddr+p.Memsz)
			k.size = max(k.size, int(p.Off+p.Filesz))
		case elf.PT_NOTE:
			if p.Filesz > maxNotes {
				return nil, fmt.Errorf("the kernel's notes are %d bytes", p.Filesz)
			}
			notes := make([]byte, p.Filesz)
			if _, err := p.ReadAt(notes, 0); err != nil {
				return nil, fmt.Errorf("reading the kernel's notes: %w", err)
			}
			xenNotes(notes, func(kind uint32, desc []byte) {
				switch kind {
				case xenNoteGuestOS:
					osName = cString(desc)
				case xenNoteGuestVersion:
					osVersion = cString(desc)
				case xenNotePhys32Entry:
					if len(desc) >= 4 {
						entry = le.Uint32(desc)
					}
				}
			})
		}
	}
	if entry == 0 {
		return nil, errors.New("the kernel has no PVH entry point")
	}
	in := false
	for _, s := range k.segments {
		in = in || uint64(entry) >= s.addr && uint64(entry) < s.addr+s.size
	}
	if !in {
		return nil, fmt.Errorf("the kernel's PVH entry point %#x is in none of its segments", entry)
	}
	k.entry, k.initSize = uint64(entry), uint32(end-k.prefAddress)
	k.Version = strings.TrimPrefix(osName+"-"+osVersion, "-")
	return k, nil
}

// xenNotes calls f for each of Xen's notes in a note segment.
func xenNotes(notes []byte, f func(kind uint32, desc []byte)) {
	for len(notes) >= 12 {
		namesz, descsz, kind := uint64(le.Uint32(notes)), uint64(le.Uint32(notes[4:])), le.Uint32(notes[8:])
		notes = notes[12:]
		name, desc := (namesz+3)&^3, (descsz+3)&^3
		if name+desc > uint64(len(notes)) {
			return
		}
		if cString(notes[:namesz]) == "Xen" {
			f(kind, notes[name:name+descsz])
		}
		notes = notes[name+desc:]
	}
}

func cString(b []byte) string {
	b, _, _ = bytes.Cut(b, []byte{0})
	return string(b)
}

// loadPVH writes what a PVH kernel is started with, but for the kernel
// itself, into the guest's first MiB.
func loadPVH(first []byte, low, high uint64, l Layout, k *Kernel, cmdline string, devices []Device, apicIDs []uint32) (Layout, error) {
	if len(cmdline) > int(k.cmdlineMax) || cmdlineAddr+len(cmdline)+1 > lowMemEnd {
		return l, fmt.Errorf("kernel command line too long (%d bytes)", len(cmdline))
	}
	copy(first[cmdlineAddr:], cmdline)
	first[cmdlineAddr+len(cmdline)] = 0
	rsdp, err := writeACPI(first[acpiAddr:acpiEnd], acpiAddr, devices, apicIDs)
	if err != nil {
		return l, err
	}

	// hvm_memmap_table_entry: address, size, type, reserved.
	entries := memoryMap(low, high, l.Reserved)
	mm := first[pvhMemmap:]
	for i, e := range entries {
		le.PutUint64(mm[i*24:], e.addr)
		le.PutUint64(mm[i*24+8:], e.size)
		le.PutUint32(mm[i*24+16:], e.kind)
		le.PutUint32(mm[i*24+20:], 0)
	}

	// hvm_start_info, version 1: the one with a memory map.
	si := first[pvhStartInfo : pvhStartInfo+56]
	clear(si)
	le.PutUint32(si[0:], pvhStartMagic)
	le.PutUint32(si[4:], 1)
	le.PutUint64(si[24:], cmdlineAddr)
	le.PutUint64(si[32:], rsdp)
	le.PutUint64(si[40:], pvhMemmap)
	le.PutUint32(si[48:], uint32(len(entries)))
	l.StartInfo = pvhStartInfo
	return l, nil
}
