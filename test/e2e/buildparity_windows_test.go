//go:build windows

package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/quasidock/runwhp/internal/buildssh"
)

// The build parity tests check iteration 46's builder: ssh mounts, named
// contexts, mounts from= elsewhere, git and URL contexts, and --output.

// sshKey writes a new ed25519 key to a file of the test's own, and gives
// the file and the key's fingerprint.
func sshKey(t *testing.T) (string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return file, ssh.FingerprintSHA256(sp)
}

// TestBuildSSH forwards agents to RUN --mount=type=ssh: one on a pipe of
// the test's own, and one runwhp serves from a key file. A static agent
// client in the step lists the key and has it sign; the mount points are
// in no layer.
func TestBuildSSH(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base := mirrored(t, alpine)
	key, fp := sshKey(t)
	agent, err := buildssh.Serve([]string{key})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	bin, err := buildLinux("sshcheck")
	if err != nil {
		t.Fatal(err)
	}
	check, err := os.ReadFile(filepath.Join(bin, "sshcheck"))
	if err != nil {
		t.Fatal(err)
	}
	dir := buildDir(t, map[string]string{"sshcheck": string(check), "Dockerfile": fmt.Sprintf(`FROM %s
COPY --chmod=755 sshcheck /usr/local/bin/sshcheck
RUN --mount=type=ssh sshcheck > /default.out && echo "$SSH_AUTH_SOCK" >> /default.out
RUN --mount=type=ssh,id=file,target=/tmp/agent.sock,uid=1000,mode=0600 sh -c 'sshcheck /tmp/agent.sock > /file.out && ls -ln /tmp/agent.sock | cut -c1-10 >> /file.out && stat -c %%u /tmp/agent.sock >> /file.out'
RUN test ! -e /run/buildkit && test ! -e /tmp/agent.sock && echo clean > /clean
`, base)})
	s.ok("build", "--ssh", "default="+agent.Pipe(), "--ssh", "file="+key, "-t", "ssh:1", dir)
	got := s.ok("run", "--rm", "ssh:1", "cat", "/default.out", "/file.out", "/clean").stdout
	if !strings.HasPrefix(got, fp+" ") || strings.Count(got, fp) != 2 || strings.Count(got, "signed\n") != 2 ||
		!strings.Contains(got, "/run/buildkit/ssh_agent.0\n") || !strings.Contains(got, "srw-------\n1000\n") || !strings.HasSuffix(got, "clean\n") {
		t.Errorf("the image's account of its agents:\n%s", got)
	}

	// A required agent that was not given.
	req := buildDir(t, map[string]string{"Dockerfile": "FROM " + base + "\nRUN --mount=type=ssh,required=true true\n"})
	if r := s.cli("", "build", req); r.code != 1 || !strings.Contains(r.stderr, "unset ssh forward key default") {
		t.Errorf("a required agent missing: %d\n%s", r.code, r.stderr)
	}

	// compose's build.ssh.
	p := newComposeProject(t, s, map[string]string{
		"compose.yaml": fmt.Sprintf("services:\n  app:\n    build:\n      context: .\n      ssh:\n        - default=%s\n", filepath.ToSlash(key)),
		"Dockerfile":   string(must(os.ReadFile(filepath.Join(dir, "Dockerfile")))),
		"sshcheck":     string(check),
	})
	p.ok("build")
	if got := s.ok("run", "--rm", "proj-app", "cat", "/default.out").stdout; !strings.HasPrefix(got, fp+" ") || !strings.Contains(got, "signed\n") {
		t.Errorf("compose's build.ssh: %q", got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestBuildContexts serves FROM and COPY --from with --build-context: a
// directory, less its own .dockerignore, and an image in place of a stage;
// and compose's additional_contexts with service:NAME.
func TestBuildContexts(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base, bb := mirrored(t, alpine), mirrored(t, busybox)
	extra := buildDir(t, map[string]string{"e.txt": "extra\n", "skip": "x", ".dockerignore": "skip\n"})
	dir := buildDir(t, map[string]string{"Dockerfile": fmt.Sprintf(`FROM %s AS base
RUN echo never > /never
FROM extra AS fromdir
FROM base
COPY --from=extra e.txt /e.txt
COPY --from=fromdir e.txt /e2.txt
RUN test ! -e /never && test ! -e /skip && test ! -e /etc/alpine-release && cat /e.txt /e2.txt > /out
`, base)})
	s.ok("build", "--build-context", "extra="+extra, "--build-context", "base=docker-image://"+bb, "-t", "ctx:1", dir)
	if got := s.ok("run", "--rm", "ctx:1", "cat", "/out").stdout; got != "extra\nextra\n" {
		t.Errorf("the image's /out: %q", got)
	}
	if r := s.cli("", "build", "--build-context", "x="+filepath.Join(extra, "nope"), dir); r.code != 1 || !strings.Contains(r.stderr, "failed to get build context x") {
		t.Errorf("a missing directory: %d\n%s", r.code, r.stderr)
	}

	p := newComposeProject(t, s, map[string]string{
		"compose.yaml":    "services:\n  base:\n    build: ./base\n  app:\n    build:\n      context: ./app\n      additional_contexts:\n        dep: service:base\n",
		"base/Dockerfile": "FROM " + base + "\nRUN echo from-base > /b\n",
		"app/Dockerfile":  "FROM dep\nRUN cat /b > /b2\n",
	})
	p.ok("build", "app")
	if got := s.ok("run", "--rm", "proj-app", "cat", "/b2").stdout; got != "from-base\n" {
		t.Errorf("additional_contexts service:base: %q", got)
	}
}

// TestBuildMountFrom mounts from= a stage, an image and a named context, a
// bind that takes writes the host never sees, and a cache a stage fills;
// a change to the source stage runs the step again.
func TestBuildMountFrom(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base, bb := mirrored(t, alpine), mirrored(t, busybox)
	extra := buildDir(t, map[string]string{"sub/f": "from-extra\n"})
	dir := buildDir(t, map[string]string{"ctx.txt": "ctx\n", "Dockerfile": fmt.Sprintf(`FROM %s AS tools
ARG V=1
RUN mkdir /c && echo seed > /c/s && chown 123:45 /c && echo "tool $V" > /tool
FROM %s
RUN --mount=from=tools,source=/tool,target=/t --mount=type=bind,from=%s,source=/etc,target=/bb --mount=from=extra,source=sub,target=/e --mount=type=bind,target=/ctx,rw --mount=type=cache,from=tools,source=/c,target=/cache \
    cat /t /e/f > /out && test -f /bb/passwd && echo w > /ctx/written && cat /ctx/written >> /out && stat -c %%u:%%g /cache >> /out && cat /cache/s >> /out && echo m > /cache/m
RUN --mount=type=cache,from=tools,source=/c,target=/cache ls /cache >> /out
RUN test ! -e /t && test ! -e /ctx && test ! -e /cache && test ! -e /bb && test ! -e /e
`, base, base, bb)})
	s.ok("build", "--build-context", "extra="+extra, "-t", "mf:1", dir)
	if got, want := s.ok("run", "--rm", "mf:1", "cat", "/out").stdout, "tool 1\nfrom-extra\nw\n123:45\nseed\nm\ns\n"; got != want {
		t.Errorf("the image's /out:\n got %q\nwant %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "written")); !os.IsNotExist(err) {
		t.Errorf("the rw bind wrote to the host: %v", err)
	}
	s.ok("build", "--build-context", "extra="+extra, "--build-arg", "V=2", "-t", "mf:2", dir)
	if got := s.ok("run", "--rm", "mf:2", "head", "-1", "/out").stdout; got != "tool 2\n" {
		t.Errorf("with the tools stage changed: %q", got)
	}
}

// gitServer serves the bare repositories in a directory of its own over
// git's smart HTTP, by git http-backend as a CGI program, and files at
// /files/; it gives the server's URL and the repositories' directory.
func gitServer(t *testing.T, files map[string][]byte) (string, string) {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("no git: %v", err)
	}
	dir := strings.TrimSpace(string(execPath))
	if strings.HasPrefix(dir, "/") {
		// MSYS's git gives its own path; cygpath, beside it, gives Windows's.
		w, err := exec.Command("cygpath", "-w", dir).Output()
		if err != nil {
			t.Skipf("no Windows path for git's %s: %v", dir, err)
		}
		dir = strings.TrimSpace(string(w))
	}
	backend := filepath.Join(dir, "git-http-backend.exe")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("no git http-backend: %v", err)
	}
	repos := t.TempDir()
	mux := http.NewServeMux()
	mux.Handle("/git/", http.StripPrefix("/git", &cgi.Handler{Path: backend, Root: "/",
		Env: []string{"GIT_PROJECT_ROOT=" + repos, "GIT_HTTP_EXPORT_ALL=1"}}))
	mux.HandleFunc("/files/", func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/files/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, repos
}

// gitRun runs git in dir, as the test's own user, LF line ends kept. An
// init that cannot replace the config it has just written, as gitClone's
// clone can fail, is tried again, from nothing, up to three times.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	for try := 1; ; try++ {
		cmd := exec.Command("git", append([]string{"-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "-c", "core.autocrlf=false",
			"-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
		if args[0] != "init" || try == 3 || !strings.Contains(string(out), "Permission denied") {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		t.Logf("git init in %s, try %d: %s", dir, try, strings.TrimSpace(string(out)))
		os.RemoveAll(filepath.Join(dir, ".git"))
		time.Sleep(500 * time.Millisecond)
	}
}

// gitClone makes dst in dir a bare clone of src. Under the matrix's load,
// something holding the files git has just written, Defender scanning them
// say, can fail git's replacing its new config ("could not write config
// file ...: Permission denied"), as it can runwhp's store renames: the
// clone is tried again, from nothing, up to three times.
func gitClone(t *testing.T, dir, src, dst string) {
	t.Helper()
	for try := 1; ; try++ {
		cmd := exec.Command("git", "-c", "core.autocrlf=false", "clone", "-q", "--bare", src, dst)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		if try == 3 || !strings.Contains(string(out), "Permission denied") {
			t.Fatalf("git clone %s %s: %v\n%s", src, dst, err, out)
		}
		t.Logf("git clone %s, try %d: %s", dst, try, strings.TrimSpace(string(out)))
		os.RemoveAll(filepath.Join(dir, dst))
		time.Sleep(500 * time.Millisecond)
	}
}

// gitBlob puts a file of git's mode in dir's index, as git has it on
// Linux, whatever Windows can hold.
func gitBlob(t *testing.T, dir, mode, name, data string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "blob")
	os.WriteFile(f, []byte(data), 0o644)
	sum := gitRun(t, dir, "hash-object", "-w", "--no-filters", f)
	gitRun(t, dir, "update-index", "--add", "--cacheinfo", mode+","+sum+","+name)
}

// TestBuildRemote builds from a git repository over HTTP, at a branch and
// a subdir, with a submodule, an executable that fails with CRLF line
// ends and a symlink, through build, compose and the Engine API; and from
// a tarball URL and a Dockerfile URL.
func TestBuildRemote(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base := mirrored(t, alpine)

	var tarball bytes.Buffer
	zw := gzip.NewWriter(&tarball)
	tw := tar.NewWriter(zw)
	tdf := "FROM " + base + "\nCOPY f /f\nRUN stat -c %u:%g:%a /f > /owner\n"
	tw.WriteHeader(&tar.Header{Name: "Dockerfile", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(tdf))})
	tw.Write([]byte(tdf))
	tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Mode: 0o640, Uid: 1000, Gid: 1000, Size: 3})
	tw.Write([]byte("f!\n"))
	tw.Close()
	zw.Close()
	srv, repos := gitServer(t, map[string][]byte{
		"ctx.tar.gz": tarball.Bytes(),
		"Dockerfile": []byte("FROM " + base + "\nRUN echo plain > /p\n"),
	})

	mod := t.TempDir()
	gitRun(t, mod, "init", "-q")
	gitBlob(t, mod, "100644", "m.txt", "module\n")
	gitRun(t, mod, "commit", "-q", "-m", "m")
	gitClone(t, repos, mod, "mod.git")
	modHead := gitRun(t, mod, "rev-parse", "HEAD")

	work := t.TempDir()
	gitRun(t, work, "init", "-q")
	gitBlob(t, work, "100644", "Dockerfile", "FROM scratch\n")
	gitRun(t, work, "commit", "-q", "-m", "main")
	gitRun(t, work, "checkout", "-q", "-b", "other")
	gitBlob(t, work, "100644", "sub/Dockerfile", "FROM "+base+"\nCOPY . /ctx\nRUN /ctx/run.sh > /out && readlink /ctx/ln >> /out && cat /ctx/mod/m.txt >> /out && stat -c %a /ctx/run.sh /ctx/plain >> /out && test ! -e /ctx/.git\n")
	gitBlob(t, work, "100755", "sub/run.sh", "#!/bin/sh\necho run-ok\n")
	gitBlob(t, work, "120000", "sub/ln", "run.sh")
	gitBlob(t, work, "100644", "sub/plain", "plain\n")
	gitBlob(t, work, "100644", ".gitmodules", "[submodule \"sub/mod\"]\n\tpath = sub/mod\n\turl = ../mod.git\n")
	gitRun(t, work, "update-index", "--add", "--cacheinfo", "160000,"+modHead+",sub/mod")
	gitRun(t, work, "commit", "-q", "-m", "other")
	gitClone(t, repos, work, "r.git")

	repo := srv + "/git/r.git"
	want := "run-ok\nrun.sh\nmodule\n755\n644\n"
	s.ok("build", "-t", "remote:1", repo+"#other:sub")
	if got := s.ok("run", "--rm", "remote:1", "cat", "/out").stdout; got != want {
		t.Errorf("the git context's files:\n got %q\nwant %q", got, want)
	}
	if r := s.cli("", "build", repo+"#nosuchref"); r.code != 1 || !strings.Contains(r.stderr, "repository does not contain ref nosuchref") {
		t.Errorf("a missing ref: %d\n%s", r.code, r.stderr)
	}

	p := newComposeProject(t, s, map[string]string{
		"compose.yaml": fmt.Sprintf("services:\n  app:\n    build:\n      context: %q\n", repo+"?ref=other&subdir=sub"),
	})
	p.ok("build")
	if got := s.ok("run", "--rm", "proj-app", "cat", "/out").stdout; got != want {
		t.Errorf("compose's git context: %q", got)
	}

	s.ok("build", "-t", "remote:tar", srv+"/files/ctx.tar.gz")
	if got := s.ok("run", "--rm", "remote:tar", "cat", "/owner").stdout; got != "1000:1000:640\n" {
		t.Errorf("the tarball's file: %q", got)
	}
	s.ok("build", "-t", "remote:df", srv+"/files/Dockerfile")
	if got := s.ok("run", "--rm", "remote:df", "cat", "/p").stdout; got != "plain\n" {
		t.Errorf("the Dockerfile URL's image: %q", got)
	}
	if r := s.cli("", "build", srv+"/files/nope.tar"); r.code != 1 || !strings.Contains(r.stderr, "invalid response status 404") {
		t.Errorf("a 404: %d\n%s", r.code, r.stderr)
	}
}

// TestBuildRemoteAPI builds the Engine API's remote=, a git repository, as
// docker-py's build(path=URL) asks.
func TestBuildRemoteAPI(t *testing.T) {
	parallel(t)
	d := newDockerAPI(t)
	base := d.image(alpine)
	srv, repos := gitServer(t, nil)
	work := t.TempDir()
	gitRun(t, work, "init", "-q")
	gitBlob(t, work, "100644", "d/Dockerfile.api", "FROM "+base+"\nCOPY x /x\n")
	gitBlob(t, work, "100644", "d/x", "api\n")
	gitRun(t, work, "commit", "-q", "-m", "api")
	gitClone(t, repos, work, "api.git")

	q := url.Values{"remote": {srv + "/git/api.git#main:d"}, "dockerfile": {"Dockerfile.api"}, "t": {"apiremote:1"}}
	resp, err := d.client().Post("http://runwhp/v1.56/build?"+q.Encode(), "application/x-tar", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte(`"errorDetail"`)) {
		t.Fatalf("POST /build?remote=: %s\n%s", resp.Status, body)
	}
	if got := d.dok("run", "--rm", "apiremote:1", "cat", "/x"); got != "api\n" {
		t.Errorf("the API's remote build: %q", got)
	}
}

// TestBuildOutput writes a scratch stage's files with -o: to a directory,
// a tar file and stdout, as BuildKit's exporters write them, and records
// no image.
func TestBuildOutput(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	base := mirrored(t, alpine)
	dir := buildDir(t, map[string]string{"Dockerfile": fmt.Sprintf(`FROM %s AS b
RUN mkdir -p /out/d && echo hello > /out/d/f && chmod 640 /out/d/f && ln -s d/f /out/ln
FROM scratch
COPY --from=b /out/ /
`, base)})
	out := filepath.Join(t.TempDir(), "out")
	r := s.ok("build", "-o", out, "-t", "out:1", dir)
	if !strings.Contains(r.stderr, "exporting to client directory") || strings.Contains(r.stderr, "exporting to image") {
		t.Errorf("progress:\n%s", r.stderr)
	}
	if b, err := os.ReadFile(filepath.Join(out, "d", "f")); err != nil || string(b) != "hello\n" {
		t.Errorf("d/f: %q %v", b, err)
	}
	if l, err := os.Readlink(filepath.Join(out, "ln")); err != nil || l != "d/f" {
		t.Errorf("ln: %q %v", l, err)
	}
	if r := s.cli("", "image", "inspect", "out:1"); r.code == 0 {
		t.Error("-o recorded the image")
	}

	entries := func(data []byte) string {
		var b strings.Builder
		tr := tar.NewReader(bytes.NewReader(data))
		for {
			hdr, err := tr.Next()
			if err != nil {
				break
			}
			fmt.Fprintf(&b, "%s %c %o %s\n", hdr.Name, hdr.Typeflag, hdr.Mode, hdr.Linkname)
		}
		return b.String()
	}
	want := "d/ 5 755 \nd/f 0 640 \nln 2 777 d/f\n"
	file := filepath.Join(t.TempDir(), "x.tar")
	s.ok("build", "-o", "type=tar,dest="+file, dir)
	if got := entries(must(os.ReadFile(file))); got != want {
		t.Errorf("the tar file:\n got %q\nwant %q", got, want)
	}
	if got := entries([]byte(s.ok("build", "-q", "-o", "-", dir).stdout)); got != want {
		t.Errorf("the tar on stdout:\n got %q\nwant %q", got, want)
	}
	if r := s.cli("", "build", "-o", "type=local", dir); r.code != 2 || !strings.Contains(r.stderr, "dest is required for local exporter") {
		t.Errorf("type=local without dest: %d\n%s", r.code, r.stderr)
	}
}
