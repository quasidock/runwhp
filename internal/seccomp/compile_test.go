package seccomp

import (
	"strings"
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// personality's numbers, a call with an argument to compare.
const (
	personality64  = 135
	personality32  = 136
	unameNr64      = 63
	largestNamed64 = 135 // personality, the largest a test profile names
)

func compile(t *testing.T, p *specs.LinuxSeccomp) []Instruction {
	t.Helper()
	f, err := Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	return f.Instructions
}

func uintp(u uint) *uint { return &u }

func allArchs(p *specs.LinuxSeccomp) *specs.LinuxSeccomp {
	p.Architectures = []specs.Arch{specs.ArchX86_64, specs.ArchX86, specs.ArchX32}
	return p
}

// TestOperators checks each comparison against an argument, on the full 64
// bits for x86_64 and on the low 32 for i386, as libseccomp compares them.
func TestOperators(t *testing.T) {
	const big = 0x1_0000_0008
	for _, c := range []struct {
		op       specs.LinuxSeccompOperator
		value    uint64
		valueTwo uint64
		match    []uint64 // on x86_64
		miss     []uint64
		match32  []uint64 // on i386, given as 32 bits
		miss32   []uint64
	}{
		{op: specs.OpEqualTo, value: big, match: []uint64{big}, miss: []uint64{8, 0x2_0000_0008, big + 1}, match32: []uint64{8}, miss32: []uint64{9}},
		{op: specs.OpNotEqual, value: big, match: []uint64{8, 0}, miss: []uint64{big}, match32: []uint64{9}, miss32: []uint64{8}},
		{op: specs.OpLessThan, value: big, match: []uint64{0, 8, big - 1}, miss: []uint64{big, big + 1, 1 << 63}, match32: []uint64{7}, miss32: []uint64{8, 9}},
		{op: specs.OpLessEqual, value: big, match: []uint64{0, big}, miss: []uint64{big + 1, 0x2_0000_0000}, match32: []uint64{8}, miss32: []uint64{9}},
		{op: specs.OpGreaterThan, value: big, match: []uint64{big + 1, 0x2_0000_0000, 1 << 63}, miss: []uint64{big, 0xffff_ffff}, match32: []uint64{9}, miss32: []uint64{8}},
		{op: specs.OpGreaterEqual, value: big, match: []uint64{big, 0x2_0000_0000}, miss: []uint64{big - 1, 9}, match32: []uint64{8, 0xffff_ffff}, miss32: []uint64{7}},
		{op: specs.OpMaskedEqual, value: 0xff_0000_00f0, valueTwo: 0x01_0000_0010, match: []uint64{0x01_0000_0010, 0xf01_0000_001f}, miss: []uint64{0x10, 0x01_0000_0020}, match32: []uint64{0x10, 0x1f}, miss32: []uint64{0x20}},
	} {
		f := compile(t, allArchs(&specs.LinuxSeccomp{
			DefaultAction: specs.ActAllow,
			Syscalls: []specs.LinuxSyscall{{Names: []string{"personality"}, Action: specs.ActErrno,
				Args: []specs.LinuxSeccompArg{{Index: 1, Value: c.value, ValueTwo: c.valueTwo, Op: c.op}}}},
		}))
		check := func(arch, nr uint32, arg uint64, want uint32) {
			t.Helper()
			if got := run(t, f, data{nr: nr, arch: arch, args: [6]uint64{0, arg}}); got != want {
				t.Errorf("%s: arch %#x arg %#x: %#x, want %#x", c.op, arch, arg, got, want)
			}
		}
		for _, a := range c.match {
			check(auditArchX86_64, personality64, a, retErrno|errnoEPERM)
		}
		for _, a := range c.miss {
			check(auditArchX86_64, personality64, a, retAllow)
		}
		for _, a := range c.match32 {
			check(auditArchI386, personality32, a, retErrno|errnoEPERM)
			check(auditArchX86_64, personality64|x32Bit, a, retErrno|errnoEPERM)
		}
		for _, a := range c.miss32 {
			check(auditArchI386, personality32, a, retAllow)
			check(auditArchX86_64, personality64|x32Bit, a, retAllow)
		}
	}
}

// TestRules checks how conditions combine: those on different arguments
// all hold, while several on one argument split the rule into one for each
// condition, any of which may hold, as runc splits them.
func TestRules(t *testing.T) {
	arg := func(i uint, v uint64) specs.LinuxSeccompArg {
		return specs.LinuxSeccompArg{Index: i, Value: v, Op: specs.OpEqualTo}
	}
	f := compile(t, &specs.LinuxSeccomp{
		DefaultAction: specs.ActAllow,
		Syscalls: []specs.LinuxSyscall{
			{Names: []string{"personality"}, Action: specs.ActErrno, Args: []specs.LinuxSeccompArg{arg(0, 1), arg(1, 2)}},
			{Names: []string{"uname"}, Action: specs.ActErrno, Args: []specs.LinuxSeccompArg{arg(0, 1), arg(0, 3), arg(1, 2)}},
		},
	})
	for _, c := range []struct {
		nr   uint32
		args [6]uint64
		want uint32
	}{
		{personality64, [6]uint64{1, 2}, retErrno | errnoEPERM},
		{personality64, [6]uint64{1, 0}, retAllow},
		{personality64, [6]uint64{0, 2}, retAllow},
		{unameNr64, [6]uint64{1, 0}, retErrno | errnoEPERM},
		{unameNr64, [6]uint64{3, 0}, retErrno | errnoEPERM},
		{unameNr64, [6]uint64{0, 2}, retErrno | errnoEPERM},
		{unameNr64, [6]uint64{0, 0}, retAllow},
	} {
		if got := run(t, f, data{nr: c.nr, arch: auditArchX86_64, args: c.args}); got != c.want {
			t.Errorf("nr %d args %v: %#x, want %#x", c.nr, c.args[:2], got, c.want)
		}
	}
}

// TestActions checks what each action returns, and the errno an ERRNO or
// TRACE returns by default.
func TestActions(t *testing.T) {
	for _, c := range []struct {
		action   specs.LinuxSeccompAction
		errnoRet *uint
		want     uint32
	}{
		{specs.ActKill, nil, retKillThread},
		{specs.ActKillThread, nil, retKillThread},
		{specs.ActKillProcess, nil, retKillProcess},
		{specs.ActTrap, nil, retTrap},
		{specs.ActErrno, nil, retErrno | errnoEPERM},
		{specs.ActErrno, uintp(13), retErrno | 13},
		{specs.ActTrace, nil, retTrace | errnoEPERM},
		{specs.ActTrace, uintp(5), retTrace | 5},
		{specs.ActLog, nil, retLog},
	} {
		f := compile(t, &specs.LinuxSeccomp{
			DefaultAction: specs.ActAllow,
			Syscalls:      []specs.LinuxSyscall{{Names: []string{"uname"}, Action: c.action, ErrnoRet: c.errnoRet}},
		})
		if got := run(t, f, data{nr: unameNr64, arch: auditArchX86_64}); got != c.want {
			t.Errorf("%s: %#x, want %#x", c.action, got, c.want)
		}
	}
}

// TestDefaults checks the default action, the answer for other
// architectures, and runc's stub that answers ENOSYS for numbers past the
// largest the profile names.
func TestDefaults(t *testing.T) {
	f := compile(t, &specs.LinuxSeccomp{
		DefaultAction:   specs.ActErrno,
		DefaultErrnoRet: uintp(13),
		Syscalls: []specs.LinuxSyscall{
			{Names: []string{"uname", "personality", "nosuchcall"}, Action: specs.ActAllow},
		},
	})
	for _, c := range []struct {
		nr, arch uint32
		want     uint32
	}{
		{unameNr64, auditArchX86_64, retAllow},
		{personality64, auditArchX86_64, retAllow},
		{0, auditArchX86_64, retErrno | 13},
		{largestNamed64 + 1, auditArchX86_64, retErrno | errnoENOSYS},
		{1000, auditArchX86_64, retErrno | errnoENOSYS},
		// Not in the profile's architectures, the default's x86_64 alone.
		{unameNr64 | x32Bit, auditArchX86_64, retKillThread},
		{personality32, auditArchI386, retKillThread},
		{unameNr64, 0xc00000b7, retKillThread}, // aarch64
	} {
		if got := run(t, f, data{nr: c.nr, arch: c.arch}); got != c.want {
			t.Errorf("nr %#x arch %#x: %#x, want %#x", c.nr, c.arch, got, c.want)
		}
	}
	// No stub with a default that allows, logs or answers ENOSYS itself.
	for _, def := range []specs.LinuxSeccompAction{specs.ActAllow, specs.ActLog} {
		f := compile(t, &specs.LinuxSeccomp{DefaultAction: def,
			Syscalls: []specs.LinuxSyscall{{Names: []string{"uname"}, Action: specs.ActErrno}}})
		want, _ := action(def, nil)
		if got := run(t, f, data{nr: 1000, arch: auditArchX86_64}); got != want {
			t.Errorf("default %s: %#x", def, got)
		}
	}
}

func TestFlags(t *testing.T) {
	f, err := Compile(&specs.LinuxSeccomp{DefaultAction: specs.ActAllow,
		Flags: []specs.LinuxSeccompFlag{"SECCOMP_FILTER_FLAG_TSYNC", specs.LinuxSeccompFlagLog, specs.LinuxSeccompFlagSpecAllow}})
	if err != nil || f.Flags != 7 {
		t.Fatalf("%+v, %v", f, err)
	}
}

func TestRefused(t *testing.T) {
	for _, c := range []struct {
		name string
		p    specs.LinuxSeccomp
		want string
	}{
		{"notify default", specs.LinuxSeccomp{DefaultAction: specs.ActNotify}, "NOTIFY"},
		{"notify rule", specs.LinuxSeccomp{DefaultAction: specs.ActAllow,
			Syscalls: []specs.LinuxSyscall{{Names: []string{"uname"}, Action: specs.ActNotify}}}, "NOTIFY"},
		{"listener", specs.LinuxSeccomp{DefaultAction: specs.ActAllow, ListenerPath: "/run/x.sock"}, "listener"},
		{"flag", specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Flags: []specs.LinuxSeccompFlag{"SECCOMP_FILTER_FLAG_NEW_LISTENER"}}, "flag"},
		{"operator", specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{{Names: []string{"uname"},
			Action: specs.ActErrno, Args: []specs.LinuxSeccompArg{{Index: 0, Op: "SCMP_CMP_SOMETIMES"}}}}}, "SCMP_CMP_SOMETIMES"},
		{"index", specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{{Names: []string{"uname"},
			Action: specs.ActErrno, Args: []specs.LinuxSeccompArg{{Index: 6, Op: specs.OpEqualTo}}}}}, "6"},
		{"two actions", specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{
			{Names: []string{"uname"}, Action: specs.ActErrno}, {Names: []string{"uname"}, Action: specs.ActTrap}}}, "uname"},
		{"action", specs.LinuxSeccomp{DefaultAction: "SCMP_ACT_MAYBE"}, "SCMP_ACT_MAYBE"},
	} {
		if _, err := Compile(&c.p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
