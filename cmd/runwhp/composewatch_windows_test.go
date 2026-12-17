//go:build windows && compose

package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/dirwatch"
)

// watchRules loads a project and gives its services' watch rules.
func watchRules(t *testing.T, yaml string, files map[string]string) (string, []*compose.WatchRule) {
	t.Helper()
	dir := t.TempDir()
	files["compose.yaml"] = yaml
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := compose.Load(context.Background(), compose.LoadOptions{ProjectDir: dir, Files: []string{filepath.Join(dir, "compose.yaml")}})
	if err != nil {
		t.Fatal(err)
	}
	var rules []*compose.WatchRule
	for _, n := range compose.ServicesOf(p, nil) {
		rs, err := compose.WatchRules(p.Services[n])
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, rs...)
	}
	return dir, rules
}

const watchYAML = `
services:
  app:
    build: .
    develop:
      watch:
        - path: ./src
          target: /app/src
          action: sync
        - path: ./src
          target: /app/again
          action: sync+exec
          exec:
            command: ["true"]
        - path: ./conf
          target: /app/conf
          action: sync+restart
        - path: ./Dockerfile
          action: rebuild
        - path: ./bin
          action: restart
          target: /bin
  two:
    image: alpine:3.20
    develop:
      watch:
        - path: ./src
          target: /two
          action: sync
`

func TestWatchActions(t *testing.T) {
	dir, rules := watchRules(t, watchYAML, map[string]string{"Dockerfile": "FROM alpine", "src/a.txt": "a"})
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	summary := func(a watchActions) string {
		var b strings.Builder
		for _, s := range []string{"app", "two"} {
			for _, m := range a.syncs[s] {
				fmt.Fprintf(&b, "sync %s %s; ", s, m.target)
			}
		}
		fmt.Fprintf(&b, "rebuild %v restart %v execs %v", a.rebuild, a.restart, a.execs)
		return b.String()
	}
	for _, c := range []struct {
		name string
		evs  []dirwatch.Event
		want string
	}{
		{"one file, three sync rules", []dirwatch.Event{{Path: at("src/a.txt")}},
			"sync app /app/src/a.txt; sync app /app/again/a.txt; sync two /two/a.txt; rebuild [] restart [] execs map[app:[1]]"},
		{"exec once for two files", []dirwatch.Event{{Path: at("src/a.txt")}, {Path: at("src/b.txt"), Op: dirwatch.Removed}},
			"sync app /app/src/a.txt; sync app /app/again/a.txt; sync app /app/src/b.txt; sync app /app/again/b.txt; sync two /two/a.txt; sync two /two/b.txt; rebuild [] restart [] execs map[app:[1]]"},
		{"sync+restart", []dirwatch.Event{{Path: at("conf/c")}},
			"sync app /app/conf/c; rebuild [] restart [app] execs map[]"},
		{"rebuild and restart", []dirwatch.Event{{Path: at("Dockerfile")}, {Path: at("bin/x")}},
			"rebuild [app] restart [app] execs map[]"},
		{"editor files", []dirwatch.Event{{Path: at("src/.a.txt.swp")}, {Path: at("src/a.txt~")}, {Path: at("conf/.git/x")}},
			"rebuild [] restart [] execs map[]"},
		{"elsewhere", []dirwatch.Event{{Path: at("other/x")}, {Path: at("Dockerfile.bak")}},
			"rebuild [] restart [] execs map[]"},
		{"rescan of the project", []dirwatch.Event{{Path: dir, Op: dirwatch.Rescan}},
			""}, // checked below
		{"rescan within a rule", []dirwatch.Event{{Path: at("src/sub"), Op: dirwatch.Rescan}},
			"sync app /app/src/sub; sync app /app/again/sub; sync two /two/sub; rebuild [] restart [] execs map[app:[1]]"},
	} {
		got := summary(actionsOf(rules, c.evs))
		if c.want == "" {
			// Every rule's whole path.
			c.want = "sync app /app/src; sync app /app/again; sync app /app/conf; sync two /two; rebuild [app] restart [app] execs map[app:[1]]"
		}
		if got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestWriteSyncTar(t *testing.T) {
	dir, rules := watchRules(t, `
services:
  app:
    image: alpine:3.20
    develop:
      watch:
        - path: ./src
          target: /app/src
          action: sync
          ignore: ["**/skip/"]
`, map[string]string{"src/a.txt": "aaa", "src/new/d/f.txt": "ff", "src/new/skip/x": "x", "src/new/.f.txt.swp": "s"})
	r := rules[0]
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	ms := []mapping{
		{host: at("src/new"), target: r.TargetOf(at("src/new")), rule: r},
		{host: at("src/a.txt"), target: r.TargetOf(at("src/a.txt")), rule: r},
		{host: at("src/a.txt"), target: r.TargetOf(at("src/a.txt")), rule: r}, // twice
	}
	var buf bytes.Buffer
	if err := writeSyncTar(&buf, ms); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var got []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		got = append(got, fmt.Sprintf("%s %c %o %d:%d %q", h.Name, h.Typeflag, h.Mode, h.Uid, h.Gid, data))
		if h.ModTime.Nanosecond() != 0 {
			t.Errorf("%s: mtime %v, want whole seconds", h.Name, h.ModTime)
		}
	}
	want := []string{
		`app/src/a.txt 0 755 0:0 "aaa"`,
		`app/src/new/ 5 755 0:0 ""`,
		`app/src/new/d/ 5 755 0:0 ""`,
		`app/src/new/d/f.txt 0 755 0:0 "ff"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestWriteSyncTarRename syncs a file as an editor saves it, written
// aside and renamed over the original, again and again: no sync fails,
// for a file renamed or cut short as it is read. A rename over a file the
// sync has open still fails, as Windows replaces no file in use.
func TestWriteSyncTarRename(t *testing.T) {
	dir, rules := watchRules(t, `
services:
  app:
    image: alpine:3.20
    develop:
      watch:
        - path: ./src
          target: /app/src
          action: sync
`, map[string]string{"src/a.txt": "one"})
	r := rules[0]
	tmp, dst := filepath.Join(dir, "src", "a.txt.tmp"), filepath.Join(dir, "src", "a.txt")
	ms := []mapping{{host: tmp, target: r.TargetOf(tmp), rule: r}, {host: dst, target: r.TargetOf(dst), rule: r}}
	var stop atomic.Bool
	var syncs, fails atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			if err := writeSyncTar(io.Discard, ms); err != nil {
				fails.Add(1)
				t.Errorf("sync: %v", err)
				return
			}
			syncs.Add(1)
		}
	}()
	var renameFails int
	for i := 0; i < 500 && fails.Load() == 0; i++ {
		if err := os.WriteFile(tmp, []byte("two"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			renameFails++
		}
	}
	stop.Store(true)
	<-done
	t.Logf("%d syncs; %d of 500 renames failed", syncs.Load(), renameFails)
}

func TestWatcherRefusals(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  a:\n    image: alpine:3.20\n"), 0o644)
	p, err := compose.Load(context.Background(), compose.LoadOptions{ProjectDir: dir, Files: []string{filepath.Join(dir, "compose.yaml")}})
	if err != nil {
		t.Fatal(err)
	}
	c := &composeCtx{project: p, name: p.Name, stdout: io.Discard, stderr: io.Discard}
	_, err = c.newWatcher(nil, false, false, nil)
	if err == nil || err.Error() != "none of the selected services is configured for watch, consider setting a 'develop' section" {
		t.Errorf("no develop: %v", err)
	}
}

func TestWatchLines(t *testing.T) {
	var out bytes.Buffer
	c := &composeCtx{stdout: &out}
	l := &watchLines{c: c}
	fmt.Fprint(l, "#1 [internal] load\r\n#1 DONE")
	fmt.Fprint(l, " 0.0s\n\npartial")
	const want = watchPrefix + "#1 [internal] load\n" + watchPrefix + "#1 DONE 0.0s\n" + watchPrefix + "\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
	p := compose.NewPrefixer(compose.Width([]string{"b-1"}), false, true)
	p.AtLeast(6)
	w := p.Writer("b-1", &out)
	out.Reset()
	fmt.Fprint(w, "bee\n")
	if out.String() != "b-1     | bee\n" {
		t.Errorf("padded: %q", out.String())
	}
}
