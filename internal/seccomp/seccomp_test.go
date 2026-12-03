package seccomp

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// data is seccomp_data.
type data struct {
	nr   uint32
	arch uint32
	args [6]uint64
}

func (d data) bytes() []byte {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint32(b[0:], d.nr)
	binary.LittleEndian.PutUint32(b[4:], d.arch)
	for i, a := range d.args {
		binary.LittleEndian.PutUint64(b[16+8*i:], a)
	}
	return b
}

// run runs filter on d as the kernel would, and returns what it returns.
func run(t *testing.T, filter []Instruction, d data) uint32 {
	t.Helper()
	in := d.bytes()
	var a uint32
	for pc := 0; pc < len(filter); pc++ {
		ins := filter[pc]
		switch ins.Code {
		case opLoadWord:
			if ins.K+4 > uint32(len(in)) || ins.K%4 != 0 {
				t.Fatalf("load of %d", ins.K)
			}
			a = binary.LittleEndian.Uint32(in[ins.K:])
		case opAnd:
			a &= ins.K
		case opJump:
			pc += int(ins.K)
		case opJumpEq, opJumpGt, opJumpGe, opJumpSet:
			var ok bool
			switch ins.Code {
			case opJumpEq:
				ok = a == ins.K
			case opJumpGt:
				ok = a > ins.K
			case opJumpGe:
				ok = a >= ins.K
			case opJumpSet:
				ok = a&ins.K != 0
			}
			if ok {
				pc += int(ins.Jt)
			} else {
				pc += int(ins.Jf)
			}
		case opReturn:
			return ins.K
		default:
			t.Fatalf("instruction %#x at %d", ins.Code, pc)
		}
	}
	t.Fatal("ran off the end")
	return 0
}

func readDocker(t *testing.T, name string) (*specs.LinuxSeccomp, []Instruction) {
	t.Helper()
	dir := filepath.Join("testdata", "docker29")
	b, err := os.ReadFile(filepath.Join(dir, name+".profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p specs.LinuxSeccomp
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(filepath.Join(dir, name+".filter.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fs [][]struct {
		Code uint16 `json:"code"`
		Jt   uint8  `json:"jt"`
		Jf   uint8  `json:"jf"`
		K    uint32 `json:"k"`
	}
	if err := json.Unmarshal(b, &fs); err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 {
		t.Fatalf("%d filters", len(fs))
	}
	f := make([]Instruction, len(fs[0]))
	for i, in := range fs[0] {
		f[i] = Instruction{in.Code, in.Jt, in.Jf, in.K}
	}
	return &p, f
}

// newerThanDocker are system calls Linux 6.18 has that Docker 29.10's
// runc's libseccomp does not know: uretprobe (335); on x32,
// map_shadow_stack (453); and 457-466, from statmount to removexattrat. Its
// rules for them are dropped, so it denies those its profile allows, with
// EPERM, or with ENOSYS past the last it knows, 456 but on x32, where
// runwhp allows them, as the profile says; and it answers ENOSYS for those
// past 456 the profile does not name, where runwhp answers EPERM, as for
// any other.
func newerThanDocker(d data, got, want uint32) bool {
	nr := d.nr &^ x32Bit
	x32 := d.arch == auditArchX86_64 && d.nr&x32Bit != 0
	if !(nr == 335 || nr >= 457 && nr <= 466 || x32 && nr == 453) {
		return false
	}
	denied := want == retErrno|errnoEPERM || want == retErrno|errnoENOSYS
	return denied && (got == retAllow || got == retErrno|errnoEPERM && want == retErrno|errnoENOSYS)
}

// samples are argument vectors around each of the profile's conditions.
func samples(p *specs.LinuxSeccomp) [][6]uint64 {
	out := [][6]uint64{{}}
	edge := func(v uint64) []uint64 {
		return []uint64{v, v - 1, v + 1, v | 1<<32, v &^ (1 << 32), v ^ 0xffffffff, ^uint64(0), v << 1}
	}
	for _, s := range p.Syscalls {
		for _, a := range s.Args {
			vals := edge(a.Value)
			if a.Op == specs.OpMaskedEqual {
				vals = append(vals, edge(a.ValueTwo)...)
				vals = append(vals, a.ValueTwo&a.Value, a.ValueTwo&a.Value|^a.Value)
			}
			for _, v := range vals {
				var args [6]uint64
				args[a.Index] = v
				out = append(out, args)
			}
		}
	}
	r := rand.New(rand.NewSource(1))
	for range 30 {
		var args [6]uint64
		for i := range args {
			args[i] = r.Uint64() >> uint(r.Intn(64))
		}
		out = append(out, args)
	}
	return out
}

func TestDocker(t *testing.T) {
	for _, name := range []string{"default", "sysadmin", "capall", "capnone", "custom"} {
		t.Run(name, func(t *testing.T) {
			p, docker := readDocker(t, name)
			f, err := Compile(p)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d instructions, Docker's %d", len(f.Instructions), len(docker))
			args := samples(p)
			type arch struct {
				audit, base uint32
			}
			archs := []arch{{auditArchX86_64, 0}, {auditArchX86_64, x32Bit}, {auditArchI386, 0}, {0xc00000b7, 0}, {0x40000028, 0}}
			var diffs []string
			for _, a := range archs {
				for nr := uint32(0); nr < 1100; nr++ {
					for _, av := range args {
						d := data{nr: a.base + nr, arch: a.audit, args: av}
						got, want := run(t, f.Instructions, d), run(t, docker, d)
						if got == want {
							continue
						}
						if newerThanDocker(d, got, want) {
							continue
						}
						diffs = append(diffs, fmt.Sprintf("arch %#x nr %#x args %#x: %#x, Docker's %#x", a.audit, d.nr, av, got, want))
						break
					}
				}
			}
			for _, nr := range []uint32{0x3fffffff, x32Bit | 0x3fffffff, 0xffffffff} {
				d := data{nr: nr, arch: auditArchX86_64}
				if got, want := run(t, f.Instructions, d), run(t, docker, d); got != want {
					diffs = append(diffs, fmt.Sprintf("nr %#x: %#x, Docker's %#x", nr, got, want))
				}
			}
			if len(diffs) > 0 {
				if len(diffs) > 30 {
					diffs = append(diffs[:30], fmt.Sprintf("and %d more", len(diffs)-30))
				}
				t.Fatalf("decisions differ:\n%s", strings.Join(diffs, "\n"))
			}
		})
	}
}
