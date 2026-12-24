//go:build windows

package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/kernel"
)

// These tests have FreeBSD containers use what is around them: the host's
// folders, networks with other containers, and Docker's tools.

// TestFreeBSDBinds has a container use folders and files of the host's.
func TestFreeBSDBinds(t *testing.T) {
	parallel(t)
	img := freebsd(t, 2)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "host.txt"), "from windows")
	writeFile(t, filepath.Join(dir, "one.conf"), "conf")
	os.Mkdir(filepath.Join(dir, "inner"), 0o755)
	sh := func(flags []string, script string) result {
		return run(t, append(flags, img, "sh", "-c", script)...)
	}
	read := func(t *testing.T, name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Error(err)
		}
		return string(b)
	}

	// A folder, a file and a volume in it, one read-only, and one made.
	missing := filepath.Join(dir, "made", "here")
	r := sh([]string{"-v", dir + ":/d", "-v", filepath.Join(dir, "one.conf") + ":/etc/one.conf:ro", "-v", dir + ":/ro:ro",
		"-v", filepath.Join(dir, "host.txt") + ":/d/inner/in.txt", "-v", newVolume(t) + ":/d/vol", "-v", missing + ":/m"},
		`cat /d/host.txt; echo; cat /etc/one.conf /d/inner/in.txt; echo; echo x 2>/dev/null > /etc/one.conf || echo refused; touch /ro/x 2>/dev/null || echo refused
echo mine > /d/new; echo in > /d/vol/f; echo made > /m/f; stat -f '%Su %Sp' /d/new
cd /d && ln -s new link && ln new hard && mv hard moved && mkdir -p a/b && echo deep > a/b/c && mv a z && cat link z/b/c && stat -f %l moved
rm moved z/b/c && rmdir z/b z && ls | tr '\n' ' '; ls -d nothere 2>/dev/null || echo; chmod 640 new; stat -f %Lp new
cp /bin/echo prog && ./prog ran && chmod u+w prog && : > prog; stat -f %z prog; rm prog
echo one > app; echo two >> app; printf X | dd of=app bs=1 seek=1 conv=notrunc 2>/dev/null; cat app; rm app`)
	expect(t, r, "from windows\nconffrom windows\nrefused\nrefused\nroot -rw-r--r--\nmine\ndeep\n2\nhost.txt inner link made new one.conf vol \n640\nran\n0\noXe\ntwo\n", 0)
	if s := read(t, "new"); s != "mine\n" {
		t.Errorf("the host has %q", s)
	}
	if s := read(t, "made/here/f"); s != "made\n" {
		t.Errorf("the folder made has %q", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "vol", "f")); err == nil {
		t.Error("what went into the volume is on the host")
	}

	concurrently(t,
		subtest{"owner", func(t *testing.T) {
			d := t.TempDir()
			writeFile(t, filepath.Join(d, "f"), "x")
			expect(t, run(t, "-u", "nobody", "-v", d+":/d", img, "sh", "-c", "stat -f %Su /d/f; echo y >> /d/f && cat /d/f; touch /d/g; stat -f %Su /d/g"), "nobody\nxy\nnobody\n", 0)
		}},
		subtest{"big", func(t *testing.T) {
			d := t.TempDir()
			data := make([]byte, 200<<20)
			rand.Read(data)
			if err := os.WriteFile(filepath.Join(d, "in"), data, 0o644); err != nil {
				t.Fatal(err)
			}
			r := run(t, "-v", d+":/d", img, "sh", "-c", "sha256 -q /d/in; cp /d/in /d/out")
			sum := sha256.Sum256(data)
			expect(t, r, hex.EncodeToString(sum[:])+"\n", 0)
			if out, err := os.ReadFile(filepath.Join(d, "out")); err != nil || !bytes.Equal(out, data) {
				t.Errorf("200 MiB came back as %d bytes, or others: %v", len(out), err)
			}
		}},
		subtest{"many", func(t *testing.T) {
			d := t.TempDir()
			r := run(t, "-v", d+":/d", img, "sh", "-c", "cd /d; for i in $(jot 300); do echo $i > f$i; done; cat f* | sort -n | tail -1; ls | wc -l | tr -d ' '; rm f*; ls | wc -l | tr -d ' '")
			expect(t, r, "300\n300\n0\n", 0)
		}},
		subtest{"read alone", func(t *testing.T) {
			// Reading a file leaves its times as they are.
			d, old := t.TempDir(), time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			f := filepath.Join(d, "f")
			writeFile(t, f, "x")
			if err := os.Chtimes(f, old, old); err != nil {
				t.Fatal(err)
			}
			expect(t, run(t, "-v", d+":/d", img, "sh", "-c", "cat /d/f; stat -f ' %m' /d/f"), "x 1577934245\n", 0)
			fi, err := os.Stat(f)
			if err != nil {
				t.Fatal(err)
			}
			if at := time.Unix(0, fi.Sys().(*syscall.Win32FileAttributeData).LastAccessTime.Nanoseconds()); !at.Equal(old) || !fi.ModTime().Equal(old) {
				t.Errorf("read, it was last accessed %v and changed %v", at.UTC(), fi.ModTime().UTC())
			}
		}},
		subtest{"bound volume", func(t *testing.T) {
			d, v := t.TempDir(), newVolume(t)
			volumeCmd(t, nil, "", "create", "-o", "type=none", "-o", "o=bind", "-o", "device="+d, v)
			// Empty, it is filled from the image.
			expect(t, run(t, "-v", v+":/etc/ssl", img, "sh", "-c", "[ -s /etc/ssl/cert.pem ] && echo filled"), "filled\n", 0)
			if _, err := os.Stat(filepath.Join(d, "cert.pem")); err != nil {
				t.Error(err)
			}
		}},
		subtest{"stopped as it writes", func(t *testing.T) {
			d, name := t.TempDir(), newName(t)
			detached(t, "--name", name, "-v", d+":/d", img, "sh", "-c", "echo ready; while :; do dd if=/dev/zero of=/d/f bs=1m count=64 2>/dev/null; done")
			waitLogLong(t, name, "ready", freebsdStart)
			time.Sleep(300 * time.Millisecond)
			begin := time.Now()
			if r := cli(t, "stop", "-t", "0", name); r.code != 0 || time.Since(begin) > 15*time.Second {
				t.Errorf("stop took %v: %+v", time.Since(begin), r)
			}
			if err := os.Remove(filepath.Join(d, "f")); err != nil {
				t.Errorf("the host's file is still held: %v", err)
			}
		}})
}

// watcherBSD is watcherDir's for FreeBSD.
var watcherBSD = sync.OnceValues(func() (string, error) { return buildFor("freebsd", "watcher") })

// TestFreeBSDWatch has the host change files a container watches, with
// inotify and with kqueue, and files it has read, or has open.
func TestFreeBSDWatch(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	bin, err := watcherBSD()
	if err != nil {
		t.Fatal(err)
	}
	const d = 10 * time.Second
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "old"), "v1")
	in, kq := newName(t), newName(t)
	for name, flag := range map[string]string{in: "-cat", kq: "-kqueue"} {
		detached(t, "--name", name, "-v", bin+":/t:ro", "-v", dir+":/src", img, "/t/watcher", flag, "/src")
		waitLogLong(t, name, "ready", freebsdStart)
	}
	writeFile(t, filepath.Join(dir, "old"), "v2") // of the same size
	waitLine(t, in, `content /src/old: "v2"`, d)
	waitLogLong(t, kq, "WRITE", d)
	writeFile(t, filepath.Join(dir, "new"), "hello")
	waitLine(t, in, "CREATE /src/new", d)
	waitLine(t, in, `content /src/new: "hello"`, d)
	waitLine(t, kq, "WRITE /src", d)
	os.Mkdir(filepath.Join(dir, "d"), 0o755)
	waitLine(t, in, "CREATE|ISDIR /src/d", d)
	time.Sleep(200 * time.Millisecond) // for the watcher to watch it
	writeFile(t, filepath.Join(dir, "d", "f"), "in d")
	waitLine(t, in, `content /src/d/f: "in d"`, d)
	os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "newer"))
	waitAny(t, in, d, "MOVED_TO /src/newer", "CREATE /src/newer")
	// An editor's save.
	writeFile(t, filepath.Join(dir, ".old.tmp"), "v3")
	if err := os.Rename(filepath.Join(dir, ".old.tmp"), filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	waitAny(t, in, d, "MOVED_TO /src/old", `content /src/old: "v3"`)
	expect(t, execIn(t, in, "cat", "/src/old"), "v3", 0)
	if err := os.RemoveAll(filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	waitLine(t, in, "DELETE /src/d/f", d)
	waitLine(t, in, "DELETE|ISDIR /src/d", d)

	// One that watches nothing sees each change too, whether it opens the
	// file anew or has had it open, and its own writes stay whole.
	name := newName(t)
	writeFile(t, filepath.Join(dir, "seen"), "AAAA")
	detached(t, "--name", name, "-v", dir+":/src", img, "sh", "-c",
		"exec 3</src/seen 4>>/src/seen; cat /src/seen; echo; until [ -e /src/go ]; do sleep 0.1; done; sleep 1.5; cat <&3; echo; echo mine >&4; cat /src/seen; sleep 600")
	waitLogLong(t, name, "AAAA", freebsdStart)
	writeFile(t, filepath.Join(dir, "seen"), "BBBB")
	expect(t, execIn(t, name, "cat", "/src/seen"), "BBBB", 0)
	writeFile(t, filepath.Join(dir, "go"), "")
	waitLogLong(t, name, "BBBB\nBBBBmine", d)
	if b, _ := os.ReadFile(filepath.Join(dir, "seen")); string(b) != "BBBBmine\n" {
		t.Errorf("the host has %q", b)
	}
}

// TestFreeBSDUserNetwork has FreeBSD and Linux containers find and reach
// each other.
func TestFreeBSDUserNetwork(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	a, b := newNetworkWith(t, "--ipv6"), newNetworkWith(t, "--internal")
	bsd, linux := newName(t), newName(t)
	serve := func(nc string) string {
		return "echo up; while :; do echo hi | " + nc + " >/dev/null; done"
	}
	detached(t, "--name", bsd, "--network", "name="+a+",alias=web", "--network", b, img, "sh", "-c", serve("nc -N -l 80"))
	detached(t, "--name", linux, "--network", a, "--network", b, alpine, "sh", "-c", serve("nc -l -p 80"))
	waitLogLong(t, bsd, "up", freebsdStart)
	waitLogLong(t, linux, "up", freebsdStart)

	// The first network to know a name answers, and b has no IPv6: so that is
	// asked for on a by name.
	expect(t, execIn(t, linux, "sh", "-c", fmt.Sprintf("nc web 80 </dev/null; ping -c1 -W5 %s >/dev/null && echo 4; ping6 -c1 -W5 %s.%s >/dev/null && echo 6", bsd, bsd, a)), "hi\n4\n6\n", 0)
	expect(t, execIn(t, bsd, "sh", "-c", fmt.Sprintf("nc -N %s 80 </dev/null; ping -4 -c1 -t5 %s >/dev/null && echo 4; ping -6 -c1 -t5 %s.%s >/dev/null && echo 6; ifconfig -l; grep -c %s /etc/hosts",
		linux, linux, linux, a, "$(hostname)")), "hi\n4\n6\nlo0 vtnet0 vtnet1\n3\n", 0)
	// 200 MB by name, with their checksum.
	recv := newName(t)
	detached(t, "--name", recv, "--network", a, img, "sh", "-c", "echo up; nc -l 9 | sha256")
	waitLogLong(t, recv, "up", freebsdStart)
	const send = "head -c 209715200 /dev/zero | nc -N %s 9"
	zeros := sha256.Sum256(make([]byte, 200<<20))
	time.Sleep(200 * time.Millisecond)
	if r := execIn(t, bsd, "sh", "-c", fmt.Sprintf(send, recv)); r.code != 0 {
		t.Errorf("sending 200 MB: %+v", r)
	}
	waitLogLong(t, recv, hex.EncodeToString(zeros[:]), 30*time.Second)

	expect(t, run(t, "--network", b, img, "sh", "-c", "ping -c1 -t1 1.1.1.1 >/dev/null 2>&1 || echo inside"), "inside\n", 0)
	expect(t, run(t, "--network", "name="+a+",ip="+address(t, a, 77), img, "sh", "-c", "ifconfig vtnet0 | grep -c ."+"77' '"), "1\n", 0)
}

// address is the address of network's subnet whose last number is n.
func address(t *testing.T, network string, n int) string {
	t.Helper()
	r := cli(t, "network", "inspect", "-f", "{{range .IPAM.Config}}{{println .Subnet}}{{end}}", network)
	for _, s := range strings.Fields(r.stdout) {
		if p, _, ok := strings.Cut(s, "0/"); ok && strings.Count(s, ".") == 3 {
			return p + fmt.Sprint(n)
		}
	}
	t.Fatalf("no IPv4 subnet: %+v", r)
	return ""
}

// TestFreeBSDNetworkLive has a running FreeBSD container join networks and
// leave them: its names, addresses, default route, DNS and published port
// follow.
func TestFreeBSDNetworkLive(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	first, second := newNetwork(t), newNetworkWith(t, "--ipv6")
	bsd, linux := newName(t), newName(t)
	onHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "host\n") }))
	defer onHost.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(onHost.URL, "http://"), ":")
	detached(t, "--name", bsd, "--hostname", "bsd", "--network", first, "--add-host", "h:host-gateway", "-p", "127.0.0.1::80", img, "sh", "-c",
		`echo up; while :; do printf 'HTTP/1.0 200 OK\r\n\r\npage\nconf\nkey\nn\n' | nc -N -l 80 >/dev/null; done`)
	detached(t, "--name", linux, "--network", second, alpine, "sleep", "600")
	waitLogLong(t, bsd, "up", freebsdStart)
	addr := strings.TrimSpace(cli(t, "port", bsd, "80").stdout)
	freebsdServes(t, "on one network", addr)
	nets := func() []string {
		t.Helper()
		var up []string
		for _, i := range strings.Fields(execIn(t, bsd, "ifconfig", "-l").stdout) {
			if i != "lo0" {
				up = append(up, i)
			}
		}
		return up
	}
	ok := func(args ...string) {
		t.Helper()
		if r := cli(t, args...); r.code != 0 {
			t.Fatalf("runwhp %s: %+v", strings.Join(args, " "), r)
		}
	}
	// DNS, and the way out, whichever network they go through.
	reaches := func(what string) {
		t.Helper()
		if r := execIn(t, bsd, "sh", "-c", "fetch -T 10 -qo - http://h:"+port+"/; ping -c 3 -i 0.3 -t 5 "+linux+" >/dev/null && echo reached"); r.stdout != "host\nreached\n" {
			t.Errorf("%s: %+v\n%s", what, r, execIn(t, bsd, "sh", "-c", "cat /etc/resolv.conf; ifconfig").stdout)
		}
	}
	ok("network", "connect", "--alias", "bee", second, bsd)
	if up := nets(); len(up) != 2 {
		t.Errorf("on two networks, its interfaces are %v", up)
	}
	reaches("on two networks")
	if r := execIn(t, linux, "sh", "-c", "ping -c 1 -W 5 bee >/dev/null && ping -6 -c 1 -W 5 "+bsd+" >/dev/null && echo reached"); r.stdout != "reached\n" {
		t.Errorf("from the Linux container: %+v", r)
	}
	if out := execIn(t, bsd, "grep", "-c", "bsd$", "/etc/hosts").stdout; out != "3\n" {
		t.Errorf("/etc/hosts names it %s times, want 3", out)
	}
	freebsdServes(t, "on two networks", addr)

	// The one that had its default route, DNS and port goes.
	ok("network", "disconnect", first, bsd)
	reaches("without its first network")
	freebsdServes(t, "without its first network", addr)
	if up := nets(); len(up) != 1 {
		t.Errorf("without its first network, its interfaces are %v", up)
	}
	// What the container writes in resolv.conf stays.
	execIn(t, bsd, "sh", "-c", "echo '# mine' >> /etc/resolv.conf")
	ok("network", "connect", first, bsd)
	expect(t, execIn(t, bsd, "tail", "-1", "/etc/resolv.conf"), "# mine\n", 0)

	for i := range 20 {
		ok("network", "disconnect", first, bsd)
		ok("network", "connect", first, bsd)
		if up := nets(); len(up) != 2 {
			t.Fatalf("round %d: its interfaces are %v", i, up)
		}
	}
	reaches("after 20 rounds")
	freebsdServes(t, "after 20 rounds", addr)
	ok("network", "disconnect", first, bsd)
	ok("network", "disconnect", second, bsd)
	if up := nets(); len(up) != 0 {
		t.Errorf("on no network, its interfaces are %v", up)
	}
	ok("network", "connect", second, bsd)
	reaches("on a network again")
	// And as it is started again, it is on those it was last on.
	ok("restart", "-t", "0", bsd)
	waitStatus(t, bsd, "running", freebsdStart)
	reaches("started again")
}

// TestFreeBSDFiles copies files in and out of a container, running and
// stopped, and exports it.
func TestFreeBSDFiles(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	name, dir, v := newName(t), t.TempDir(), newVolume(t)
	os.MkdirAll(filepath.Join(dir, "in", "sub"), 0o755)
	writeFile(t, filepath.Join(dir, "in", "sub", "f"), "copied")
	writeFile(t, filepath.Join(dir, "bound"), "bound")
	detached(t, "--name", name, "-v", dir+":/b", "-v", v+":/v", "--tmpfs", "/t", img, "sh", "-c", "mkdir -p /made; echo made > /made/m; ln -s m /made/l; echo up; exec sleep 600")
	waitLogLong(t, name, "up", freebsdStart)
	check := func(when string) {
		t.Helper()
		if r := cli(t, "cp", filepath.Join(dir, "in"), name+":/v/"+when); r.code != 0 {
			t.Errorf("%s: cp in: %+v", when, r)
		}
		for p, want := range map[string]string{"/v/" + when + "/sub/f": "copied", "/made/m": "made\n", "/b/bound": "bound"} {
			out := filepath.Join(t.TempDir(), "out")
			if r := cli(t, "cp", name+":"+p, out); r.code != 0 {
				t.Errorf("%s: cp of %s: %+v", when, p, r)
			}
			if b, _ := os.ReadFile(out); string(b) != want {
				t.Errorf("%s: %s came as %q, want %q", when, p, b, want)
			}
		}
		if r := cli(t, "cp", name+":/nosuch", dir); r.code == 0 || !strings.Contains(r.stderr, "/nosuch") {
			t.Errorf("%s: cp of nothing: %+v", when, r)
		}
		r := cli(t, "export", name)
		got := map[string]*tar.Header{}
		for tr := tar.NewReader(strings.NewReader(r.stdout)); ; {
			h, err := tr.Next()
			if err != nil {
				if err != io.EOF {
					t.Errorf("%s: export: %v", when, err)
				}
				break
			}
			got[h.Name] = h
		}
		if got["made/m"] == nil || got["bin/sh"] == nil || got["made/l"] == nil || got["made/l"].Linkname != "m" || got["v/"] == nil {
			t.Errorf("%s: the export lacks files: %d entries", when, len(got))
		}
		for n := range got {
			for _, m := range []string{"b/", "v/", "t/", "dev/"} {
				if strings.HasPrefix(n, m) && n != m {
					t.Errorf("%s: the export has %s, of what is mounted", when, n)
				}
			}
		}
	}
	check("running")
	if r := cli(t, "stop", "-t", "1", name); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	check("stopped")
	cli(t, "start", name)
	expect(t, execIn(t, name, "cat", "/v/stopped/sub/f"), "copied", 0)

	ro := newName(t)
	detached(t, "--name", ro, "--read-only", "--tmpfs", "/t", img, "sleep", "600")
	if r := cli(t, "cp", filepath.Join(dir, "bound"), ro+":/x"); r.code == 0 || !strings.Contains(r.stderr, "read-only") {
		t.Errorf("cp into a read-only root: %+v", r)
	}
	if r := cli(t, "cp", filepath.Join(dir, "bound"), ro+":/t/x"); r.code != 0 {
		t.Errorf("cp into its tmpfs: %+v", r)
	}
}

// TestFreeBSDOptions tries the limits and commands FreeBSD has its own ways
// for.
func TestFreeBSDOptions(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	check := func(name, want string, code int, args ...string) subtest {
		return subtest{name, func(t *testing.T) { expect(t, run(t, args...), want, code) }}
	}
	concurrently(t,
		check("ulimit", "123\n456\n0\nnobody\n", 3, "--ulimit", "nofile=123:456", "--ulimit", "core=0", "-u", "nobody", img, "sh", "-c", "ulimit -n; ulimit -Hn; ulimit -c; id -un; exit 3"),
		check("ulimit, not found", "", 127, "--ulimit", "nofile=99", img, "nosuch"),
		check("read-only", "refused\nok\n/new/dir\n", 0, "--read-only", "--tmpfs", "/tmp", "-w", "/new/dir", img, "sh", "-c", "touch /x 2>/dev/null || echo refused; echo ok > /tmp/f; cat /tmp/f; pwd"),
		// What docker-init would do is done: signals end the process, and
		// what it leaves behind is reaped.
		check("init", "143\n", 0, "--init", img, "sh", "-c", "sleep 60 & kill $!; wait $!; echo $?"),
	)
	name := newName(t)
	detached(t, "--name", name, "--cpus", "2", "--ulimit", "nofile=77", img, "sh", "-c",
		"i=0; while :; do i=$((i+1)); echo $i > /n; [ $i = 1 ] && echo up; sleep 0.05; done")
	waitLogLong(t, name, "up", freebsdStart)
	expect(t, execIn(t, name, "sh", "-c", "ulimit -n; nproc"), "77\n2\n", 0)
	if r := cli(t, "top", name); r.code != 0 || !strings.Contains(r.stdout, "while :; do") || strings.Contains(r.stdout, "/init") || !strings.Contains(r.stdout, "root") {
		t.Errorf("top: %+v", r)
	}
	// What a paused container's processes do not do shows in its files.
	n := func() string {
		out := filepath.Join(t.TempDir(), "n")
		if r := cli(t, "cp", name+":/n", out); r.code != 0 {
			t.Errorf("cp: %+v", r)
		}
		b, _ := os.ReadFile(out)
		return string(b)
	}
	if r := cli(t, "pause", name); r.code != 0 {
		t.Fatalf("pause: %+v", r)
	}
	if s := cli(t, "ps", "--filter", "name="+name, "--format", "{{.Status}}"); !strings.Contains(s.stdout, "(Paused)") {
		t.Errorf("ps: %+v", s)
	}
	was := n()
	time.Sleep(500 * time.Millisecond)
	if now := n(); now != was {
		t.Errorf("it counted from %s to %s while paused", was, now)
	}
	if r := cli(t, "unpause", name); r.code != 0 {
		t.Fatalf("unpause: %+v", r)
	}
	for deadline := time.Now().Add(10 * time.Second); n() == was; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it does not go on")
		}
	}
	if r := cli(t, "update", "--cpus", "1", name); r.code != 0 {
		t.Errorf("update --cpus 1: %+v", r)
	}
	expect(t, execIn(t, name, "nproc"), "1\n", 0)
	for want, args := range map[string][]string{"2 vCPUs": {"--cpus", "4"}, "a fraction of a CPU": {"--cpus", "0.5"}, "MiB of memory": {"-m", "3g"}, "--pids-limit": {"--pids-limit", "9"}} {
		if r := cli(t, append(append([]string{"update"}, args...), name)...); r.code == 0 || !strings.Contains(r.stderr, want) {
			t.Errorf("update %v: %+v, want %q", args, r, want)
		}
	}
	cli(t, "stop", "-t", "0", name)
	if r := cli(t, "update", "-m", "3g", name); r.code != 0 {
		t.Errorf("update -m of a stopped container: %+v", r)
	}
}

// freebsdProject is a project of a FreeBSD service and a Linux one that asks
// it for a page, made of files bound into it.
func freebsdProject(img string) map[string]string {
	return map[string]string{
		"compose.yaml": `services:
  web:
    image: ` + img + `
    platform: freebsd/amd64
    init: true
    command: ["sh", "-c", "while :; do { printf 'HTTP/1.0 200 OK\\r\\n\\r\\n'; cat /site/page /etc/app.conf /run/secrets/key /data/n; } | nc -N -l 80 >/dev/null; done"]
    volumes: ["./site:/site:ro", "data:/data"]
    configs: [{source: app, target: /etc/app.conf}]
    secrets: [key]
    ulimits: {nofile: 1024}
    ports: ["127.0.0.1::80"]
    healthcheck: {test: ["CMD-SHELL", "[ -e /data/n ] || echo n > /data/n"], interval: 500ms, retries: 200}
  client:
    image: ` + alpine + `
    command: ["sh", "-c", "wget -qO- http://web/ && cp /d/n /d/linux && exec sleep 600"]
    init: true
    depends_on: {web: {condition: service_healthy}}
    volumes: ["data:/d"]
configs: {app: {file: ./app.conf}}
secrets: {key: {file: ./key}}
volumes: {data: {}}
`,
		"site/page": "page\n", "app.conf": "conf\n", "key": "key\n",
	}
}

const freebsdPage = "page\nconf\nkey\nn\n"

// TestFreeBSDDocker drives FreeBSD containers with the docker CLI and Docker
// Compose's plugin.
func TestFreeBSDDocker(t *testing.T) {
	parallel(t)
	img := freebsd(t, 2)
	d := newDockerAPI(t)
	d.ok("load", "-i", freebsdArchive(t))
	d.image(alpine)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "f"), "bound\n")
	// Two at once that want FreeBSD's kernel, which this store is without,
	// and the image's root made: one makes it.
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if r := d.docker1("run", "--rm", "--platform", "freebsd/amd64", "-v", dir+":/b", "-e", "A=1", img, "sh", "-c", "uname -s; cat /b/f; echo $A; exit 4"); r.code != 4 || r.stdout != "FreeBSD\nbound\n1\n" {
				t.Errorf("docker run: %+v", r)
			}
		})
	}
	wg.Wait()
	if out := d.dok("image", "inspect", "-f", "{{.Os}}", img); strings.TrimSpace(out) != "freebsd" {
		t.Errorf("docker image inspect: %s", out)
	}
	d.dok("run", "-d", "--name", "bsd", "-v", "vol:/v", img, "sh", "-c", "echo up; exec sleep 600")
	if out := d.dok("exec", "-w", "/v", "bsd", "sh", "-c", "echo x > f; pwd"); out != "/v\n" {
		t.Errorf("docker exec: %q", out)
	}
	d.dok("cp", filepath.Join(dir, "f"), "bsd:/v/g")
	out := filepath.Join(dir, "out")
	d.dok("cp", "bsd:/v/g", out)
	if b, _ := os.ReadFile(out); string(b) != "bound\n" {
		t.Errorf("docker cp gave %q", b)
	}
	if out := d.dok("logs", "bsd"); out != "up\n" {
		t.Errorf("docker logs: %q", out)
	}
	if out := d.dok("top", "bsd"); !strings.Contains(out, "sleep 600") {
		t.Errorf("docker top: %s", out)
	}
	d.dok("pause", "bsd")
	d.dok("unpause", "bsd")
	d.dok("exec", "bsd", "sh", "-c", "echo c > /committed")
	if out := d.dok("diff", "bsd"); out != "A /committed\nA /v\n" {
		t.Errorf("docker diff: %q", out)
	}
	d.dok("commit", "bsd", "bsd:committed")
	if out := d.dok("run", "--rm", "bsd:committed", "cat", "/committed"); out != "c\n" {
		t.Errorf("the image docker commit made: %q", out)
	}
	built := buildDir(t, map[string]string{"Dockerfile": "FROM " + img + "\nRUN uname -s > /s\nCOPY c /c\n", "c": "c\n"})
	cmd := d.cmd(nil, "build", "--platform", "freebsd/amd64", "-t", "bsd:built", built)
	cmd.Env = append(cmd.Env, "DOCKER_BUILDKIT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("docker build: %v\n%s", err, out)
	} else if out := d.dok("run", "--rm", "bsd:built", "cat", "/s", "/c"); out != "FreeBSD\nc\n" {
		t.Errorf("the image docker build made: %q", out)
	}
	if r := d.docker1("run", "--rm", "--privileged", img, "true"); r.code == 0 || !strings.Contains(r.stderr, "FreeBSD containers do not take --privileged") {
		t.Errorf("docker run --privileged: %+v", r)
	}
	d.dok("rm", "-f", "bsd")

	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		t.Log("RUNWHP_E2E_COMPOSE_PLUGIN is not set: Docker Compose is not tried")
		return
	}
	installComposePlugin(t, d, plugin)
	project := buildDir(t, freebsdProject(img))
	compose := func(args ...string) string {
		t.Helper()
		r := d.run(project, nil, d.docker, append([]string{"compose", "-p", "bsd"}, args...)...)
		if r.code != 0 {
			t.Fatalf("docker compose %s: exit %d\n%s\n%s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
		}
		return r.stdout
	}
	compose("up", "-d", "--wait")
	freebsdServes(t, "Docker Compose", strings.TrimSpace(compose("port", "web", "80")))
	if out := compose("exec", "-T", "client", "wget", "-qO-", "http://web/"); out != freebsdPage {
		t.Errorf("the Linux service got %q", out)
	}
	compose("down", "-v")
}

// TestFreeBSDKernelFetch has pull and both starts fetch FreeBSD's kernel,
// which the store lacks each time, as after an update to a runwhp that boots
// another. TestFreeBSDDocker's first containers have the Engine API fetch it.
func TestFreeBSDKernelFetch(t *testing.T) {
	parallel(t)
	freebsd(t, 1)
	if os.Getenv(kernel.FreeBSDEnv) != "" {
		t.Skip(kernel.FreeBSDEnv + " boots a local kernel")
	}
	const img = "ghcr.io/freebsd/freebsd-runtime:15.2" // a small one
	d := newDockerAPI(t)
	if r := d.ok("pull", "--platform", "freebsd/amd64", img); !strings.Contains(r.stderr, "pulled FreeBSD's kernel") {
		t.Errorf("pull: %+v", r)
	}
	expect(t, d.cli("", "run", "--pull", "never", "--name", "once", img, "sh", "-c", "echo ran"), "ran\n", 0)
	forget := func() {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(d.root, "kernels", "sha256", strings.TrimPrefix(kernel.FreeBSDDefault.Digest, "sha256:"))); err != nil {
			t.Fatal(err)
		}
	}
	forget()
	if r := d.cli("", "run", "--rm", "--pull", "never", img, "sh", "-c", ":"); r.code != 125 || !strings.Contains(r.stderr, "--pull=never") || !strings.Contains(r.stderr, "runwhp pull") {
		t.Errorf("--pull never without the kernel: %+v", r)
	}
	if r := d.ok("start", "-a", "once"); r.stdout != "ran\n" || !strings.Contains(r.stderr, "pulled FreeBSD's kernel") {
		t.Errorf("start -a: %+v", r)
	}
	forget()
	d.dok("start", "once")
	d.dok("wait", "once")
	if out := d.dok("logs", "once"); out != "ran\nran\nran\n" {
		t.Errorf("docker start: %q", out)
	}
}

// TestFreeBSDCompose brings the same project up with runwhp's compose.
func TestFreeBSDCompose(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	p := newComposeProject(t, &ownStore{t, storeDir(t)}, freebsdProject(img))
	p.ok("up", "-d", "--wait")
	freebsdServes(t, "compose", strings.TrimSpace(p.ok("port", "web", "80").stdout))
	if out := p.ok("exec", "-T", "client", "wget", "-qO-", "http://web/").stdout; out != freebsdPage {
		t.Errorf("the Linux service got %q", out)
	}
	p.ok("up", "-d", "--wait", "--force-recreate", "web")
	freebsdServes(t, "compose, made again", strings.TrimSpace(p.ok("port", "web", "80").stdout))
	p.ok("down", "-v")
}

// TestFreeBSDComposeBuild builds a project's images, of both systems, one of
// them from a stage of the other's.
func TestFreeBSDComposeBuild(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	p := newComposeProject(t, &ownStore{t, storeDir(t)}, map[string]string{
		// A name of its own, as TestFreeBSDCompose has a project in this store.
		"compose.yaml": `name: bsdbuild
services:
  bsd:
    build: {context: ., dockerfile: bsd.Dockerfile, platforms: [freebsd/amd64]}
    platform: freebsd/amd64
    command: ["sh", "-c", "cat /made /copied; uname -s"]
  linux:
    build: {context: ., dockerfile: linux.Dockerfile}
    command: ["sh", "-c", "cat /made; uname -s"]
`,
		"bsd.Dockerfile":   "FROM --platform=linux/amd64 " + mirrored(t, alpine) + " AS made\nRUN uname -s > /made\nFROM " + img + "\nCOPY --from=made /made /copied\nRUN uname -s > /made\n",
		"linux.Dockerfile": "FROM " + mirrored(t, alpine) + "\nRUN uname -s > /made\n",
	})
	p.ok("build")
	for service, want := range map[string]string{"bsd": "FreeBSD\nLinux\nFreeBSD\n", "linux": "Linux\nLinux\n"} {
		if out := p.ok("run", "--rm", "-T", service).stdout; out != want {
			t.Errorf("%s: %q, want %q", service, out, want)
		}
	}
	p.ok("down", "-v", "--rmi", "local")
}

// freebsdServes checks that the project's page is served at addr.
func freebsdServes(t *testing.T, what, addr string) {
	t.Helper()
	var err error
	var b []byte
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		var resp *http.Response
		if resp, err = http.Get("http://" + addr + "/"); err != nil {
			continue // between two of nc's runs
		}
		b, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) == freebsdPage {
			return
		}
	}
	t.Errorf("%s: the FreeBSD service gives %q, %v", what, b, err)
}
