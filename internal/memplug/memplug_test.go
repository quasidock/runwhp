package memplug

import "testing"

const mib = 1 << 20

func TestLayoutFor(t *testing.T) {
	for _, c := range []struct {
		limit uint64
		want  Layout
	}{
		{6 * mib, Layout{Base: 6 * mib}},
		{256 * mib, Layout{Base: 256 * mib}},
		{511 * mib, Layout{Base: 511 * mib}},
		{512 * mib, Layout{Base: Base, Cap: 256 * mib}},
		{7852 * mib, Layout{Base: Base, Cap: 7596 * mib}},
		{1023*mib + 512<<10, Layout{Base: Base, Cap: 764 * mib}},
	} {
		if got := LayoutFor(c.limit); got != c.want {
			t.Errorf("LayoutFor(%d MiB) = %+v, want %+v", c.limit/mib, got, c.want)
		}
	}
	if CapFor(100*mib) != 0 || CapFor(Base) != 0 {
		t.Error("a limit under the base has room to plug")
	}
}

func TestHigh(t *testing.T) {
	limit := uint64(7852 * mib)
	for _, c := range []struct{ total, want uint64 }{
		{220 * mib, 134 * mib},                      // booted on the base: 64 MiB and a tenth
		{4000 * mib, 3536 * mib},                    // grown
		{70 * mib, 0},                               // less than the headroom: none
		{limit - 200*mib, 0},                        // all it can have, but for what the kernel keeps
		{7252 * mib, 7252*mib - Headroom(7252*mib)}, // not yet
	} {
		if got := High(c.total, 0, limit); got != c.want {
			t.Errorf("High(%d MiB) = %d MiB, want %d MiB", c.total/mib, got/mib, c.want/mib)
		}
	}
	// What the kernel keeps back is kept under memory.high too.
	if got, want := High(1898*mib, 58*mib, limit), 1898*mib-Headroom(1898*mib)-58*mib; got != want {
		t.Errorf("High with a reserve = %d MiB, want %d MiB", got/mib, want/mib)
	}
	if got := High(150*mib, 80*mib, limit); got != 0 {
		t.Errorf("High of a guest under its headroom and reserve = %d MiB, want none", got/mib)
	}
	// The headroom is no reason to lift memory.high while there is more to
	// plug: a 4 GiB container's guest at 3700 MiB keeps it.
	if got := High(3700*mib, 0, 4096*mib); got != 3700*mib-Headroom(3700*mib) {
		t.Errorf("High at 3700 MiB of 4096 = %d MiB, want it held", got/mib)
	}
	if got := High(3900*mib, 0, 4096*mib); got != 0 {
		t.Errorf("High at 3900 MiB of 4096 = %d MiB, want it lifted", got/mib)
	}
}

// A crossing while a plug is on its way grows the guest as soon as that
// plug is in, rather than once the container crosses again: a writer fast
// enough fills what the plug brings first, and is killed before it can.
func TestPolicyGrowsAfterPendingPlug(t *testing.T) {
	p := &Policy{Base: Base, Cap: 3840 * mib}
	if got, ok := p.Next(Report{MemTotal: 220 * mib, MemAvailable: 40 * mib, High: 1}, 0, 0); !ok || got != 256*mib {
		t.Fatalf("first crossing: %d MiB, %v", got/mib, ok)
	}
	if _, ok := p.Plugged(256*mib, 256*mib); ok {
		t.Error("grew after a plug with no crossing meanwhile")
	}
	if got, ok := p.Next(Report{MemTotal: 476 * mib, MemAvailable: 40 * mib, High: 2}, 256*mib, 256*mib); !ok || got != 512*mib {
		t.Fatalf("second crossing: %d MiB, %v", got/mib, ok)
	}
	// Crossed again while the plug to 512 MiB is half in: nothing yet.
	if _, ok := p.Next(Report{MemTotal: 600 * mib, MemAvailable: 40 * mib, High: 3}, 384*mib, 512*mib); ok {
		t.Error("grew while a plug was pending")
	}
	if _, ok := p.Plugged(448*mib, 512*mib); ok {
		t.Error("grew before the plug was in")
	}
	// In: a quarter of 512 MiB is 128, less than 256 MiB.
	if got, ok := p.Plugged(512*mib, 512*mib); !ok || got != 768*mib {
		t.Fatalf("plug in: %d MiB, %v", got/mib, ok)
	}
	if _, ok := p.Plugged(768*mib, 768*mib); ok {
		t.Error("grew twice for one crossing")
	}
	// A crossing pending when the container frees memory: nothing more.
	if _, ok := p.Next(Report{MemTotal: 1000 * mib, MemAvailable: 40 * mib, High: 4}, 512*mib, 768*mib); ok {
		t.Error("grew while a plug was pending")
	}
	if _, ok := p.Next(Report{MemTotal: 1000 * mib, MemAvailable: 700 * mib, High: 4}, 768*mib, 768*mib); ok {
		t.Error("shrank on the first idle report")
	}
	if _, ok := p.Plugged(768*mib, 768*mib); ok {
		t.Error("grew for a crossing the container has since left behind")
	}
}

func TestPolicyGrows(t *testing.T) {
	p := &Policy{Base: Base, Cap: 1024 * mib}
	// Crossing memory.high with little available plugs at least 256 MiB.
	if got, ok := p.Next(Report{MemTotal: 220 * mib, MemAvailable: 40 * mib, High: 1}, 0, 0); !ok || got != 256*mib {
		t.Fatalf("first crossing: %d MiB, %v", got/mib, ok)
	}
	// Not again while that plug is on its way.
	if _, ok := p.Next(Report{MemTotal: 300 * mib, MemAvailable: 40 * mib, High: 2}, 128*mib, 256*mib); ok {
		t.Error("grew while a plug was pending")
	}
	// The same count again is no crossing.
	if _, ok := p.Next(Report{MemTotal: 470 * mib, MemAvailable: 40 * mib, High: 2}, 256*mib, 256*mib); ok {
		t.Error("grew without a crossing")
	}
	// A quarter of what is plugged, once that is more than 256 MiB,
	// rounded up to a step.
	if got, ok := p.Next(Report{MemTotal: 470 * mib, MemAvailable: 40 * mib, High: 3}, 256*mib, 256*mib); !ok || got != 512*mib {
		t.Fatalf("second crossing: %d MiB, %v", got/mib, ok)
	}
	if got, ok := p.Next(Report{MemTotal: 1500 * mib, MemAvailable: 40 * mib, High: 4}, 896*mib, 896*mib); !ok || got != 1024*mib {
		t.Fatalf("at the cap: %d MiB, %v", got/mib, ok)
	}
	if _, ok := p.Next(Report{MemTotal: 1250 * mib, MemAvailable: 40 * mib, High: 5}, 1024*mib, 1024*mib); ok {
		t.Error("grew past the cap")
	}
	// A crossing with plenty reclaimable is the container's own limit at
	// work, not the guest's: nothing is plugged.
	q := &Policy{Base: Base, Cap: 1024 * mib}
	if _, ok := q.Next(Report{MemTotal: 1000 * mib, MemAvailable: 400 * mib, High: 1}, 512*mib, 512*mib); ok {
		t.Error("grew with 400 MiB available")
	}
}

func TestPolicyShrinks(t *testing.T) {
	p := &Policy{Base: Base, Cap: 4096 * mib}
	idle := Report{MemTotal: 2200 * mib, MemAvailable: 2000 * mib}
	for i := range idleReports - 1 {
		if _, ok := p.Next(idle, 2048*mib, 2048*mib); ok {
			t.Fatalf("shrank after %d idle reports", i+1)
		}
	}
	// 200 MiB used: 250 kept, all within the base.
	if got, ok := p.Next(idle, 2048*mib, 2048*mib); !ok || got != 0 {
		t.Fatalf("shrank to %d MiB, %v", got/mib, ok)
	}
	// A busy report starts the count again.
	p.Next(idle, 2048*mib, 2048*mib)
	p.Next(Report{MemTotal: 2200 * mib, MemAvailable: 500 * mib}, 2048*mib, 2048*mib)
	p.Next(idle, 2048*mib, 2048*mib)
	if _, ok := p.Next(idle, 2048*mib, 2048*mib); ok {
		t.Error("shrank after a busy report")
	}
	// 1000 MiB used: 1250 kept, 994 past the base, rounded up to 1024.
	q := &Policy{Base: Base, Cap: 4096 * mib}
	half := Report{MemTotal: 3300 * mib, MemAvailable: 2300 * mib}
	var got uint64
	var ok bool
	for range idleReports {
		got, ok = q.Next(half, 3072*mib, 3072*mib)
	}
	if !ok || got != 1024*mib {
		t.Errorf("shrank to %d MiB, %v", got/mib, ok)
	}
	// Less than a step to give back is left as it is.
	for range idleReports {
		got, ok = q.Next(half, 1100*mib, 1100*mib)
	}
	if ok {
		t.Errorf("shrank by less than a step, to %d MiB", got/mib)
	}
}

// A guest with half its memory available is not idle while its use grows,
// as a writer starved of the host's processors makes it: TestMemoryPluggedStress
// lost a fill as the guest gave back what it was filling.
func TestPolicyKeepsGrowingGuest(t *testing.T) {
	p := &Policy{Base: Base, Cap: 3840 * mib}
	for i, avail := range []uint64{800, 750, 700, 650, 600, 550} {
		if got, ok := p.Next(Report{MemTotal: 1000 * mib, MemAvailable: avail * mib}, 768*mib, 768*mib); ok {
			t.Fatalf("report %d, %d MiB used: shrank to %d MiB", i, 1000-avail, got/mib)
		}
	}
	// Once its use stops growing, it is idle.
	var ok bool
	for range idleReports {
		_, ok = p.Next(Report{MemTotal: 1000 * mib, MemAvailable: 540 * mib}, 768*mib, 768*mib)
	}
	if !ok {
		t.Error("did not shrink once use stopped growing")
	}
}

// A container that reads back the page cache it lost is short of memory,
// though MemAvailable counts that cache: kind's node, in a guest that
// booted on 256 MiB, re-read its binaries about 3,500 pages a second, and
// the host plugged nothing, its crossings having plenty "available".
func TestPolicyThrash(t *testing.T) {
	const s = int64(1e9)
	p := &Policy{Base: Base, Cap: 2048 * mib}
	cache := func(high, thrash uint64, at int64) Report {
		return Report{MemTotal: 1000 * mib, MemAvailable: 400 * mib, High: high, Thrash: thrash, At: at}
	}
	// The first count only starts the measure.
	if _, ok := p.Next(cache(1, 0, 10*s), 512*mib, 512*mib); ok {
		t.Fatal("grew on the first count")
	}
	// 4096 pages in a second, 16 MiB/s: the crossing grows the guest.
	if got, ok := p.Next(cache(2, 4096, 11*s), 512*mib, 512*mib); !ok || got != 768*mib {
		t.Fatalf("crossing while thrashing: %d MiB, %v", got/mib, ok)
	}
	// A count less than thrashWindow later keeps the measure as it was.
	if got, ok := p.Next(cache(3, 4096, 11*s+s/10), 768*mib, 768*mib); !ok || got != 1024*mib {
		t.Fatalf("crossing 100 ms later: %d MiB, %v", got/mib, ok)
	}
	// Not idle while it thrashes, however much is available.
	idle := func(high, thrash uint64, at int64) Report {
		return Report{MemTotal: 1000 * mib, MemAvailable: 600 * mib, High: high, Thrash: thrash, At: at}
	}
	thrash, at := uint64(4096), 11*s
	for i := range idleReports + 1 {
		thrash, at = thrash+8192, at+2*s
		if got, ok := p.Next(idle(3, thrash, at), 1024*mib, 1024*mib); ok {
			t.Fatalf("report %d while thrashing: shrank to %d MiB", i, got/mib)
		}
	}
	// 100 pages a second is no thrash: a crossing with plenty available
	// plugs nothing, and the guest is idle again.
	thrash, at = thrash+1000, at+10*s
	if _, ok := p.Next(cache(4, thrash, at), 1024*mib, 1024*mib); ok {
		t.Fatal("grew at 100 pages a second")
	}
	for i := range idleReports {
		thrash, at = thrash+1000, at+10*s
		if got, ok := p.Next(idle(4, thrash, at), 1024*mib, 1024*mib); ok != (i == idleReports-1) || ok && got != 256*mib {
			t.Fatalf("report %d after the thrash: shrank to %d MiB, %v", i, got/mib, ok)
		}
	}
	// A guest that started again counts from 0: no rate from that.
	q := &Policy{Base: Base, Cap: 2048 * mib}
	q.Next(cache(1, 1<<20, 100*s), 512*mib, 512*mib)
	if _, ok := q.Next(cache(2, 10, s), 512*mib, 512*mib); ok {
		t.Error("grew on a count that went back")
	}
	// An init that counts nothing, At 0, is as before.
	r := &Policy{Base: Base, Cap: 2048 * mib}
	for i := range 3 {
		if _, ok := r.Next(cache(uint64(i+1), 0, 0), 512*mib, 512*mib); ok {
			t.Fatal("grew with no counts")
		}
	}
}

func TestPolicyCapLowered(t *testing.T) {
	p := &Policy{Base: Base, Cap: 512 * mib}
	if got, ok := p.Next(Report{MemTotal: 1500 * mib, MemAvailable: 100 * mib}, 1024*mib, 1024*mib); !ok || got != 512*mib {
		t.Errorf("requested %d MiB, %v, over a cap of 512 MiB", got/mib, ok)
	}
}
