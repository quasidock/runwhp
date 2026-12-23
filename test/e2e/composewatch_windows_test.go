//go:build windows

package e2e

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/hosttest"
)

// bgCommand is a command run in a process group of its own, so that it
// can be sent Ctrl+Break, its output gathered as it comes.
type bgCommand struct {
	t              *testing.T
	cmd            *exec.Cmd
	stdout, stderr syncBuffer
	// done is closed once the command has exited, with err.
	done chan struct{}
	err  error
}

func startBackground(t *testing.T, cmd *exec.Cmd) *bgCommand {
	t.Helper()
	b := &bgCommand{t: t, cmd: cmd, done: make(chan struct{})}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	cmd.Stdout, cmd.Stderr = &b.stdout, &b.stderr
	// runwhp compose runs runwhp-compose.exe, and docker compose its
	// plugin, which have the output pipes too.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { b.err = cmd.Wait(); close(b.done) }()
	t.Cleanup(func() {
		select {
		case <-b.done:
		default:
			b.kill()
			<-b.done
		}
	})
	return b
}

// kill ends the command and the processes it started.
func (b *bgCommand) kill() {
	exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(b.cmd.Process.Pid)).Run()
	b.cmd.Process.Kill()
}

// waitOutput waits for want in what the command wrote, and fails the test
// if it does not come within d.
func (b *bgCommand) waitOutput(want string, d time.Duration) {
	b.t.Helper()
	for deadline := time.Now().Add(d); !strings.Contains(b.stdout.String()+b.stderr.String(), want); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.t.Fatalf("no %q within %v\nstdout:\n%s\nstderr:\n%s", want, d, b.stdout.String(), b.stderr.String())
		}
	}
}

// interrupt sends Ctrl+Break, as Ctrl+C would stop it, and gives the exit
// code.
func (b *bgCommand) interrupt() int {
	b.t.Helper()
	const ctrlBreak = 1
	if r, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent").Call(ctrlBreak, uintptr(b.cmd.Process.Pid)); r == 0 {
		b.t.Skipf("cannot send Ctrl+Break here (no shared console?): %v", err)
	}
	select {
	case <-b.done:
		return exitCode(b.err)
	case <-time.After(30 * time.Second):
		b.kill()
		b.t.Fatalf("did not stop after Ctrl+C\nstdout:\n%s\nstderr:\n%s", b.stdout.String(), b.stderr.String())
	}
	return -1
}

// waitUntil calls check until it says yes, and fails the test with what it
// last said if it does not within d.
func waitUntil(t *testing.T, d time.Duration, what string, check func() (bool, string)) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(d); ; time.Sleep(50 * time.Millisecond) {
		var ok bool
		if ok, last = check(); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v; last: %s", what, d, last)
		}
	}
}

func projectFile(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

const watchProject = `name: %NAME%
services:
  app:
    build: .
    command: ["sh", "-c", "trap 'exit 0' TERM; echo started v$$(cat /app/v); while :; do sleep 0.2; done"]
    develop:
      watch:
        - path: ./src
          target: /app/src
          action: sync
          ignore: [ignored/]
        - path: ./inc
          target: /app/inc
          action: sync
          include: ["*.txt"]
        - path: ./conf
          target: /app/conf
          action: sync+restart
        - path: ./ex
          target: /app/ex
          action: sync+exec
          exec:
            command: ["sh", "-c", "echo exec saw $$(cat /app/ex/e.txt)"]
        - path: ./v
          action: rebuild
  two:
    image: %ALPINE%
    command: ["sh", "-c", "trap 'exit 0' TERM; while :; do sleep 0.2; done"]
    scale: 2
    develop:
      watch:
        - path: ./shared
          target: /shared
          action: sync
          initial_sync: true
`

func watchFiles(t *testing.T, name string) map[string]string {
	return map[string]string{
		"compose.yaml":  composeFile(t, strings.ReplaceAll(watchProject, "%NAME%", name)),
		"Dockerfile":    composeFile(t, "FROM %ALPINE%\nCOPY . /app\n"),
		".dockerignore": "**/*.log\n",
		"v":             "1\n",
		"src/a.txt":     "one\n",
		"src/b.txt":     "bee\n",
		"inc/keep.txt":  "keep\n",
		"conf/c.txt":    "c1\n",
		"ex/e.txt":      "e1\n",
		"shared/x.txt":  "x1\n",
	}
}

// TestComposeWatch follows a project's develop.watch rules: a write, an
// editor's save by rename, a delete and a new directory synced; ignore,
// include, .dockerignore and editor temporary files left out; every replica
// synced, initial_sync; sync+restart, sync+exec, and a rebuild that makes
// the container again from the new image. Ctrl+C leaves them running.
func TestComposeWatch(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, watchFiles(t, "e2ewatch"))
	w := startBackground(t, p.command("watch", "--prune"))
	w.waitOutput("Watch enabled", 120*time.Second)
	cat := func(service, path string, index int) (bool, string) {
		r := p.run("exec", "-T", "--index", fmt.Sprint(index), service, "cat", path)
		return r.code == 0, strings.TrimSpace(r.stdout + r.stderr)
	}
	has := func(service, path, want string, index int) {
		t.Helper()
		waitUntil(t, 10*time.Second, service+" "+path, func() (bool, string) {
			ok, got := cat(service, path, index)
			return ok && got == want, got
		})
	}
	gone := func(service, path string) {
		t.Helper()
		waitUntil(t, 10*time.Second, path+" removed", func() (bool, string) {
			ok, got := cat(service, path, 1)
			return !ok, got
		})
	}
	// initial_sync, into both replicas.
	has("two", "/shared/x.txt", "x1", 1)
	has("two", "/shared/x.txt", "x1", 2)

	projectFile(t, p.dir, "src/a.txt", "two\n")
	has("app", "/app/src/a.txt", "two", 1)
	w.waitOutput(`Syncing service "app" after 1 changes were detected`, 10*time.Second)
	// An editor's save: a temporary file renamed over the original.
	projectFile(t, p.dir, "src/a.txt.tmp", "three\n")
	if err := os.Rename(filepath.Join(p.dir, "src", "a.txt.tmp"), filepath.Join(p.dir, "src", "a.txt")); err != nil {
		t.Fatal(err)
	}
	has("app", "/app/src/a.txt", "three", 1)
	hosttest.Remove(t, filepath.Join(p.dir, "src", "b.txt"))
	gone("app", "/app/src/b.txt")
	projectFile(t, p.dir, "src/d/e/f.txt", "deep\n")
	has("app", "/app/src/d/e/f.txt", "deep", 1)
	// What is left out, then a file that is not, synced after them.
	projectFile(t, p.dir, "src/ignored/x.txt", "x\n")
	projectFile(t, p.dir, "src/x.log", "log\n")
	projectFile(t, p.dir, "src/.a.txt.swp", "swap\n")
	projectFile(t, p.dir, "inc/skip.md", "md\n")
	projectFile(t, p.dir, "inc/more.txt", "more\n")
	has("app", "/app/inc/more.txt", "more", 1)
	projectFile(t, p.dir, "src/last.txt", "last\n")
	has("app", "/app/src/last.txt", "last", 1)
	for _, f := range []string{"/app/src/ignored/x.txt", "/app/src/x.log", "/app/src/.a.txt.swp", "/app/inc/skip.md"} {
		if ok, got := cat("app", f, 1); ok {
			t.Errorf("%s was synced: %s", f, got)
		}
	}
	// Every replica.
	projectFile(t, p.dir, "shared/y.txt", "y\n")
	has("two", "/shared/y.txt", "y", 1)
	has("two", "/shared/y.txt", "y", 2)

	// sync+restart, and sync+exec.
	projectFile(t, p.dir, "conf/c.txt", "c2\n")
	w.waitOutput(`service(s) ["app"] restarted`, 30*time.Second)
	has("app", "/app/conf/c.txt", "c2", 1)
	projectFile(t, p.dir, "ex/e.txt", "e2\n")
	w.waitOutput("exec saw e2\n", 30*time.Second)

	// A rebuild: a new image, a new container that runs it.
	before := p.ids()["e2ewatch-app-1"]
	projectFile(t, p.dir, "v", "2\n")
	w.waitOutput(`service(s) ["app"] successfully built`, 120*time.Second)
	waitUntil(t, 60*time.Second, "the rebuilt container", func() (bool, string) {
		r := p.run("logs", "app")
		return strings.Contains(r.stdout, "started v2"), r.stdout
	})
	if after := p.ids()["e2ewatch-app-1"]; after == before || after == "" {
		t.Errorf("app-1 is %q, was %q", after, before)
	}
	has("app", "/app/src/a.txt", "three", 1) // the build context had it

	if code := w.interrupt(); code != 130 {
		t.Errorf("watch exited %d after Ctrl+C", code)
	}
	if out := w.stdout.String() + w.stderr.String(); strings.Contains(out, "Error") {
		t.Errorf("watch reported an error:\n%s", out)
	}
	if got := p.ok("ps", "-q").stdout; strings.Count(got, "\n") != 3 {
		t.Errorf("not all running after watch:\n%s", got)
	}
}

// TestComposeUpWatch runs attached up --watch: the watcher's lines with
// Docker Compose's prefix, the rebuilt container's output followed, and
// Ctrl+C stopping it all; up -d --watch is refused.
func TestComposeUpWatch(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, watchFiles(t, "e2eupw"))
	if r := p.run("up", "-d", "--watch"); r.code != 1 || !strings.Contains(r.stderr, "--detach cannot be combined with --abort-on-container-exit, --abort-on-container-failure, --attach, --attach-dependencies or --watch") {
		t.Errorf("up -d --watch: %+v", r)
	}
	up := startBackground(t, p.command("up", "--watch", "app"))
	up.waitOutput("app-1   | started v1\n", 120*time.Second)
	if out := up.stdout.String(); !strings.Contains(out, "\x1b[92m        ⦿ \x1b[0mWatch enabled\n") || !strings.Contains(out, "Attaching to app-1\n") {
		t.Errorf("up --watch's start:\n%q", out)
	}
	projectFile(t, p.dir, "v", "2\n")
	up.waitOutput("app-1   | started v2\n", 120*time.Second)
	out := up.stdout.String()
	for _, want := range []string{
		"\x1b[92m        ⦿ \x1b[0mRebuilding service(s) [\"app\"] after changes were detected...\n",
		"\x1b[92m        ⦿ \x1b[0mservice(s) [\"app\"] successfully built\n",
		"\r\x1b[Kapp-1 has been recreated\n", "\r\x1b[Kapp-1 exited with code 0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("up --watch's output has no %q:\n%s", want, out)
		}
	}
	if i, j := strings.Index(out, "has been recreated"), strings.Index(out, "exited with code 0"); i < 0 || j < i {
		t.Errorf("the recreated line comes after the exit:\n%s", out)
	}
	if code := up.interrupt(); code != 130 {
		t.Errorf("up --watch exited %d after Ctrl+C", code)
	}
	if !strings.Contains(up.stderr.String(), " Compose Stopping Gracefully Stopping... press Ctrl+C again to force\n") {
		t.Errorf("after Ctrl+C:\n%s", up.stderr.String())
	}
	if got := p.ok("ps", "-q").stdout; got != "" {
		t.Errorf("still running after Ctrl+C:\n%s", got)
	}
}

const attachProject47 = `name: e2eatt
services:
  db:
    image: %ALPINE%
    command: ["sh", "-c", "trap 'exit 0' TERM; echo db started; while :; do sleep 0.2; done"]
  web:
    image: %ALPINE%
    depends_on: [db]
    command: ["sh", "-c", "trap 'exit 0' TERM; echo web started; while :; do sleep 0.2; done"]
  side:
    image: %ALPINE%
    environment: ["V=${V:-1}"]
    command: ["sh", "-c", "trap 'exit 0' TERM; echo side started $$V; while :; do sleep 0.2; done"]
`

// TestComposeUpAttach chooses whose output attached up follows, and follows
// containers restarted, and made again, by another compose meanwhile.
func TestComposeUpAttach(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, attachProject47)})
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--attach", "db"}, "Attaching to db-1\n"},
		{[]string{"--no-attach", "db"}, "Attaching to side-1, web-1\n"},
		{[]string{"web"}, "Attaching to web-1\n"},
		{[]string{"--attach-dependencies", "web"}, "Attaching to db-1, web-1\n"},
	} {
		up := startBackground(t, p.command(append([]string{"up"}, c.args...)...))
		up.waitOutput("Attaching to", 60*time.Second)
		up.waitOutput(" started", 30*time.Second)
		if code := up.interrupt(); code != 130 || !strings.Contains(up.stdout.String(), c.want) {
			t.Errorf("up %s: exit %d\n%s", strings.Join(c.args, " "), code, up.stdout.String())
		}
	}
	for _, c := range []struct {
		args []string
		err  string
	}{
		{[]string{"--attach", "nope"}, "cannot attach to services not included in up: nope"},
		{[]string{"--attach", "db", "--attach-dependencies"}, "cannot combine --attach and --attach-dependencies"},
		{[]string{"-d", "--attach", "db"}, "--detach cannot be combined with"},
	} {
		if r := p.run(append([]string{"up"}, c.args...)...); r.code != 1 || !strings.Contains(r.stderr, c.err) {
			t.Errorf("up %s: %+v", strings.Join(c.args, " "), r)
		}
	}

	// Another compose restarts db and makes side again.
	up := startBackground(t, p.command("up"))
	up.waitOutput("side-1  | side started 1\n", 60*time.Second)
	p.ok("restart", "db")
	up.waitOutput("\r\x1b[Kdb-1 exited with code 0 (restarting)\n", 30*time.Second)
	waitUntil(t, 30*time.Second, "db's second run followed", func() (bool, string) {
		out := up.stdout.String()
		return strings.Count(out, "db-1    | db started\n") == 2, out
	})
	cmd := p.command("up", "-d", "side")
	cmd.Env = append(cmd.Env, "V=2")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("up -d side: %v\n%s", err, out)
	}
	up.waitOutput("side-1  | side started 2\n", 30*time.Second)
	// The old one's end is told if attached up sees it stop: another
	// compose may remove it before it looks.
	out := up.stdout.String()
	if i, j := strings.Index(out, "\r\x1b[Kside-1 has been recreated\n"), strings.Index(out, "side-1  | side started 2\n"); i < 0 || j < i {
		t.Errorf("side made again:\n%s", out)
	}
	if code := up.interrupt(); code != 130 {
		t.Errorf("up exited %d after Ctrl+C", code)
	}
}

// TestComposeDependsRestart: up making db again restarts web, which depends
// on it with restart: true, around it, and leaves side, which depends on it
// plainly, running.
func TestComposeDependsRestart(t *testing.T) {
	parallel(t)
	s := newOwnStore(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2edr
services:
  db:
    image: %ALPINE%
    environment: ["V=${V:-1}"]
    command: ["sh", "-c", "trap 'exit 0' TERM; while :; do sleep 0.2; done"]
  web:
    image: %ALPINE%
    depends_on:
      db: {condition: service_started, restart: true}
    command: ["sh", "-c", "trap 'exit 0' TERM; while :; do sleep 0.2; done"]
  side:
    image: %ALPINE%
    depends_on: [db]
    command: ["sh", "-c", "trap 'exit 0' TERM; while :; do sleep 0.2; done"]
`)})
	p.ok("up", "-d")
	before := p.ids()
	cmd := p.command("up", "-d")
	cmd.Env = append(cmd.Env, "V=2")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	var got []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, " Container ") {
			got = append(got, strings.TrimSpace(l))
		}
	}
	want := []string{"Container e2edr-web-1 Stopping", "Container e2edr-web-1 Stopped", "Container e2edr-db-1 Recreate",
		"Container e2edr-db-1 Recreated", "Container e2edr-db-1 Starting", "Container e2edr-db-1 Started"}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) || !slices.Contains(got, "Container e2edr-web-1 Started") ||
		slices.Contains(got, "Container e2edr-side-1 Stopping") {
		t.Errorf("up's progress:\n%s", strings.Join(got, "\n"))
	}
	after := p.ids()
	if after["e2edr-web-1"] != before["e2edr-web-1"] || after["e2edr-db-1"] == before["e2edr-db-1"] {
		t.Errorf("IDs before %v, after %v", before, after)
	}
	if got := p.ok("ps", "-q").stdout; strings.Count(got, "\n") != 3 {
		t.Errorf("not all running:\n%s", got)
	}
}

// TestComposeRecreateDowntime: a port-published service made again is down
// only from the old container's stop to the new one's start, its VM booted
// before; one with a volume is stopped first, as before. It is timed, so
// it runs alone: at 16 vCPUs, beside an emulated build and Testcontainers'
// Java, the hypervisor ran at 100 % through all three rounds once, and
// each took 220-430 ms.
func TestComposeRecreateDowntime(t *testing.T) {
	s := newOwnStore(t)
	port := freePort(t)
	p := newComposeProject(t, s, map[string]string{"compose.yaml": composeFile(t, `name: e2edown
services:
  web:
    image: %ALPINE%
    ports: ["127.0.0.1:`+port+`:80"]
    stop_grace_period: 1s
    command: ["sh", "-c", "trap 'exit 0' TERM; echo hi > /tmp/hi; nc -lk -p 80 -e cat /tmp/hi & wait"]
`)})
	p.ok("up", "-d")
	probe := func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 20*time.Millisecond)
		if err != nil {
			return false
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(500 * time.Millisecond))
		buf := make([]byte, 3)
		n, _ := c.Read(buf)
		return string(buf[:n]) == "hi\n"
	}
	waitUntil(t, 30*time.Second, "web answering", func() (bool, string) { return probe(), "" })
	// The outage is the longest the service fails probes from before up's
	// start until it is seen answering again. A probe failing after that
	// is the machine's load, a 20 ms dial or 500 ms read missed: it is
	// waited out, and fails the test only if the service stays down.
	type episode struct{ from, to time.Time }
	var downs []time.Duration
	for range 3 {
		stop := make(chan struct{})
		done := make(chan []episode)
		go func() {
			var eps []episode
			var down time.Time
			for {
				select {
				case <-stop:
					for end := time.Now().Add(2 * time.Second); !down.IsZero() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
						if t0 := time.Now(); probe() {
							eps, down = append(eps, episode{down, t0}), time.Time{}
						}
					}
					if !down.IsZero() {
						eps = append(eps, episode{from: down})
					}
					done <- eps
					return
				default:
				}
				t0 := time.Now()
				if ok := probe(); !ok && down.IsZero() {
					down = t0
				} else if ok && !down.IsZero() {
					eps, down = append(eps, episode{down, t0}), time.Time{}
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		time.Sleep(200 * time.Millisecond)
		before := p.ids()["e2edown-web-1"]
		p.ok("up", "-d", "--force-recreate")
		waitUntil(t, 10*time.Second, "web answering again", func() (bool, string) { return probe(), "" })
		back := time.Now()
		time.Sleep(100 * time.Millisecond)
		close(stop)
		var d time.Duration
		for _, e := range <-done {
			switch {
			case e.to.IsZero():
				t.Fatalf("web down from %v after answering again", e.from.Sub(back))
			case e.from.Before(back):
				d = max(d, e.to.Sub(e.from))
			default:
				t.Logf("a probe failed %v after web answered again, for %v", e.from.Sub(back), e.to.Sub(e.from))
			}
		}
		if after := p.ids()["e2edown-web-1"]; after == before {
			t.Errorf("web-1 was not made again")
		}
		t.Logf("down for %v", d)
		downs = append(downs, d)
	}
	// i46 stopped it first: down about 620 ms, its VM booting meanwhile.
	// The median: the matrix's load can lengthen one round past it.
	slices.Sort(downs)
	if downs[1] > 400*time.Millisecond {
		t.Errorf("down for %v as web was made again", downs)
	}
}

// TestDockerComposeWatch runs Docker Compose's watch through the API: a
// sync, a delete, which Compose makes with an exec it starts twice, and a
// rebuild.
func TestDockerComposeWatch(t *testing.T) {
	parallel(t)
	plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
	if plugin == "" {
		runwhp(t)
		t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
	}
	d := clientsAPI(t)
	installComposePlugin(t, d, plugin)
	dir := buildDir(t, map[string]string{
		"compose.yaml": `services:
  app:
    build: .
    command: ["sh", "-c", "trap 'exit 0' TERM; echo started v$$(cat /app/v); while :; do sleep 0.2; done"]
    develop:
      watch:
        - {path: ./src, target: /app/src, action: sync}
        - {path: ./v, action: rebuild}
`,
		"Dockerfile": "FROM alpine:3.20\nCOPY . /app\n",
		"v":          "1\n",
		"src/a.txt":  "one\n",
		"src/b.txt":  "bee\n",
	})
	// Compose's watch locks the project with a file of its PID in its
	// runtime folder, by default the user's LocalAppData\docker-compose,
	// which it leaves when killed, as the test ends it: a later run whose
	// stale PID Windows has given another process would be refused. The
	// test's Compose has a folder of its own.
	runtimeDir := "XDG_RUNTIME_DIR=" + t.TempDir()
	compose := func(args ...string) result {
		t.Helper()
		return d.run(dir, []string{runtimeDir}, d.docker, append([]string{"compose", "-p", "rwcw"}, args...)...)
	}
	t.Cleanup(func() { compose("down", "-t", "0") })
	cmd := exec.Command(d.docker, "compose", "-p", "rwcw", "watch")
	cmd.Dir, cmd.Env = dir, append(d.env(), runtimeDir)
	w := startBackground(t, cmd)
	w.waitOutput("Watch enabled", 180*time.Second)
	cat := func(path string) (bool, string) {
		r := compose("exec", "-T", "app", "cat", path)
		return r.code == 0, strings.TrimSpace(r.stdout + r.stderr)
	}
	projectFile(t, dir, "src/a.txt", "two\n")
	waitUntil(t, 20*time.Second, "a.txt synced", func() (bool, string) { ok, got := cat("/app/src/a.txt"); return ok && got == "two", got })
	hosttest.Remove(t, filepath.Join(dir, "src", "b.txt"))
	waitUntil(t, 20*time.Second, "b.txt removed", func() (bool, string) { ok, got := cat("/app/src/b.txt"); return !ok, got })
	projectFile(t, dir, "v", "2\n")
	waitUntil(t, 120*time.Second, "the rebuilt container", func() (bool, string) {
		r := compose("logs", "app")
		return strings.Contains(r.stdout, "started v2"), r.stdout + r.stderr
	})
	if out := w.stdout.String() + w.stderr.String(); strings.Contains(out, "Error") || strings.Contains(out, "error") {
		t.Errorf("watch reported an error:\n%s", out)
	}
}
