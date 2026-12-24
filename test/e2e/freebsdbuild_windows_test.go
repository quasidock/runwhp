//go:build windows

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/bsdroot"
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

// treesDiffer says how two of freebsdTree's outputs do.
func treesDiffer(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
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
	return strings.Join(differ, "\n")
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
	// What a program changes through a mapping alone is found at once.
	mm, err := buildFor("freebsd", "mmapwrite")
	if err != nil {
		t.Fatal(err)
	}
	mapped := newName(t)
	detached(t, "--name", mapped, "-v", mm+":/t:ro", img, "/t/mmapwrite", "-wait", "/etc/shells", "/etc/ttys")
	waitLogLong(t, mapped, "ready", freebsdStart)
	expect(t, cli(t, "diff", mapped), "C /etc\nC /etc/shells\nC /etc/ttys\nA /t\n", 0)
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
			t.Errorf("%s: its files are not the container's: %d %s\n%s", ref, r.code, r.stderr, treesDiffer(r.stdout, want.stdout))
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

// freebsdDockerfile has a step of each kind in a FreeBSD image, with a
// stage of Linux's before them.
func freebsdDockerfile(img, linux string) string {
	return fmt.Sprintf(`FROM --platform=linux/amd64 %[2]s AS linux
RUN mkdir /out && uname -s > /out/system && ln -s system /out/link

FROM %[1]s AS files
RUN echo from-files > /etc/two && mkdir -m 700 /seed && echo s > /seed/s && chown -R 65534 /seed

FROM %[1]s
ARG WHO=world
ENV GREETING="hello $WHO"
RUN uname -s > /system && id -un > /user && hostname > /host && echo no > /etc/hosts
WORKDIR /app/dir
COPY --from=linux --chown=nobody:nobody /out/ linux/
COPY --chmod=755 mmapwrite /bin/
ADD f sub/ added/
RUN mmapwrite /etc/shells && rm /etc/ddb.conf && mv /etc/services /etc/moved && ln /etc/ttys /etc/ttys2
RUN --mount=type=cache,target=/var/cache/e2e,uid=65534,mode=700 --mount=type=tmpfs,target=/mnt/t \
	echo x >> /var/cache/e2e/n && stat -f '%%Su %%Lp' /var/cache/e2e > /cache && touch /mnt/t/f
RUN --mount=type=cache,target=/var/cache/e2e wc -l < /var/cache/e2e/n >> /cache
RUN --mount=type=cache,from=files,source=/seed,target=/seeded stat -f '%%u %%Lp' /seeded >> /cache; cat /seeded/s >> /cache
RUN --mount=type=bind,source=sub,target=/ctx --mount=type=bind,from=files,source=/etc/two,target=/a/b/two --mount=type=secret,id=s \
	cat /ctx/g /a/b/two /run/secrets/s > /mounts; echo kept > /a/kept; touch /ctx/no 2>/dev/null || echo refused >> /mounts
RUN <<EOT
echo heredoc > /heredoc
EOT
USER nobody
RUN id -un > /tmp/user
CMD ["sh", "-c", "echo $GREETING"]
`, img, linux)
}

// TestFreeBSDBuild builds a FreeBSD image from a Dockerfile, and checks its
// files, and that its layers alone give the same ones: the root its
// containers have at first is the disk its steps left.
func TestFreeBSDBuild(t *testing.T) {
	parallel(t)
	img := freebsd(t, 3)
	linux := mirrored(t, alpine)
	mm, err := buildFor("freebsd", "mmapwrite")
	if err != nil {
		t.Fatal(err)
	}
	dir := buildDir(t, map[string]string{"Dockerfile": freebsdDockerfile(img, linux), "f": "f\n", "sub/g": "g\n", "secret": "s3\n"})
	b, err := os.ReadFile(filepath.Join(mm, "mmapwrite"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "mmapwrite"), string(b))
	ref := newImage(t)
	build := func(args ...string) result {
		return cli(t, append(append([]string{"build", "--platform", "freebsd/amd64", "--secret", "id=s,src=" + filepath.Join(dir, "secret")}, args...), dir)...)
	}
	r := build("--no-cache", "-t", ref)
	if r.code != 0 {
		t.Fatalf("build: %+v", r)
	}
	expect(t, run(t, ref), "hello world\n", 0)
	expect(t, run(t, "-u", "0", ref, "sh", "-c", `cat /system /user /host /cache /mounts /heredoc /tmp/user; pwd; cat linux/system; stat -f '%Su %Sp %Y' linux/system linux/link; ls added; head -c 1 /etc/shells; echo
ls -d /etc/ddb.conf /etc/services /var/cache/e2e /mnt/t /seeded /ctx /run/secrets /a/b 2>/dev/null; cat /a/kept; head -2 /etc/hosts | grep -c no`),
		"FreeBSD\nroot\nbuildkitsandbox\nnobody 700\n       1\n65534 700\ns\ng\nfrom-files\ns3\nrefused\nheredoc\nnobody\n/app/dir\nLinux\nnobody -rw-r--r-- \nnobody lrwxr-xr-x system\nf\ng\nM\nkept\n0\n", 1)

	var layers []string
	if err := json.Unmarshal([]byte(cli(t, "image", "inspect", "-f", "{{json .RootFS.Layers}}", ref).stdout), &layers); err != nil {
		t.Fatal(err)
	}
	id := bsdroot.Name(layers)
	if !bsdroot.Has(storeDir(t), id) {
		t.Error("the last step did not leave the image's root")
	}
	built := run(t, "-u", "0", ref, "sh", "-c", freebsdTree)
	file := filepath.Join(t.TempDir(), "image.tar")
	if r := cli(t, "save", "-o", file, ref); r.code != 0 {
		t.Fatalf("save: %+v", r)
	}
	if r := cli(t, "rmi", ref); r.code != 0 || bsdroot.Has(storeDir(t), id) {
		t.Fatalf("the image's root is still there: %+v", r)
	}
	if r := cli(t, "load", "-i", file); r.code != 0 {
		t.Fatalf("load: %+v", r)
	}
	if again := run(t, "-u", "0", ref, "sh", "-c", freebsdTree); again.stdout != built.stdout || strings.Count(built.stdout, "\n") < 1000 {
		t.Errorf("the image's layers give other files than its steps left:\n%s", treesDiffer(again.stdout, built.stdout))
	}

	// Again, from the cache; and with one step changed.
	first := cli(t, "image", "inspect", "-f", "{{.Id}}", ref).stdout
	if r := build("-t", ref); r.code != 0 || strings.Contains(r.stderr, "] RUN") && !strings.Contains(r.stderr, "CACHED") || cli(t, "image", "inspect", "-f", "{{.Id}}", ref).stdout != first {
		t.Errorf("a build from the cache: %+v", r)
	}
	writeFile(t, filepath.Join(dir, "sub", "g"), "changed\n")
	if r := build("-t", ref); r.code != 0 {
		t.Errorf("a build with a file changed: %+v", r)
	}
	expect(t, run(t, ref, "cat", "/mounts"), "changed\nfrom-files\ns3\nrefused\n", 0)
}

// TestFreeBSDBuildRefused has steps fail, and what a FreeBSD step cannot
// have refused.
func TestFreeBSDBuildRefused(t *testing.T) {
	parallel(t)
	img := freebsd(t, 1)
	linux := mirrored(t, alpine)
	var tests []subtest
	for _, c := range []struct{ name, step, want string }{
		{"exit code", "RUN exit 7", "did not complete successfully: exit code: 7"},
		{"no program", `RUN ["/no/such"]`, "/no/such"},
		{"ssh", "RUN --mount=type=ssh true", "RUN --mount=type=ssh is not supported for FreeBSD images"},
		{"writes to the context", "RUN --mount=type=bind,rw,target=/x true", "nothing keeps its writes from the source"},
		{"a Linux stage's files", "RUN --mount=type=bind,from=linux,target=/x true", "use COPY --from"},
		{"host network", "RUN --network=host true", "RUN --network=host is not supported for FreeBSD images"},
		{"another platform", "FROM --platform=freebsd/arm64 " + img, "runwhp builds images of linux and freebsd/amd64 only"},
	} {
		tests = append(tests, subtest{c.name, func(t *testing.T) {
			dir := buildDir(t, map[string]string{"Dockerfile": "FROM --platform=linux/amd64 " + linux + " AS linux\nFROM " + img + "\n" + c.step + "\n"})
			if r := cli(t, "build", "--no-cache", "--platform", "freebsd/amd64", "--allow", "network.host", dir); r.code == 0 || !strings.Contains(r.stderr, c.want) {
				t.Errorf("%+v, want %q", r, c.want)
			}
		}})
	}
	concurrently(t, tests...)
}
