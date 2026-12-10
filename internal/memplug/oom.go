package memplug

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Counter is the value of the line "name value" in a file of such lines,
// as memory.events and /proc/vmstat are, or 0 if there is none.
func Counter(data []byte, name string) uint64 {
	for _, line := range bytes.Split(data, []byte("\n")) {
		if v, ok := bytes.CutPrefix(line, []byte(name+" ")); ok {
			n, _ := strconv.ParseUint(string(bytes.TrimSpace(v)), 10, 64)
			return n
		}
	}
	return 0
}

// OOMSummary describes the guest's memory as an OOM kill left it, for the
// host's log: from /proc/zoneinfo, each zone's free pages, its min
// watermark and what it manages, and from /proc/meminfo, given as kB
// lines, what tmpfs and the kernel hold. global says the kill was the
// guest's, not the container's cgroup's.
func OOMSummary(global bool, zoneinfo, meminfo []byte) string {
	var b strings.Builder
	if global {
		b.WriteString("the guest ran out")
	} else {
		b.WriteString("the container reached its limit")
	}
	const page = 4096
	mib := func(pages uint64) uint64 { return pages * page >> 20 }
	zone := ""
	var free, low, managed uint64
	flush := func() {
		if zone != "" && managed > 0 {
			fmt.Fprintf(&b, "; %s free %d MiB, min %d, managed %d", zone, mib(free), mib(low), mib(managed))
		}
		zone, free, low, managed = "", 0, 0, 0
	}
	for _, line := range strings.Split(string(zoneinfo), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) >= 4 && f[0] == "Node" && f[2] == "zone":
			flush()
			zone = f[3]
		case zone == "" || len(f) < 2:
		case f[0] == "pages" && len(f) >= 3 && f[1] == "free":
			free, _ = strconv.ParseUint(f[2], 10, 64)
		case f[0] == "min":
			low, _ = strconv.ParseUint(f[1], 10, 64)
		case f[0] == "managed":
			managed, _ = strconv.ParseUint(f[1], 10, 64)
		}
	}
	flush()
	for _, name := range []string{"MemTotal", "MemFree", "MemAvailable", "Shmem", "Slab", "PageTables", "Percpu"} {
		if v, ok := kB(meminfo, name); ok {
			fmt.Fprintf(&b, "; %s %d MiB", name, v>>10)
		}
	}
	return b.String()
}

// Reserve is what the kernel keeps back, by /proc/zoneinfo, from the pages
// a container's processes and tmpfs use: in each zone, its high watermark
// and the most it protects from allocations that could have been made
// above it, as the kernel's totalreserve_pages counts them.
func Reserve(zoneinfo []byte) uint64 {
	const page = 4096
	var total, high, protect uint64
	inZone := false
	flush := func() {
		total += high + protect
		high, protect = 0, 0
	}
	for _, line := range strings.Split(string(zoneinfo), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) >= 4 && f[0] == "Node" && f[2] == "zone":
			flush()
			inZone = true
		case !inZone || len(f) < 2:
		case f[0] == "high": // the watermark; a per-CPU list's is "high:"
			high, _ = strconv.ParseUint(f[1], 10, 64)
		case f[0] == "protection:":
			for _, v := range strings.FieldsFunc(strings.Join(f[1:], ""), func(r rune) bool { return r == '(' || r == ')' || r == ',' }) {
				if n, err := strconv.ParseUint(v, 10, 64); err == nil {
					protect = max(protect, n)
				}
			}
		}
	}
	flush()
	return total * page
}

// kB is the value, in kB, of name in /proc/meminfo.
func kB(meminfo []byte, name string) (uint64, bool) {
	for _, line := range bytes.Split(meminfo, []byte("\n")) {
		if v, ok := bytes.CutPrefix(line, []byte(name+":")); ok {
			f := bytes.Fields(v)
			if len(f) == 0 {
				return 0, false
			}
			n, err := strconv.ParseUint(string(f[0]), 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}
