//go:build windows

package install

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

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
		t.Errorf("current leads to %q", l.Installed())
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
	if data, err := os.ReadFile(filepath.Join(l.Current(), "runwhp.exe")); err != nil || string(data) != "runwhp.exe two" {
		t.Errorf("current's runwhp is %q (%v)", data, err)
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

// TestUseTaken: current may be a folder of the user's.
func TestUseTaken(t *testing.T) {
	l := Layout{t.TempDir()}
	os.MkdirAll(l.Version("1"), 0o755)
	os.Mkdir(l.Current(), 0o755)
	os.WriteFile(filepath.Join(l.Current(), "mine"), nil, 0o644)
	if err := l.Use("1"); err == nil {
		t.Error("a folder with a file in it was made a junction")
	}
	os.Remove(filepath.Join(l.Current(), "mine"))
	if err := l.Use("1"); err != nil {
		t.Errorf("an empty folder: %v", err)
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
	where(t, filepath.Join(l.Current(), "runwhp.exe"))() // runs from 2
	if err := l.Use("3"); err != nil {
		t.Fatal(err)
	}
	removed, busy, err := l.Sweep("3")
	if err != nil || !slices.Equal(removed, []string{"1"}) || !slices.Equal(busy, []string{"2"}) {
		t.Errorf("swept %v, left %v (%v)", removed, busy, err)
	}
	if ps, err := Running(l.Root); err != nil || len(ps) != 1 || !strings.EqualFold(ps[0].Path, filepath.Join(l.Version("2"), "runwhp.exe")) {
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
		if added, err := k.AddToPath(l.Current(), backup); err != nil || !added {
			t.Fatalf("%s: added %v (%v)", c.name, added, err)
		}
		if added, err := k.AddToPath(l.Current(), backup); err != nil || added {
			t.Errorf("%s: added again: %v (%v)", c.name, added, err)
		}
		if err := k.Register(l, "1"); err != nil {
			t.Fatal(err)
		}
		if at := k.Location(); at != l.Root {
			t.Errorf("%s: installed at %q, want %q", c.name, at, l.Root)
		}
		if v, kind, err := env.GetStringValue("Path"); err != nil || !strings.HasPrefix(v, c.old) || !strings.Contains(v, l.Current()) || c.kind != registry.NONE && kind != c.kind {
			t.Errorf("%s: PATH is %q, of kind %d (%v)", c.name, v, kind, err)
		}
		if c.kind != registry.NONE {
			if was, err := os.ReadFile(backup); err != nil || string(was) != c.old {
				t.Errorf("%s: kept as %q (%v)", c.name, was, err)
			}
		}
		if err := k.RemoveFromPath(l.Current()); err != nil {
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
