package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
)

const watchProject = `
services:
  app:
    build: .
    develop:
      watch:
        - path: ./src
          target: /app/src
          action: sync
          ignore: [ignored/, "*.tmp"]
        - path: ./src
          target: /app/txt
          action: sync+restart
          include: ["*.txt"]
        - path: .
          target: /app
          action: sync+exec
          exec:
            command: ["sh", "-c", "echo hi"]
            user: nobody
            working_dir: /app
            environment: [A=1]
        - path: ./init
          target: /app/init
          action: sync
          initial_sync: true
        - path: ./Dockerfile
          action: rebuild
  img:
    image: alpine:3.20
  plain:
    image: alpine:3.20
    develop:
      watch:
        - path: ./x
          target: /x
          action: restart
`

func TestWatchRules(t *testing.T) {
	p, dir := project(t, map[string]string{
		"compose.yaml":  watchProject,
		"Dockerfile":    "FROM alpine",
		".dockerignore": "**/*.log\nsecret/\n",
	}, LoadOptions{})
	if !Watched(p, []string{"img", "app"}) || Watched(p, []string{"img"}) {
		t.Error("Watched: app has rules, img none")
	}
	rules, err := WatchRules(p.Services["app"])
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 5 {
		t.Fatalf("%d rules, want 5", len(rules))
	}
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	if rules[0].Path != at("src") || rules[0].Target != "/app/src" || rules[0].Action != types.WatchActionSync || !rules[0].Syncs() {
		t.Errorf("rule 0: %+v", rules[0])
	}
	if e := rules[2].Exec; strings.Join(e.Command, " ") != "sh -c echo hi" || e.User != "nobody" || e.WorkingDir != "/app" || *e.Environment["A"] != "1" {
		t.Errorf("rule 2's exec: %+v", e)
	}
	if !rules[3].InitialSync || rules[4].Syncs() {
		t.Errorf("rules 3, 4: %+v %+v", rules[3], rules[4])
	}
	for _, c := range []struct {
		rule int
		rel  string
		want bool
	}{
		{0, "src/a.txt", true},
		{0, "SRC/sub/b.go", true},
		{0, "src", true},
		{0, "src2/a.txt", false},
		{0, "src/ignored/x.txt", false},
		{0, "src/ignored", false},
		{0, "src/x.tmp", false},
		{0, "src/.a.txt.swp", false},
		{0, "src/a.txt~", false},
		{0, "src/4913", false},
		{0, "src/.git/HEAD", false},
		{0, "src/node_modules/m.txt", true},
		{0, "src/z.log", false},   // .dockerignore's **/*.log
		{1, "src/keep.md", false}, // include *.txt
		{1, "src/b.txt", true},
		{1, "src/sub/c.txt", false},
		{2, "other/x.log", false},
		{2, "secret/s.txt", false},
		{2, "other/p.txt", true},
		{2, "Dockerfile", true},
		{4, "Dockerfile", true},
		{4, "Dockerfile2", false},
	} {
		if got := rules[c.rule].Matches(at(c.rel)); got != c.want {
			t.Errorf("rule %d (%s) matches %s: %v, want %v", c.rule, rules[c.rule].Path, c.rel, got, c.want)
		}
	}
	for _, c := range []struct {
		rule      int
		rel, want string
	}{
		{0, "src/a.txt", "/app/src/a.txt"},
		{0, "src/new/d/f.txt", "/app/src/new/d/f.txt"},
		{0, "src", "/app/src"},
		{2, "Dockerfile", "/app/Dockerfile"},
	} {
		if got := rules[c.rule].TargetOf(at(c.rel)); got != c.want {
			t.Errorf("rule %d: target of %s = %s, want %s", c.rule, c.rel, got, c.want)
		}
	}
	// No build: no .dockerignore, and restart needs none.
	rules, err = WatchRules(p.Services["plain"])
	if err != nil || len(rules) != 1 || !rules[0].Matches(at("x/a.log")) {
		t.Errorf("plain's rules: %v, %v", rules, err)
	}
	if rules, err := WatchRules(p.Services["img"]); err != nil || rules != nil {
		t.Errorf("img's rules: %v, %v", rules, err)
	}
}

func TestWatchRulesRefused(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": `
services:
  a:
    image: alpine:3.20
    develop:
      watch:
        - path: ./x
          action: rebuild
`}, LoadOptions{})
	_, err := WatchRules(p.Services["a"])
	if err == nil || err.Error() != `can't watch service "a" with action rebuild without a build context` {
		t.Errorf("rebuild without build: %v", err)
	}
}

func TestWatchTargetRequired(t *testing.T) {
	dir := t.TempDir()
	o := LoadOptions{ProjectDir: dir, Files: []string{filepath.Join(dir, "compose.yaml")}}
	if err := os.WriteFile(o.Files[0], []byte("services:\n  a:\n    image: alpine:3.20\n    develop:\n      watch:\n        - path: ./x\n          action: sync\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "services.a.develop.watch: target is required for non-rebuild actions: invalid compose project") {
		t.Errorf("sync without target: %v", err)
	}
}

func TestDevelopNotIgnored(t *testing.T) {
	p, _ := project(t, map[string]string{"compose.yaml": watchProject, "Dockerfile": "FROM alpine"}, LoadOptions{})
	var pr Problems
	Translate(p, p.Services["app"], &pr)
	for _, w := range pr.Warnings {
		if strings.Contains(w, "develop") {
			t.Errorf("warning %q", w)
		}
	}
}
