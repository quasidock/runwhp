package vm

import "testing"

// TestUARTLoopback checks that what a driver writes to test the port in
// loopback mode is not taken for output.
func TestUARTLoopback(t *testing.T) {
	var lines []string
	u := newUART(func() {}, func(l string) { lines = append(lines, l) })
	write := func(s string) {
		for _, c := range []byte(s) {
			u.write(0, c)
		}
	}
	write("one\n")
	u.write(4, 0x10)
	write("a test\n")
	u.write(4, 0)
	write("two\n")
	if len(lines) != 2 || lines[0] != "one" || lines[1] != "two" {
		t.Errorf("the lines are %q", lines)
	}
}
