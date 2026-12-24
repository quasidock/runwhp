//go:build windows

package e2e

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/volume"
)

var bsdLockerDir = sync.OnceValues(func() (string, error) { return buildFor("freebsd", "locker") })

func bsdLocker(t *testing.T) string {
	t.Helper()
	dir, err := bsdLockerDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir + ":/t:ro"
}

// TestFreeBSDSharedVolume has two FreeBSD containers and a Linux one use one
// volume at once.
func TestFreeBSDSharedVolume(t *testing.T) {
	parallel(t)
	img := freebsd(t, 3)
	v := sharedVolume(t)
	a, b, c := newName(t), newName(t), newName(t)
	const dir = "/etc/newsyslog.conf.d" // which the image has two files in
	detached(t, "--name", a, "-v", v+":"+dir, "-v", bsdLocker(t), img, "sh", "-c", "echo up; exec sleep 600")
	waitLogLong(t, a, "up", freebsdStart)
	detached(t, "--name", b, "-v", v+":/data", "-v", bsdLocker(t), img, "sh", "-c", "echo up; exec sleep 600")
	detached(t, "--name", c, "-v", v+":/d", "-v", locker(t), alpine, "sh", "-c", "echo up; exec sleep 600")
	waitLogLong(t, b, "up", freebsdStart)
	waitLogLong(t, c, "up", freebsdStart)
	expect(t, execIn(t, c, "ls", "/d"), "opensm.conf\npf.conf\n", 0)

	// What one does, the others see at once.
	expect(t, execIn(t, a, "sh", "-c", "cd "+dir+" && echo one > f && mkdir sub && echo x > sub/x && ln f g && ln -s f l && chmod 640 f && chown 7:8 f && mv pf.conf sub/"), "", 0)
	expect(t, execIn(t, c, "sh", "-c", "cd /d && cat f && stat -c '%a %u %g %h' f && readlink l && ls sub && echo two >> f && mv sub moved && rm opensm.conf"), "one\n640 7 8 2\nf\npf.conf\nx\n", 0)
	expect(t, execIn(t, b, "sh", "-c", "cd /data && cat f && ls && echo three >> g && mv g h && truncate -s 3 moved/pf.conf"), "one\ntwo\nf\ng\nl\nmoved\n", 0)
	expect(t, execIn(t, a, "sh", "-c", "cd "+dir+" && cat h && stat -f '%z %l' moved/pf.conf f && ls"), "one\ntwo\nthree\n3 1\n14 2\nf\nh\nl\nmoved\n", 0)
	// And what a container has open: it reads what others add to it.
	expect(t, execIn(t, b, "sh", "-c", "exec 3< /data/f; head -c 3 <&3 >/dev/null; echo four >> /data/f; sleep 0.2; cat <&3 | tail -1"), "four\n", 0)

	// Locks hold between them all, and what was read under one is not old.
	var wg sync.WaitGroup
	for name, d := range map[string]string{a: dir, b: "/data", c: "/d"} {
		wg.Go(func() { expect(t, execIn(t, name, "/t/locker", "count", d+"/count", "150"), "", 0) })
	}
	wg.Wait()
	expect(t, execIn(t, c, "cat", "/d/count"), "450", 0)
	// A program in the volume runs.
	expect(t, execIn(t, b, "sh", "-c", "cp /bin/expr /data/ && /data/expr 6 '*' 7"), "42\n", 0)

	// Attributes, and a large file.
	expect(t, execIn(t, b, "sh", "-c", "setextattr user k v /data/f && dd if=/dev/random of=/data/big bs=1m count=100 2>/dev/null"), "", 0)
	expect(t, execIn(t, c, "/t/locker", "getx", "/d/f", "user.k"), "v\n", 0)
	sum := strings.TrimSpace(execIn(t, a, "sha256", "-q", dir+"/big").stdout)
	if r := execIn(t, c, "sha256sum", "/d/big"); len(sum) != 64 || !strings.HasPrefix(r.stdout, sum) {
		t.Errorf("100 MB are %s to one and %s to another", sum, r.stdout)
	}

	// A server that dies takes the volume with it; a container started again
	// has it back.
	vol, err := volume.Open(storeDir(t)).Get(v)
	if err != nil {
		t.Fatal(err)
	}
	st, err := vol.ServerStatus()
	if err != nil {
		t.Fatal(err)
	}
	execIn(t, c, "sync")
	p, err := os.FindProcess(st.PID)
	if err != nil {
		t.Fatal(err)
	}
	p.Kill()
	p.Wait()
	if r := execIn(t, b, "sh", "-c", "echo lost > /data/lost"); r.code == 0 {
		t.Errorf("a write after the server died: %+v", r)
	}
	if r := cli(t, "restart", "-t", "0", b); r.code != 0 {
		t.Errorf("restart: %+v", r)
	}
	expect(t, execIn(t, b, "head", "-1", "/data/f"), "one\n", 0)
}

// TestFreeBSDVolumeOfLinux gives a FreeBSD container a volume a running Linux
// one has the disk of, and has that end meanwhile; and then gives it one
// that nobody has, but Linux containers have used.
func TestFreeBSDVolumeOfLinux(t *testing.T) {
	parallel(t)
	img := freebsd(t, 2)
	v := newVolume(t)
	linux, bsd := newName(t), newName(t)
	detached(t, "--name", linux, "-v", v+":/d", alpine, "sh", "-c", "echo linux > /d/f; echo up; exec sleep 600")
	waitLogLong(t, linux, "up", freebsdStart)
	detached(t, "--name", bsd, "-v", v+":/data", img, "sh", "-c",
		"cat /data/f; echo up; i=0; while [ $i -lt 400 ]; do i=$((i+1)); echo $i >> /data/log || { echo failed at $i; break; }; sleep 0.01; done; echo done; exec sleep 600")
	waitLogLong(t, bsd, "up", freebsdStart)
	waitFor(t, 20*time.Second, func() bool { return execIn(t, linux, "test", "-s", "/d/log").code == 0 })
	if r := cli(t, "stop", "-t", "5", linux); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	waitLogLong(t, bsd, "done", freebsdStart)
	if r := cli(t, "logs", bsd); r.stdout != "linux\nup\ndone\n" {
		t.Errorf("the FreeBSD container's output: %q", r.stdout)
	}
	var want strings.Builder
	for i := range 400 {
		fmt.Fprintln(&want, i+1)
	}
	expect(t, run(t, "-v", v+":/d", alpine, "cat", "/d/log"), want.String(), 0)
	cli(t, "stop", "-t", "0", bsd)
	waitFor(t, 30*time.Second, func() bool { return !inspectVolume(t, v).Served })
	expect(t, run(t, "-v", v+":/data:ro", img, "sh", "-c", "tail -1 /data/log; touch /data/x 2>/dev/null || echo refused"), "400\nrefused\n", 0)
}

// TestFreeBSDVolumeCreated makes containers of a new volume before any
// starts, as Docker Compose does: it is one for all of them, filled by the
// first made, whichever starts first. A volume a container has used stays its
// own, and others are told what to do.
func TestFreeBSDVolumeCreated(t *testing.T) {
	parallel(t)
	img := freebsd(t, 3)
	v := newVolume(t)
	if r := cli(t, "volume", "create", v); r.code != 0 {
		t.Fatalf("volume create: %+v", r)
	}
	a, b, c := newName(t), newName(t), newName(t)
	for _, args := range [][]string{
		{"--name", a, "-v", v + ":/etc/newsyslog.conf.d", img, "sh", "-c", "echo a > /etc/newsyslog.conf.d/a; sleep 600"},
		{"--name", b, "-v", v + ":/data", img, "sh", "-c", "ls /data; echo b > /data/b; sleep 600"},
		{"--name", c, "-v", v + ":/d", alpine, "sh", "-c", "ls /d; echo c > /d/c; sleep 600"},
	} {
		if r := cli(t, append([]string{"create"}, args...)...); r.code != 0 {
			t.Fatalf("create: %+v", r)
		}
	}
	seen := "opensm.conf\npf.conf\n"
	for _, name := range []string{c, b, a} {
		if r := cli(t, "start", name); r.code != 0 {
			t.Fatalf("start: %+v", r)
		}
		file := map[string]string{a: "/etc/newsyslog.conf.d/a", b: "/data/b", c: "/d/c"}[name]
		waitFor(t, freebsdStart, func() bool { return execIn(t, name, "test", "-s", file).code == 0 })
		if name == a {
			continue // its output is its files'
		}
		if r := cli(t, "logs", name); r.stdout != seen {
			t.Errorf("a container found %q, want %q", r.stdout, seen)
		}
		if name == c {
			seen = "c\n" + seen
		}
	}
	expect(t, execIn(t, c, "ls", "/d"), "a\nb\nc\nopensm.conf\npf.conf\n", 0)

	own, used := newVolume(t), newName(t)
	detached(t, "--name", used, "-v", own+":/data", img, "sh", "-c", "echo mine > /data/f; echo up; exec sleep 600")
	waitLogLong(t, used, "up", freebsdStart)
	for _, other := range []string{img, alpine} {
		if r := run(t, "-v", own+":/data", other, "true"); r.code == 0 || !strings.Contains(r.stderr, "one") || !strings.Contains(r.stderr, "volume create --opt shared=true NAME") {
			t.Errorf("another container of a volume in use: %+v", r)
		}
	}
	cli(t, "stop", "-t", "0", used)
	expect(t, run(t, "-v", own+":/data", img, "cat", "/data/f"), "mine\n", 0)
}

// TestFreeBSDTrim has what a container deletes give its space back to the
// host, in a volume and in a kept container's own files, soon after, and as
// it runs.
func TestFreeBSDTrim(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	v, name := newVolume(t), newName(t)
	const write = "mkdir $1/d; for i in $(jot 60); do dd if=/dev/random of=$1/d/$i bs=1m count=1 2>/dev/null; done; echo keep > $1/keep; sync"
	detached(t, "--name", name, "-v", v+":/data", img, "sh", "-c", "for d in /data /var; do set -- $d; "+write+"; done; echo up; exec sleep 600")
	waitLogLong(t, name, "up", freebsdStart)
	vol, err := volume.Open(storeDir(t)).Get(v)
	if err != nil {
		t.Fatal(err)
	}
	c, err := container.Open(storeDir(t)).Resolve(name)
	if err != nil {
		t.Fatal(err)
	}
	took := func() (inVolume, inLayer int64) {
		t.Helper()
		a, err := vol.OnDisk()
		if err != nil {
			t.Fatal(err)
		}
		b, err := disk.Allocated(c.RW())
		if err != nil {
			t.Fatal(err)
		}
		return a >> 20, b >> 20
	}
	waitFor(t, 20*time.Second, func() bool { a, b := took(); return a >= 60 && b >= 60 })
	expect(t, execIn(t, name, "sh", "-c", "find /data/d /var/d -type f -delete; sync"), "", 0)
	waitFor(t, 20*time.Second, func() bool { a, b := took(); return a < 20 && b < 20 })
	if a, b := took(); a >= 20 || b >= 20 {
		t.Errorf("after 60 MiB were deleted of each, the volume has %d MiB and the container %d", a, b)
	}
	// What was freed is used again, and what was not is whole.
	expect(t, execIn(t, name, "sh", "-c", "dd if=/dev/random of=/data/again bs=1m count=40 2>/dev/null; sha256 -q /data/again > /data/sum; cat /data/keep /var/keep"), "keep\nkeep\n", 0)
	(&ownStore{t, storeDir(t)}).killRunwhp(name)
	if r := cli(t, "start", name); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	expect(t, execIn(t, name, "cat", "/var/keep", "/data/keep"), "keep\nkeep\n", 0)
}

// TestFreeBSDTmpfsVolume shares a volume kept in memory.
func TestFreeBSDTmpfsVolume(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	v := newVolume(t)
	if r := cli(t, "volume", "create", "-o", "type=tmpfs", "-o", "device=tmpfs", v); r.code != 0 {
		t.Fatalf("volume create: %+v", r)
	}
	name := newName(t)
	detached(t, "--name", name, "-v", v+":/data", img, "sh", "-c", "echo f > /data/f; echo up; exec sleep 600")
	waitLogLong(t, name, "up", freebsdStart)
	expect(t, run(t, "-v", v+":/d", alpine, "sh", "-c", "cat /d/f; echo g > /d/g"), "f\n", 0)
	expect(t, execIn(t, name, "cat", "/data/g"), "g\n", 0)
}
