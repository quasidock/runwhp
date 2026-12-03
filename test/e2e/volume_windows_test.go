//go:build windows

package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitImage has git in it, for the ownership checks git makes.
const gitImage = "alpine/git:v2.47.2"

// shared is a new host directory holding files.
func shared(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func readHost(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBindReadWrite(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"in.txt": "from the host\n", "sub/deep.txt": "deep\n"})
	r := run(t, "-v", dir+":/src", alpine, "sh", "-c",
		"cat /src/in.txt /src/sub/deep.txt && echo from the container > /src/out.txt && mkdir -p /src/new/dir && ls /src")
	expect(t, r, "from the host\ndeep\nin.txt\nnew\nout.txt\nsub\n", 0)
	if got := readHost(t, filepath.Join(dir, "out.txt")); got != "from the container\n" {
		t.Errorf("host reads %q", got)
	}
	if st, err := os.Stat(filepath.Join(dir, "new", "dir")); err != nil || !st.IsDir() {
		t.Errorf("new/dir on the host: %v", err)
	}
}

func TestBindLargeFiles(t *testing.T) {
	parallel(t)
	data := make([]byte, 20<<20)
	rand.Read(data)
	sum := sha256.Sum256(data)
	dir := shared(t, map[string]string{"in": string(data)})
	r := run(t, "-v", dir+":/s", alpine, "sh", "-c",
		"sha256sum /s/in | cut -d' ' -f1; head -c 20971520 /dev/urandom > /s/out; sha256sum /s/out | cut -d' ' -f1")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	lines := strings.Fields(r.stdout)
	if len(lines) != 2 || lines[0] != hex.EncodeToString(sum[:]) {
		t.Fatalf("container read %q, want %x", r.stdout, sum)
	}
	out := sha256.Sum256([]byte(readHost(t, filepath.Join(dir, "out"))))
	if lines[1] != hex.EncodeToString(out[:]) {
		t.Errorf("container wrote %s, host reads %x", lines[1], out)
	}
}

func TestBindReadOnly(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"f": "data"})
	r := run(t, "-v", dir+":/s:ro", alpine, "sh", "-c", "cat /s/f; echo; touch /s/new")
	expect(t, r, "data\n", 1)
	if !strings.Contains(r.stderr, "Read-only file system") {
		t.Errorf("stderr %q", r.stderr)
	}
	expect(t, run(t, "--mount", "type=bind,source="+dir+",target=/s,readonly", alpine, "rm", "/s/f"), "", 1)
	if _, err := os.Stat(filepath.Join(dir, "f")); err != nil {
		t.Errorf("a read-only mount lost its file: %v", err)
	}
}

func TestBindFile(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"app.conf": "key=1\n", "hosts": "1.2.3.4 custom\n"})
	r := run(t,
		"-v", filepath.Join(dir, "app.conf")+":/new/dir/app.conf",
		"-v", filepath.Join(dir, "hosts")+":/etc/hosts:ro",
		alpine, "sh", "-c", "cat /new/dir/app.conf /etc/hosts; echo key=2 > /new/dir/app.conf")
	// The user's /etc/hosts wins over the one runwhp writes.
	expect(t, r, "key=1\n1.2.3.4 custom\n", 0)
	if got := readHost(t, filepath.Join(dir, "app.conf")); got != "key=2\n" {
		t.Errorf("host reads %q", got)
	}
	if got := readHost(t, filepath.Join(dir, "hosts")); got != "1.2.3.4 custom\n" {
		t.Errorf("runwhp wrote into the host's file: %q", got)
	}
}

func TestBindNested(t *testing.T) {
	parallel(t)
	outer := shared(t, map[string]string{"o": "outer\n"})
	inner := shared(t, map[string]string{"i": "inner\n"})
	// Given inner first: parents are mounted first whatever the order.
	r := run(t, "-v", inner+":/x/y", "-v", outer+":/x", alpine, "sh", "-c", "cat /x/o /x/y/i")
	expect(t, r, "outer\ninner\n", 0)
	if st, err := os.Stat(filepath.Join(outer, "y")); err != nil || !st.IsDir() {
		t.Errorf("the inner mount point was not made in the outer share: %v", err)
	}
}

func TestBindOwner(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"f": ""})
	r := run(t, "-u", "1000:1001", "-v", dir+":/s", "-w", "/s", alpine, "sh", "-c",
		"stat -c '%u:%g %a' . f; echo x > mine; stat -c '%u:%g %a' mine")
	expect(t, r, "1000:1001 755\n1000:1001 755\n1000:1001 644\n", 0)
	// Without -u, alpine runs as root.
	expect(t, run(t, "-v", dir+":/s", alpine, "stat", "-c", "%u:%g", "/s/f"), "0:0\n", 0)
}

// TestBindOwnerLabel has host files belong to a user other than the
// container's, root, who can then do with them all that an owner may.
func TestBindOwnerLabel(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"f": "", "owned": "", "late/f": ""})
	expect(t, run(t, "-v", dir+":/s", alpine, "chown", "999:998", "/s/owned"), "", 0)
	const label = "io.runwhp.bind-owner=nobody"
	name := running(t, "-l", label, "-v", dir+":/s", "-v", filepath.Join(dir, "late")+":/late:delegated")
	stat := "stat -c '%u:%g %a %n' /s /s/f /s/owned /late/f"
	const shown = "65534:65534 755 /s\n65534:65534 755 /s/f\n999:998 755 /s/owned\n65534:65534 755 /late/f\n"
	expect(t, execIn(t, name, "sh", "-c", "id -u; "+stat), "0\n"+shown, 0)
	expect(t, execIn(t, "-u", "nobody", name, "sh", "-ec",
		"echo x >> /s/f; echo x >> /late/f; echo x > /s/mine; mkdir /s/d; chmod 700 /s/f; touch -d '2020-01-01 00:00:00' /s/f; stat -c '%u %a %Y' /s/f; rm -r /s/d; echo x >> /s/owned"),
		"65534 700 1577836800\n", 1)
	if got := readHost(t, filepath.Join(dir, "f")); got != "x\n" {
		t.Errorf("the host sees %q", got)
	}
	// Root, whose files they are not, still writes them.
	expect(t, execIn(t, name, "sh", "-ec", "echo y >> /s/mine; chmod 755 /s/f; cat /s/mine"), "x\ny\n", 0)

	// The owner is the same to cp of a stopped container, and once it is
	// started again.
	if r := cli(t, "stop", "-t", "0", name); r.code != 0 {
		t.Fatalf("stop: %+v", r)
	}
	if err := os.WriteFile(filepath.Join(dir, "new"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r := cli(t, "cp", name+":/s/new", "-")
	if h, err := tar.NewReader(strings.NewReader(r.stdout)).Next(); err != nil || h.Uid != 65534 || h.Gid != 65534 {
		t.Errorf("cp of a stopped container: %+v, %v, exit %d, %s", h, err, r.code, r.stderr)
	}
	if r := cli(t, "start", name); r.code != 0 {
		t.Fatalf("start: %+v", r)
	}
	expect(t, execIn(t, name, "sh", "-c", stat), shown, 0)

	expect(t, run(t, "-l", "io.runwhp.bind-owner=1000:1001", "-v", dir+":/s", alpine, "stat", "-c", "%u:%g", "/s"), "1000:1001\n", 0)
	expect(t, run(t, "-l", "io.runwhp.bind-owner=", "-u", "7", "-v", dir+":/s", alpine, "stat", "-c", "%u:%g", "/s"), "7:0\n", 0)
	if r := run(t, "-l", "io.runwhp.bind-owner=nosuch", "-v", dir+":/s", alpine, "true"); r.code != 125 || !strings.Contains(r.stderr, "unable to find user nosuch") {
		t.Errorf("an owner the image lacks: %+v", r)
	}
	// A dev container's remoteUser, as Dev Containers' label has it, and
	// one the image lacks, which no one asked runwhp for.
	expect(t, run(t, "-l", `devcontainer.metadata=[{"id":"x"},{"remoteUser":"nobody"}]`, "-v", dir+":/s", alpine, "stat", "-c", "%u", "/s"), "65534\n", 0)
	expect(t, run(t, "-l", `devcontainer.metadata=[{"remoteUser":"nosuch"}]`, "-u", "7", "-v", dir+":/s", alpine, "stat", "-c", "%u", "/s"), "7\n", 0)
	// Without a bind mount there is nothing to own.
	expect(t, run(t, "-l", "io.runwhp.bind-owner=nosuch", alpine, "true"), "", 0)
}

// TestBindOwnerWatch has a host change replayed to a watcher keep the
// owner a label names.
func TestBindOwnerWatch(t *testing.T) {
	parallel(t)
	dir := shared(t, nil)
	name := watching(t, []string{"-l", "io.runwhp.bind-owner=nobody", "-v", dir + ":/s"}, "/s")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitLine(t, name, "CREATE /s/f", 10*time.Second)
	expect(t, execIn(t, name, "stat", "-c", "%u:%g %a", "/s/f"), "65534:65534 755\n", 0)
}

// TestBindOwnerGit has git, which refuses a repository that is not its
// user's, take one made on the host, as a user other than the container's.
func TestBindOwnerGit(t *testing.T) {
	parallel(t)
	dir := shared(t, nil)
	expect(t, run(t, "-v", dir+":/repo", "-w", "/repo", gitImage, "init", "-q"), "", 0)
	// A repository of the host's has no owners: a copy of the files loses
	// those the container gave them.
	host := t.TempDir()
	if err := os.CopyFS(host, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	script := "git status --short && git -c user.email=e@x -c user.name=e commit -q --allow-empty -m x && echo ok"
	name := newName(t)
	detached(t, "--name", name, "-l", "io.runwhp.bind-owner=nobody", "-v", host+":/repo", "-w", "/repo", "--entrypoint", "sleep", gitImage, "300")
	expect(t, execIn(t, "-u", "nobody", "-e", "HOME=/tmp", name, "sh", "-c", script), "ok\n", 0)
	if r := execIn(t, name, "git", "status", "--short"); r.code == 0 || !strings.Contains(r.stderr, "dubious ownership") {
		t.Errorf("git as root, whose repository it is not: %+v", r)
	}
}

func TestBindGitOwnership(t *testing.T) {
	parallel(t)
	dir := shared(t, nil)
	r := run(t, "-u", "1000", "-e", "HOME=/tmp", "-v", dir+":/repo", "-w", "/repo", "--entrypoint", "sh", gitImage, "-c",
		"git init -q && git -c user.email=e@x -c user.name=e commit -q --allow-empty -m x && git status --short && echo ok")
	expect(t, r, "ok\n", 0)
}

func TestBindMetadataPersists(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"script": "#!/bin/sh\necho ran\n", "owned": ""})
	expect(t, run(t, "-v", dir+":/s", alpine, "sh", "-c",
		"chmod 700 /s/script && chown 999:998 /s/owned && chmod 640 /s/owned && ln -s script /s/link && mkfifo /s/fifo"), "", 0)
	r := run(t, "-v", dir+":/s", alpine, "sh", "-c",
		"stat -c '%a %u:%g %F' /s/script /s/owned /s/link /s/fifo; readlink /s/link; /s/link")
	expect(t, r, "700 0:0 regular file\n640 999:998 regular empty file\n777 0:0 symbolic link\n644 0:0 fifo\nscript\nran\n", 0)
}

func TestBindRenameAndDelete(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"a": "new", "b": "old", "c": "kept open"})
	r := run(t, "-v", dir+":/s", alpine, "sh", "-c",
		"mv /s/a /s/b && cat /s/b && echo && exec 3</s/c && rm /s/c && cat <&3 && echo && ls /s")
	expect(t, r, "new\nkept open\nb\n", 0)
	if _, err := os.Stat(filepath.Join(dir, "c")); !os.IsNotExist(err) {
		t.Errorf("c is still on the host: %v", err)
	}
}

func TestBindSeesHostChanges(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"f": "before"})
	var stdout, stderr bytes.Buffer
	cmd := command(t, runArgs("-v", dir+":/s", alpine, "sh", "-c",
		`cat /s/f; echo; while [ "$(cat /s/f)" != after ]; do sleep 0.1; done; echo seen`)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(stdout.String(), "before") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	changed := time.Now()
	os.WriteFile(filepath.Join(dir, "f"), []byte("after"), 0o644)
	select {
	case err := <-done:
		if err != nil || stdout.String() != "before\nseen\n" {
			t.Fatalf("%v: %q %q", err, stdout.String(), stderr.String())
		}
		if took := time.Since(changed); took > 3*time.Second {
			t.Errorf("the change took %v to show", took)
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("the container never saw the change: %q", stdout.String())
	}
}

func TestBindJunctionIsNotFollowed(t *testing.T) {
	parallel(t)
	outside := shared(t, map[string]string{"secret": "do not read"})
	dir := shared(t, nil)
	link := filepath.Join(dir, "out")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	r := run(t, "-v", dir+":/s", alpine, "sh", "-c", "stat -c %F /s/out; cat /s/out/secret")
	if r.code == 0 || !strings.HasPrefix(r.stdout, "symbolic link\n") || strings.Contains(r.stdout, "do not read") {
		t.Errorf("exit %d, stdout %q", r.code, r.stdout)
	}
}

func TestBindMountPoints(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"f": "x"})
	// alpine's /var/run is a link to /run: the mount lands where it leads.
	expect(t, run(t, "-v", dir+":/var/run/app", alpine, "ls", "/run/app"), "f\n", 0)
	// The working directory may be in a share, and is made there.
	expect(t, run(t, "-v", dir+":/s", "-w", "/s/made/here", alpine, "pwd"), "/s/made/here\n", 0)
	if _, err := os.Stat(filepath.Join(dir, "made", "here")); err != nil {
		t.Errorf("working directory not made on the host: %v", err)
	}
}

func TestBindSources(t *testing.T) {
	parallel(t)
	parent := t.TempDir()
	missing := filepath.Join(parent, "made", "by", "v")
	expect(t, run(t, "-v", missing+":/m", alpine, "ls", "/m"), "", 0)
	if st, err := os.Stat(missing); err != nil || !st.IsDir() {
		t.Errorf("-v did not make its source: %v", err)
	}
	r := run(t, "--mount", "type=bind,source="+filepath.Join(parent, "nope")+",target=/m", alpine, "true")
	expect(t, r, "", 125)
	if !strings.Contains(r.stderr, "does not exist") {
		t.Errorf("stderr %q", r.stderr)
	}
	r = run(t, "-v", "C:data:/m", alpine, "true")
	expect(t, r, "", 125)
	if !strings.Contains(r.stderr, "not an absolute Windows path") {
		t.Errorf("stderr %q", r.stderr)
	}
}

// TestBindManyFiles makes and lists a tree of many small files, which is
// mostly lookups and attribute requests.
func TestBindManyFiles(t *testing.T) {
	parallel(t)
	dir := shared(t, nil)
	r := run(t, "-v", dir+":/s", "-w", "/s", alpine, "sh", "-c", `
		for d in $(seq 20); do mkdir d$d; for f in $(seq 50); do echo $d$f > d$d/f$f; done; done
		find . -type f | wc -l; cat d7/f13; du -s . >/dev/null && echo ok`)
	expect(t, r, "1000\n713\nok\n", 0)
	ents, err := os.ReadDir(filepath.Join(dir, "d20"))
	if err != nil || len(ents) != 50 {
		t.Errorf("host sees %d files in d20: %v", len(ents), err)
	}
	if t.Failed() {
		fmt.Println(r.stderr)
	}
}

// TestBindDelegated writes to a delegated bind mount, whose writes the guest
// caches, in small pieces: everything is on the host after the run.
func TestBindDelegated(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"old.txt": "old\n", "gone.txt": "x"})
	r := run(t, "-v", dir+":/d:delegated", alpine, "sh", "-c", `
		head -c 20971520 /dev/urandom > /tmp/data
		dd if=/tmp/data of=/d/small bs=820 2>/dev/null
		sha256sum /tmp/data | cut -d' ' -f1
		echo one >> /d/log; echo two >> /d/log
		mkdir /d/new && echo made > /d/new/file && mv /d/old.txt /d/renamed.txt && rm /d/gone.txt
		cat /d/renamed.txt`)
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	lines := strings.Fields(r.stdout)
	if len(lines) != 2 || lines[1] != "old" {
		t.Fatalf("stdout %q", r.stdout)
	}
	sum := sha256.Sum256([]byte(readHost(t, filepath.Join(dir, "small"))))
	if hex.EncodeToString(sum[:]) != lines[0] {
		t.Errorf("the host's copy has sha256 %x, the container wrote %s", sum, lines[0])
	}
	if got := readHost(t, filepath.Join(dir, "log")); got != "one\ntwo\n" {
		t.Errorf("appended file on the host: %q", got)
	}
	if got := readHost(t, filepath.Join(dir, "new", "file")); got != "made\n" {
		t.Errorf("new file on the host: %q", got)
	}
	if got := readHost(t, filepath.Join(dir, "renamed.txt")); got != "old\n" {
		t.Errorf("renamed file on the host: %q", got)
	}
	for _, name := range []string{"old.txt", "gone.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still on the host: %v", name, err)
		}
	}
}

// TestBindDelegatedClose checks that a file the container closes reaches
// the host while the container runs.
func TestBindDelegatedClose(t *testing.T) {
	parallel(t)
	dir := shared(t, nil)
	name := running(t, "-v", dir+":/d:delegated")
	expect(t, execIn(t, name, "sh", "-c", "echo closed > /d/f"), "", 0)
	if got := readHost(t, filepath.Join(dir, "f")); got != "closed\n" {
		t.Errorf("host reads %q while the container runs", got)
	}
	// So does what fsync pushes out of a file still open.
	expect(t, execIn(t, name, "sh", "-c", "exec 3>/d/open; echo synced >&3; fsync /d/open; cat /d/open"), "synced\n", 0)
	if got := readHost(t, filepath.Join(dir, "open")); got != "synced\n" {
		t.Errorf("host reads %q after fsync", got)
	}
}

// TestBindDelegatedMixed mounts a consistent and a delegated share in one
// container, and a read-only one asked to be delegated, which is not.
func TestBindDelegatedMixed(t *testing.T) {
	parallel(t)
	a := shared(t, map[string]string{"a": "consistent\n"})
	b := shared(t, map[string]string{"b": "delegated\n"})
	c := shared(t, map[string]string{"c": "read-only\n"})
	r := run(t, "--debug", "-v", a+":/a", "-v", b+":/b:delegated", "--mount", "type=bind,source="+c+",target=/c,readonly,consistency=delegated",
		alpine, "sh", "-c", "cat /a/a /b/b /c/c; echo x > /a/new; echo y > /b/new; echo z > /c/new 2>/dev/null || echo refused")
	if r.code != 0 || r.stdout != "consistent\ndelegated\nread-only\nrefused\n" {
		t.Fatalf("exit %d, stdout %q, stderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if readHost(t, filepath.Join(a, "new")) != "x\n" || readHost(t, filepath.Join(b, "new")) != "y\n" {
		t.Error("writes did not reach the host")
	}
	// Two file systems: the read-only share is with the consistent one.
	if !strings.Contains(r.stderr, `fs "runwhp"`) || !strings.Contains(r.stderr, `fs "runwhp-delegated"`) {
		t.Errorf("want both virtio-fs devices in the VMM's statistics:\n%s", r.stderr)
	}
}
