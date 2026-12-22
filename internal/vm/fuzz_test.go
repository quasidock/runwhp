package vm

import (
	"encoding/binary"
	"testing"
)

// FuzzDecode decodes any bytes as the instruction behind a device's exit,
// which a guest can change under its other processors.
func FuzzDecode(f *testing.F) {
	for _, code := range [][]byte{{0x89, 0x02}, {0x44, 0x8b, 0x04, 0x25, 1, 2, 3, 4}, {0x0f, 0xb6, 0x40, 8}, {0x66, 0x41, 0x89, 0x84, 0x24, 0, 1, 0, 0}, {0x48}, {}} {
		f.Add(code)
	}
	f.Fuzz(func(t *testing.T, code []byte) {
		opcode(code)
		op, ok := decodeMov(code)
		if !ok {
			return
		}
		if op.length < 2 || op.length > len(code) || op.length > 15 {
			t.Errorf("% x is %d bytes long", code, op.length)
		}
		if op.reg < 0 || op.reg > 15 || op.size != 1 && op.size != 2 && op.size != 4 && op.size != 8 {
			t.Errorf("% x moves %d bytes with register %d", code, op.size, op.reg)
		}
		if again, ok := decodeMov(code[:op.length]); !ok || again != op {
			t.Errorf("% x: %+v, and %+v of its own bytes alone", code, op, again)
		}
	})
}

// FuzzIOAPIC writes the I/O APIC's registers and pulses its lines.
func FuzzIOAPIC(f *testing.F) {
	f.Add([]byte{0, 0x18, 0, 0, 0, 1, 0x31, 0, 0, 0, 2, 4, 0, 0, 0})
	f.Fuzz(func(t *testing.T, in []byte) {
		a, _ := testIOAPIC()
		for ; len(in) >= 5; in = in[5:] {
			v := binary.LittleEndian.Uint32(in[1:])
			switch in[0] % 4 {
			case 0:
				a.write(0, v)
			case 1:
				a.write(0x10, v)
			case 2:
				a.pulse(int(int32(v)))
			case 3:
				a.write(uint64(v), v)
				a.read(uint64(v))
			}
			a.read(0x10)
		}
	})
}
