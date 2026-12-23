package vm

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestICR(t *testing.T) {
	for _, c := range []struct {
		icr  icr
		from uint32
		to   []uint32 // of 4
	}{
		{0x02000000_00004500, 0, []uint32{2}},           // INIT to APIC 2
		{0x02000000_00004610, 0, []uint32{2}},           // SIPI, vector 10
		{0x06000000_00004d00, 0, []uint32{1, 2}},        // a logical destination
		{0xff000000_00004500, 0, []uint32{0, 1, 2, 3}},  // broadcast
		{0x02000000_00044500, 1, []uint32{1}},           // to itself
		{0x00000000_00084500, 1, []uint32{0, 1, 2, 3}},  // all
		{0x00000000_000c4600, 1, []uint32{0, 2, 3}},     // all others
		{0x07000000_00004500, 0, nil},                   // one there is not
		{0x02000000_0000c500 &^ 0x4000, 0, []uint32{2}}, // INIT's end
	} {
		var to []uint32
		for i := range uint32(4) {
			if c.icr.names(i, c.from) {
				to = append(to, i)
			}
		}
		if !slices.Equal(to, c.to) {
			t.Errorf("%#x from %d goes to %v, want %v", uint64(c.icr), c.from, to, c.to)
		}
	}
	if c := icr(0x4610); c.kind() != icrSipi || c.vector() != 0x10 || c.deassert() {
		t.Errorf("a SIPI: kind %d, vector %#x, end %v", c.kind(), c.vector(), c.deassert())
	}
	if !icr(0x8500).deassert() || icr(0xc500).deassert() || icr(0x4500).deassert() {
		t.Error("the end of an INIT is not told from an INIT")
	}
}

// TestStarter starts a vCPU as FreeBSD does, INIT, its end, and two SIPIs:
// it is started once, and the sender goes on only once it has run, however
// late that is.
func TestStarter(t *testing.T) {
	const initTo, endTo, sipiTo = icr(0xc500), icr(0x8500), icr(0x4610)
	to := func(c icr, index int) icr { return c | icr(index)<<56 }
	synctest.Test(t, func(t *testing.T) {
		var sent []string
		var ran [3]atomic.Bool
		s := newStarter(3, func(kind, index, vector uint32) error {
			sent = append(sent, fmt.Sprintf("%d to %d, %#x", kind, index, vector))
			return nil
		}, func(index uint32) bool { return ran[index].Load() })
		stop := make(chan struct{})
		if !s.wait(0, stop) {
			t.Error("the boot processor waits")
		}
		up := make(chan bool, 1)
		go func() {
			ok := s.wait(1, stop)
			time.Sleep(20 * time.Second) // the host is busy
			ran[1].Store(true)
			up <- ok
		}()
		synctest.Wait()
		began := time.Now()
		for _, c := range []icr{to(initTo, 1), to(endTo, 1)} {
			if err := s.interrupt(0, c, stop); err != nil {
				t.Fatal(err)
			}
		}
		if len(up) != 0 || time.Since(began) != 0 {
			t.Errorf("after INIT: started %v, after %s", len(up) != 0, time.Since(began))
		}
		if err := s.interrupt(0, to(sipiTo, 1), stop); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited < 20*time.Second || waited > 21*time.Second {
			t.Errorf("the sender went on after %s", waited)
		}
		if !<-up {
			t.Error("vCPU 1 may not run")
		}
		s.interrupt(0, to(sipiTo, 1), stop) // the second does nothing
		if want := []string{"6 to 1, 0x10"}; !slices.Equal(sent, want) {
			t.Errorf("sent %q, want %q", sent, want)
		}

		// Reset and started again, as a kernel does with a processor it had
		// taken down, it gets both.
		sent = nil
		for _, c := range []icr{to(initTo, 1), to(endTo, 1), to(sipiTo, 1), to(sipiTo, 1)} {
			s.interrupt(0, c, stop)
		}
		if want := []string{"5 to 1, 0x0", "6 to 1, 0x10"}; !slices.Equal(sent, want) {
			t.Errorf("sent %q, want %q", sent, want)
		}

		// The guest's end ends every wait.
		done := make(chan bool, 2)
		go func() { done <- s.wait(2, stop) }()
		synctest.Wait()
		close(stop)
		if <-done {
			t.Error("a vCPU never started may run")
		}
		s.interrupt(0, to(sipiTo, 2), stop)

		s = newStarter(2, func(_, _, _ uint32) error { return errors.New("no") }, func(uint32) bool { return true })
		if err := s.interrupt(0, to(sipiTo, 1), make(chan struct{})); err == nil {
			t.Error("a SIPI that failed was not told")
		}
	})
}
