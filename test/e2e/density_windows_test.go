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

// TestLayersDAX checks that a guest on runwhp's kernel reads its image's
// layers in place, from the host's page cache: they are persistent memory,
// pmem0, a partition each, not a disk; every file reads back as it does
// from the disk, and adds nothing to the container's page cache; a write
// to them fails, and the guest goes on; RUNWHP_LAYER_DAX=0 gives the disk;
// and a member, whose layers are disks added to the guest, runs beside
// them.
func TestLayersDAX(t *testing.T) {
	parallel(t)
	ownKernel(t)
	// The digest of every file under /usr, and how much the container's
	// page cache grew reading them, in MiB.
	const read = `cached() { awk '/^Cached:/ {print $2}' /proc/meminfo; }
a=$(cached)
find /usr -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -c1-16
echo $(( ($(cached) - a) / 1024 ))
ls /sys/block | tr '\n' ' '`
	type reading struct {
		digest string
		cached int
		disks  string
	}
	readUsr := func(t *testing.T) reading {
		t.Helper()
		r := run(t, "python:3.12-slim", "sh", "-c", read)
		f := strings.Split(r.stdout, "\n")
		if r.code != 0 || len(f) != 3 {
			t.Fatalf("reading /usr: %+v", r)
		}
		n, err := strconv.Atoi(f[1])
		if err != nil {
			t.Fatalf("reading /usr: %+v", r)
		}
		return reading{f[0], n, f[2]}
	}
	dax := readUsr(t)
	if !strings.Contains(dax.disks, "pmem0 ") || dax.cached > 16 {
		t.Errorf("with the layers read in place, the guest has %q, and reading /usr cached %d MiB", dax.disks, dax.cached)
	}

	t.Run("disk", func(t *testing.T) {
		setEnv(t, "RUNWHP_LAYER_DAX", "0")
		blk := readUsr(t)
		if strings.Contains(blk.disks, "pmem") || blk.cached < 48 {
			t.Errorf("with RUNWHP_LAYER_DAX=0, the guest has %q, and reading /usr cached %d MiB", blk.disks, blk.cached)
		}
		if blk.digest != dax.digest {
			t.Errorf("/usr's files read %s from the disk, %s in place", blk.digest, dax.digest)
		}
	})

	const write = `d=$(cat /sys/block/pmem0/dev)
mknod /tmp/p b ${d%:*} ${d#*:}
cat /sys/block/pmem0/ro
dd if=/dev/zero of=/tmp/p bs=4096 count=1 seek=4 2>&1 | head -1
echo goes on`
	r := run(t, "--privileged", alpine, "sh", "-c", write)
	if r.code != 0 || !strings.HasPrefix(r.stdout, "1\n") || !strings.Contains(r.stdout, "Operation not permitted") || !strings.HasSuffix(r.stdout, "goes on\n") {
		t.Errorf("writing to the layers: %+v", r)
	}

	name := newName(t)
	detached(t, "--name", name, alpine, "sleep", "300")
	expect(t, run(t, "--network", "container:"+name, "python:3.12-slim", "python3", "-c", "print(6 * 7)"), "42\n", 0)
}
