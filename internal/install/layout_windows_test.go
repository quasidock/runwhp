//go:build windows

package install

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"

	"github.com/quasidock/runwhp/internal/selfexe"
)

// TestMain has a copy of the test program say where it is, each time it is
// sent a line.
func TestMain(m *testing.M) {
	if os.Getenv("INSTALL_TEST_WHERE") == "" {
		os.Exit(m.Run())
	}
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		p, err := selfexe.File("beside")
		data, err2 := os.ReadFile(p)
		fmt.Println(p, err, string(data), err2)
	}
}

// where starts the copy of the test program at exe, until the test ends, and
// returns what asks it where it is.
func where(t *testing.T, exe string) (ask func() string) {
	t.Helper()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "INSTALL_TEST_WHERE=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); cmd.Wait() })
	r := bufio.NewReader(out)
	return func() string {
		io.WriteString(in, "\n")
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(line)
	}
}

func TestPlace(t *testing.T) {
	src, l := t.TempDir(), Layout{filepath.Join(t.TempDir(), "with a space, 目录")}
	release(t, src, "one")
	place := func(want string) {
		t.Helper()
		got, err := l.Place(src, "1.2.3")
		if err != nil || got != want {
			t.Fatalf("placed as %q (%v), want %q", got, err, want)
		}
		if d, released, err := Verify(l.Version(got)); err != nil || !released || len(d) > 0 {
			t.Fatalf("%s is not whole: %v %v", got, d, err)
		}
	}
	place("1.2.3")
	place("1.2.3") // there already
	if err := l.Use("1.2.3"); err != nil {
		t.Fatal(err)
	}
	if l.Installed() != "1.2.3" {
		t.Errorf("installed is %q", l.Installed())
	}
	if of, v, ok := Of(l.Program()); !ok || of != l || v != "1.2.3" {
		t.Errorf("the program on PATH is of %v, %q, %v", of, v, ok)
	}
	if of, v, ok := Of(filepath.Join(l.Version("1.2.3"), "runwhp.exe")); !ok || of != l || v != "1.2.3" {
		t.Errorf("a program of it is of %v, %q, %v", of, v, ok)
	}
	if _, _, ok := Of(filepath.Join(src, "runwhp.exe")); ok {
		t.Error("a program elsewhere is taken for an installed one")
	}

	// Another release of the same name, and one that was damaged, each go
	// beside it; a setup cut short leaves a folder with no list.
	release(t, src, "two")
	place("1.2.3.2")
	if err := os.WriteFile(filepath.Join(l.Version("1.2.3.2"), "runwhp-init"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	place("1.2.3.3")
	os.Mkdir(l.Version("9"), 0o755)
	if err := l.Use("1.2.3.3"); err != nil {
		t.Fatal(err)
	}
	removed, busy, err := l.Sweep("1.2.3.3")
	if err != nil || len(busy) > 0 || !slices.Equal(removed, []string{"1.2.3", "1.2.3.2", "9"}) {
		t.Errorf("swept %v, left %v (%v)", removed, busy, err)
	}
	if data, err := os.ReadFile(l.Program()); err != nil || string(data) != "runwhp.exe two" {
		t.Errorf("the runwhp on PATH is %q (%v)", data, err)
	}

	os.WriteFile(filepath.Join(src, "runwhp.exe"), []byte("not this"), 0o755)
	if _, err := l.Place(src, "2"); err == nil || !strings.Contains(err.Error(), "runwhp.exe") {
		t.Errorf("a damaged release: %v", err)
	}
	os.Remove(filepath.Join(src, SumsFile))
	if _, err := l.Place(src, "2"); err == nil || !strings.Contains(err.Error(), "not a release") {
		t.Errorf("no release: %v", err)
	}
	if _, err := os.Stat(l.Version("2")); err == nil {
		t.Error("a refused release left its folder")
	}
}

// TestFree: a folder may be the user's.
func TestFree(t *testing.T) {
	l := Layout{t.TempDir()}
	if err := l.Free(); err != nil {
		t.Errorf("an empty folder: %v", err)
	}
	if err := (Layout{filepath.Join(l.Root, "not", "there")}).Free(); err != nil {
		t.Errorf("a folder that is not there: %v", err)
	}
	os.MkdirAll(l.Bin(), 0o755)
	os.WriteFile(l.Program(), []byte("mine"), 0o755)
	if err := l.Free(); err == nil {
		t.Error("a folder with a bin of the user's is taken")
	}
	os.Mkdir(l.Versions(), 0o755)
	if err := l.Free(); err != nil {
		t.Errorf("an installed runwhp: %v", err)
	}
	for _, at := range []string{`\\server\share\runwhp`, `runwhp`} {
		if err := (Layout{at}).Free(); err == nil {
			t.Errorf("%s is taken", at)
		}
	}
}

// TestUse starts a program by the name on PATH and gives that name to
// another version as it runs: it goes on finding its own version's files,
// though it had not looked for them before, and the next one finds the
// other's. Its name of before is there for as long as it runs.
func TestUse(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	l := Layout{filepath.Join(t.TempDir(), "a folder, žluťoučký")}
	for _, v := range []string{"1", "2", "3"} {
		if err := os.MkdirAll(l.Version(v), 0o755); err != nil {
			t.Fatal(err)
		}
		if os.WriteFile(filepath.Join(l.Version(v), program), data, 0o755) != nil || os.WriteFile(filepath.Join(l.Version(v), "beside"), []byte(v), 0o644) != nil {
			t.Fatal("cannot make the versions")
		}
	}
	want := func(ask func() string, v string) {
		t.Helper()
		if got, want := ask(), fmt.Sprint(filepath.Join(l.Version(v), "beside"), " <nil> ", v, " <nil>"); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	use := func(v string) {
		t.Helper()
		if err := l.Use(v); err != nil || l.Installed() != v {
			t.Fatalf("installed is %q (%v), want %s", l.Installed(), err, v)
		}
	}
	use("1")
	asked, silent := where(t, l.Program()), where(t, l.Program())
	want(asked, "1")
	use("2")
	second := where(t, l.Program())
	use("2")
	use("3")
	want(asked, "1")
	want(silent, "1")
	want(second, "2")
	want(where(t, l.Program()), "3")
	removed, busy, err := l.Sweep("3")
	if err != nil || len(removed) != 0 || !slices.Equal(busy, []string{"1", "2"}) {
		t.Errorf("swept %v, left %v (%v)", removed, busy, err)
	}
	want(silent, "1")
	if names, _ := os.ReadDir(l.Bin()); len(names) != 3 {
		t.Errorf("bin has %d programs, want three, each with one that runs", len(names))
	}
}

func TestSweepBusy(t *testing.T) {
	l := Layout{t.TempDir()}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1", "2", "3"} {
		os.MkdirAll(l.Version(v), 0o755)
		if err := os.WriteFile(filepath.Join(l.Version(v), "runwhp.exe"), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Use("2"); err != nil {
		t.Fatal(err)
	}
	where(t, l.Program())() // runs from 2
	if err := l.Use("3"); err != nil {
		t.Fatal(err)
	}
	removed, busy, err := l.Sweep("3")
	if err != nil || !slices.Equal(removed, []string{"1"}) || !slices.Equal(busy, []string{"2"}) {
		t.Errorf("swept %v, left %v (%v)", removed, busy, err)
	}
	if ps, err := Running(l.Root); err != nil || len(ps) != 1 || !strings.EqualFold(selfexe.Real(ps[0].Path), filepath.Join(l.Version("2"), "runwhp.exe")) {
		t.Errorf("running: %v (%v)", ps, err)
	}
}

// TestKeys edits a stand-in for the user's keys.
func TestKeys(t *testing.T) {
	const base = `Software\runwhp-test-keys`
	t.Setenv("RUNWHP_SETUP_KEY", base)
	k := UserKeys()
	clean := func() {
		for _, s := range []string{`\Uninstall\runwhp`, `\Uninstall`, `\Environment`, ``} {
			registry.DeleteKey(registry.CURRENT_USER, base+s)
		}
	}
	clean()
	t.Cleanup(clean)
	l := Layout{t.TempDir()}
	src := t.TempDir()
	release(t, src, "1")
	if _, err := l.Place(src, "1"); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(l.Root, "path-before.txt")
	for _, c := range []struct {
		name string
		kind uint32
		old  string
	}{{"none", registry.NONE, ""}, {"empty", registry.SZ, ""}, {"plain", registry.SZ, `C:\a;`}, {"expanded", registry.EXPAND_SZ, `%USERPROFILE%\bin;;C:\é`}} {
		clean()
		env, _, err := registry.CreateKey(registry.CURRENT_USER, k.Environment, registry.ALL_ACCESS)
		if err != nil {
			t.Fatal(err)
		}
		switch c.kind {
		case registry.SZ:
			env.SetStringValue("Path", c.old)
		case registry.EXPAND_SZ:
			env.SetExpandStringValue("Path", c.old)
		}
		if added, err := k.AddToPath(l.Bin(), backup); err != nil || !added {
			t.Fatalf("%s: added %v (%v)", c.name, added, err)
		}
		if added, err := k.AddToPath(l.Bin(), backup); err != nil || added {
			t.Errorf("%s: added again: %v (%v)", c.name, added, err)
		}
		if err := k.Register(l, "1"); err != nil {
			t.Fatal(err)
		}
		if at := k.Location(); at != l.Root {
			t.Errorf("%s: installed at %q, want %q", c.name, at, l.Root)
		}
		if v, kind, err := env.GetStringValue("Path"); err != nil || !strings.HasPrefix(v, c.old) || !strings.Contains(v, l.Bin()) || c.kind != registry.NONE && kind != c.kind {
			t.Errorf("%s: PATH is %q, of kind %d (%v)", c.name, v, kind, err)
		}
		if c.kind != registry.NONE {
			if was, err := os.ReadFile(backup); err != nil || string(was) != c.old {
				t.Errorf("%s: kept as %q (%v)", c.name, was, err)
			}
		}
		if err := k.RemoveFromPath(l.Bin()); err != nil {
			t.Fatal(err)
		}
		v, kind, err := env.GetStringValue("Path")
		if c.kind == registry.NONE {
			if err != registry.ErrNotExist {
				t.Errorf("%s: PATH is left as %q (%v)", c.name, v, err)
			}
		} else if v != c.old || kind != c.kind {
			t.Errorf("%s: PATH came back as %q, of kind %d", c.name, v, kind)
		}
		env.Close()
		if err := k.Unregister(); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.OpenKey(registry.CURRENT_USER, k.Uninstall, registry.QUERY_VALUE); err != registry.ErrNotExist {
			t.Errorf("%s: the entry in Installed apps is left (%v)", c.name, err)
		}
	}
	if err := k.Unregister(); err != nil {
		t.Errorf("nothing to remove: %v", err)
	}
}
