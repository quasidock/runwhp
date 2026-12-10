package memplug

import (
	"os"
	"testing"
)

func TestCounter(t *testing.T) {
	events := []byte("low 0\nhigh 4127\nmax 0\noom 0\noom_kill 1\noom_group_kill 0\n")
	for name, want := range map[string]uint64{"high": 4127, "oom": 0, "oom_kill": 1, "oom_group_kill": 0, "none": 0} {
		if got := Counter(events, name); got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
}

func TestOOMSummary(t *testing.T) {
	zoneinfo := []byte(`Node 0, zone      DMA
  per-node stats
      nr_inactive_anon 12
  pages free     3584
        boost    0
        min      22
        low      27
        high     32
        spanned  4095
        present  3998
        managed  3840
Node 0, zone    DMA32
  pages free     1024
        boost    0
        min      1280
        low      1600
        managed  60000
Node 0, zone   Normal
  pages free     0
        min      0
        managed  0
Node 0, zone  Movable
  pages free     51200
        min      100
        managed  524288
`)
	meminfo := []byte("MemTotal:        2662400 kB\nMemFree:          212000 kB\nMemAvailable:      90000 kB\nShmem:           2097152 kB\nSlab:              30720 kB\n")
	got := OOMSummary(true, zoneinfo, meminfo)
	want := "the guest ran out; DMA free 14 MiB, min 0, managed 15; DMA32 free 4 MiB, min 5, managed 234; Movable free 200 MiB, min 0, managed 2048; MemTotal 2600 MiB; MemFree 207 MiB; MemAvailable 87 MiB; Shmem 2048 MiB; Slab 30 MiB"
	if got != want {
		t.Errorf("summary:\n%s\nwant\n%s", got, want)
	}
	if got := OOMSummary(false, nil, nil); got != "the container reached its limit" {
		t.Errorf("cgroup's, nothing else: %q", got)
	}
}

// TestReserve reads what the kernel keeps back in a guest of a 4 GiB
// container grown to 2410 MiB: each zone's high watermark and largest
// protection, in pages, DMA's 27 and 2395, DMA32's 420 and 2176, Normal's
// 735 and 14336, and Movable's 1274; the per-CPU lists' "high:" are not
// watermarks.
func TestReserve(t *testing.T) {
	zones, err := os.ReadFile("testdata/zoneinfo-grown.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := uint64(27+2395+420+2176+735+14336+1274) * 4096
	if got := Reserve(zones); got != want {
		t.Errorf("Reserve = %d pages, want %d", got/4096, want/4096)
	}
	if got := Reserve(nil); got != 0 {
		t.Errorf("Reserve of nothing = %d", got)
	}
}
