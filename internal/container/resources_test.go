package container

import (
	"errors"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
)

func TestQuotaNanoCPUs(t *testing.T) {
	for _, c := range []struct {
		quota, period, want int64
		ok                  bool
	}{
		{0, 0, 0, true}, {-1, 0, 0, true}, {0, 50000, 0, true},
		{50000, 0, 5e8, true}, {150000, 50000, 3e9, true}, {1000, 1000000, 1e6, true},
		{999, 0, 0, false}, {50000, 999, 0, false}, {50000, 1000001, 0, false}, {1 << 62, 0, 0, false},
	} {
		got, err := QuotaNanoCPUs(c.quota, c.period)
		if got != c.want || (err == nil) != c.ok {
			t.Errorf("%d of %d: %d, %v; want %d", c.quota, c.period, got, err, c.want)
		}
	}
}

func TestNanoCPUs(t *testing.T) {
	for _, c := range []struct {
		nano     int64
		cpus     int
		recorded int64
	}{{1e7, 1, 1e7}, {5e8, 1, 5e8}, {1e9, 1, 0}, {15e8, 2, 15e8}, {4e9, 4, 0}} {
		cfg := &Config{PidsLimit: 7}
		cfg.SetNanoCPUs(c.nano)
		if cfg.CPUs != c.cpus || cfg.NanoCPUs != c.recorded || cfg.AllNanoCPUs() != c.nano {
			t.Errorf("%d: %d CPUs, %d recorded, %d in all", c.nano, cfg.CPUs, cfg.NanoCPUs, cfg.AllNanoCPUs())
		}
		// In its own VM, a whole number of CPUs needs no quota; in a larger
		// one it does.
		if got, want := cfg.Limits(cfg.CPUs), (guestspec.Limits{NanoCPUs: c.recorded, PidsLimit: 7}); got != want {
			t.Errorf("%d: limits %+v, want %+v", c.nano, got, want)
		}
		if got := cfg.Limits(8); got.NanoCPUs != c.nano {
			t.Errorf("%d with 8 vCPUs: %+v", c.nano, got)
		}
	}
}

func TestResources(t *testing.T) {
	c := &Config{CPUs: 4, Memory: 512 << 20, PidsLimit: 5, Restart: RestartPolicy{Name: RestartAlways}}
	if n := c.With(Resources{}); n.CPUs != 4 || n.Memory != c.Memory || n.PidsLimit != 5 || n.Restart != c.Restart {
		t.Errorf("nothing changed made %+v", n)
	}
	n := c.With(Resources{NanoCPUs: 15e8, Memory: 1 << 30, PidsLimit: -1})
	if n.CPUs != 2 || n.NanoCPUs != 15e8 || n.Memory != 1<<30 || n.PidsLimit != 0 || c.CPUs != 4 || c.PidsLimit != 5 {
		t.Errorf("%+v from %+v", n, c)
	}
	for _, x := range []struct {
		r  Resources
		ok bool
	}{
		{Resources{NanoCPUs: 5e8}, true}, {Resources{NanoCPUs: 4e9, PidsLimit: 3, Memory: 512 << 20}, true},
		{Resources{NanoCPUs: 41e8}, false}, {Resources{Memory: 1 << 30}, false},
	} {
		err := x.r.CheckRunning(c, 4, 0)
		if x.ok && err != nil || !x.ok && !errors.Is(err, ErrResourcesRunning) {
			t.Errorf("%+v: %v", x.r, err)
		}
	}
	// A VM that grows can have its memory changed, as far as it can grow.
	for _, x := range []struct {
		mem uint64
		ok  bool
	}{{1 << 30, true}, {128 << 20, true}, {4 << 30, true}, {4<<30 + 2<<20, false}} {
		err := Resources{Memory: x.mem}.CheckRunning(c, 4, 4<<30)
		if x.ok && err != nil || !x.ok && !errors.Is(err, ErrResourcesRunning) {
			t.Errorf("%d MiB in a VM that grows to 4 GiB: %v", x.mem>>20, err)
		}
	}
}
