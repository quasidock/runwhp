// Package hostnet is what a guest on the host network needs of the kernel:
// small cgroup BPF programs, assembled here, that report the sockets the
// container listens on and send what the container sends to its loopback,
// where nothing in the guest listens, to the host instead; and, for kernels
// without cgroup BPF, the reading of /proc/net that finds listeners by
// polling.
//
// The programs are built as eBPF instructions by hand rather than compiled
// from C, so that runwhp needs no compiler and no BPF library: each is a few
// dozen instructions, and its bytes are checked by tests on any platform.
package hostnet

import (
	"encoding/binary"
	"fmt"
)

// insn is one eBPF instruction.
type insn struct {
	op       uint8
	dst, src uint8
	off      int16
	imm      int32
}

// Registers.
const (
	r0 = iota
	r1
	r2
	r3
	r4
	r5
	r6
	r7
	r8
	r9
	r10 // the frame pointer, read-only
)

// Instruction classes, sizes, modes, operations and sources, as the kernel's
// include/uapi/linux/bpf_common.h and bpf.h name them.
const (
	clsLD    = 0x00
	clsLDX   = 0x01
	clsST    = 0x02
	clsSTX   = 0x03
	clsALU   = 0x04
	clsJMP   = 0x05
	clsJMP32 = 0x06
	clsALU64 = 0x07

	sizeW  = 0x00
	sizeH  = 0x08
	sizeB  = 0x10
	sizeDW = 0x18

	modeIMM = 0x00
	modeMEM = 0x60

	aluADD = 0x00
	aluMOV = 0xb0

	srcK = 0x00
	srcX = 0x08

	jmpJA   = 0x00
	jmpJEQ  = 0x10
	jmpJGT  = 0x20
	jmpJNE  = 0x50
	jmpCALL = 0x80
	jmpEXIT = 0x90
	jmpJLT  = 0xa0

	// pseudoMapFD in a 64-bit immediate load's source register says its
	// immediate is a map's file descriptor.
	pseudoMapFD = 1
)

// Helper functions, by the kernel's numbers (enum bpf_func_id).
const (
	fnMapLookupElem   = 1
	fnMapUpdateElem   = 2
	fnMapDeleteElem   = 3
	fnGetSocketCookie = 46
	fnSkLookupTCP     = 84
	fnSkLookupUDP     = 85
	fnSkRelease       = 86
	fnRingbufOutput   = 130
)

func (i insn) encode(b []byte) {
	b[0] = i.op
	b[1] = i.dst&0x0f | i.src<<4
	binary.LittleEndian.PutUint16(b[2:], uint16(i.off))
	binary.LittleEndian.PutUint32(b[4:], uint32(i.imm))
}

// asm builds a program: instructions, with jumps to labels resolved at the
// end.
type asm struct {
	insns  []insn
	labels map[string]int
	jumps  map[int]string // instruction index -> the label it jumps to
	err    error
}

func newAsm() *asm { return &asm{labels: map[string]int{}, jumps: map[int]string{}} }

func (a *asm) emit(is ...insn) { a.insns = append(a.insns, is...) }

// label names the next instruction.
func (a *asm) label(name string) {
	if _, ok := a.labels[name]; ok && a.err == nil {
		a.err = fmt.Errorf("label %s defined twice", name)
	}
	a.labels[name] = len(a.insns)
}

func (a *asm) jumpTo(i insn, label string) {
	a.jumps[len(a.insns)] = label
	a.emit(i)
}

// mov64 sets dst to imm, sign-extended.
func (a *asm) mov64(dst uint8, imm int32) {
	a.emit(insn{op: clsALU64 | aluMOV | srcK, dst: dst, imm: imm})
}

// mov32 sets dst to imm, zero-extended.
func (a *asm) mov32(dst uint8, imm uint32) {
	a.emit(insn{op: clsALU | aluMOV | srcK, dst: dst, imm: int32(imm)})
}

func (a *asm) movReg(dst, src uint8) {
	a.emit(insn{op: clsALU64 | aluMOV | srcX, dst: dst, src: src})
}

func (a *asm) add64(dst uint8, imm int32) {
	a.emit(insn{op: clsALU64 | aluADD | srcK, dst: dst, imm: imm})
}

// stackPtr sets dst to the frame pointer plus off.
func (a *asm) stackPtr(dst uint8, off int16) {
	a.movReg(dst, r10)
	a.add64(dst, int32(off))
}

// ldx loads size bytes at src+off into dst.
func (a *asm) ldx(size uint8, dst, src uint8, off int16) {
	a.emit(insn{op: clsLDX | modeMEM | size, dst: dst, src: src, off: off})
}

// stx stores size bytes of src at dst+off.
func (a *asm) stx(size uint8, dst uint8, off int16, src uint8) {
	a.emit(insn{op: clsSTX | modeMEM | size, dst: dst, src: src, off: off})
}

// st stores size bytes of imm at dst+off.
func (a *asm) st(size uint8, dst uint8, off int16, imm int32) {
	a.emit(insn{op: clsST | modeMEM | size, dst: dst, off: off, imm: imm})
}

// zero clears n bytes of the stack from off, n and off multiples of 8.
func (a *asm) zero(off int16, n int) {
	a.mov64(r1, 0)
	for i := 0; i < n; i += 8 {
		a.stx(sizeDW, r10, off+int16(i), r1)
	}
}

// ldMap loads a map's file descriptor into dst, for a helper's argument.
func (a *asm) ldMap(dst uint8, fd int) {
	a.emit(insn{op: clsLD | sizeDW | modeIMM, dst: dst, src: pseudoMapFD, imm: int32(fd)}, insn{})
}

func (a *asm) call(fn int32) { a.emit(insn{op: clsJMP | jmpCALL, imm: fn}) }

func (a *asm) exit() { a.emit(insn{op: clsJMP | jmpEXIT}) }

// ja jumps to label.
func (a *asm) ja(label string) { a.jumpTo(insn{op: clsJMP | jmpJA}, label) }

// jmp64 jumps to label if dst op imm, comparing all 64 bits.
func (a *asm) jmp64(op uint8, dst uint8, imm int32, label string) {
	a.jumpTo(insn{op: clsJMP | op | srcK, dst: dst, imm: imm}, label)
}

// jmp32 jumps to label if dst op imm, comparing the low 32 bits.
func (a *asm) jmp32(op uint8, dst uint8, imm uint32, label string) {
	a.jumpTo(insn{op: clsJMP32 | op | srcK, dst: dst, imm: int32(imm)}, label)
}

// returnOne ends the program with 1, which lets the socket operation
// proceed.
func (a *asm) returnOne() {
	a.mov64(r0, 1)
	a.exit()
}

// bytes resolves the jumps and encodes the program.
func (a *asm) bytes() ([]byte, error) {
	if a.err != nil {
		return nil, a.err
	}
	for at, l := range a.jumps {
		to, ok := a.labels[l]
		if !ok {
			return nil, fmt.Errorf("label %s is not defined", l)
		}
		off := to - at - 1
		if off < -32768 || off > 32767 {
			return nil, fmt.Errorf("jump to %s too far", l)
		}
		a.insns[at].off = int16(off)
	}
	b := make([]byte, 8*len(a.insns))
	for i, in := range a.insns {
		in.encode(b[8*i:])
	}
	return b, nil
}
