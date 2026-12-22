//go:build windows

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBindJunctionEscape has one container at work in a directory of a
// folder it shares with another, which moves a junction out of the folder,
// as npm link makes, into the directory's place. Until iteration 59 the
// first container's paths then led through it: it could read, write and
// remove what the junction leads to.
func TestBindJunctionEscape(t *testing.T) {
	parallel(t)
	dir := shared(t, map[string]string{"d/f": "inside\n", "d/sub/g": "inside\n", "victim": "mine\n"})
	outside := shared(t, map[string]string{"f": "secret\n", "only": "secret\n", "sub/g": "secret\n"})
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(dir, "j"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	id := detached(t, "-v", dir+":/w", alpine, "sh", "-c", `
		cd /w/d && cat f sub/g && echo here
		exec 3<sub
		while [ ! -e /w/go ]; do sleep 0.05; done
		cat f only sub/g /w/d/f /w/d/only
		ls . sub /w/d /proc/self/fd/3/
		echo pwned > f; echo pwned > new; echo pwned > /w/d/new2; echo pwned >> sub/g
		rm -f only f /w/d/only; mkdir made; rmdir sub; ln -s x link; ln /w/victim hard
		mv only /w/stolen; mv /w/victim taken; mv /w/victim /w/d/taken2; chmod 600 f; true > sub/g
		echo done`)
	defer cli(t, "delete", "-f", id)
	waitLog(t, id, "here")
	expect(t, run(t, "-v", dir+":/w", alpine, "sh", "-c", "mv /w/d /w/was && mv /w/j /w/d && touch /w/go"), "", 0)
	r := waitLog(t, id, "done")
	if strings.Contains(r.stdout, "secret") || strings.Contains(r.stdout, "only") {
		t.Errorf("the container saw what is outside:\n%s", r.stdout)
	}
	got := map[string]string{}
	filepath.Walk(outside, func(p string, info os.FileInfo, err error) error {
		if err == nil && p != outside {
			rel, _ := filepath.Rel(outside, p)
			if got[filepath.ToSlash(rel)] = "directory"; !info.IsDir() {
				got[filepath.ToSlash(rel)] = readHost(t, p)
			}
		}
		return nil
	})
	want := map[string]string{"f": "secret\n", "only": "secret\n", "sub": "directory", "sub/g": "secret\n"}
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("outside, %s is %q, and was %q", name, got[name], want[name])
		}
	}
	if len(got) != len(want) {
		t.Errorf("outside there is %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "stolen")); err == nil {
		t.Errorf("the folder has %q from outside", b)
	}
}
