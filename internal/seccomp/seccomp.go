// Package seccomp compiles OCI seccomp profiles, Docker's included once
// resolved, to the classic BPF filters the kernel takes, as runc does
// through libseccomp: a filter makes the same decision as runc's for every
// system call of x86_64, x32 and i386. It is plain Go, so the host can
// check a profile, and init compile it.
package seccomp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	profiles "github.com/moby/profiles/seccomp"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// The architectures, as seccomp_data gives them.
const (
	auditArchX86_64 = 0xc000003e
	auditArchI386   = 0x40000003
	x32Bit          = 0x40000000
)

// What a filter returns, as linux/seccomp.h has it.
const (
	retKillProcess = 0x80000000
	retKillThread  = 0x00000000
	retTrap        = 0x00030000
	retErrno       = 0x00050000
	retTrace       = 0x7ff00000
	retLog         = 0x7ffc0000
	retAllow       = 0x7fff0000
)

// The filter flags a profile may ask for, as linux/seccomp.h has them.
var flagValues = map[specs.LinuxSeccompFlag]uint32{
	"SECCOMP_FILTER_FLAG_TSYNC":     1,
	specs.LinuxSeccompFlagLog:       2,
	specs.LinuxSeccompFlagSpecAllow: 4,
}

const (
	errnoEPERM  = 1
	errnoENOSYS = 38
)

// The offsets of seccomp_data's fields.
const (
	offNr   = 0
	offArch = 4
	offArgs = 16
)

// Filter is a compiled profile.
type Filter struct {
	Instructions []Instruction
	// Flags are seccomp(2)'s for SECCOMP_SET_MODE_FILTER.
	Flags uint32
}

// abi is an architecture's system calls, as a filter tells them apart.
type abi struct {
	name     specs.Arch
	syscalls map[string]uint32
	// wide compares arguments as 64 bits; the others compare their low 32,
	// as libseccomp does for 32-bit architectures and x32.
	wide bool
}

var (
	abiX86_64 = &abi{specs.ArchX86_64, x86_64Syscalls, true}
	abiX32    = &abi{specs.ArchX32, x32Syscalls, false}
	abiI386   = &abi{specs.ArchX86, i386Syscalls, false}
)

// rule is one of a system call's: its conditions all hold, and it decides.
type rule struct {
	conds []specs.LinuxSeccompArg
	ret   uint32
}

// call is what a filter does for one system call: the first of its rules
// that holds decides, or else its fallback.
type call struct {
	nr       uint32
	rules    []rule
	fallback uint32
}

// Compile compiles p. System calls an architecture has no number for are
// left out, as runc leaves them out, as are architectures other than x86's.
func Compile(p *specs.LinuxSeccomp) (*Filter, error) {
	if p == nil {
		return nil, errors.New("no seccomp profile")
	}
	if p.ListenerPath != "" || p.ListenerMetadata != "" {
		return nil, errors.New("seccomp profiles with a listener are not supported")
	}
	def, err := action(p.DefaultAction, p.DefaultErrnoRet)
	if err != nil {
		return nil, fmt.Errorf("default action: %w", err)
	}
	f := &Filter{}
	for _, fl := range p.Flags {
		v, ok := flagValues[fl]
		if !ok {
			return nil, fmt.Errorf("seccomp flag %s is not supported", fl)
		}
		f.Flags |= v
	}
	var abis []*abi
	if len(p.Architectures) == 0 {
		abis = []*abi{abiX86_64} // the native architecture's, alone
	}
	for _, a := range p.Architectures {
		for _, x := range []*abi{abiX86_64, abiX32, abiI386} {
			if a == x.name && !slices.Contains(abis, x) {
				abis = append(abis, x)
			}
		}
	}
	calls := map[*abi]map[uint32]*call{}
	for _, x := range abis {
		calls[x] = map[uint32]*call{}
	}
	// runc's stub: past the last system call the profile names on an
	// architecture, calls are taken for ones the kernel does not have,
	// ENOSYS, so that a C library falls back to the ones it has.
	last := map[*abi]uint32{}
	for i, s := range p.Syscalls {
		ret, err := action(s.Action, s.ErrnoRet)
		if err != nil {
			return nil, fmt.Errorf("syscalls[%d]: %w", i, err)
		}
		for _, a := range s.Args {
			if err := checkArg(a); err != nil {
				return nil, fmt.Errorf("syscalls[%d]: %w", i, err)
			}
		}
		for _, x := range abis {
			for _, name := range s.Names {
				nr, ok := x.syscalls[name]
				if !ok {
					continue
				}
				last[x] = max(last[x], nr)
				if ret == def {
					continue // libseccomp refuses it, and runc leaves it out
				}
				c := calls[x][nr]
				if c == nil {
					c = &call{nr: nr, fallback: def}
					calls[x][nr] = c
				}
				if err := c.add(s.Args, ret, def); err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
			}
		}
	}
	stub := def != retAllow && def != retLog && def != retErrno|errnoENOSYS

	var prog program
	kill := prog.newLabel()
	prog.load(offArch)
	sections := map[*abi]label{}
	has := func(x *abi) bool { return calls[x] != nil }
	if has(abiX86_64) || has(abiX32) {
		l := prog.newLabel()
		next := prog.newLabel()
		prog.jumpIf(opJumpEq, auditArchX86_64, l, next)
		prog.mark(next)
		sections[abiX86_64] = l
	}
	if has(abiI386) {
		l := prog.newLabel()
		next := prog.newLabel()
		prog.jumpIf(opJumpEq, auditArchI386, l, next)
		prog.mark(next)
		sections[abiI386] = l
	}
	prog.jump(kill)

	if l, ok := sections[abiX86_64]; ok {
		prog.mark(l)
		prog.load(offNr)
		x32, native := prog.newLabel(), prog.newLabel()
		prog.jumpIf(opJumpSet, x32Bit, x32, native)
		prog.mark(native)
		if has(abiX86_64) {
			section(&prog, abiX86_64, calls[abiX86_64], last[abiX86_64], stub, def)
		} else {
			prog.jump(kill)
		}
		prog.mark(x32)
		if has(abiX32) {
			section(&prog, abiX32, calls[abiX32], last[abiX32], stub, def)
		} else {
			prog.jump(kill)
		}
	}
	if l, ok := sections[abiI386]; ok {
		prog.mark(l)
		prog.load(offNr)
		section(&prog, abiI386, calls[abiI386], last[abiI386], stub, def)
	}
	prog.mark(kill)
	prog.ret(retKillThread) // as libseccomp does for an architecture it was not given
	f.Instructions, err = prog.assemble()
	if err != nil {
		return nil, err
	}
	return f, nil
}

// add adds a profile's entry for the call. runc gives libseccomp an entry
// with several conditions on one argument as a rule for each condition, so
// that they hold if any does; otherwise all must.
func (c *call) add(args []specs.LinuxSeccompArg, ret, def uint32) error {
	if len(args) == 0 {
		if c.fallback != def && c.fallback != ret {
			return fmt.Errorf("two actions for every call of it, %#x and %#x", c.fallback, ret)
		}
		c.fallback = ret
		return nil
	}
	seen := map[uint]bool{}
	split := false
	for _, a := range args {
		split = split || seen[a.Index]
		seen[a.Index] = true
	}
	if split {
		for _, a := range args {
			c.rules = append(c.rules, rule{[]specs.LinuxSeccompArg{a}, ret})
		}
		return nil
	}
	c.rules = append(c.rules, rule{args, ret})
	return nil
}

// section emits an architecture's part of the filter, with the system
// call's number loaded.
func section(prog *program, x *abi, calls map[uint32]*call, last uint32, stub bool, def uint32) {
	if stub {
		enosys, next := prog.newLabel(), prog.newLabel()
		prog.jumpIf(opJumpGt, last, enosys, next)
		prog.mark(enosys)
		prog.ret(retErrno | errnoENOSYS)
		prog.mark(next)
	}
	list := make([]*call, 0, len(calls))
	for _, c := range calls {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].nr < list[j].nr })
	// The numbers the section may see, in runs that the filter decides the
	// same way, without looking at the arguments, or calls of their own
	// that look at them.
	lo := uint32(0)
	if x == abiX32 {
		lo = x32Bit
	}
	hi := uint32(0xffffffff)
	if stub {
		hi = last
	}
	var segs []segment
	add := func(s segment) {
		if n := len(segs); n > 0 && s.call == nil && segs[n-1].call == nil && segs[n-1].ret == s.ret {
			segs[n-1].hi = s.hi
			return
		}
		segs = append(segs, s)
	}
	next := uint64(lo) // 64 bits, past the last number
	for _, c := range list {
		if c.nr < lo || c.nr > hi {
			continue
		}
		if uint64(c.nr) > next {
			add(segment{lo: uint32(next), hi: c.nr - 1, ret: def})
		}
		if len(c.rules) == 0 {
			add(segment{lo: c.nr, hi: c.nr, ret: c.fallback})
		} else {
			add(segment{lo: c.nr, hi: c.nr, call: c})
		}
		next = uint64(c.nr) + 1
	}
	if next <= uint64(hi) {
		add(segment{lo: uint32(next), hi: hi, ret: def})
	}
	tree(prog, x, segs)
}

// segment is a run of system call numbers: the filter returns ret for each,
// or, for a single number, does as its call says.
type segment struct {
	lo, hi uint32
	ret    uint32
	call   *call
}

// tree emits a search among segs, sorted, for the one holding the number,
// which is somewhere in them, and what the filter does there.
func tree(prog *program, x *abi, segs []segment) {
	if len(segs) == 1 {
		if c := segs[0].call; c != nil {
			c.emit(prog, x)
		} else {
			prog.ret(segs[0].ret)
		}
		return
	}
	mid := len(segs) / 2
	high, low := prog.newLabel(), prog.newLabel()
	prog.jumpIf(opJumpGe, segs[mid].lo, high, low)
	prog.mark(low)
	tree(prog, x, segs[:mid])
	prog.mark(high)
	tree(prog, x, segs[mid:])
}

// emit emits the call's rules, with its number loaded; each ends in a
// return.
func (c *call) emit(prog *program, x *abi) {
	for _, r := range c.rules {
		pass, fail := prog.newLabel(), prog.newLabel()
		for i, a := range r.conds {
			holds := prog.newLabel()
			if i == len(r.conds)-1 {
				holds = pass
			}
			cond(prog, x, a, holds, fail)
			if holds != pass {
				prog.mark(holds)
			}
		}
		prog.mark(pass)
		prog.ret(r.ret)
		prog.mark(fail)
	}
	prog.ret(c.fallback)
}

// cond emits a test of one condition: to pass if it holds, else to fail.
func cond(prog *program, x *abi, a specs.LinuxSeccompArg, pass, fail label) {
	lo := uint32(offArgs + 8*a.Index)
	hi := lo + 4
	v, mask := a.Value, uint64(0)
	if a.Op == specs.OpMaskedEqual {
		mask, v = a.Value, a.ValueTwo&a.Value // libseccomp masks the value too
	}
	vlo, vhi := uint32(v), uint32(v>>32)
	if !x.wide {
		// The low word only, against the value's.
		prog.load(lo)
		switch a.Op {
		case specs.OpEqualTo:
			prog.jumpIf(opJumpEq, vlo, pass, fail)
		case specs.OpNotEqual:
			prog.jumpIf(opJumpEq, vlo, fail, pass)
		case specs.OpGreaterThan:
			prog.jumpIf(opJumpGt, vlo, pass, fail)
		case specs.OpGreaterEqual:
			prog.jumpIf(opJumpGe, vlo, pass, fail)
		case specs.OpLessThan:
			prog.jumpIf(opJumpGe, vlo, fail, pass)
		case specs.OpLessEqual:
			prog.jumpIf(opJumpGt, vlo, fail, pass)
		case specs.OpMaskedEqual:
			prog.and(uint32(mask))
			prog.jumpIf(opJumpEq, vlo, pass, fail)
		}
		return
	}
	low := prog.newLabel()
	prog.load(hi)
	switch a.Op {
	case specs.OpEqualTo:
		prog.jumpIf(opJumpEq, vhi, low, fail)
		prog.mark(low)
		prog.load(lo)
		prog.jumpIf(opJumpEq, vlo, pass, fail)
	case specs.OpNotEqual:
		prog.jumpIf(opJumpEq, vhi, low, pass)
		prog.mark(low)
		prog.load(lo)
		prog.jumpIf(opJumpEq, vlo, fail, pass)
	case specs.OpGreaterThan, specs.OpGreaterEqual:
		eq := prog.newLabel()
		prog.jumpIf(opJumpGt, vhi, pass, eq)
		prog.mark(eq)
		prog.jumpIf(opJumpEq, vhi, low, fail)
		prog.mark(low)
		prog.load(lo)
		if a.Op == specs.OpGreaterThan {
			prog.jumpIf(opJumpGt, vlo, pass, fail)
		} else {
			prog.jumpIf(opJumpGe, vlo, pass, fail)
		}
	case specs.OpLessThan, specs.OpLessEqual:
		eq := prog.newLabel()
		prog.jumpIf(opJumpGt, vhi, fail, eq)
		prog.mark(eq)
		prog.jumpIf(opJumpEq, vhi, low, pass)
		prog.mark(low)
		prog.load(lo)
		if a.Op == specs.OpLessThan {
			prog.jumpIf(opJumpGe, vlo, fail, pass)
		} else {
			prog.jumpIf(opJumpGt, vlo, fail, pass)
		}
	case specs.OpMaskedEqual:
		prog.and(uint32(mask >> 32))
		prog.jumpIf(opJumpEq, vhi, low, fail)
		prog.mark(low)
		prog.load(lo)
		prog.and(uint32(mask))
		prog.jumpIf(opJumpEq, vlo, pass, fail)
	}
}

func checkArg(a specs.LinuxSeccompArg) error {
	if a.Index > 5 {
		return fmt.Errorf("argument index %d: a system call has 6", a.Index)
	}
	switch a.Op {
	case specs.OpEqualTo, specs.OpNotEqual, specs.OpGreaterThan, specs.OpGreaterEqual,
		specs.OpLessThan, specs.OpLessEqual, specs.OpMaskedEqual:
		return nil
	}
	return fmt.Errorf("comparison %q is not one seccomp has", a.Op)
}

// action is what a filter returns for an action of a profile. ERRNO and
// TRACE return EPERM unless errnoRet says otherwise, as runc has them.
func action(a specs.LinuxSeccompAction, errnoRet *uint) (uint32, error) {
	code := uint32(errnoEPERM)
	if errnoRet != nil {
		if *errnoRet > 0xffff {
			return 0, fmt.Errorf("errnoRet %d is too large", *errnoRet)
		}
		code = uint32(*errnoRet)
	}
	switch a {
	case specs.ActKill, specs.ActKillThread:
		return retKillThread, nil
	case specs.ActKillProcess:
		return retKillProcess, nil
	case specs.ActTrap:
		return retTrap, nil
	case specs.ActErrno:
		return retErrno | code, nil
	case specs.ActTrace:
		return retTrace | code, nil
	case specs.ActAllow:
		return retAllow, nil
	case specs.ActLog:
		return retLog, nil
	case specs.ActNotify:
		return 0, errors.New("SCMP_ACT_NOTIFY is not supported")
	}
	return 0, fmt.Errorf("unknown action %q", a)
}

// CheckProfile checks a profile in Docker's format as far as it can be
// before it is resolved against a container's capabilities and kernel:
// that it reads, and that its actions, comparisons and flags are ones a
// filter can have.
func CheckProfile(body []byte) error {
	var p profiles.Seccomp
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("reading the seccomp profile: %w", err)
	}
	if p.DefaultAction == "" && len(p.Syscalls) == 0 {
		return nil // no filter, as Docker takes it
	}
	if len(p.Architectures) != 0 && len(p.ArchMap) != 0 {
		return errors.New("the seccomp profile has both architectures and archMap")
	}
	if p.ListenerPath != "" || p.ListenerMetadata != "" {
		return errors.New("seccomp profiles with a listener are not supported")
	}
	if _, err := action(p.DefaultAction, p.DefaultErrnoRet); err != nil {
		return fmt.Errorf("default action: %w", err)
	}
	for _, fl := range p.Flags {
		if _, ok := flagValues[fl]; !ok {
			return fmt.Errorf("seccomp flag %s is not supported", fl)
		}
	}
	for i, s := range p.Syscalls {
		if s == nil {
			continue
		}
		if s.Name != "" && len(s.Names) != 0 {
			return fmt.Errorf("syscalls[%d]: both name and names", i)
		}
		if _, err := action(s.Action, s.ErrnoRet); err != nil {
			return fmt.Errorf("syscalls[%d]: %w", i, err)
		}
		for _, a := range s.Args {
			if err := checkArg(a); err != nil {
				return fmt.Errorf("syscalls[%d]: %w", i, err)
			}
		}
	}
	return nil
}
