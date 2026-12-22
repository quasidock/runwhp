package memplug

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMeminfo checks a container's meminfo made from a 6.18 guest's, which
// has 239180 kB, and the memory.stat of a container of 1 GiB in it.
func TestMeminfo(t *testing.T) {
	guest, err := os.ReadFile("testdata/meminfo-guest.txt")
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile("testdata/memory-stat.txt")
	if err != nil {
		t.Fatal(err)
	}
	const limit, current = 1 << 30, 2203648
	got := Meminfo(guest, stat, limit, current)

	gotLines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
	guestLines := strings.Split(strings.TrimSuffix(string(guest), "\n"), "\n")
	if len(gotLines) != len(guestLines) {
		t.Fatalf("%d lines, the guest's %d:\n%s", len(gotLines), len(guestLines), got)
	}
	for i := range gotLines {
		g, _, _ := strings.Cut(gotLines[i], ":")
		w, _, _ := strings.Cut(guestLines[i], ":")
		if g != w {
			t.Errorf("line %d is %q, the guest's %q", i+1, g, w)
		}
	}

	free := uint64(limit - current)
	want := map[string]uint64{
		"MemTotal":     limit >> 10,
		"MemFree":      free >> 10,
		"MemAvailable": (free + 1429504 + 21848) >> 10,
		"Buffers":      0,
		"Cached":       1429504 >> 10,
		"Active":       (4096 + 499712) >> 10,
		"Inactive":     (57344 + 929792) >> 10,
		"AnonPages":    122880 >> 10,
		"Mapped":       1040384 >> 10,
		"Slab":         (21848 + 41104) >> 10,
		"KernelStack":  16384 >> 10,
		"PageTables":   262144 >> 10,
		"CommitLimit":  limit >> 11,
		// Not the cgroup's to count: the guest's.
		"VmallocTotal": 34359738367,
		"DirectMap2M":  241664,
		"Committed_AS": 82976,
	}
	for name, v := range want {
		if line := find(got, name); line != fmt.Sprintf("%-16s%8d kB", name+":", v) {
			t.Errorf("%s: %q, want %d kB", name, line, v)
		}
	}
	// Written as the kernel writes it: the value ends in column 24.
	if line := find(got, "MemTotal"); line != "MemTotal:        1048576 kB" {
		t.Errorf("MemTotal line %q", line)
	}

	// Available memory is never more than the limit.
	if line := find(Meminfo(guest, []byte("file 4294967296\n"), limit, 0), "MemAvailable"); line != fmt.Sprintf("%-16s%8d kB", "MemAvailable:", limit>>10) {
		t.Errorf("MemAvailable over the limit: %q", line)
	}
	// Nor is used memory over it.
	if line := find(Meminfo(guest, stat, limit, 2*limit), "MemFree"); line != fmt.Sprintf("%-16s%8d kB", "MemFree:", 0) {
		t.Errorf("MemFree past the limit: %q", line)
	}
	if !bytes.Equal(Meminfo(guest, stat, 0, current), guest) {
		t.Error("no limit changed the guest's meminfo")
	}
}

func find(meminfo []byte, name string) string {
	for _, line := range strings.Split(string(meminfo), "\n") {
		if strings.HasPrefix(line, name+":") {
			return line
		}
	}
	return ""
}

// BenchmarkMeminfo times a container's meminfo, which init makes at each
// open.
func BenchmarkMeminfo(b *testing.B) {
	guest, err := os.ReadFile("testdata/meminfo-guest.txt")
	if err != nil {
		b.Fatal(err)
	}
	stat, err := os.ReadFile("testdata/memory-stat.txt")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		Meminfo(guest, stat, 1<<30, 2203648)
	}
}
