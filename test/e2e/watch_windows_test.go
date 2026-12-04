//go:build windows

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// watcherDir builds watcher, the tests' inotify watcher, for the guest.
var watcherDir = sync.OnceValues(func() (string, error) { return buildLinux("watcher") })

// watcher is a bind mount of watcher's directory at /t.
func watcher(t *testing.T) string {
	t.Helper()
	dir, err := watcherDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir + ":/t:ro"
}

// watching runs a container that watches paths with watcher -cat, with
// args before the image, and waits until it is ready.
func watching(t *testing.T, args []string, paths ...string) string {
	t.Helper()
	name := newName(t)
	argv := append([]string{"--name", name, "-v", watcher(t)}, args...)
	argv = append(argv, alpine, "/t/watcher", "-cat")
	detached(t, append(argv, paths...)...)
	waitLine(t, name, "ready", 20*time.Second)
	return name
}

// waitLine waits for a line of the container's log, and fails if it does
// not come within d.
func waitLine(t *testing.T, name, line string, d time.Duration) {
	t.Helper()
	var out string
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		out = cli(t, "logs", name).stdout
		for _, l := range strings.Split(out, "\n") {
			if l == line {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no line %q in %s's log within %v:\n%s%s", line, name, d, out, diagLog(t, name))
}

// waitAny waits for any of lines.
func waitAny(t *testing.T, name string, d time.Duration, lines ...string) string {
	t.Helper()
	var out string
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		out = cli(t, "logs", name).stdout
		for _, l := range strings.Split(out, "\n") {
			for _, want := range lines {
				if l == want {
					return l
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("none of %q in %s's log within %v:\n%s%s", lines, name, d, out, diagLog(t, name))
	return ""
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestBindWatch has the host change a bind mount's files, each as editors
// and tools do, and a watcher in the container see each change, and read
// what changed at once.
func TestBindWatch(t *testing.T) {
	parallel(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "save.txt"), "v1")
	os.Mkdir(filepath.Join(dir, "burst"), 0o755)
	name := watching(t, []string{"-v", dir + ":/src"}, "/src")
	const d = 5 * time.Second

	writeFile(t, filepath.Join(dir, "a.txt"), "hello")
	waitLine(t, name, "CREATE /src/a.txt", d)
	waitLine(t, name, `content /src/a.txt: "hello"`, d)
	writeFile(t, filepath.Join(dir, "a.txt"), "hello again")
	waitLine(t, name, `content /src/a.txt: "hello again"`, d)
	f, _ := os.OpenFile(filepath.Join(dir, "a.txt"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(", and again")
	f.Close()
	waitLine(t, name, `content /src/a.txt: "hello again, and again"`, d)
	os.Truncate(filepath.Join(dir, "a.txt"), 5)
	waitLine(t, name, `content /src/a.txt: "hello"`, d)

	os.Mkdir(filepath.Join(dir, "d"), 0o755)
	waitLine(t, name, "CREATE|ISDIR /src/d", d)
	time.Sleep(200 * time.Millisecond) // for the watcher to watch it
	writeFile(t, filepath.Join(dir, "d", "f"), "in d")
	waitLine(t, name, `content /src/d/f: "in d"`, d)

	// A move to another directory: a rename on NTFS, which tells which
	// file moved; a removal and a creation on ReFS, which does not.
	os.Rename(filepath.Join(dir, "a.txt"), filepath.Join(dir, "d", "b.txt"))
	waitAny(t, name, d, "MOVED_TO /src/d/b.txt", "CREATE /src/d/b.txt")
	os.Rename(filepath.Join(dir, "d", "b.txt"), filepath.Join(dir, "d", "c.txt"))
	waitAny(t, name, d, "MOVED_TO /src/d/c.txt", "CREATE /src/d/c.txt")

	// An editor's save: a new file renamed over the old one.
	writeFile(t, filepath.Join(dir, ".save.txt.tmp"), "v2")
	if err := os.Rename(filepath.Join(dir, ".save.txt.tmp"), filepath.Join(dir, "save.txt")); err != nil {
		t.Fatal(err)
	}
	waitAny(t, name, d, "MOVED_TO /src/save.txt", `content /src/save.txt: "v2"`)
	expect(t, execIn(t, name, "cat", "/src/save.txt"), "v2", 0)

	// A case-only rename.
	writeFile(t, filepath.Join(dir, "case"), "c")
	waitLine(t, name, "CREATE /src/case", d)
	os.Rename(filepath.Join(dir, "case"), filepath.Join(dir, "CASE"))
	waitAny(t, name, d, "MOVED_TO /src/CASE", "CREATE /src/CASE")

	// A tree removed: each file, then the directory.
	if err := os.RemoveAll(filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	waitLine(t, name, "DELETE /src/d/f", d)
	waitLine(t, name, "DELETE|ISDIR /src/d", d)

	// A burst, as a checkout or an install makes.
	const n = 1000
	for i := range n {
		writeFile(t, filepath.Join(dir, "burst", fmt.Sprintf("f%d", i)), "x")
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		log := cli(t, "logs", name).stdout
		got := strings.Count(log, "\nCREATE /src/burst/f")
		if got == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d files made seen", got, n)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestBindWatchOwnWrites has the container change its own bind mount: each
// event comes once, and the host's record of the change raises none again.
// The script waits for the watcher to be ready, and to watch /src/dd before
// it moves a file there.
func TestBindWatchOwnWrites(t *testing.T) {
	parallel(t)
	dir := t.TempDir()
	r := run(t, "-v", dir+":/src", "-v", watcher(t), alpine, "sh", "-c",
		"/t/watcher /src > /tmp/w & until grep -qx ready /tmp/w; do sleep 0.05; done; "+
			"echo x > /src/mine; echo y >> /src/mine; mkdir /src/dd; "+
			"until grep -qx 'CREATE|ISDIR /src/dd' /tmp/w; do sleep 0.05; done; "+
			"mv /src/mine /src/dd/m; rm -rf /src/dd; sleep 3; cat /tmp/w")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	counts := map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(r.stdout), "\n") {
		counts[l]++
	}
	for want, n := range map[string]int{"CREATE /src/mine": 1, "MODIFY /src/mine": 2, "CLOSE_WRITE /src/mine": 2,
		"CREATE|ISDIR /src/dd": 1, "MOVED_FROM /src/mine": 1, "MOVED_TO /src/dd/m": 1, "DELETE|ISDIR /src/dd": 1} {
		if counts[want] != n {
			t.Errorf("%q %d times, want %d, as the container's own changes raise it; the watcher saw:\n%s", want, counts[want], n, r.stdout)
		}
	}
}

// TestBindWatchVariants watches a read-only bind, a single file's, a
// delegated one's, and a bind with watching off.
func TestBindWatchVariants(t *testing.T) {
	parallel(t)
	const d = 5 * time.Second
	concurrently(t,
		subtest{"ReadOnly", func(t *testing.T) {
			dir := t.TempDir()
			name := watching(t, []string{"-v", dir + ":/src:ro"}, "/src")
			writeFile(t, filepath.Join(dir, "f"), "ro")
			waitLine(t, name, `content /src/f: "ro"`, d)
		}},
		subtest{"File", func(t *testing.T) {
			dir := t.TempDir()
			conf := filepath.Join(dir, "app.conf")
			writeFile(t, conf, "a=1")
			name := watching(t, []string{"-v", conf + ":/etc/app.conf"}, "/etc/app.conf")
			writeFile(t, filepath.Join(dir, "other"), "x")
			writeFile(t, conf, "a=2")
			waitLine(t, name, `content /etc/app.conf: "a=2"`, d)
		}},
		subtest{"Delegated", func(t *testing.T) {
			dir := t.TempDir()
			name := watching(t, []string{"-v", dir + ":/src:delegated"}, "/src")
			writeFile(t, filepath.Join(dir, "f"), "delegated")
			waitLine(t, name, "CREATE /src/f", d)
			waitLine(t, name, `content /src/f: "delegated"`, d)
		}},
		subtest{"Off", func(t *testing.T) {
			setEnv(t, "RUNWHP_WATCH", "0")
			dir := t.TempDir()
			name := watching(t, []string{"-v", dir + ":/src"}, "/src")
			writeFile(t, filepath.Join(dir, "f"), "x")
			time.Sleep(2 * time.Second)
			if log := cli(t, "logs", name).stdout; strings.Contains(log, "/src/f") {
				t.Errorf("with RUNWHP_WATCH=0, the watcher saw:\n%s", log)
			}
		}},
	)
}

// TestBindWatchNode has Node's fs.watch, libuv's inotify, which nodemon,
// vite and webpack use, see a host edit.
func TestBindWatchNode(t *testing.T) {
	parallel(t)
	node := mirrored(t, "node:22-alpine")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.js"), "1")
	writeFile(t, filepath.Join(dir, "w.js"), `
const fs = require('fs');
fs.watch('/app', {recursive: true}, (ev, f) => {
  console.log(ev, f, JSON.stringify(fs.readFileSync('/app/' + f, 'utf8')));
});
console.log('ready');
`)
	name := newName(t)
	detached(t, "--name", name, "-v", dir+":/app", node, "node", "/app/w.js")
	waitLine(t, name, "ready", 60*time.Second)
	writeFile(t, filepath.Join(dir, "index.js"), "2")
	waitLine(t, name, `change index.js "2"`, 5*time.Second)
}

// TestSharedVolumeWatch has one container change a shared volume while
// another watches it.
func TestSharedVolumeWatch(t *testing.T) {
	parallel(t)
	v := sharedVolume(t)
	const d = 5 * time.Second
	name := watching(t, []string{"-v", v + ":/data"}, "/data")
	expect(t, run(t, "-v", v+":/data", alpine, "sh", "-c", "echo hello > /data/new; mkdir /data/d"), "", 0)
	waitLine(t, name, "CREATE /data/new", d)
	waitLine(t, name, `content /data/new: "hello\n"`, d)
	waitLine(t, name, "CREATE|ISDIR /data/d", d)
	time.Sleep(200 * time.Millisecond)
	expect(t, run(t, "-v", v+":/data", alpine, "sh", "-c", "echo more >> /data/new; sleep 0.5; mv /data/new /data/d/moved; echo in > /data/d/f"), "", 0)
	waitLine(t, name, `content /data/new: "hello\nmore\n"`, d)
	waitLine(t, name, "MOVED_TO /data/d/moved", d)
	waitLine(t, name, `content /data/d/f: "in\n"`, d)
	expect(t, run(t, "-v", v+":/data", alpine, "rm", "-rf", "/data/d"), "", 0)
	waitLine(t, name, "DELETE /data/d/moved", d)
	waitLine(t, name, "DELETE|ISDIR /data/d", d)

	// The watcher's container's own change, once.
	expect(t, execIn(t, name, "sh", "-c", "echo mine > /data/mine"), "", 0)
	waitLine(t, name, "CREATE /data/mine", d)
	time.Sleep(time.Second)
	if n := strings.Count(cli(t, "logs", name).stdout, "\nCREATE /data/mine\n"); n != 1 {
		t.Errorf("its own create seen %d times, want once", n)
	}
}

// diagLog is the end of the container's runwhp.log, where runwhp's and,
// with --debug, init's messages go.
func diagLog(t *testing.T, name string) string {
	var st struct{ Bundle string }
	if err := json.Unmarshal([]byte(cli(t, "state", name).stdout), &st); err != nil || st.Bundle == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(st.Bundle, "runwhp.log"))
	if err != nil || len(b) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return "\nrunwhp.log ends:\n" + strings.Join(lines[max(0, len(lines)-40):], "\n")
}
