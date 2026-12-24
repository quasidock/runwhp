//go:build windows

package e2e

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// freebsdTree prints all that an image keeps of a FreeBSD container's files,
// with the contents' checksums, but what the host writes and where its
// mounts are.
const freebsdTree = `find -sx / -path /dev -prune -o -path /data -prune -o -path /anon -prune -o -path /etc/hosts -o -path /etc/resolv.conf -o -type d -exec stat -f '%Sp %u %g %N' {} + -o -exec stat -f '%Sp %u %g %l %m %z %N %Y' {} +
find -sx / -path /dev -prune -o -path /data -prune -o -path /anon -prune -o -path /etc/hosts -o -path /etc/resolv.conf -o -type f -exec sha256 -r {} +`

// freebsdChanges is one change of each kind, and freebsdDiff what docker
// diff makes of them.
const freebsdChanges = `set -e
mkdir -p /new/sub; echo a > /new/sub/f; ln -s f /new/link; mkfifo /new/fifo; setextattr user k v /new/sub/f
echo x >> /etc/motd.template
rm /etc/ddb.conf; rm -r /etc/newsyslog.conf.d; mkdir /etc/newsyslog.conf.d; echo n > /etc/newsyslog.conf.d/n
mv /etc/services /etc/services.old; ln /etc/ttys /etc/ttys2; chown 7 /etc/shells; chmod 700 /media
rm /etc/phones; mkdir /etc/phones; rm -r /etc/ppp; echo f > /etc/ppp
echo no > /etc/hosts; echo gone > /was; rm /was
echo same > /etc/fbtab; touch -r /etc/protocols /etc/rpc
echo data > /data/f; echo x > /anon/f; echo ready; exec sleep 1000`

var freebsdDiff = []string{
	"A /anon", "A /data", "C /etc", "D /etc/ddb.conf", "C /etc/fbtab", "C /etc/motd.template",
	"C /etc/newsyslog.conf.d", "A /etc/newsyslog.conf.d/n", "D /etc/newsyslog.conf.d/opensm.conf", "D /etc/newsyslog.conf.d/pf.conf",
	"C /etc/phones", "C /etc/ppp", "C /etc/rpc", "D /etc/services", "A /etc/services.old", "C /etc/shells", "C /etc/ttys", "A /etc/ttys2", "C /media",
	"A /new", "A /new/fifo", "A /new/link", "A /new/sub", "A /new/sub/f",
}

// newImage names an image that is removed as the test ends.
func newImage(t *testing.T) string {
	t.Helper()
	ref := "e2e/" + newName(t) + ":1"
	t.Cleanup(func() { cli(t, "rmi", "-f", ref) })
	return ref
}

// TestFreeBSDDiff changes a container's files in every way, and checks what
// diff says of them, running and stopped, and that an image committed of
// it has all of its files as they are, here and in another store.
func TestFreeBSDDiff(t *testing.T) {
	parallel(t)
	img := freebsd(t, 2)
	name, v := newName(t), newVolume(t)
	detached(t, "--name", name, "--hostname", "h", "-v", v+":/data", "-v", "/anon", img, "sh", "-c", freebsdChanges)
	waitLogLong(t, name, "ready", freebsdStart)
	diff := func(when string) {
		t.Helper()
		r := cli(t, "diff", name)
		got := strings.Split(strings.TrimSpace(r.stdout), "\n")
		if r.code != 0 || !slices.Equal(got, freebsdDiff) {
			t.Errorf("%s: diff: %d %s\n%s\nwant\n%s", when, r.code, r.stderr, strings.Join(got, "\n"), strings.Join(freebsdDiff, "\n"))
		}
	}
	diff("running")
	want := execIn(t, name, "sh", "-c", freebsdTree)
	if want.code != 0 || strings.Count(want.stdout, "\n") < 1000 {
		t.Fatalf("the container's files: %d lines, %+v", strings.Count(want.stdout, "\n"), want.stderr)
	}
	running, stopped := newImage(t), newImage(t)
	if r := cli(t, "commit", "-c", "ENV A=b", name, running); r.code != 0 {
		t.Fatalf("commit: %+v", r)
	}
	same := func(ref string) {
		t.Helper()
		r := run(t, ref, "sh", "-c", `test "$A" = b && test "$(getextattr -q user k /new/sub/f)" = v || echo "no: $A"; `+freebsdTree)
		if r.code != 0 || r.stdout != want.stdout {
			g, w := strings.Split(r.stdout, "\n"), strings.Split(want.stdout, "\n")
			var differ []string
			for _, l := range g {
				if !slices.Contains(w, l) && len(differ) < 20 {
					differ = append(differ, "has  "+l)
				}
			}
			for _, l := range w {
				if !slices.Contains(g, l) && len(differ) < 40 {
					differ = append(differ, "want "+l)
				}
			}
			t.Errorf("%s: its files are not the container's: %d %s\n%s", ref, r.code, r.stderr, strings.Join(differ, "\n"))
		}
	}
	same(running)

	if r := cli(t, "stop", "-t", "0", name); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	diff("stopped")
	if r := cli(t, "commit", "-c", "ENV A=b", name, stopped); r.code != 0 {
		t.Fatalf("commit of a stopped container: %+v", r)
	}
	same(stopped)
	if r := cli(t, "image", "inspect", "-f", "{{.Os}}/{{.Architecture}} {{len .RootFS.Layers}}", stopped); r.stdout != "freebsd/amd64 2\n" {
		t.Errorf("the image: %+v", r)
	}

	// Saved and loaded, the same image, and through Docker's API.
	file := filepath.Join(t.TempDir(), "image.tar")
	id := cli(t, "image", "inspect", "-f", "{{.Id}}", stopped).stdout
	if r := cli(t, "save", "-o", file, stopped); r.code != 0 {
		t.Fatalf("save: %+v", r)
	}
	cli(t, "rmi", stopped)
	if r := cli(t, "load", "-i", file); r.code != 0 || cli(t, "image", "inspect", "-f", "{{.Id}}", stopped).stdout != id {
		t.Errorf("load: %+v", r)
	}
	same(stopped)
}
