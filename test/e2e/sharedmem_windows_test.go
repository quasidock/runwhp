//go:build windows

package e2e

import (
	"os"
	"strings"
	"testing"
	"time"
)

// throughMemory reports whether a run's --debug output says its volume's
// requests went through shared memory.
func throughMemory(r result) bool {
	return strings.Contains(r.stderr, "waiting, 0 failed, through shared memory")
}

// usesMemory reports whether shared volumes' requests go through shared
// memory here: not on another kernel, nor with RUNWHP_VOLUME_SHM=0 in the
// tests' environment.
func usesMemory() bool { return !otherKernel() && os.Getenv("RUNWHP_VOLUME_SHM") != "0" }

// ioCheck writes and reads back files of many sizes in /d, in pieces, and
// prints nothing if each comes back as it was.
const ioCheck = `set -e; cd /d; mkdir -p io$0
head -c 5000000 /dev/urandom > /tmp/src
for bs in 1 100 4095 4096 65536 524288 1048577; do
	n=$((bs * 40)); [ $n -gt 5000000 ] && n=5000000
	head -c $n /tmp/src > /tmp/want
	dd if=/tmp/want of=io$0/f$bs bs=$bs 2>/dev/null
	cmp /tmp/want io$0/f$bs
done
sync; echo 3 > /proc/sys/vm/drop_caches
cmp /tmp/want io$0/f1048577; rm -r io$0`

// TestSharedVolumeMemory: a shared volume's requests go through memory on
// runwhp's kernel, and through a pipe on another's or when told to, and
// either way what is written is read back.
func TestSharedVolumeMemory(t *testing.T) {
	parallel(t)
	for _, c := range []struct {
		name, env string
		want      bool
	}{{"memory", "1", !otherKernel()}, {"pipe", "0", false}} {
		t.Run(c.name, func(t *testing.T) {
			parallel(t)
			setEnv(t, "RUNWHP_VOLUME_SHM", c.env)
			v := sharedVolume(t)
			r := run(t, "--debug", "--privileged", "-v", v+":/d", alpine, "sh", "-c", ioCheck, "x")
			if r.code != 0 || r.stdout != "" {
				t.Fatalf("exit %d, %q\n%s", r.code, r.stdout, r.stderr)
			}
			if got := throughMemory(r); got != c.want {
				t.Errorf("through shared memory: %v, want %v, in:\n%s", got, c.want, r.stderr)
			}
		})
	}
}

// TestSharedVolumeMemoryKilled kills containers' runwhps as they write to
// a shared volume: the server lets go of the locks each held, and its part
// of the memory serves the next.
func TestSharedVolumeMemoryKilled(t *testing.T) {
	parallel(t)
	v := sharedVolume(t)
	keep := newName(t)
	detached(t, "--name", keep, "-v", v+":/d", alpine, "sleep", "600")
	for i := range 4 {
		n := newName(t)
		detached(t, "--name", n, "-v", v+":/d", alpine, "flock", "-x", "/d/lock", "sh", "-c",
			"touch /d/held; while :; do dd if=/dev/zero of=/d/big bs=1M count=20 2>/dev/null; done")
		waitFor(t, 15*time.Second, func() bool { return execIn(t, keep, "test", "-s", "/d/big").code == 0 })
		if r := execIn(t, keep, "flock", "-n", "/d/lock", "true"); r.code == 0 {
			t.Fatalf("round %d: the lock is free while it is held", i)
		}
		p, err := os.FindProcess(stateOf(t, n).Pid)
		if err != nil {
			t.Fatal(err)
		}
		p.Kill()
		p.Wait()
		expect(t, execIn(t, keep, "timeout", "10", "flock", "-x", "/d/lock", "sh", "-c", "rm /d/big /d/held; echo free"), "free\n", 0)
	}
	r := run(t, "--debug", "--privileged", "-v", v+":/d", alpine, "sh", "-c", ioCheck, "x")
	if r.code != 0 || r.stdout != "" || throughMemory(r) != usesMemory() {
		t.Errorf("after them: exit %d, %q\n%s", r.code, r.stdout, r.stderr)
	}
}

// TestSharedVolumeListing: a container sees another's every change to a
// directory it has listed at its next listing, one that leaves the
// directory's times as they were too, and lists an unchanged one from its
// kernel's cache.
func TestSharedVolumeListing(t *testing.T) {
	parallel(t)
	setEnv(t, "RUNWHP_VOLUME_CACHE_MS", "60000") // whatever is stale stays so
	v := sharedVolume(t)
	a, b := newName(t), newName(t)
	detached(t, "--name", a, "-v", v+":/d", alpine, "sleep", "600")
	detached(t, "--name", b, "-v", v+":/d", alpine, "sleep", "600")
	expect(t, execIn(t, a, "sh", "-c", "mkdir /d/l /d/o; touch /d/l/a /d/l/b"), "", 0)
	want := func(c, names string) {
		t.Helper()
		for range 2 {
			expect(t, execIn(t, c, "sh", "-c", "ls /d/l | tr '\\n' ' '"), names, 0)
		}
	}
	want(b, "a b ")
	for _, s := range []struct{ change, names string }{
		{"touch /d/l/c", "a b c "},
		{"rm /d/l/a", "b c "},
		{"mv /d/l/b /d/l/z", "c z "},
		{"mv /d/l/z /d/o/z", "c "},
		{"mv /d/o/z /d/l/y", "c y "},
		{"mkdir /d/l/dir", "c dir y "},
		{"ln -s x /d/l/s; ln /d/l/c /d/l/h", "c dir h s y "},
		{"rmdir /d/l/dir", "c h s y "},
		{"touch -r /d/l /tmp/t; rm /d/l/h; touch /d/l/n; touch -r /tmp/t /d/l", "c n s y "},
	} {
		expect(t, execIn(t, a, "sh", "-c", s.change), "", 0)
		want(b, s.names)
		want(a, s.names)
	}
	// Its own changes, with the listing cached.
	expect(t, execIn(t, b, "sh", "-c", "ls /d/l >/dev/null; touch /d/l/own; ls /d/l | tr '\\n' ' '; rm /d/l/own; ls /d/l | tr '\\n' ' '"), "c n own s y c n s y ", 0)
	// A long one, read in many pieces.
	expect(t, execIn(t, a, "sh", "-c", "mkdir /d/long; cd /d/long; for i in $(seq 3000); do echo > name-$i; done"), "", 0)
	for range 3 {
		expect(t, execIn(t, b, "sh", "-c", "ls /d/long | wc -l; ls /d/long | sort | uniq -d"), "3000\n", 0)
	}
	expect(t, execIn(t, a, "rm", "/d/long/name-1500"), "", 0)
	expect(t, execIn(t, b, "sh", "-c", "ls /d/long | wc -l"), "2999\n", 0)

	// A second look at a tree sends an OPENDIR and a RELEASEDIR for each
	// directory, and no listing; and a GETATTR, for find's lstat of it, as
	// the kernel forgets a directory's atime each time it is listed.
	expect(t, execIn(t, a, "sh", "-c", "for i in $(seq 50); do mkdir -p /d/tree/$i; touch /d/tree/$i/x /d/tree/$i/y; done"), "", 0)
	const look = "find /d/tree > /dev/null; "
	once := forwarded(t, v, look)
	twice := forwarded(t, v, look+look)
	t.Logf("requests: one look at 51 directories %d, a second %d more", once, twice-once)
	if more := twice - once; more > 3*51+20 {
		t.Errorf("a second look at 51 directories sent %d requests, want about 153", more)
	}
}

// TestVolumeLiveMemory: a container that shares the volume of a running
// one does so through memory, also once its session has moved to the
// volume's own server.
func TestVolumeLiveMemory(t *testing.T) {
	parallel(t)
	setEnv(t, "RUNWHP_VOLUME_GRACE", "1")
	v := newVolume(t)
	a, b := newName(t), newName(t)
	liveDiag(t, v, a, b)
	detached(t, "--name", a, "-v", v+":/data", alpine, "sleep", "600")
	r := run(t, "--debug", "--privileged", "-v", v+":/d", alpine, "sh", "-c", ioCheck, "x")
	if r.code != 0 || r.stdout != "" || throughMemory(r) != usesMemory() {
		t.Errorf("beside its holder: exit %d, %q\n%s", r.code, r.stdout, r.stderr)
	}
	if r := execIn(t, a, "sh", "-c", "grep volmem /proc/mounts; ls /dev | grep pmem; true"); r.stdout != "" {
		t.Errorf("the holder's container sees the memory: %q", r.stdout)
	}
	detached(t, "--debug", "--name", b, "-v", v+":/data", alpine, "sh", "-c", writer)
	waitFor(t, 15*time.Second, func() bool { return logLines(t, b) > 100 })
	cli(t, "stop", "-t", "0", a)
	before := logLines(t, b)
	waitFor(t, 15*time.Second, func() bool { return logLines(t, b) > before+1000 })
	if r := cli(t, "logs", b); strings.Contains(r.stdout+r.stderr, "FAILED") {
		t.Errorf("writes failed across the handover: %s", r.stdout+r.stderr)
	}
	cli(t, "stop", "-t", "0", b)
	if log := diagLog(t, b); !strings.Contains(log, "moved 1 times") || strings.Contains(log, "through shared memory, moved 1 times") != usesMemory() {
		t.Errorf("the client's log:\n%s", log)
	}
	expect(t, run(t, "-v", v+":/data", alpine, "awk", `NR != $1 { print "line", NR, "is", $1; exit 1 }`, "/data/log"), "", 0)
}
