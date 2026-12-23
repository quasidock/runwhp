package guestproc

import (
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// TestFreeBSDSignal checks the numbers against FreeBSD's sys/signal.h.
func TestFreeBSDSignal(t *testing.T) {
	for name, want := range map[string]int{
		"HUP": 1, "INT": 2, "QUIT": 3, "ILL": 4, "TRAP": 5, "ABRT": 6, "FPE": 8, "KILL": 9, "BUS": 10, "SEGV": 11, "SYS": 12,
		"PIPE": 13, "ALRM": 14, "TERM": 15, "URG": 16, "STOP": 17, "TSTP": 18, "CONT": 19, "CHLD": 20, "TTIN": 21, "TTOU": 22,
		"IO": 23, "XCPU": 24, "XFSZ": 25, "VTALRM": 26, "PROF": 27, "WINCH": 28, "USR1": 30, "USR2": 31, "RTMIN": 65, "RTMIN+1": 66,
		"STKFLT": 0, "PWR": 0,
	} {
		n, err := guestspec.ParseSignal(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := freebsdSignal(n); got != want {
			t.Errorf("SIG%s, Linux's %d, is %d; want %d", name, n, got, want)
		}
	}
}
