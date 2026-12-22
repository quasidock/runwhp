//go:build windows

package e2e

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// meminfoField reads a field of /proc/meminfo output, in bytes.
func meminfoField(t *testing.T, out, field string) uint64 {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(field) + `:\s+(\d+) kB$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no %s in %q", field, out)
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	return n << 10
}

// TestMemInfo checks the container's own /proc/meminfo in a guest that
// grows, which boots on less than the container's memory: MemTotal is the
// container's memory, MemAvailable is no more and falls as the container
// uses memory, the container's process, execs and procps' free read the
// same, and a member reads its own.
func TestMemInfo(t *testing.T) {
	parallel(t)
	if otherKernel() {
		t.Skip("a guest on another kernel boots with all its memory, and keeps the kernel's meminfo")
	}
	bigMemory(t, 1)
	name := newName(t)
	detached(t, "--name", name, "-m", "1g", "--tmpfs", "/t:size=600m", alpine, "sleep", "300")
	meminfo := func() string {
		t.Helper()
		r := execIn(t, name, "cat", "/proc/meminfo")
		if r.code != 0 {
			t.Fatalf("reading /proc/meminfo: %+v", r)
		}
		return r.stdout
	}
	before := meminfo()
	if got := memTotal(t, before); got != 1<<30 {
		t.Errorf("MemTotal is %d MiB; want the container's 1024", got>>20)
	}
	if guest := guestMemory(t, name); guest == 0 || guest >= 1<<30 {
		t.Errorf("the guest has %d MiB (0 if it does not grow): it did not boot on less", guest>>20)
	}
	avail := meminfoField(t, before, "MemAvailable")
	if avail > 1<<30 || avail < 900<<20 {
		t.Errorf("an idle container's MemAvailable is %d MiB of 1024", avail>>20)
	}
	// A tmpfs file is the container's memory, as shmem, which is not
	// reclaimable.
	if r := execIn(t, name, "sh", "-c", "head -c 314572800 /dev/zero >/t/f"); r.code != 0 {
		t.Fatalf("filling 300 MiB: %+v", r)
	}
	if after := meminfoField(t, meminfo(), "MemAvailable"); after+280<<20 > avail {
		t.Errorf("MemAvailable went from %d MiB to %d with 300 MiB in a tmpfs", avail>>20, after>>20)
	}

	r := run(t, "-m", "768m", alpine, "cat", "/proc/meminfo")
	if r.code != 0 || memTotal(t, r.stdout) != 768<<20 {
		t.Errorf("the container's process: %+v", r)
	}
	// kind's node image has procps, whose free reads /proc/meminfo, as
	// top and kubelet do.
	r = run(t, "-m", "1g", "--entrypoint", "free", mirrored(t, kindNode), "-m")
	if f := strings.Fields(lineWith(r.stdout, "Mem:")); r.code != 0 || len(f) < 2 || f[1] != "1024" {
		t.Errorf("procps free -m: %+v", r)
	}
	r = run(t, "--network", "container:"+name, "-m", "300m", alpine, "cat", "/proc/meminfo")
	if r.code != 0 || memTotal(t, r.stdout) != 300<<20 {
		t.Errorf("a member with -m 300m: %+v", r)
	}
}

// lineWith returns the first line of out that holds s, or "".
func lineWith(out, s string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, s) {
			return line
		}
	}
	return ""
}
