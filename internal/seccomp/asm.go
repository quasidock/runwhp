package seccomp

import "fmt"

// Instruction is a classic BPF instruction, as the kernel's struct
// sock_filter is laid out.
type Instruction struct {
	Code uint16
	Jt   uint8
	Jf   uint8
	K    uint32
}

// The classic BPF opcodes a filter uses.
const (
	opLoadWord = 0x20 // BPF_LD | BPF_W | BPF_ABS
	opAnd      = 0x54 // BPF_ALU | BPF_AND | BPF_K
	opJump     = 0x05 // BPF_JMP | BPF_JA
	opJumpEq   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	opJumpGt   = 0x25 // BPF_JMP | BPF_JGT | BPF_K
	opJumpGe   = 0x35 // BPF_JMP | BPF_JGE | BPF_K
	opJumpSet  = 0x45 // BPF_JMP | BPF_JSET | BPF_K
	opReturn   = 0x06 // BPF_RET | BPF_K
)

// maxInstructions is the kernel's limit on a filter, BPF_MAXINSNS.
const maxInstructions = 4096

// label names a place in a program.
type label int

// op is an instruction whose jumps go to labels.
type op struct {
	code   uint16
	k      uint32
	jt, jf label // for a conditional jump
	to     label // for an unconditional one
	here   label // the label this op marks, with code 0, emitting nothing
	long   bool  // its jumps are too far for a conditional jump's offsets
}

// program builds a filter of ops with labels, and lays it out, making jumps
// too far for a byte go through unconditional ones, as libseccomp does.
type program struct {
	ops    []op
	labels int
}

func (p *program) newLabel() label {
	p.labels++
	return label(p.labels)
}

func (p *program) mark(l label)    { p.ops = append(p.ops, op{here: l}) }
func (p *program) load(off uint32) { p.ops = append(p.ops, op{code: opLoadWord, k: off}) }
func (p *program) and(k uint32)    { p.ops = append(p.ops, op{code: opAnd, k: k}) }
func (p *program) ret(k uint32)    { p.ops = append(p.ops, op{code: opReturn, k: k}) }
func (p *program) jump(to label)   { p.ops = append(p.ops, op{code: opJump, to: to}) }
func (p *program) jumpIf(code uint16, k uint32, jt, jf label) {
	p.ops = append(p.ops, op{code: code, k: k, jt: jt, jf: jf})
}

// size is how many instructions o takes.
func (o op) size() int {
	switch {
	case o.code == 0:
		return 0
	case o.jt != 0 && o.long:
		return 3 // the condition, then a jump for each way
	default:
		return 1
	}
}

// assemble lays the program out.
func (p *program) assemble() ([]Instruction, error) {
	for {
		at := make(map[label]int, p.labels)
		n := 0
		for _, o := range p.ops {
			if o.code == 0 {
				at[o.here] = n
			}
			n += o.size()
		}
		if n > maxInstructions {
			return nil, fmt.Errorf("the filter needs %d instructions, more than the kernel's %d", n, maxInstructions)
		}
		// Lengthen every conditional jump that cannot reach, and lay out
		// again, until none needs it.
		grew := false
		pc := 0
		for i := range p.ops {
			o := &p.ops[i]
			if o.jt != 0 && !o.long {
				for _, l := range []label{o.jt, o.jf} {
					t, ok := at[l]
					if !ok {
						return nil, fmt.Errorf("label %d is not marked", l)
					}
					if t-(pc+1) > 255 || t < pc+1 {
						o.long, grew = true, true
					}
				}
			}
			pc += o.size()
		}
		if grew {
			continue
		}
		out := make([]Instruction, 0, n)
		for _, o := range p.ops {
			pc := len(out)
			switch {
			case o.code == 0:
			case o.code == opJump:
				t := at[o.to]
				if t < pc+1 {
					return nil, fmt.Errorf("a jump back, to %d from %d", t, pc)
				}
				out = append(out, Instruction{Code: opJump, K: uint32(t - (pc + 1))})
			case o.jt != 0 && o.long:
				out = append(out,
					Instruction{Code: o.code, K: o.k, Jt: 0, Jf: 1},
					Instruction{Code: opJump, K: uint32(at[o.jt] - (pc + 2))},
					Instruction{Code: opJump, K: uint32(at[o.jf] - (pc + 3))})
			case o.jt != 0:
				out = append(out, Instruction{Code: o.code, K: o.k,
					Jt: uint8(at[o.jt] - (pc + 1)), Jf: uint8(at[o.jf] - (pc + 1))})
			default:
				out = append(out, Instruction{Code: o.code, K: o.k})
			}
		}
		return out, nil
	}
}
