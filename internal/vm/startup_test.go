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

// TestStarter starts a vCPU as kernels do, INIT, its end, and two SIPIs: it
// is started once, and the sender goes on only once it has begun, however
// late that is.
func TestStarter(t *testing.T) {
	const initTo, endTo, sipiTo = icr(0xc500), icr(0x8500), icr(0x4610)
	to := func(c icr, index int) icr { return c | icr(index)<<56 }
	synctest.Test(t, func(t *testing.T) {
		var sent []string
		// What a vCPU did as it was made, 7 here, does not say that it has begun.
		var did [3]atomic.Uint64
		held := 0
		s := newStarter(3, func(kind, index, vector uint32) error {
			sent = append(sent, fmt.Sprintf("%d to %d, %#x", kind, index, vector))
			return nil
		}, func(index uint32) (uint64, error) { return 7 + did[index].Load(), nil }, func() { held++ })
		stop := make(chan struct{})
		go func() {
			time.Sleep(20 * time.Second) // the host is busy
			did[1].Add(1)
		}()
		began := time.Now()
		for _, c := range []icr{to(initTo, 1), to(endTo, 1)} {
			if err := s.interrupt(0, c, stop); err != nil {
				t.Fatal(err)
			}
		}
		if len(sent) != 0 || time.Since(began) != 0 {
			t.Errorf("INIT to one never started: sent %q, after %s", sent, time.Since(began))
		}
		if err := s.interrupt(0, to(sipiTo, 1), stop); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited < 20*time.Second || waited > 21*time.Second {
			t.Errorf("the sender went on after %s", waited)
		}
		s.interrupt(0, to(sipiTo, 1), stop) // the second does nothing
		if want := []string{"6 to 1, 0x10"}; !slices.Equal(sent, want) {
			t.Errorf("sent %q, want %q", sent, want)
		}

		// Reset and started again, as a kernel does with a processor it had
		// taken down, it gets both.
		sent = nil
		go func() { time.Sleep(time.Second); did[1].Add(1) }()
		began = time.Now()
		for _, c := range []icr{to(initTo, 1), to(endTo, 1), to(sipiTo, 1), to(sipiTo, 1)} {
			s.interrupt(0, c, stop)
		}
		if waited := time.Since(began); waited < time.Second || waited > 2*time.Second {
			t.Errorf("the sender of the second start went on after %s", waited)
		}
		if held != 2 {
			t.Errorf("held %d times, for two starts", held)
		}
		if want := []string{"5 to 1, 0x0", "6 to 1, 0x10"}; !slices.Equal(sent, want) {
			t.Errorf("sent %q, want %q", sent, want)
		}

		// The guest's end ends the wait for one that never begins.
		time.AfterFunc(time.Minute, func() { close(stop) })
		began = time.Now()
		if s.interrupt(0, to(sipiTo, 2), stop); time.Since(began) != time.Minute {
			t.Errorf("the guest's end, after a minute, ended the wait after %s", time.Since(began))
		}

		s = newStarter(2, func(_, _, _ uint32) error { return errors.New("no") }, func(uint32) (uint64, error) { return 0, nil }, nil)
		if err := s.interrupt(0, to(sipiTo, 1), make(chan struct{})); err == nil {
			t.Error("a SIPI that failed was not told")
		}
		// Where Windows does not count, nobody waits.
		s = newStarter(2, func(_, _, _ uint32) error { return nil }, func(uint32) (uint64, error) { return 0, errors.New("no") }, nil)
		if err := s.interrupt(0, to(sipiTo, 1), make(chan struct{})); err != nil {
			t.Error(err)
		}
	})
}
