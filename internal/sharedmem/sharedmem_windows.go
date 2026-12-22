//go:build windows

// Package sharedmem is memory that processes, and a guest one of them
// runs, can all read and write.
package sharedmem

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/whp"
)

// Memory is memory that this process, a guest it runs, and other
// processes given its handle can all read and write. It belongs to no
// file: its pages are the page file's, and take nothing until committed.
type Memory struct {
	section windows.Handle
	view    uintptr
	size    uint64

	mu     sync.Mutex // held as the handle is given, and closed
	closed bool
}

const (
	secReserve = 0x4000000
	// Align is what shared memory's size is a multiple of: Linux
	// gives persistent memory page structures only in whole sections.
	Align = 2 << 20
)

// New makes size bytes of shared memory, none of it committed.
func New(size uint64) (*Memory, error) {
	if size == 0 || size%Align != 0 {
		return nil, fmt.Errorf("shared memory of %#x bytes is not a multiple of %#x", size, Align)
	}
	h, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|secReserve, uint32(size>>32), uint32(size), nil)
	if err != nil {
		return nil, fmt.Errorf("making shared memory: %w", err)
	}
	m, err := Open(h, 0, size)
	if err != nil {
		windows.CloseHandle(h)
	}
	return m, err
}

// Open maps size bytes at off of the shared memory whose handle
// is h, a handle of this process's own, which it owns from then on.
// off is a multiple of 64 KiB, the granularity of Windows's views.
func Open(h windows.Handle, off, size uint64) (*Memory, error) {
	view, err := windows.MapViewOfFile(h, windows.FILE_MAP_READ|windows.FILE_MAP_WRITE, uint32(off>>32), uint32(off), uintptr(size))
	if err != nil {
		return nil, fmt.Errorf("mapping shared memory: %w", err)
	}
	return &Memory{section: h, view: view, size: size}, nil
}

// View is where the memory is mapped in this process.
func (m *Memory) View() uintptr { return m.view }

// ErrClosed means the memory was closed.
var ErrClosed = errors.New("the shared memory is closed")

// Give makes a handle to the memory for process, a handle to it that may
// duplicate handles into it, and returns it: that process is to open the
// memory with it, or close it.
func (m *Memory) Give(process windows.Handle) (windows.Handle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, ErrClosed
	}
	var h windows.Handle
	err := windows.DuplicateHandle(windows.CurrentProcess(), m.section, process, &h, 0, false, windows.DUPLICATE_SAME_ACCESS)
	return h, err
}

// Size is how many bytes of it this process has mapped.
func (m *Memory) Size() uint64 { return m.size }

// Bytes is the n bytes at off, which it commits.
func (m *Memory) Bytes(off, n uint64) ([]byte, error) {
	if off > m.size || n > m.size-off {
		return nil, fmt.Errorf("%#x bytes at %#x are not within shared memory of %#x", n, off, m.size)
	}
	if n == 0 {
		return nil, nil
	}
	if err := whp.CommitMemory(m.view+uintptr(off), n); err != nil {
		return nil, err
	}
	return unsafe.Slice((*byte)(viewPointer(m.view+uintptr(off))), int(n)), nil
}

// viewPointer is the pointer to addr, in a view and so outside Go's heap.
func viewPointer(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

// Close unmaps the memory and closes its handle. Nothing Bytes returned may
// be used after it.
func (m *Memory) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	return errors.Join(windows.UnmapViewOfFile(m.view), windows.CloseHandle(m.section))
}
