//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
)

func runCmd(f func([]string, *bytes.Buffer) int, args ...string) (string, int) {
	var out bytes.Buffer
	code := f(args, &out)
	return out.String(), code
}

func psCmd(args []string, out *bytes.Buffer) int      { return cmdPs(args, out) }
func rmCmd(args []string, out *bytes.Buffer) int      { return cmdRm(args, out) }
func inspectCmd(args []string, out *bytes.Buffer) int { return cmdInspect(args, out) }

func TestPsRmInspect(t *testing.T) {
	root, _, _, _ := imageStore(t)
	cs, err := container.Open(root).List()
	if err != nil || len(cs) != 1 {
		t.Fatalf("containers %v: %v", cs, err)
	}
	c := cs[0]
	name := strings.TrimPrefix(containerName(c), "/")

	// Running ones alone by default: the stopped container needs -a.
	if out, code := runCmd(psCmd); code != 0 || out != "CONTAINER ID   IMAGE     COMMAND   CREATED   STATUS    PORTS     NAMES\n" {
		t.Errorf("ps: exit %d, %q", code, out)
	}
	out, code := runCmd(psCmd, "-a")
	if lines := strings.Split(strings.TrimSpace(out), "\n"); code != 0 || len(lines) != 2 || !strings.HasPrefix(lines[1], c.Short()+"   app:1 ") ||
		!strings.HasSuffix(lines[1], "   "+name) {
		t.Errorf("ps -a: exit %d\n%s", code, out)
	}
	if out, _ := runCmd(psCmd, "-a", "-q"); out != c.Short()+"\n" {
		t.Errorf("ps -a -q: %q", out)
	}
	if out, _ := runCmd(psCmd, "-l", "-q", "--no-trunc"); out != c.ID+"\n" {
		t.Errorf("ps -l -q --no-trunc: %q", out)
	}
	var row map[string]any
	if out, _ := runCmd(psCmd, "-a", "--format", "json"); json.Unmarshal([]byte(out), &row) != nil || row["Names"] != name ||
		row["HealthStatus"] != "none" || row["Image"] != "app:1" || row["Command"] != `"sh"` {
		t.Errorf("ps -a --format json: %q", out)
	}
	if out, _ := runCmd(psCmd, "-a", "--format", `{{.Names}} {{.State}} {{upper .Image}}`); out != name+" created APP:1\n" {
		t.Errorf("ps -a with a template: %q", out)
	}
	for _, args := range [][]string{{"-a", "--format", "{{.Nope}}"}, {"--format", "{{"}, {"-f", "nope=1"}, {"-a", "-f", "before=nosuch"}} {
		if _, code := runCmd(psCmd, args...); code != 1 {
			t.Errorf("ps %q: exit %d, want 1", args, code)
		}
	}

	// inspect looks a name up as a container, then an image, network and
	// volume.
	var objs []map[string]any
	out, code = runCmd(inspectCmd, name, "app:1")
	if err := json.Unmarshal([]byte(out), &objs); err != nil || code != 0 || len(objs) != 2 || objs[0]["Name"] != "/"+name ||
		objs[0]["Id"] != c.ID || objs[1]["Id"] != sha("one") {
		t.Errorf("inspect: exit %d, %v\n%s", code, err, out)
	}
	if out, code := runCmd(inspectCmd, "-f", "{{.Name}} {{.State.Status}}", name); code != 0 || out != "/"+name+" created\n" {
		t.Errorf("inspect -f: exit %d, %q", code, out)
	}
	if out, code := runCmd(inspectCmd, "nosuch"); code != 1 || out != "[]\n" {
		t.Errorf("inspect of nothing: exit %d, %q", code, out)
	}
	if out, code := runCmd(inspectCmd, "-f", "{{.Id}}", "app:1", "nosuch"); code != 1 || out != sha("one")+"\n" {
		t.Errorf("inspect of one and nothing: exit %d, %q", code, out)
	}
	for _, args := range [][]string{{"--type", "container", "app:1"}, {"--type", "image", name}, {"--type", "bogus", name}, {"--type", "node", name}} {
		if _, code := runCmd(inspectCmd, args...); code != 1 {
			t.Errorf("inspect %q: exit %d, want 1", args, code)
		}
	}
	var buf bytes.Buffer
	if code := cmdContainer([]string{"inspect", "-f", "{{.Image}}", name}, nil, &buf); code != 0 || buf.String() != c.Config.ImageID+"\n" {
		t.Errorf("container inspect: exit %d, %q", code, buf.String())
	}

	// rm, as Docker's.
	if out, code := runCmd(rmCmd, "--link", name+"/alias"); code != 1 || out != "" {
		t.Errorf("rm --link: exit %d, %q", code, out)
	}
	if out, code := runCmd(rmCmd, name, "nosuch"); code != 1 || out != name+"\n" {
		t.Errorf("rm: exit %d, %q", code, out)
	}
	if cs, _ := container.Open(root).List(); len(cs) != 0 {
		t.Errorf("left after rm: %v", cs)
	}
}

func TestRmOneTexts(t *testing.T) {
	root, _, _, _ := imageStore(t)
	store := container.Open(root)
	for ref, want := range map[string]string{
		"nosuch":   "No such container: nosuch",
		"a/b":      "No such container: a/b",
		"nolinker": "No such container: nolinker",
	} {
		if err := rmOne(store, ref, false, false, false); err == nil || err.Error() != want {
			t.Errorf("rm %s: %v, want %q", ref, err, want)
		}
	}
	if err := rmOne(store, "x", false, false, true); err == nil || !strings.Contains(err.Error(), "default link name") {
		t.Errorf("rm --link x: %v", err)
	}
}
