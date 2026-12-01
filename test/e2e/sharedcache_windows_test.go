//go:build windows

package e2e

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// coherenceDir builds coherence, the tests' checker of what one container
// sees of another's changes to a shared volume, for Linux, once.
var coherenceDir = sync.OnceValues(func() (string, error) { return buildLinux("coherence") })

// TestSharedVolumeCoherence has one container change a shared volume's
// files while another, which caches what it is given of them, checks it
// sees each change as soon as it returns: a write, read and through a
// mapping made before it; a file removed and made again, as SQLite's
// journal is; an editor's save; a chmod; a directory removed and made
// again; and a rename of the directory its working directory is in.
func TestSharedVolumeCoherence(t *testing.T) {
	parallel(t)
	dir, err := coherenceDir()
	if err != nil {
		t.Fatal(err)
	}
	v := sharedVolume(t)
	const rounds = "120"
	tool := dir + ":/t:ro"
	var b result
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		b = run(t, "-v", v+":/d", "-v", tool, alpine, "/t/coherence", "b", "/d", rounds)
	}()
	a := run(t, "-v", v+":/d", "-v", tool, alpine, "/t/coherence", "a", "/d", rounds)
	wg.Wait()
	if a.code != 0 {
		t.Errorf("the changing container: %+v", a)
	}
	if b.code != 0 || !strings.Contains(b.stdout, rounds+" rounds, 0 differences") {
		t.Errorf("the checking container saw stale files:\n%s%s", b.stdout, b.stderr)
	}
}

// TestSharedVolumeSQLite has two containers insert into one SQLite
// database at once, each in transactions of its own: every row is kept,
// and neither gets an I/O error, which caching the journal SQLite removes
// and makes again each transaction would cause.
func TestSharedVolumeSQLite(t *testing.T) {
	parallel(t)
	v := sharedVolume(t)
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
	for round := 1; round <= 3; round++ {
		var wg sync.WaitGroup
		results := make([]result, 2)
		for i, w := range []string{"a", "b"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i] = run(t, "-v", v+":/d", py, "python3", "-c", insert(w))
			}()
		}
		wg.Wait()
		for i, r := range results {
			if r.code != 0 {
				t.Fatalf("round %d, writer %d: %+v", round, i, r)
			}
		}
		expect(t, run(t, "-v", v+":/d", py, "python3", "-c",
			"import sqlite3; c=sqlite3.connect('/d/t.db'); print(c.execute('select count(*) from t').fetchone()[0]); print(c.execute('pragma integrity_check').fetchone()[0])"),
			fmt.Sprintf("%d\nok\n", 1000*round), 0)
	}
}

var forwardedRE = regexp.MustCompile(`fuse requests forwarded: (\d+)`)

// forwarded runs a container on the shared volume v and returns how many
// requests its runwhp forwarded to the volume's server.
func forwarded(t *testing.T, v, script string) int {
	t.Helper()
	r := run(t, "--debug", "-v", v+":/d", alpine, "sh", "-c", script)
	if r.code != 0 {
		t.Fatalf("%s: %+v", script, r)
	}
	m := forwardedRE.FindStringSubmatch(r.stderr)
	if m == nil {
		t.Fatalf("no count of requests forwarded in:\n%s", r.stderr)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// TestSharedVolumeCacheSpeed: a container looking at files a second time
// asks the server for nothing, caching what it was given the first time.
// (Listing a directory is a request each time: a directory's content is
// not cached.)
func TestSharedVolumeCacheSpeed(t *testing.T) {
	parallel(t)
	// Leases of a minute, which the volume's server, started by this
	// test's first run, takes from its environment: a busy machine may
	// take longer than a second between the looks.
	setEnv(t, "RUNWHP_VOLUME_CACHE_MS", "60000")
	v := sharedVolume(t)
	expect(t, run(t, "-v", v+":/d", alpine, "sh", "-c",
		"for i in $(seq 100); do mkdir -p /d/t/$i; touch /d/t/$i/a /d/t/$i/b /d/t/$i/c; done"), "", 0)
	// One stat of all 300 each time, well within the second a lease lasts,
	// however busy the machine.
	const paths = "P=$(for i in $(seq 100); do echo /d/t/$i/a /d/t/$i/b /d/t/$i/c; done); "
	const stats = "stat $P > /dev/null; "
	none := forwarded(t, v, paths)
	once := forwarded(t, v, paths+stats)
	twice := forwarded(t, v, paths+stats+stats)
	first, second := once-none, twice-once
	t.Logf("requests: boot %d, first 300 stats %d, second %d", none, first, second)
	if first < 300 || second*10 > first {
		t.Errorf("stats of 300 files sent %d requests the first time, %d the second: want under a tenth", first, second)
	}
}
