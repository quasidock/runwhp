// Package imagecommit gives back what Windows charges a runwhp process for
// Go's FIPS 140-3 entropy buffer, which it never uses.
//
// Go keeps a 32 MiB scratch buffer for the CPU jitter entropy source of
// its FIPS 140-3 mode, crypto/internal/fips140/drbg's memory, in the BSS,
// expecting untouched pages to cost nothing. On Windows the BSS is part of
// the image's writable .data section, whose pages are copy-on-write, and
// Windows charges each of them to the commit of every process that maps
// the image, as it maps it: 32 MiB for every runwhp, a container's runwhp
// among them, whatever it does. Outside FIPS 140-3 mode, crypto/rand reads
// the system's generator, and nothing touches the buffer; making its pages
// read-only gives the charge back, but only early in the process's life:
// on the test machine, done 300 ms after its start it still did, and 600
// ms after it no longer did. runwhp's commands call Release first thing in
// main.
//
// The linker puts the buffer, the largest of the BSS's variables, at its
// end, which is the end of .data: Release finds it there, through the
// image's headers in memory, and the package's test checks the layout
// against the symbols of a program built as runwhp's are.
package imagecommit

import (
	"crypto/fips140"
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/windows"
)

// bufferSize is the size of Go's buffer, entropy.ScratchBuffer.
const bufferSize = 1 << 25

const pageSize = 4096

// Release makes the pages of Go's entropy buffer read-only, unless FIPS
// 140-3 mode is on, and returns how many bytes of commit it gave back: 0
// if the image is not laid out as Release expects, or Windows refuses.
func Release() uintptr {
	if fips140.Enabled() {
		return 0
	}
	var mod windows.Handle
	if err := windows.GetModuleHandleEx(0, nil, &mod); err != nil {
		return 0
	}
	start, end, ok := bufferPages(imageHeaders(&mod), uintptr(mod))
	if !ok {
		return 0
	}
	var old uint32
	if err := windows.VirtualProtect(start, end-start, windows.PAGE_READONLY, &old); err != nil {
		return 0
	}
	return end - start
}

// imageHeaders returns the first page of the image whose module handle,
// its base address, is *mod: its headers.
func imageHeaders(mod *windows.Handle) []byte {
	return unsafe.Slice(*(**byte)(unsafe.Pointer(mod)), pageSize)
}

// bufferPages finds, from the image's headers, the whole pages of the last
// bufferSize bytes of .data, if they lie past its initialised data, in the
// BSS.
func bufferPages(h []byte, base uintptr) (start, end uintptr, ok bool) {
	if len(h) < 0x40 || h[0] != 'M' || h[1] != 'Z' {
		return 0, 0, false
	}
	pe := int(binary.LittleEndian.Uint32(h[0x3c:]))
	if pe+24 > len(h) || string(h[pe:pe+4]) != "PE\x00\x00" {
		return 0, 0, false
	}
	sections := int(binary.LittleEndian.Uint16(h[pe+6:]))
	table := pe + 24 + int(binary.LittleEndian.Uint16(h[pe+20:]))
	for i := range sections {
		s := table + 40*i
		if s+40 > len(h) {
			return 0, 0, false
		}
		if string(h[s:s+8]) != ".data\x00\x00\x00" {
			continue
		}
		virtualSize := uintptr(binary.LittleEndian.Uint32(h[s+8:]))
		addr := uintptr(binary.LittleEndian.Uint32(h[s+12:]))
		raw := uintptr(binary.LittleEndian.Uint32(h[s+16:]))
		if virtualSize < raw+bufferSize {
			return 0, 0, false
		}
		bufEnd := base + addr + virtualSize
		start = (bufEnd - bufferSize + pageSize - 1) &^ (pageSize - 1)
		end = bufEnd &^ (pageSize - 1)
		return start, end, true
	}
	return 0, 0, false
}
