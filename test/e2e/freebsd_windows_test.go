//go:build windows

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"golang.org/x/sync/semaphore"

	"github.com/quasidock/runwhp/internal/bsdroot"
	"github.com/quasidock/runwhp/internal/ufs"
)

// freebsdImage is FreeBSD's own image with its usual commands, but no
// compilers.
const freebsdImage = "ghcr.io/freebsd/freebsd-notoolchain:15.2"

// freebsdStart is how long a test waits for what takes a FreeBSD guest's
// start: half a minute, beside guests that keep all the host's processors
// busy, and more for several.
const freebsdStart = 2 * time.Minute

var freebsdOnce struct {
	sync.Mutex
	loaded bool
}

// freebsdWide is how many tests of FreeBSD guests with many vCPUs run at
// once. As it boots, the kernel has all its processors flush their TLBs
// some hundred times, and waits for the last of them each time: with more
// guests at it than the host has CPUs, a boot takes half a minute. A test of
// many guests at once, as gib says, runs alone.
var freebsdWide = semaphore.NewWeighted(2)

// freebsdArchive is freebsdImage's archive in out\e2e-images, which it is
// first fetched into.
func freebsdArchive(t *testing.T) string {
	t.Helper()
	dir := e2eImages(t)
	path := filepath.Join(dir, "freebsd-notoolchain_15.2.tar")
	if _, err := os.Stat(path); err == nil {
		return path
	}
	img, err := remote.Image(parseRef(t, freebsdImage), remote.WithPlatform(v1.Platform{OS: "freebsd", Architecture: "amd64"}))
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(dir, 0o755)
	tmp := path + ".tmp"
	if err := tarball.WriteToFile(tmp, parseRef(t, freebsdImage), img); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// freebsd returns freebsdImage, in the user's store with its root made, for
// a test of FreeBSD containers. They have a kernel of their own, so there is
// nothing to test with another of Linux's.
//
// Its guests take gib GiB of the host's memory at once: each some 200 MiB,
// three times what a Linux one takes.
func freebsd(t *testing.T, gib int64) string {
	t.Helper()
	runwhp(t)
	if otherKernel() {
		t.Skip("RUNWHP_E2E_RUN_FLAGS boots another Linux kernel")
	}
	bigMemory(t, gib) // before a place in freebsdWide, whose holders all have theirs
	if slices.Contains(withFlags(nil), "--cpus=16") {
		places := min(gib, 2)
		freebsdWide.Acquire(context.Background(), places)
		t.Cleanup(func() { freebsdWide.Release(places) })
	}
	freebsdOnce.Lock()
	defer freebsdOnce.Unlock()
	if !freebsdOnce.loaded {
		if cli(t, "image", "inspect", freebsdImage).code != 0 {
			if r := cli(t, "load", "-i", freebsdArchive(t)); r.code != 0 {
				t.Fatalf("loading %s: %+v", freebsdImage, r)
			}
		}
		if r := run(t, freebsdImage, "true"); r.code != 0 {
			t.Fatalf("the first FreeBSD container: %+v", r)
		}
		freebsdOnce.loaded = true
	}
	return freebsdImage
}

func TestFreeBSDRun(t *testing.T) {
	parallel(t)
	img := freebsd(t, 4)
	sh := func(script string) []string { return []string{img, "sh", "-c", script} }
	with := func(flags []string, script string) []string { return append(flags, sh(script)...) }
	check := func(name string, args []string, stdout string, code int) subtest {
		return subtest{name, func(t *testing.T) { expect(t, run(t, args...), stdout, code) }}
	}
	concurrently(t,
		check("output", sh("uname -s; echo err >&2"), "FreeBSD\n", 0),
		check("exit", sh("exit 3"), "", 3),
		check("not found", []string{img, "nosuch"}, "", 127),
		check("not a program", []string{img, "/etc"}, "", 126),
		check("killed", sh("kill -KILL $$"), "", 137),
		// FreeBSD's SIGUSR1 is 30, not Linux's 10.
		check("signal", sh("kill -USR1 $$; sleep 5"), "", 158),
		check("user", with([]string{"-u", "nobody", "-e", "A=b c", "-w", "/made/here", "--hostname", "bsd"}, `id -un; echo "$A"; pwd; hostname; echo "$HOME"; touch /x 2>/dev/null || echo refused`),
			"nobody\nb c\n/made/here\nbsd\n/nonexistent\nrefused\n", 0),
		check("groups", with([]string{"-u", "1234:5", "--group-add", "mail"}, "id"), "uid=1234 gid=5(operator) groups=6(mail)\n", 0),
		check("no input", sh("cat; echo end"), "end\n", 0),
		// Only what is the container's: its processes, and Docker's devices.
		check("jail", sh(`ps ax -o comm= | grep -c -e init -e kernel; ls /dev | tr '\n' ' '; echo; ifconfig vtnet0 10.9.9.9 2>/dev/null || echo refused; mount | wc -l | tr -d ' '`),
			"0\nfd full hv_tsc null random stderr stdin stdout urandom zero \nrefused\n2\n", 0),
		check("tmpfs", with([]string{"--tmpfs", "/scratch:size=8m,mode=1777"}, `mount | grep -c 'tmpfs on /scratch'; stat -f %Mp%Lp /scratch; dd if=/dev/zero of=/scratch/f bs=1m count=20 2>/dev/null || echo full`), "1\n1777\nfull\n", 0),
		subtest{"input", func(t *testing.T) {
			data := make([]byte, 40<<20)
			rand.Read(data)
			r := runWithInput(t, bytes.NewReader(data), "-i", img, "cat")
			if r.code != 0 || sha256.Sum256([]byte(r.stdout)) != sha256.Sum256(data) {
				t.Errorf("40 MiB came back as %d bytes, or others; exit %d, %s", len(r.stdout), r.code, r.stderr)
			}
		}},
		subtest{"clock", func(t *testing.T) {
			r := run(t, sh("date +%s")...)
			s, _ := strconv.ParseInt(strings.TrimSpace(r.stdout), 10, 64)
			if d := time.Since(time.Unix(s, 0)); d < -2*time.Second || d > 10*time.Second {
				t.Errorf("the container's time is %v behind", d)
			}
		}},
		subtest{"init's tests", testFreeBSDInit},
	)
}

// testFreeBSDInit runs guestproc's unit tests, half of FreeBSD's init, on
// FreeBSD.
func testFreeBSDInit(t *testing.T) {
	out := filepath.Join(t.TempDir(), "guestproc.test")
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go.exe"), "test", "-c", "-o", out, "github.com/quasidock/runwhp/internal/guestproc")
	cmd.Env = append(os.Environ(), "GOOS=freebsd", "GOARCH=amd64", "CGO_ENABLED=0")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the tests: %v\n%s", err, msg)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := runWithInput(t, f, "-i", freebsdImage, "sh", "-c", "cat > /tmp/t && chmod +x /tmp/t && cd /tmp && ./t -test.v 2>&1")
	if r.code != 0 || !strings.Contains(r.stdout, "\nPASS\n") {
		t.Errorf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestFreeBSDTerminal(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	p := startPTY(t, 30, 100, "-it", img, "sh")
	defer p.close()
	p.waitWithin(freebsdStart, "#")
	p.typeKeys("stty size; tty; echo done-$((40+2))\r")
	p.waitFor("done-42")
	if s := p.text(); !strings.Contains(s, "30 100") || !strings.Contains(s, "/dev/pts/") {
		t.Errorf("the terminal says\n%s", s)
	}
	p.typeKeys("sleep 60\r")
	time.Sleep(300 * time.Millisecond)
	p.typeKeys("\x03") // ends sleep, not the shell
	p.typeKeys("exit 7\r")
	if code := p.wait(); code != 7 {
		t.Errorf("exit %d\n%s", code, p.text())
	}
}

func TestFreeBSDLifecycle(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	name := newName(t)
	detached(t, "--name", name, "-e", "A=1", img, "sh", "-c",
		"trap 'echo stopping; exit 5' TERM; echo run $(cat /count 2>/dev/null | wc -l | tr -d ' '); echo x >> /count; while :; do sleep 0.1; done")
	waitLog(t, name, "run 0")
	if r := cli(t, "inspect", "-f", "{{.State.Status}} {{.Platform}}", name); r.stdout != "running freebsd\n" {
		t.Errorf("inspect: %+v", r)
	}
	expect(t, cli(t, "exec", name, "sh", "-c", "echo $A; id -un; exit 4"), "1\nroot\n", 4)
	expect(t, cli(t, "exec", "-u", "nobody", "-w", "/var", "-e", "B=2", name, "sh", "-c", "id -un; pwd; echo $B"), "nobody\n/var\n2\n", 0)
	expect(t, cli(t, "exec", name, "nosuch"), "", 127)
	if r := cli(t, "stats", "--no-stream", "--format", "{{.PIDs}} {{.MemUsage}}", name); r.code != 0 || strings.HasPrefix(r.stdout, "0 ") || strings.HasPrefix(r.stdout, "-") {
		t.Errorf("stats: %+v", r)
	}
	big := cli(t, "exec", name, "sh", "-c", "dd if=/dev/zero bs=1m count=30 2>/dev/null")
	if big.code != 0 || len(big.stdout) != 30<<20 {
		t.Errorf("exec passed on %d bytes of 30 MiB, exit %d", len(big.stdout), big.code)
	}

	// Stopped by its own handler, started again with its files.
	begin := time.Now()
	if r := cli(t, "stop", "-t", "20", name); r.code != 0 || time.Since(begin) > 20*time.Second {
		t.Errorf("stop took %v: %+v", time.Since(begin), r)
	}
	if s := stateOf(t, name); s.Status != "stopped" || exitCodeOf(s) != 5 {
		t.Errorf("after stop: %+v", s)
	}
	if r := cli(t, "start", name); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	waitLog(t, name, "run 1")
	// Killed with its runwhp's help, and with all it wrote.
	if r := cli(t, "exec", name, "sh", "-c", "echo y >> /count"); r.code != 0 {
		t.Errorf("exec: %+v", r)
	}
	if r := cli(t, "kill", name, "KILL"); r.code != 0 {
		t.Errorf("kill: %+v", r)
	}
	if s := waitStatus(t, name, "stopped", 10*time.Second); exitCodeOf(s) != 137 {
		t.Errorf("after kill: exit %d, %+v", exitCodeOf(s), s)
	}
	cli(t, "start", name)
	waitLog(t, name, "run 3")

	t.Run("restart", func(t *testing.T) {
		name := newName(t)
		detached(t, "--name", name, "--restart", "on-failure:2", img, "sh", "-c", "echo again; exit 9")
		waitStatus(t, name, "stopped", freebsdStart) // after two more starts
		if r := cli(t, "logs", name); strings.Count(r.stdout, "again\n") != 3 {
			t.Errorf("it ran as %q", r.stdout)
		}
	})
	t.Run("created", func(t *testing.T) {
		name := newName(t)
		created(t, "--name", name, img, "echo", "started")
		if r := cli(t, "start", "-a", name); r.stdout != "started\n" || r.code != 0 {
			t.Errorf("start -a: %+v", r)
		}
	})
}

func TestFreeBSDNetwork(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	// A server on the host, for what the container fetches.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.Read(make([]byte, 4096))
				io.WriteString(c, "HTTP/1.0 200 OK\r\nContent-Length: 10\r\n\r\nfrom host\n")
			}()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	concurrently(t,
		subtest{"out", func(t *testing.T) {
			r := run(t, "--add-host", "host.docker.internal:host-gateway", img, "sh", "-c",
				fmt.Sprintf("fetch -qo - http://host.docker.internal:%d/; ping -c1 -t5 10.0.2.2 >/dev/null && echo pinged; drill localhost @10.0.2.3 >/dev/null && echo resolved", port))
			expect(t, r, "from host\npinged\nresolved\n", 0)
		}},
		subtest{"none", func(t *testing.T) {
			expect(t, run(t, "--network", "none", img, "sh", "-c", "ifconfig -l; ping -c1 -t1 127.0.0.1 >/dev/null && echo lo"), "lo0\nlo\n", 0)
		}},
		subtest{"published", func(t *testing.T) {
			name, port := newName(t), freePort(t)
			data := make([]byte, 20<<20)
			rand.Read(data)
			detached(t, "--name", name, "-p", port+":80", img, "sh", "-c", "nc -l 80 > /in; sha256 -q /in; sleep 600")
			var c net.Conn
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				// The host's port takes a connection before nc listens, and
				// closes it: one that takes data is nc's.
				if c, err = net.Dial("tcp", "127.0.0.1:"+port); err == nil {
					c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
					if _, err = c.Read(make([]byte, 1)); os.IsTimeout(err) {
						break
					}
					c.Close()
				}
				if time.Now().After(deadline) {
					t.Fatalf("nothing answers on port %s: %v", port, err)
				}
			}
			if _, err := c.Write(data); err != nil {
				t.Error(err)
			}
			c.Close()
			sum := sha256.Sum256(data)
			waitLog(t, name, hex.EncodeToString(sum[:]))
		}},
	)
}

// freebsdLayer is a layer of the entries given, each a header and a body.
func freebsdLayer(t *testing.T, entries ...any) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i := 0; i < len(entries); i += 2 {
		h, body := entries[i].(tar.Header), entries[i+1].(string)
		h.Size = int64(len(body))
		if h.Mode == 0 {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, body)
	}
	tw.Close()
	data := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// TestFreeBSDLayers runs an image of three layers, of which each changes
// what is below it, and has its root go as it does.
func TestFreeBSDLayers(t *testing.T) {
	parallel(t)
	freebsd(t, 1)
	base, err := tarball.ImageFromPath(freebsdArchive(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, dir := byte(tar.TypeReg), byte(tar.TypeDir)
	img, err := mutate.AppendLayers(base,
		freebsdLayer(t,
			tar.Header{Name: "l/gone", Typeflag: reg}, "x", tar.Header{Name: "l/old", Typeflag: reg}, "old", tar.Header{Name: "l/dir/f", Typeflag: reg}, "f",
			tar.Header{Name: "l/opq/a", Typeflag: reg}, "a", tar.Header{Name: "l/opq/sub/b", Typeflag: reg}, "b",
			tar.Header{Name: "l/link", Typeflag: tar.TypeSymlink, Linkname: "/l/dir"}, "", tar.Header{Name: "l/two", Typeflag: reg}, "two"),
		freebsdLayer(t,
			tar.Header{Name: "l/.wh.gone", Typeflag: reg}, "", tar.Header{Name: "l/old", Typeflag: reg, Mode: 0o4711, Uid: 7, Gid: 8}, "new",
			// Its own files, before and after it says the directory is opaque.
			tar.Header{Name: "l/opq/sub/mine", Typeflag: reg}, "m", tar.Header{Name: "l/opq/.wh..wh..opq", Typeflag: reg}, "", tar.Header{Name: "l/opq/late", Typeflag: reg}, "l",
			// Through a link of the layer below, and a hard link.
			tar.Header{Name: "l/link/through", Typeflag: reg}, "t", tar.Header{Name: "l/hard", Typeflag: tar.TypeLink, Linkname: "l/old"}, "",
			tar.Header{Name: "l/dir/", Typeflag: dir, Mode: 0o700}, ""),
	)
	if err != nil {
		t.Fatal(err)
	}
	var b [4]byte
	rand.Read(b[:])
	ref := "e2e/bsd-layers:" + hex.EncodeToString(b[:])
	path := filepath.Join(t.TempDir(), "image.tar")
	if err := tarball.WriteToFile(path, parseRef(t, ref), img); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "load", "-i", path); r.code != 0 {
		t.Fatalf("load: %+v", r)
	}
	t.Cleanup(func() { cli(t, "rmi", "-f", ref) })
	r := run(t, ref, "sh", "-c", "cd /l; find . | sort; cat old; stat -f '%Lp %Mp %u %g' old; stat -f %l hard; stat -f %Lp dir; readlink link")
	expect(t, r, ".\n./dir\n./dir/f\n./dir/through\n./hard\n./link\n./old\n./opq\n./opq/late\n./opq/sub\n./opq/sub/mine\n./two\n"+
		"new711 4 7 8\n2\n700\n/l/dir\n", 0)

	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	var diffIDs []string
	for _, d := range cf.RootFS.DiffIDs {
		diffIDs = append(diffIDs, d.String())
	}
	root, _ := bsdroot.Path(storeDir(t), diffIDs)
	if _, err := os.Stat(root); err != nil {
		t.Errorf("the image's root: %v", err)
	}
	if r := cli(t, "rmi", ref); r.code != 0 {
		t.Errorf("rmi: %+v", r)
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("the image's root is still there after the image")
	}
}

func TestFreeBSDVolume(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	v := newVolume(t)
	// New, it is filled with what the image has there.
	expect(t, run(t, "-v", v+":/etc/ssl", img, "sh", "-c", "[ -s /etc/ssl/cert.pem ] && echo filled; echo kept > /etc/ssl/mine; mount | grep -c 'on /etc/ssl'"), "filled\n1\n", 0)
	expect(t, run(t, "-v", v+":/data:ro", img, "sh", "-c", "cat /data/mine; touch /data/x 2>/dev/null || echo refused"), "kept\nrefused\n", 0)
	clean := func() bool {
		t.Helper()
		f, err := os.Open(filepath.Join(storeDir(t), "volumes", v, "disk.ufs"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		ok, err := ufs.Clean(f)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !clean() {
		t.Error("the volume was not unmounted")
	}
	// It is one container's at a time, and FreeBSD's alone.
	name := newName(t)
	detached(t, "--name", name, "-v", v+":/data", img, "sleep", "600")
	if r := run(t, "-v", v+":/data", img, "true"); r.code != 125 || !strings.Contains(r.stderr, v) {
		t.Errorf("a second container: %+v", r)
	}
	cli(t, "delete", "-f", name)
	if r := run(t, "-v", v+":/data", alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "for FreeBSD containers") {
		t.Errorf("a Linux container: %+v", r)
	}
	lv, uv := newVolume(t), newVolume(t)
	volumeCmd(t, nil, "", "create", lv)
	if r := run(t, "-v", lv+":/data", img, "true"); r.code != 125 || !strings.Contains(r.stderr, "for Linux containers") {
		t.Errorf("a Linux volume: %+v", r)
	}
	if r := volumeCmd(t, nil, "", "create", "-o", "type=ufs", uv); r.code != 0 {
		t.Errorf("volume create -o type=ufs: %+v", r)
	}
	expect(t, run(t, "-v", uv+":/data", img, "sh", "-c", "echo hi > /data/f; cat /data/f"), "hi\n", 0)

	// Its containers' runwhps killed as they write: what was synced is there
	// each time, and the volume is checked and goes on.
	for i := range 5 {
		name := newName(t)
		detached(t, "--name", name, "-v", v+":/data", img, "sh", "-c",
			fmt.Sprintf("for n in $(jot 50); do dd if=/dev/random of=/data/r%d.$n bs=64k count=1 2>/dev/null; done; echo synced-%d > /data/s%d; fsync /data/s%d; echo ready; while :; do for n in $(jot 20); do dd if=/dev/zero of=/data/w$n bs=64k count=4 2>/dev/null; rm -f /data/w$((n-3)); done; done", i, i, i, i))
		waitLogLong(t, name, "ready", freebsdStart)
		time.Sleep(time.Duration(50+60*i) * time.Millisecond)
		(&ownStore{t, storeDir(t)}).killRunwhp(name)
	}
	if clean() {
		t.Log("the last kill left the volume clean")
	}
	expect(t, run(t, "-v", v+":/data", img, "sh", "-c", "cat /data/s?; cat /data/mine"), "synced-0\nsynced-1\nsynced-2\nsynced-3\nsynced-4\nkept\n", 0)
}

// TestFreeBSDRefused checks that what a FreeBSD container cannot do is
// refused, and said, rather than left out.
func TestFreeBSDRefused(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	refused := func(name, want string, args ...string) subtest {
		return subtest{name, func(t *testing.T) {
			if r := cli(t, args...); r.code == 0 || !strings.Contains(r.stderr, want) {
				t.Errorf("runwhp %s: %+v, want %q", strings.Join(args, " "), r, want)
			}
		}}
	}
	var tests []subtest
	for _, flags := range [][]string{
		{"--network", "host"}, {"--privileged"}, {"--cap-add", "NET_ADMIN"}, {"--cap-drop", "ALL"}, {"--security-opt", "no-new-privileges"},
		{"--read-only"}, {"--cpus", "1.5"}, {"--init"}, {"--ulimit", "nofile=99"}, {"--pids-limit", "9"}, {"--shm-size", "1m"},
		{"--sysctl", "net.ipv4.ip_forward=1"}, {"--storage-opt", "size=10g"}, {"-v", t.TempDir() + ":/x"},
	} {
		tests = append(tests, refused(flags[0], "FreeBSD containers do not take", append(append([]string{"run", "--rm"}, flags...), img, "true")...))
	}
	name, linux := newName(t), newName(t)
	detached(t, "--name", name, img, "sleep", "600")
	for _, c := range [][]string{{"cp", name + ":/etc/hosts", t.TempDir()}, {"diff", name}, {"commit", name, "e2e/none"}, {"export", name}, {"top", name}, {"pause", name}, {"update", "--cpus", "1", name}} {
		tests = append(tests, refused(c[0], "FreeBSD containers", c...))
	}
	tests = append(tests,
		refused("sharing its network", "FreeBSD containers", "run", "--name", linux, "--network", "container:"+name, alpine, "true"),
		refused("arm64", "", "pull", "--platform", "freebsd/riscv64", freebsdImage),
		subtest{"the Engine API", func(t *testing.T) {
			d := newDockerAPI(t)
			d.ok("load", "-i", freebsdArchive(t))
			if r := d.docker1("run", "--rm", "--platform", "freebsd/amd64", img, "true"); r.code == 0 || !strings.Contains(r.stderr, "through the Engine API") {
				t.Errorf("docker run: %+v", r)
			}
			if out := d.dok("image", "inspect", "-f", "{{.Os}}", img); strings.TrimSpace(out) != "freebsd" {
				t.Errorf("docker image inspect: %s", out)
			}
		}},
		subtest{"compose", func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  bsd:\n    image: "+img+"\n    platform: freebsd/amd64\n    command: sleep 600\n"), 0o644)
			cmd := command(t, "compose", "-f", filepath.Join(dir, "compose.yaml"), "-p", "e2ebsd"+hex.EncodeToString([]byte(name[4:8])), "up", "-d")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "through compose") {
				t.Errorf("compose up: %v\n%s", err, out)
			}
			cmd = command(t, "compose", "-f", filepath.Join(dir, "compose.yaml"), "-p", "e2ebsd"+hex.EncodeToString([]byte(name[4:8])), "down")
			cmd.Run()
		}})
	concurrently(t, tests...)
}
