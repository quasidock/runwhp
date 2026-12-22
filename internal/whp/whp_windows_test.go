//go:build windows

package whp

import (
	"errors"
	"sync"
	"testing"
	"unsafe"
)

func testPartition(t testing.TB) *Partition {
	t.Helper()
	if !Present() {
		t.Skip("no Windows hypervisor")
	}
	p, err := CreatePartition()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	n, mode := uint32(1), uint32(ApicModeXApic)
	if err := errors.Join(p.SetProperty(PropProcessorCount, unsafe.Pointer(&n), 4),
		p.SetProperty(PropLocalApicEmulationMode, unsafe.Pointer(&mode), 4), p.Setup(), p.CreateVP(0)); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestClosedPartition makes every call that other threads may make while,
// and after, the partition is closed: none may reach Windows then.
func TestClosedPartition(t *testing.T) {
	calls := map[string]func(*Partition) error{
		"MapGpa":           func(p *Partition) error { return p.MapGpa(0, 0, 4096, MapRead) },
		"UnmapGpa":         func(p *Partition) error { return p.UnmapGpa(0, 4096) },
		"PopulateGpa":      func(p *Partition) error { return p.PopulateGpa(0, 4096) },
		"PopulateGpaRead":  func(p *Partition) error { return p.PopulateGpaRead(0, 4096) },
		"RequestInterrupt": func(p *Partition) error { return p.RequestInterrupt(0, 0, 0, 0x40) },
		"VPRuntime":        func(p *Partition) error { _, _, err := p.VPRuntime(0); return err },
		"Cancel":           func(p *Partition) error { p.Cancel(0); return ErrClosed },
	}
	for range 20 {
		p := testPartition(t)
		var wg sync.WaitGroup
		ready := make(chan struct{}, len(calls))
		for _, f := range calls {
			wg.Go(func() {
				ready <- struct{}{}
				for range 200 {
					f(p)
				}
			})
		}
		<-ready
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		for name, f := range calls {
			if err := f(p); !errors.Is(err, ErrClosed) {
				t.Errorf("%s after Close: %v", name, err)
			}
		}
		if err := p.Close(); err != nil {
			t.Errorf("a second Close: %v", err)
		}
		wg.Wait()
	}
}

// BenchmarkRequestInterrupt has many threads interrupt one vCPU, for what
// guarding the partition costs.
func BenchmarkRequestInterrupt(b *testing.B) {
	p := testPartition(b)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			p.RequestInterrupt(0, 0, 0, 0x40)
		}
	})
}
