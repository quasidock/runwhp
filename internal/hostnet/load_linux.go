//go:build linux

package hostnet

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// bpf(2) commands and map types.
const (
	cmdMapCreate     = 0
	cmdMapLookupElem = 1
	cmdMapGetNextKey = 4
	cmdProgLoad      = 5
	cmdProgAttach    = 8

	mapHash    = 1
	mapRingbuf = 27

	fNoPrealloc = 1 // BPF_F_NO_PREALLOC
	fAllowMulti = 2 // BPF_F_ALLOW_MULTI
)

// Map sizes: listeners kept at most, redirected sockets remembered at most,
// and the ring's bytes, each wake-up taking 16 of them. The maps' entries
// are allocated as they are added, so a guest pays for those it uses.
const (
	maxSockets    = 4096
	maxRedirected = 65536
	maxAuto       = 65536
	ringSize      = 64 << 10
)

func bpf(cmd int, attr unsafe.Pointer, size uintptr) (int, error) {
	r, _, e := unix.Syscall(unix.SYS_BPF, uintptr(cmd), uintptr(attr), size)
	if e != 0 {
		return 0, e
	}
	return int(r), nil
}

type mapCreateAttr struct {
	mapType, keySize, valueSize, maxEntries, mapFlags uint32
}

func createMap(typ, key, value, entries uint32) (int, error) {
	a := mapCreateAttr{mapType: typ, keySize: key, valueSize: value, maxEntries: entries}
	if typ == mapHash {
		a.mapFlags = fNoPrealloc
	}
	fd, err := bpf(cmdMapCreate, unsafe.Pointer(&a), unsafe.Sizeof(a))
	if err != nil {
		return -1, fmt.Errorf("creating a BPF map of type %d: %w", typ, err)
	}
	return fd, nil
}

type progLoadAttr struct {
	progType, insnCnt        uint32
	insns, license           uint64
	logLevel, logSize        uint32
	logBuf                   uint64
	kernVersion, progFlags   uint32
	progName                 [16]byte
	progIfindex, expectedAtt uint32
}

var license = []byte("MIT\x00")

func loadProgram(p Program) (int, error) {
	load := func(logBuf []byte) (int, error) {
		a := progLoadAttr{
			progType:    p.Type,
			insnCnt:     uint32(len(p.Code) / 8),
			insns:       uint64(uintptr(unsafe.Pointer(&p.Code[0]))),
			license:     uint64(uintptr(unsafe.Pointer(&license[0]))),
			expectedAtt: p.ExpectedAttach,
		}
		copy(a.progName[:15], p.Name)
		if logBuf != nil {
			a.logLevel, a.logSize = 1, uint32(len(logBuf))
			a.logBuf = uint64(uintptr(unsafe.Pointer(&logBuf[0])))
		}
		// The verifier gives up with EAGAIN when a signal is pending, as
		// Go's runtime sends SIGURG to preempt, the more often the more
		// CPUs are busy; libbpf and cilium/ebpf try again too.
		var fd int
		var err error
		for deadline := time.Now().Add(2 * time.Second); ; {
			fd, err = bpf(cmdProgLoad, unsafe.Pointer(&a), unsafe.Sizeof(a))
			if err != unix.EAGAIN && err != unix.EINTR || time.Now().After(deadline) {
				break
			}
		}
		runtime.KeepAlive(p.Code)
		runtime.KeepAlive(logBuf)
		return fd, err
	}
	fd, err := load(nil)
	if err == nil {
		return fd, nil
	}
	// Again with the verifier's log, to say why.
	log := make([]byte, 256<<10)
	if fd, err2 := load(log); err2 == nil {
		return fd, nil // it failed once, not again
	}
	text := strings.TrimRight(string(log[:max(0, strings.IndexByte(string(log), 0))]), "\n")
	if lines := strings.Split(text, "\n"); len(lines) > 12 {
		text = strings.Join(lines[len(lines)-12:], "\n")
	}
	return -1, fmt.Errorf("loading BPF program %s: %w:\n%s", p.Name, err, text)
}

type progAttachAttr struct {
	targetFD, attachBPFFD, attachType, attachFlags uint32
}

func attach(cgroup, prog int, typ uint32) error {
	a := progAttachAttr{targetFD: uint32(cgroup), attachBPFFD: uint32(prog), attachType: typ, attachFlags: fAllowMulti}
	_, err := bpf(cmdProgAttach, unsafe.Pointer(&a), unsafe.Sizeof(a))
	return err
}

// Loaded are the programs, loaded, and their maps.
type Loaded struct {
	maps  Maps
	fds   []int
	progs []loadedProgram
	ring  *ring
}

type loadedProgram struct {
	name   string
	fd     int
	attach uint32
}

// Prepare creates the maps, and loads the programs, attached nowhere yet:
// with track those that keep the listening sockets, with redirect those
// that send loopback traffic to the gateway.
func Prepare(p Params, track, redirect bool) (_ *Loaded, err error) {
	l := &Loaded{maps: Maps{Sockets: -1, Redirected: -1, Ring: -1, Auto: -1}}
	defer func() {
		if err != nil {
			l.Close()
		}
	}()
	if l.maps.Sockets, err = createMap(mapHash, socketKeySize, socketValueSize, maxSockets); err != nil {
		return nil, err
	}
	l.fds = append(l.fds, l.maps.Sockets)
	if l.maps.Redirected, err = createMap(mapHash, redirKeySize, redirValueSize, maxRedirected); err != nil {
		return nil, err
	}
	l.fds = append(l.fds, l.maps.Redirected)
	if l.maps.Ring, err = createMap(mapRingbuf, 0, 0, ringSize); err != nil {
		return nil, err
	}
	l.fds = append(l.fds, l.maps.Ring)
	if l.maps.Auto, err = createMap(mapHash, autoKeySize, autoValueSize, maxAuto); err != nil {
		return nil, err
	}
	l.fds = append(l.fds, l.maps.Auto)
	if track {
		if l.ring, err = openRing(l.maps.Ring, ringSize); err != nil {
			return nil, err
		}
	}
	progs, err := Programs(l.maps, p, track, redirect)
	if err != nil {
		return nil, err
	}
	for _, pr := range progs {
		fd, err := loadProgram(pr)
		if err != nil {
			return nil, err
		}
		l.fds = append(l.fds, fd)
		l.progs = append(l.progs, loadedProgram{pr.Name, fd, pr.Attach})
	}
	return l, nil
}

// Attach attaches the programs to the cgroup at path: every process in it
// and below it is covered, those already there included.
func (l *Loaded) Attach(path string) error {
	cg, err := OpenCgroup(path)
	if err != nil {
		return err
	}
	defer unix.Close(cg)
	return l.AttachFD(cg, path)
}

// OpenCgroup opens the cgroup at path, for AttachFD.
func OpenCgroup(path string) (int, error) {
	cg, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return cg, nil
}

// AttachFD attaches the programs to the cgroup open as cg, which errors
// call name.
func (l *Loaded) AttachFD(cg int, name string) error {
	for _, pr := range l.progs {
		if err := attach(cg, pr.fd, pr.attach); err != nil {
			return fmt.Errorf("attaching BPF program %s to %s: %w", pr.name, name, err)
		}
	}
	return nil
}

// Load is Prepare and Attach.
func Load(path string, p Params, track, redirect bool) (*Loaded, error) {
	l, err := Prepare(p, track, redirect)
	if err != nil {
		return nil, err
	}
	if err := l.Attach(path); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Close closes the maps and programs' descriptors; the programs stay
// attached to the cgroup, which holds them, until it goes.
func (l *Loaded) Close() {
	if l.ring != nil {
		l.ring.close()
	}
	for _, fd := range l.fds {
		unix.Close(fd)
	}
	l.fds = nil
}

// Wait blocks until the listening sockets may have changed.
func (l *Loaded) Wait() error {
	if l.ring == nil {
		return errors.New("hostnet: not tracking sockets")
	}
	return l.ring.wait()
}

type mapElemAttr struct {
	mapFD uint32
	_     uint32
	key   uint64
	value uint64
	flags uint64
}

// Sockets lists the listening sockets.
func (l *Loaded) Sockets() ([]Socket, error) {
	var out []Socket
	var key, next [socketKeySize]byte
	var value [socketValueSize]byte
	first := true
	for range maxSockets + 1 {
		a := mapElemAttr{mapFD: uint32(l.maps.Sockets), value: uint64(uintptr(unsafe.Pointer(&next[0])))}
		if !first {
			a.key = uint64(uintptr(unsafe.Pointer(&key[0])))
		}
		if _, err := bpf(cmdMapGetNextKey, unsafe.Pointer(&a), unsafe.Sizeof(a)); err != nil {
			if errors.Is(err, unix.ENOENT) {
				return out, nil
			}
			return nil, fmt.Errorf("listing the listening sockets: %w", err)
		}
		first, key = false, next
		g := mapElemAttr{mapFD: uint32(l.maps.Sockets), key: uint64(uintptr(unsafe.Pointer(&key[0]))), value: uint64(uintptr(unsafe.Pointer(&value[0])))}
		if _, err := bpf(cmdMapLookupElem, unsafe.Pointer(&g), unsafe.Sizeof(g)); err != nil {
			continue // released meanwhile
		}
		if s, ok := parseSocketValue(value[:]); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// ring reads a BPF ring buffer: its records only wake the reader.
type ring struct {
	fd, epfd int
	cons     []byte // the consumer's page, read-write
	prod     []byte // the producer's page and the data, twice over
	mask     uint64
}

func openRing(fd, size int) (*ring, error) {
	page := os.Getpagesize()
	cons, err := unix.Mmap(fd, 0, page, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mapping the BPF ring: %w", err)
	}
	prod, err := unix.Mmap(fd, int64(page), page+2*size, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		unix.Munmap(cons)
		return nil, fmt.Errorf("mapping the BPF ring: %w", err)
	}
	epfd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		unix.Munmap(cons)
		unix.Munmap(prod)
		return nil, err
	}
	if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, fd, &unix.EpollEvent{Events: unix.EPOLLIN, Fd: int32(fd)}); err != nil {
		unix.Close(epfd)
		unix.Munmap(cons)
		unix.Munmap(prod)
		return nil, err
	}
	return &ring{fd: fd, epfd: epfd, cons: cons, prod: prod, mask: uint64(size - 1)}, nil
}

func (r *ring) close() {
	unix.Close(r.epfd)
	unix.Munmap(r.cons)
	unix.Munmap(r.prod)
}

const (
	ringBusy    = 1 << 31
	ringDiscard = 1 << 30
	ringHeader  = 8
)

// wait waits for records, and consumes those there are.
func (r *ring) wait() error {
	consPos := (*uint64)(unsafe.Pointer(&r.cons[0]))
	prodPos := (*uint64)(unsafe.Pointer(&r.prod[0]))
	page := uint64(os.Getpagesize())
	events := make([]unix.EpollEvent, 1)
	for {
		start := atomic.LoadUint64(consPos)
		c, p := start, atomic.LoadUint64(prodPos)
		for c < p {
			hdr := atomic.LoadUint32((*uint32)(unsafe.Pointer(&r.prod[page+c&r.mask])))
			if hdr&ringBusy != 0 {
				break
			}
			n := uint64(hdr &^ (ringBusy | ringDiscard))
			c += (n + ringHeader + 7) &^ 7
		}
		if c != start {
			atomic.StoreUint64(consPos, c)
			return nil
		}
		// Nothing committed yet: the producer's commit of the record at
		// the consumer's position wakes the ring's poll.
		if _, err := unix.EpollWait(r.epfd, events, -1); err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
