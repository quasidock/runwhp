//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"
)

// A container's device cgroup is an eBPF program on its cgroup, as runc's
// is on cgroup v2: it decides each mknod and open of a device node by the
// container's processes, and those of any cgroup below theirs.

// eBPF's opcodes, those the program uses.
const (
	ebpfLoadWord = 0x61 // BPF_LDX | BPF_MEM | BPF_W
	ebpfAnd32    = 0x54 // BPF_ALU | BPF_AND | BPF_K
	ebpfRsh32    = 0x74 // BPF_ALU | BPF_RSH | BPF_K
	ebpfMovReg   = 0xbf // BPF_ALU64 | BPF_MOV | BPF_X
	ebpfMovImm   = 0xb7 // BPF_ALU64 | BPF_MOV | BPF_K
	ebpfJumpEq   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	ebpfJumpNe   = 0x55 // BPF_JMP | BPF_JNE | BPF_K
	ebpfExit     = 0x95 // BPF_JMP | BPF_EXIT
)

// What struct bpf_cgroup_dev_ctx says of a device and an access.
const (
	devBlock = 1 // BPF_DEVCG_DEV_BLOCK
	devChar  = 2 // BPF_DEVCG_DEV_CHAR
	accMknod = 1 // BPF_DEVCG_ACC_MKNOD
	accRead  = 2 // BPF_DEVCG_ACC_READ
	accWrite = 4 // BPF_DEVCG_ACC_WRITE
	accAll   = accMknod | accRead | accWrite
)

type ebpfInsn struct {
	code     uint8
	dst, src uint8
	off      int16
	imm      int32
}

func (i ebpfInsn) bytes() []byte {
	b := make([]byte, 8)
	b[0] = i.code
	b[1] = i.dst&0xf | i.src<<4
	binary.LittleEndian.PutUint16(b[2:], uint16(i.off))
	binary.LittleEndian.PutUint32(b[4:], uint32(i.imm))
	return b
}

// deviceProgram is the program for rules: the last that matches a device
// and an access decides, as with runc; an allow matches an access all of
// which it allows, a deny one any of which it denies. Nothing matching is
// denied, as with runc, whose own list starts with a rule that denies all.
func deviceProgram(rules []specs.LinuxDeviceCgroup) ([]ebpfInsn, error) {
	// r2 the type, r3 the access, r4 the major, r5 the minor.
	prog := []ebpfInsn{
		{code: ebpfLoadWord, dst: 2, src: 1, off: 0},
		{code: ebpfAnd32, dst: 2, imm: 0xffff},
		{code: ebpfLoadWord, dst: 3, src: 1, off: 0},
		{code: ebpfRsh32, dst: 3, imm: 16},
		{code: ebpfLoadWord, dst: 4, src: 1, off: 4},
		{code: ebpfLoadWord, dst: 5, src: 1, off: 8},
	}
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		var tests []ebpfInsn // each jumps past the block when the rule does not match
		switch r.Type {
		case "", "a":
		case "b":
			tests = append(tests, ebpfInsn{code: ebpfJumpNe, dst: 2, imm: devBlock})
		case "c":
			tests = append(tests, ebpfInsn{code: ebpfJumpNe, dst: 2, imm: devChar})
		default:
			return nil, fmt.Errorf("device rule of type %q", r.Type)
		}
		acc, err := deviceAccess(r.Access)
		if err != nil {
			return nil, err
		}
		if acc != accAll {
			tests = append(tests, ebpfInsn{code: ebpfMovReg, dst: 1, src: 3})
			if r.Allow {
				// Every bit of the access allowed.
				tests = append(tests, ebpfInsn{code: ebpfAnd32, dst: 1, imm: int32(accAll &^ acc)},
					ebpfInsn{code: ebpfJumpNe, dst: 1, imm: 0})
			} else {
				// Any bit of it denied.
				tests = append(tests, ebpfInsn{code: ebpfAnd32, dst: 1, imm: int32(acc)},
					ebpfInsn{code: ebpfJumpEq, dst: 1, imm: 0})
			}
		}
		if r.Major != nil {
			tests = append(tests, ebpfInsn{code: ebpfJumpNe, dst: 4, imm: int32(*r.Major)})
		}
		if r.Minor != nil {
			tests = append(tests, ebpfInsn{code: ebpfJumpNe, dst: 5, imm: int32(*r.Minor)})
		}
		decision := int32(0)
		if r.Allow {
			decision = 1
		}
		block := append(tests, ebpfInsn{code: ebpfMovImm, dst: 0, imm: decision}, ebpfInsn{code: ebpfExit})
		for j := range tests {
			if tests[j].code == ebpfJumpNe || tests[j].code == ebpfJumpEq {
				block[j].off = int16(len(block) - j - 1)
			}
		}
		prog = append(prog, block...)
		if len(tests) == 0 {
			// It matches everything: the verifier refuses what follows.
			return prog, nil
		}
	}
	return append(prog, ebpfInsn{code: ebpfMovImm, dst: 0, imm: 0}, ebpfInsn{code: ebpfExit}), nil
}

func deviceAccess(s string) (int, error) {
	if s == "" {
		return accAll, nil
	}
	acc := 0
	for _, c := range s {
		switch c {
		case 'm':
			acc |= accMknod
		case 'r':
			acc |= accRead
		case 'w':
			acc |= accWrite
		default:
			return 0, fmt.Errorf("device access %q", s)
		}
	}
	return acc, nil
}

// loadProgram loads a program. The verifier gives up with EAGAIN when a
// signal is pending, as Go's runtime sends its threads to preempt them, so
// it tries again, as cilium's ebpf library does.
func loadProgram(load *bpfProgLoad) (fd uintptr, errno syscall.Errno) {
	for range 1000 {
		fd, _, errno = unix.Syscall(unix.SYS_BPF, unix.BPF_PROG_LOAD, uintptr(unsafe.Pointer(load)), unsafe.Sizeof(*load))
		if errno != unix.EAGAIN {
			break
		}
	}
	return fd, errno
}

// bpfProgLoad is the start of union bpf_attr for BPF_PROG_LOAD.
type bpfProgLoad struct {
	progType           uint32
	insnCnt            uint32
	insns              uint64
	license            uint64
	logLevel           uint32
	logSize            uint32
	logBuf             uint64
	kernVersion        uint32
	progFlags          uint32
	progName           [16]byte
	progIfindex        uint32
	expectedAttachType uint32
}

// bpfProgAttach is union bpf_attr for BPF_PROG_ATTACH.
type bpfProgAttach struct {
	targetFD     uint32
	attachBPFFD  uint32
	attachType   uint32
	attachFlags  uint32
	replaceBPFFD uint32
}

// limitDevices holds the container's processes to rules, as its device
// cgroup: it attaches their program to the container's cgroup, beside any
// that cgroups below it get, as Docker in Docker's runc gives them.
func (g *containerCgroup) limitDevices(rules []specs.LinuxDeviceCgroup) error {
	fd, err := loadDeviceProgram(rules)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return g.attachDevices(fd)
}

// loadDeviceProgram loads the program for rules, which needs no cgroup,
// and returns its file descriptor.
func loadDeviceProgram(rules []specs.LinuxDeviceCgroup) (int, error) {
	prog, err := deviceProgram(rules)
	if err != nil {
		return -1, err
	}
	code := make([]byte, 0, 8*len(prog))
	for _, in := range prog {
		code = append(code, in.bytes()...)
	}
	license := []byte("Apache\x00")
	load := bpfProgLoad{
		progType: unix.BPF_PROG_TYPE_CGROUP_DEVICE,
		insnCnt:  uint32(len(prog)),
		insns:    uint64(uintptr(unsafe.Pointer(&code[0]))),
		license:  uint64(uintptr(unsafe.Pointer(&license[0]))),
	}
	copy(load.progName[:], "runwhp_devices")
	fd, errno := loadProgram(&load)
	if errno != 0 {
		// Again, with the verifier's log, to say why.
		log := make([]byte, 1<<16)
		load.logLevel, load.logSize, load.logBuf = 1, uint32(len(log)), uint64(uintptr(unsafe.Pointer(&log[0])))
		loadProgram(&load)
		return -1, fmt.Errorf("loading the device cgroup's program: %w: %s", errno, strings.TrimRight(string(log), "\x00\n"))
	}
	debugf("device cgroup: %d rules, %d instructions", len(rules), len(prog))
	return int(fd), nil
}

// attachDevices attaches a program loadDeviceProgram loaded to the cgroup.
func (g *containerCgroup) attachDevices(fd int) error {
	if g == nil {
		return fmt.Errorf("the container has no cgroup")
	}
	attach := bpfProgAttach{
		targetFD:    uint32(g.dir.Fd()),
		attachBPFFD: uint32(fd),
		attachType:  unix.BPF_CGROUP_DEVICE,
		attachFlags: unix.BPF_F_ALLOW_MULTI,
	}
	if _, _, errno := unix.Syscall(unix.SYS_BPF, unix.BPF_PROG_ATTACH, uintptr(unsafe.Pointer(&attach)), unsafe.Sizeof(attach)); errno != 0 {
		return fmt.Errorf("attaching the device cgroup's program: %w", errno)
	}
	return nil
}
