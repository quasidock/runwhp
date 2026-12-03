package container

import (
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
