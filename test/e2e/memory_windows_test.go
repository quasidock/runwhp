//go:build windows

package e2e

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/vm"
	"github.com/quasidock/runwhp/internal/whp"
)

// The memory tests run in parallel: what they measure, a guest's memory and
// what its own runwhp has committed, is the container's alone.

// defaultMemory is what runwhp gives a guest without -m: half this
// machine's memory.
func defaultMemory() uint64 { return max(vm.MaxMemory()/2&^(2<<20-1), 512<<20) }

// memTotal reads MemTotal, in bytes, from /proc/meminfo output.
func memTotal(t *testing.T, out string) uint64 {
	t.Helper()
	m := regexp.MustCompile(`MemTotal:\s+(\d+) kB`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no MemTotal in %q", out)
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	return n << 10
}

// guestMemory reports the RAM the guest of running container name has
// now, as stats gives it, or 0 for a guest that does not grow. In a guest
// that grows, the container's /proc/meminfo gives the container's memory
// rather than the guest's.
func guestMemory(t *testing.T, name string) uint64 {
	t.Helper()
	s := statsOf(t, name)[name]
	if s.Error != "" {
		t.Fatalf("stats of %s: %+v", name, s)
	}
	return s.VMMemory
}

// TestMemoryAboveHole boots a guest with RAM above 4 GiB and moves data
// through it. The kernel fills its Normal zone, the RAM above 4 GiB,
// before the RAM below, so a tmpfs file of 512 MiB lands there. The guest
// boots with all its memory, as one on another kernel does.
func TestMemoryAboveHole(t *testing.T) {
	parallel(t)
	setEnv(t, "RUNWHP_VIRTIO_MEM", "0")
	const size = 512 << 20
	script := fmt.Sprintf(`
grep MemTotal /proc/meminfo
grep "System RAM" /proc/iomem
normal() { awk '/zone +Normal/ { z = 1 } z && /pages free/ { print $3; exit }' /proc/zoneinfo; }
echo before $(normal)
head -c %d /dev/urandom | tee /t/f | md5sum
md5sum </t/f
echo after $(normal)`, size)
	// /proc/iomem shows its addresses to CAP_SYS_ADMIN alone.
	r := run(t, "--cap-add", "SYS_ADMIN", "-m", "6g", "--tmpfs", "/t:size=1g", alpine, "sh", "-c", script)
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if total := memTotal(t, r.stdout); total < 6<<30*96/100 || total > 6<<30 {
		t.Errorf("MemTotal is %d MiB with -m 6g", total>>20)
	}
	if !regexp.MustCompile(`(?m)^100000000-[0-9a-f]+ : System RAM$`).MatchString(r.stdout) {
		t.Errorf("no System RAM from 4 GiB in /proc/iomem:\n%s", r.stdout)
	}
	sums := regexp.MustCompile(`(?m)^([0-9a-f]{32})  -$`).FindAllStringSubmatch(r.stdout, -1)
	if len(sums) != 2 || sums[0][1] != sums[1][1] {
		t.Errorf("checksums of what went in and what came out: %q", sums)
	}
	var before, after uint64
	for _, l := range strings.Split(r.stdout, "\n") {
		fmt.Sscanf(l, "before %d", &before)
		fmt.Sscanf(l, "after %d", &after)
	}
	if before < after || (before-after)*4096 < size*3/4 {
		t.Errorf("the Normal zone went from %d to %d free pages: the file is not above 4 GiB", before, after)
	}
}

// TestMemoryDefault checks that a container gets half this machine's
// memory unless -m says otherwise, and that a kept container records it.
// On runwhp's kernel, its guest boots on less and grows: the container's
// memory.max, and the MemTotal of its /proc/meminfo, are the container's
// memory.
func TestMemoryDefault(t *testing.T) {
	parallel(t)
	want := defaultMemory()
	name := newName(t)
	detached(t, "--name", name, alpine, "sleep", "300")
	r := execIn(t, name, "sh", "-c", "grep MemTotal /proc/meminfo; cat /sys/fs/cgroup/memory.max")
	total := memTotal(t, r.stdout)
	if otherKernel() {
		if total < want*95/100 || total > want {
			t.Errorf("MemTotal is %d MiB; want about %d MiB", total>>20, want>>20)
		}
	} else {
		if total != want {
			t.Errorf("MemTotal is %d MiB; want the container's %d MiB", total>>20, want>>20)
		}
		if got := guestMemory(t, name); got == 0 || got > want/2 {
			t.Errorf("the guest has %d MiB of %d MiB: it did not boot on less", got>>20, want>>20)
		}
		if !strings.Contains(r.stdout, fmt.Sprintf("\n%d\n", want)) {
			t.Errorf("memory.max is not %d:\n%s", want, r.stdout)
		}
	}
	if got := stateOf(t, name).Memory; got != want {
		t.Errorf("state records %d bytes of memory; want %d", got, want)
	}
}

func TestMemoryTooLarge(t *testing.T) {
	parallel(t)
	r := run(t, "-m", fmt.Sprintf("%dm", vm.MaxMemory()>>20+2), alpine, "true")
	if r.code != 125 || !strings.Contains(r.stderr, "this machine's memory") {
		t.Errorf("more memory than the machine has: %+v", r)
	}
}

// A process maps more than a growing guest has yet, as on a machine with
// the container's memory: Kafka's JVM commits a heap of 1 GiB at once. A
// limit still holds it, as Docker's does.
func TestMemoryLargeMapping(t *testing.T) {
	parallel(t)
	bigMemory(t, 1)
	dd := "dd if=/dev/zero of=/dev/null bs=1G count=1"
	if r := run(t, alpine, "sh", "-c", dd); r.code != 0 {
		t.Errorf("a buffer of 1 GiB: %+v", r)
	}
	if r := run(t, "-m", "512m", alpine, "sh", "-c", dd); r.code == 0 {
		t.Errorf("a buffer of 1 GiB under -m 512m: %+v", r)
	}
}

// TestMemoryCommittedLazily checks that a guest takes from Windows only
// what it touches: its kernel's page descriptors, 1/64 of the RAM it boots
// with, and what it uses besides.
func TestMemoryCommittedLazily(t *testing.T) {
	parallel(t)
	r := run(t, "--debug", alpine, "true")
	m := regexp.MustCompile(`memory: (\d+) MiB, committed peak (\d+) MiB`).FindStringSubmatch(r.stderr)
	if r.code != 0 || m == nil {
		t.Fatalf("exit %d, no memory statistics in:\n%s", r.code, r.stderr)
	}
	total, _ := strconv.ParseUint(m[1], 10, 64)
	peak, _ := strconv.ParseUint(m[2], 10, 64)
	// 144 MiB besides: with 16 vCPUs, runwhp's kernel touched 236-252 MiB
	// of a 7852 MiB guest that booted with all of it, the 4 MiB more of
	// them since it initialises page structures after boot. One that grows
	// boots on 256 MiB.
	limit := total/64 + 144
	if otherKernel() {
		limit += 64 // WSL's kernel, for one, takes more of its own
	}
	if peak > limit {
		t.Errorf("a %d MiB guest committed %d MiB to run true; want at most %d", total, peak, limit)
	}
	// Chunks are mapped as the guest faults on them, or ahead of that as
	// the boot profile says it will.
	n := regexp.MustCompile(`(\d+) faults, (\d+) chunks prefaulted`).FindStringSubmatch(r.stderr)
	if n == nil || n[1] == "0" && n[2] == "0" {
		t.Errorf("no memory faulted or prefaulted, in:\n%s", r.stderr)
	}
}

// TestMemoryPlugged fills 2 GiB of a container whose guest boots on less:
// memory is plugged as the container needs it, and nothing is killed. Once
// the memory is freed and the guest idle, it is unplugged. update -m
// changes the container's memory while it runs.
func TestMemoryPlugged(t *testing.T) {
	parallel(t)
	if otherKernel() {
		t.Skip("a guest on another kernel boots with all its memory")
	}
	bigMemory(t, 2)
	name := newName(t)
	detached(t, "--name", name, "-m", "4g", "--tmpfs", "/t:size=3g", alpine, "sleep", "300")
	total := func() uint64 {
		t.Helper()
		return guestMemory(t, name)
	}
	if r := execIn(t, name, "sh", "-c", "ls /sys/bus/virtio/drivers/virtio_mem | grep -q virtio"); r.code != 0 {
		t.Fatalf("no device is bound to the virtio_mem driver: %+v", r)
	}
	if before := total(); before == 0 || before > 512<<20 {
		t.Fatalf("the guest has %d MiB before: it did not boot on less", before>>20)
	}
	if got := memTotal(t, execIn(t, name, "grep", "MemTotal", "/proc/meminfo").stdout); got != 4<<30 {
		t.Errorf("the container's MemTotal is %d MiB; want its 4096", got>>20)
	}
	if r := execIn(t, name, "sh", "-c", "head -c 2147483648 /dev/zero >/t/f"); r.code != 0 {
		// Whether the guest's OOM killer, or the container's cgroup's,
		// killed it, and the memory then; dmesg is not readable from a
		// container, even privileged.
		t.Fatalf("filling 2 GiB: %+v\nthe guest has %d MiB; then:\n%s", r, total()>>20, execIn(t, name, "sh", "-c",
			"grep oom_kill /proc/vmstat; cat /sys/fs/cgroup/memory.events /sys/fs/cgroup/memory.high; grep -E 'Mem|Shmem:|Cma' /proc/meminfo").stdout)
	}
	if full := total(); full < 2<<30 {
		t.Errorf("the guest has %d MiB holding 2 GiB", full>>20)
	}
	if r := execIn(t, name, "rm", "/t/f"); r.code != 0 {
		t.Fatalf("freeing memory: %+v", r)
	}
	start := time.Now()
	for now := total(); now > 1<<30; now = total() {
		if time.Since(start) > 90*time.Second {
			t.Fatalf("the guest still has %d MiB 90 s after freeing 2 GiB", now>>20)
		}
		time.Sleep(time.Second)
	}
	t.Logf("unplugged in %.1f s", time.Since(start).Seconds())

	for _, m := range []struct {
		flag string
		max  string
	}{{"1g", "1073741824"}, {"6g", "6442450944"}} {
		if r := cli(t, "update", "-m", m.flag, name); r.code != 0 {
			t.Fatalf("update -m %s: %+v", m.flag, r)
		}
		if r := execIn(t, name, "cat", "/sys/fs/cgroup/memory.max"); strings.TrimSpace(r.stdout) != m.max {
			t.Errorf("memory.max after update -m %s: %+v", m.flag, r)
		}
	}
	if got := stateOf(t, name).Memory; got != 6<<30 {
		t.Errorf("state records %d MiB after update -m 6g", got>>20)
	}
}

// commitOf reports the memory Windows has committed to process pid.
func commitOf(t *testing.T, pid int) uint64 {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatalf("opening the container's runwhp, pid %d: %v", pid, err)
	}
	defer windows.CloseHandle(h)
	info, err := whp.ProcessMemory(syscall.Handle(h))
	if err != nil {
		t.Fatal(err)
	}
	return info.Commit
}

// needBalloon skips a test of giving memory back when the guest's kernel
// has no balloon driver, as WSL's has not.
func needBalloon(t *testing.T, name string) {
	t.Helper()
	if r := execIn(t, name, "test", "-d", "/sys/bus/virtio/drivers/virtio_balloon"); r.code != 0 {
		t.Skip("the guest's kernel has no virtio balloon driver, so it cannot give memory back")
	}
}

// TestMemoryPrivileged checks that a privileged container's guest boots on
// less and grows, as another's does, and that the container's MemTotal is
// its memory, which a kubelet sizes its node from as it starts. Filling
// 700 MiB, the guest grows, and update -m changes the container's memory.
func TestMemoryPrivileged(t *testing.T) {
	parallel(t)
	if otherKernel() {
		t.Skip("a guest on another kernel boots with all its memory")
	}
	bigMemory(t, 1)
	name := newName(t)
	detached(t, "--name", name, "--privileged", "-m", "1g", "--tmpfs", "/t:size=900m", alpine, "sleep", "300")
	total := func() uint64 {
		t.Helper()
		return memTotal(t, execIn(t, name, "grep", "MemTotal", "/proc/meminfo").stdout)
	}
	if guest := guestMemory(t, name); guest == 0 || guest > 512<<20 {
		t.Fatalf("the guest has %d MiB (0 if it does not grow): it did not boot on less", guest>>20)
	}
	if got := total(); got != 1<<30 {
		t.Errorf("MemTotal is %d MiB; want the container's 1024", got>>20)
	}
	if r := execIn(t, name, "sh", "-c", "head -c 734003200 /dev/zero >/t/f"); r.code != 0 {
		t.Fatalf("filling 700 MiB: %+v", r)
	}
	if guest := guestMemory(t, name); guest < 700<<20 {
		t.Errorf("the guest has %d MiB holding 700 MiB", guest>>20)
	}
	if r := cli(t, "update", "-m", "2g", name); r.code != 0 {
		t.Fatalf("update -m 2g: %+v", r)
	}
	if got := total(); got != 2<<30 {
		t.Errorf("MemTotal is %d MiB after update -m 2g", got>>20)
	}
}

// TestMemoryThrash checks that a guest grows for a container whose page
// cache is its working set: one that reads a file larger than the guest
// booted on again and again. MemAvailable counts that cache, and the host
// once plugged nothing, the guest reading the whole file back from its
// disk each time, as kind's node re-read its binaries.
func TestMemoryThrash(t *testing.T) {
	parallel(t)
	if otherKernel() {
		t.Skip("a guest on another kernel boots with all its memory")
	}
	bigMemory(t, 1)
	name := newName(t)
	detached(t, "--name", name, "-m", "2g", alpine, "sleep", "300")
	if r := execIn(t, name, "sh", "-c", "head -c 629145600 /dev/zero >/f && sync"); r.code != 0 {
		t.Fatalf("writing 600 MiB: %+v", r)
	}
	start := time.Now()
	for {
		r := execIn(t, name, "sh", "-c", `cat /f >/dev/null && grep workingset_refault_file /sys/fs/cgroup/memory.stat`)
		if r.code != 0 {
			t.Fatalf("reading the file: %+v", r)
		}
		guest := guestMemory(t, name)
		if guest >= 800<<20 {
			t.Logf("grew in %.1f s", time.Since(start).Seconds())
			return
		}
		if time.Since(start) > 60*time.Second {
			t.Fatalf("reading a 600 MiB file again and again for 60 s, the guest did not grow: it has %d MiB; %s", guest>>20, r.stdout)
		}
	}
}

// TestMemoryGivenBack fills 1.5 GiB of a running container's memory and
// frees it, and checks that its runwhp process takes the memory from
// Windows and gives it back.
func TestMemoryGivenBack(t *testing.T) {
	parallel(t)
	bigMemory(t, 2)
	name := newName(t)
	detached(t, "--name", name, "-m", "3g", "--tmpfs", "/t:size=2g", alpine, "sleep", "300")
	needBalloon(t, name)
	pid := stateOf(t, name).Pid
	before := commitOf(t, pid)
	if r := execIn(t, name, "sh", "-c", "head -c 1610612736 /dev/zero >/t/f"); r.code != 0 {
		t.Fatalf("filling memory: %+v", r)
	}
	full := commitOf(t, pid)
	if full < before+1400<<20 {
		t.Fatalf("commit went from %d to %d MiB filling 1.5 GiB", before>>20, full>>20)
	}
	if r := execIn(t, name, "rm", "/t/f"); r.code != 0 {
		t.Fatalf("freeing memory: %+v", r)
	}
	start := time.Now()
	var now uint64
	for now = commitOf(t, pid); now > full-1200<<20; now = commitOf(t, pid) {
		if time.Since(start) > 60*time.Second {
			t.Fatalf("commit was %d MiB before, %d full, and is still %d a minute after freeing it", before>>20, full>>20, now>>20)
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Logf("commit %d MiB before, %d full, %d %.1f s after freeing", before>>20, full>>20, now>>20, time.Since(start).Seconds())
}

// TestMemoryReclaimedWhenIdle writes 1 GiB to a container's writable
// layer, which leaves it in the guest's page cache, and checks that an
// idle guest gives the cache back, unless RUNWHP_RECLAIM_IDLE=0 says not
// to. The two containers run at once.
func TestMemoryReclaimedWhenIdle(t *testing.T) {
	parallel(t)
	bigMemory(t, 2)
	cached := func(t *testing.T, name string) uint64 {
		t.Helper()
		r := execIn(t, name, "grep", "^Cached:", "/proc/meminfo")
		var kb uint64
		if _, err := fmt.Sscanf(r.stdout, "Cached: %d kB", &kb); err != nil {
			t.Fatalf("reading Cached: %v in %+v", err, r)
		}
		return kb << 10
	}
	start := func(t *testing.T, idle string) (string, int) {
		t.Helper()
		setEnv(t, "RUNWHP_RECLAIM_IDLE", idle)
		name := newName(t)
		detached(t, "--name", name, "-m", "3g", alpine, "sleep", "300")
		needBalloon(t, name)
		if r := execIn(t, name, "sh", "-c", "head -c 1073741824 /dev/zero >/root/f && sync"); r.code != 0 {
			t.Fatalf("writing 1 GiB: %+v", r)
		}
		return name, stateOf(t, name).Pid
	}

	concurrently(t,
		subtest{"reclaimed", func(t *testing.T) {
			// A guest that boots with all its memory, which holds all it
			// caches: one that grows grows for the cache only as far as
			// memory.high holds it, and gives memory back as
			// TestMemoryGivenBack checks.
			setEnv(t, "RUNWHP_VIRTIO_MEM", "0")
			name, pid := start(t, "2")
			full := commitOf(t, pid)
			deadline := time.Now().Add(60 * time.Second)
			for c := cached(t, name); c > 400<<20; c = cached(t, name) {
				if time.Now().After(deadline) {
					t.Fatalf("the guest still caches %d MiB after a minute idle", c>>20)
				}
				time.Sleep(500 * time.Millisecond)
			}
			if full < 900<<20 {
				t.Fatalf("commit is %d MiB with 1 GiB cached", full>>20)
			}
			for now := commitOf(t, pid); now > full-500<<20; now = commitOf(t, pid) {
				if time.Now().After(deadline) {
					t.Fatalf("commit was %d MiB with the cache full and is still %d", full>>20, now>>20)
				}
				time.Sleep(500 * time.Millisecond)
			}
		}},
		subtest{"off", func(t *testing.T) {
			// A guest that grows grows for the cache only as far as
			// memory.high holds it; one that boots with all its memory
			// keeps it all.
			setEnv(t, "RUNWHP_VIRTIO_MEM", "0")
			name, _ := start(t, "0")
			time.Sleep(15 * time.Second)
			if c := cached(t, name); c < 900<<20 {
				t.Errorf("with RUNWHP_RECLAIM_IDLE=0, the cache went down to %d MiB", c>>20)
			}
		}},
	)
}
