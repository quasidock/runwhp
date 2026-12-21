package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestVolumeLive has a second container use a volume a running container
// has the disk of: the holder's guest serves it. Each sees the other's
// changes, locks hold between them, and the holder's processes keep their
// umask.
func TestVolumeLive(t *testing.T) {
	parallel(t)
	v := newVolume(t)
	a := newName(t)
	detached(t, "--name", a, "-v", v+":/data", "-v", locker(t), alpine, "sh", "-c", "echo from-a > /data/a; sleep 300")
	waitFor(t, 15*time.Second, func() bool { return execIn(t, a, "test", "-s", "/data/a").code == 0 })

	// The client sees the holder's files, and makes some with the mode
	// it asks; the holder sees them at once.
	expect(t, run(t, "-v", v+":/data", alpine, "sh", "-c", "cat /data/a; umask 0; echo from-b > /data/b; mkdir -m 777 /data/d; touch /data/e; chmod 666 /data/e"), "from-a\n", 0)
	expect(t, execIn(t, a, "sh", "-c", "cat /data/b; stat -c %a /data/d /data/e; umask"), "from-b\n777\n666\n0022\n", 0)
	if info := inspectVolume(t, v); info.Shared || !info.InUse {
		t.Errorf("volume inspect while its holder serves it: %+v", info)
	}

	// A file the holder replaces is the new one for the client, at its
	// next open.
	b := newName(t)
	detached(t, "--name", b, "-v", v+":/data", alpine, "sleep", "300")
	for i := range 3 {
		expect(t, execIn(t, b, "sh", "-c", fmt.Sprintf("echo old%d > /data/j; cat /data/j", i)), fmt.Sprintf("old%d\n", i), 0)
		expect(t, execIn(t, a, "sh", "-c", fmt.Sprintf("rm /data/j; echo new%d > /data/j", i)), "", 0)
		expect(t, execIn(t, b, "cat", "/data/j"), fmt.Sprintf("new%d\n", i), 0)
	}

	// flock, and POSIX locks, between the holder and the client.
	const waitFile = "i=0; while [ ! -e $0 ]; do i=$((i+1)); [ $i -gt 300 ] && echo gave up && exit 9; sleep 0.1; done; "
	var wg sync.WaitGroup
	var held result
	wg.Add(1)
	go func() {
		defer wg.Done()
		held = execIn(t, a, "flock", "-x", "/data/lock", "sh", "-c", "touch /data/held; "+waitFile, "/data/release")
	}()
	expect(t, execIn(t, b, "sh", "-c",
		waitFile+"flock -n /data/lock true && echo free || echo busy; touch /data/release; flock -x /data/lock echo got", "/data/held"),
		"busy\ngot\n", 0)
	wg.Wait()
	if held.code != 0 {
		t.Errorf("flock in the holder: %+v", held)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		held = run(t, "-v", v+":/data", "-v", locker(t), alpine, "/t/locker", "posix", "/data/plock", "/data/prelease", "/data/pheld")
	}()
	expect(t, execIn(t, a, "sh", "-c",
		waitFile+"/t/locker try /data/plock; touch /data/prelease; /t/locker posix /data/plock 0", "/data/pheld"),
		"busy\nlocked\n", 0)
	wg.Wait()
	if held.code != 0 || held.stdout != "locked\n" {
		t.Errorf("a POSIX lock in the client: %+v", held)
	}
}

// liveDiag logs, should the test fail, the end of each container's
// runwhp.log, and the volume's server.log.
func liveDiag(t *testing.T, v string, names ...string) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, n := range names {
			t.Logf("%s:%s", n, diagLog(t, n))
		}
		// The volume is made as the first container runs.
		var info []struct{ Mountpoint string }
		if json.Unmarshal([]byte(volumeCmd(t, nil, "", "inspect", v).stdout), &info) != nil || len(info) != 1 {
			return
		}
		if log, err := os.ReadFile(filepath.Join(filepath.Dir(info[0].Mountpoint), "server.log")); err == nil {
			t.Logf("volume %s's server.log:\n%s", v, log)
		}
	})
}

// writer is a client's loop appending its count to /data/log, one line a
// write, saying FAILED for a write that fails.
const writer = `i=0; while :; do i=$((i+1)); echo $i >> /data/log || echo FAILED $i; done`

// logLines counts the log's lines, in container c.
func logLines(t *testing.T, c string) int {
	t.Helper()
	r := execIn(t, c, "sh", "-c", "wc -l < /data/log")
	n, err := strconv.Atoi(strings.TrimSpace(r.stdout))
	if err != nil {
		t.Fatalf("lines of the log: %+v", r)
	}
	return n
}

// TestVolumeLiveHandover ends a container serving its volume while
// another writes to it in a loop: the writer's session moves to the
// volume's own server, with no write failed, lost or made twice; the
// server stops once idle, and the next container alone has the disk.
func TestVolumeLiveHandover(t *testing.T) {
	parallel(t)
	for _, tc := range []struct {
		name   string
		holder []string // run -d's flags, before the image
		end    func(t *testing.T, holder, client string)
	}{
		{"stop", nil, func(t *testing.T, holder, _ string) { cli(t, "stop", "-t", "0", holder) }},
		{"kill", nil, func(t *testing.T, holder, _ string) { cli(t, "kill", holder, "KILL") }},
		{"exit", nil, func(t *testing.T, holder, client string) { execIn(t, client, "touch", "/data/go") }},
		{"rm", []string{"--rm"}, func(t *testing.T, holder, _ string) { cli(t, "stop", "-t", "0", holder) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parallel(t)
			setEnv(t, "RUNWHP_VOLUME_GRACE", "1")
			v := newVolume(t)
			a, b := newName(t), newName(t)
			liveDiag(t, v, a, b)
			args := append([]string{"--name", a, "-v", v + ":/data"}, tc.holder...)
			detached(t, append(args, alpine, "sh", "-c", "touch /data/ready; until [ -e /data/go ]; do sleep 0.05; done")...)
			waitFor(t, 15*time.Second, func() bool { return execIn(t, a, "test", "-e", "/data/ready").code == 0 })
			detached(t, "--name", b, "-v", v+":/data", alpine, "sh", "-c", writer)
			waitFor(t, 15*time.Second, func() bool { return logLines(t, b) > 100 })

			tc.end(t, a, b)
			waitFor(t, 15*time.Second, func() bool {
				r := cli(t, "state", a)
				return r.code != 0 || strings.Contains(r.stdout, `"stopped"`)
			})
			if info := inspectVolume(t, v); !info.Served && !info.Shared {
				t.Errorf("the volume is not served once its holder handed it on: %+v", info)
			}
			// The writer goes on, through the server.
			before := logLines(t, b)
			waitFor(t, 15*time.Second, func() bool { return logLines(t, b) > before+100 })
			cli(t, "stop", "-t", "0", b)
			if r := cli(t, "logs", b); strings.Contains(r.stdout+r.stderr, "FAILED") {
				t.Errorf("writes failed across the handover: %s", r.stdout+r.stderr)
			}
			// Every count once, in order.
			expect(t, run(t, "-v", v+":/data", alpine, "awk", `NR != $1 { print "line", NR, "is", $1; exit 1 }`, "/data/log"), "", 0)

			// Idle, the server stops, and the volume is the fast kind again.
			waitFor(t, 30*time.Second, func() bool { return !inspectVolume(t, v).Served })
			expect(t, run(t, "-v", v+":/data", alpine, "sh", "-c", "grep ' /data ' /proc/mounts | cut -d' ' -f3"), "ext4\n", 0)
		})
	}
}

// TestVolumeLiveRestart restarts a container serving its volume while
// another writes to it: it hands the sessions on, and comes back as a
// client of the volume's server, both seeing one file system.
func TestVolumeLiveRestart(t *testing.T) {
	parallel(t)
	for _, tc := range []struct {
		name    string
		flags   []string
		command string
		restart func(t *testing.T, holder string)
	}{
		{"restart", nil, "echo boot >> /data/boots; sleep 300", func(t *testing.T, holder string) { cli(t, "restart", "-t", "0", holder) }},
		// The policy starts it again once it fails, as it does after its
		// first boot.
		{"policy", []string{"--restart", "on-failure"}, "echo boot >> /data/boots; [ $(wc -l < /data/boots) -ge 2 ] && exec sleep 300; until [ -e /data/go ]; do sleep 0.05; done; exit 1",
			func(t *testing.T, holder string) { execIn(t, holder, "touch", "/data/go") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parallel(t)
			v := newVolume(t)
			a, b := newName(t), newName(t)
			liveDiag(t, v, a, b)
			detached(t, append(append([]string{"--name", a, "-v", v + ":/data"}, tc.flags...), alpine, "sh", "-c", tc.command)...)
			waitFor(t, 15*time.Second, func() bool { return execIn(t, a, "test", "-e", "/data/boots").code == 0 })
			detached(t, "--name", b, "-v", v+":/data", alpine, "sh", "-c", writer)
			waitFor(t, 15*time.Second, func() bool { return logLines(t, b) > 100 })

			tc.restart(t, a)
			waitFor(t, 20*time.Second, func() bool {
				r := execIn(t, a, "sh", "-c", "wc -l < /data/boots")
				return strings.TrimSpace(r.stdout) == "2"
			})
			// The holder is now a client, and sees the writer's lines grow.
			expect(t, execIn(t, a, "sh", "-c", "grep ' /data ' /proc/mounts | cut -d' ' -f3"), "virtiofs\n", 0)
			before := logLines(t, a)
			waitFor(t, 15*time.Second, func() bool { return logLines(t, a) > before+100 })
			cli(t, "stop", "-t", "0", b)
			if r := cli(t, "logs", b); strings.Contains(r.stdout+r.stderr, "FAILED") {
				t.Errorf("writes failed across the restart: %s", r.stdout+r.stderr)
			}
			expect(t, execIn(t, a, "awk", `NR != $1 { print "line", NR, "is", $1; exit 1 }`, "/data/log"), "", 0)
		})
	}
}

// TestVolumeLiveSQLite has SQLite write one database from the container
// that has the volume's disk and from another the holder serves it to, at
// once: the locks between them keep it whole, and no insert is lost.
func TestVolumeLiveSQLite(t *testing.T) {
	parallel(t)
	v := newVolume(t)
	py := "python:3.12-slim"
	expect(t, run(t, "-v", v+":/d", py, "python3", "-c",
		"import sqlite3; c=sqlite3.connect('/d/t.db'); c.execute('create table t(x)'); c.commit()"), "", 0)
	insert := func(w string) string {
		return fmt.Sprintf(`
import sqlite3
c = sqlite3.connect('/d/t.db', timeout=60)
for i in range(50):
    with c:
        for j in range(10): c.execute('insert into t values (?)', (%q,))
`, w)
	}
	// The holder waits for the client's start, then writes as it does.
	h := newName(t)
	detached(t, "--name", h, "-v", v+":/d", py, "sh", "-c",
		"until [ -e /d/go ]; do sleep 0.05; done; python3 -c \"$0\" && touch /d/h-done; exec sleep 300", insert("h"))
	waitFor(t, 15*time.Second, func() bool { return execIn(t, h, "true").code == 0 })
	r := run(t, "-v", v+":/d", py, "sh", "-c", "touch /d/go; exec python3 -c \"$0\"", insert("c"))
	if r.code != 0 {
		t.Fatalf("the client's writes: %+v", r)
	}
	waitFor(t, 60*time.Second, func() bool { return execIn(t, h, "test", "-e", "/d/h-done").code == 0 })
	expect(t, execIn(t, h, "python3", "-c",
		"import sqlite3; c=sqlite3.connect('/d/t.db'); print(c.execute('select x, count(*) from t group by x order by x').fetchall()); print(c.execute('pragma integrity_check').fetchone()[0])"),
		"[('c', 500), ('h', 500)]\nok\n", 0)
}

// TestVolumeLiveCompose: Docker Compose's run beside a running service, on
// the service's volume, which the service's container serves it; and cp
// into a container made but not started on a volume another runs on.
func TestVolumeLiveCompose(t *testing.T) {
	parallel(t)
	t.Run("cp", func(t *testing.T) {
		parallel(t)
		v := newVolume(t)
		a := newName(t)
		detached(t, "--name", a, "-v", v+":/data", alpine, "sleep", "300")
		c := newName(t)
		created(t, "--name", c, "-v", v+":/data", alpine, "true")
		src := filepath.Join(t.TempDir(), "in")
		os.WriteFile(src, []byte("copied\n"), 0o644)
		if r := cli(t, "cp", src, c+":/data/in"); r.code != 0 {
			t.Fatalf("cp: %+v", r)
		}
		expect(t, execIn(t, a, "cat", "/data/in"), "copied\n", 0)
	})
	t.Run("docker", func(t *testing.T) {
		parallel(t)
		plugin := os.Getenv("RUNWHP_E2E_COMPOSE_PLUGIN")
		if plugin == "" {
			runwhp(t)
			t.Skip("set RUNWHP_E2E_COMPOSE_PLUGIN to Docker Compose's docker-compose.exe")
		}
		d := clientsAPI(t)
		installComposePlugin(t, d, plugin)
		proj := buildDir(t, map[string]string{"compose.yaml": `services:
  db:
    image: alpine:3.20
    init: true
    command: [sh, -c, "echo from-db > /data/db; exec sleep 1000"]
    volumes: [data:/data]
volumes:
  data: {}
`})
		compose := func(args ...string) result {
			t.Helper()
			return d.run(proj, nil, d.docker, append([]string{"compose", "-p", "e2elive"}, args...)...)
		}
		t.Cleanup(func() { compose("down", "-v", "-t", "0") })
		if r := compose("up", "-d"); r.code != 0 {
			t.Fatalf("docker compose up: %+v", r)
		}
		// Twice: the first container's start makes the volume served, and
		// the second finds it so.
		for i := range 2 {
			r := compose("run", "--rm", "db", "sh", "-c", fmt.Sprintf("for i in $(seq 50); do [ -s /data/db ] && break; sleep 0.1; done; cat /data/db; echo run%d >> /data/runs", i))
			if r.code != 0 || r.stdout != "from-db\n" {
				t.Fatalf("docker compose run %d: %+v", i, r)
			}
		}
		if r := compose("exec", "-T", "db", "cat", "/data/runs"); r.stdout != "run0\nrun1\n" {
			t.Errorf("the service's view: %+v", r)
		}
		// Served by the service's container, not shared for good.
		if r := d.cli("", "volume", "inspect", "e2elive_data"); r.code != 0 || strings.Contains(r.stdout, `"Shared": true`) {
			t.Errorf("volume inspect: %+v", r)
		}
	})
}
