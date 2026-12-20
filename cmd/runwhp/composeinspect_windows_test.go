//go:build windows && compose

package main

import (
	"bytes"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/volume"
)

func TestParseInterspersed(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		pos        []string
		down, json bool
	}{
		{[]string{"db", "--down-project"}, []string{"db"}, true, false},
		{[]string{"--json", "a", "b"}, []string{"a", "b"}, false, true},
		{[]string{"a", "--json", "b", "--down-project"}, []string{"a", "b"}, true, true},
		{[]string{"a", "--", "--json", "-"}, []string{"a", "--json", "-"}, false, false},
		{[]string{"-", "web:/tmp"}, []string{"-", "web:/tmp"}, false, false},
		{nil, nil, false, false},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		down := fs.Bool("down-project", false, "")
		js := fs.Bool("json", false, "")
		pos, err := parseInterspersed(fs, tc.args)
		if err != nil || !reflect.DeepEqual(pos, tc.pos) || *down != tc.down || *js != tc.json {
			t.Errorf("%q: %q %v %v %v", tc.args, pos, *down, *js, err)
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if _, err := parseInterspersed(fs, []string{"a", "--nope"}); err == nil {
		t.Error("an unknown flag after an argument was taken")
	}
}

func fakeContainer(name, service, number string, status container.Status, oneoff bool) *container.Container {
	l := map[string]string{compose.LabelService: service, compose.LabelNumber: number}
	if oneoff {
		l[compose.LabelOneoff] = "True"
	}
	ct := &container.Container{ID: name + strings.Repeat("0", 64-len(name)), Name: name, Config: &container.Config{Labels: l}}
	ct.State.Status = status
	if status == container.Stopped {
		ct.State.FinishedAt = time.Unix(1, 0)
	}
	return ct
}

func TestPickSpecified(t *testing.T) {
	run := fakeContainer("p-run-1", "web", "", container.Running, true)
	w3 := fakeContainer("p-web-3", "web", "3", container.Running, false)
	w1 := fakeContainer("p-web-1", "web", "1", container.Running, false)
	w2 := fakeContainer("p-web-2", "web", "2", container.Stopped, false)
	cs := []*container.Container{run, w3, w2, w1}
	for _, tc := range []struct {
		index int
		all   bool
		want  *container.Container
		err   string
	}{
		{0, false, w1, ""},
		{3, false, w3, ""},
		{2, false, nil, `service "web" is not running container #2`},
		{2, true, w2, ""},
		{5, true, nil, `service "web" is not running container #5`},
	} {
		got, err := pickSpecified(cs, "web", tc.index, tc.all)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("index %d all %v: %v, want %q", tc.index, tc.all, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("index %d all %v: %v %v, want %s", tc.index, tc.all, got, err, tc.want.Name)
		}
	}
	// A one-off comes after the service's own, and is taken when they are
	// all stopped.
	if got, err := pickSpecified([]*container.Container{run, w2}, "web", 0, false); err != nil || got != run {
		t.Errorf("one-off alone: %v %v", got, err)
	}
	if _, err := pickSpecified(nil, "db", 0, false); err == nil || err.Error() != `service "db" is not running` {
		t.Errorf("none: %v", err)
	}
}

func TestComposeStatsTables(t *testing.T) {
	a := composeStats{ct: fakeContainer("p-web-1", "web", "1", container.Running, false), project: "p", valid: true, running: true,
		cpu: 1.5, mem: 3 << 20, memLimit: 1 << 30, memPct: 0.29, netRx: 1000, netTx: 2500, blkR: 1500000, pids: 2}
	b := composeStats{ct: fakeContainer("p-db-1", "db", "1", container.Stopped, false), project: "p", valid: true}
	var buf bytes.Buffer
	printComposeStats(&buf, []composeStats{a, b}, "", false)
	want := "CONTAINER ID   NAME      CPU %     MEM USAGE / LIMIT   MEM %     NET I/O       BLOCK I/O    PIDS\n" +
		"p-web-100000   p-web-1   1.50%     3MiB / 1GiB         0.29%     1kB / 2.5kB   1.5MB / 0B   2\n" +
		"p-db-1000000   p-db-1    0.00%     0B / 0B             0.00%     0B / 0B       0B / 0B      0\n"
	if buf.String() != want {
		t.Errorf("table:\n%s\nwant:\n%s", buf.String(), want)
	}
	buf.Reset()
	printAggregateStats(&buf, []composeStats{a, b}, true)
	if got := buf.String(); got != `{"Project":"p","Containers":2,"CPUPerc":"1.50%","MemUsage":"3MiB","NetIO":"1kB / 2.5kB","BlockIO":"1.5MB / 0B","PIDs":2}`+"\n" {
		t.Errorf("aggregate json: %s", got)
	}
	buf.Reset()
	printProjectContainerStats(&buf, []composeStats{a, b}, false)
	if lines := strings.Split(buf.String(), "\n"); !strings.HasPrefix(lines[1], "p                   p-db-1") {
		t.Errorf("all projects, by name:\n%s", buf.String())
	}
}

func TestComposeVolumesOutput(t *testing.T) {
	vs := []*volume.Volume{
		{Name: "p_data", Labels: map[string]string{compose.LabelProject: "p", "com.docker.compose.volume": "data"}},
		{Name: "p_longer-volume-name"},
	}
	var buf bytes.Buffer
	printComposeVolumes(&buf, vs, "")
	if want := "DRIVER    VOLUME NAME\nlocal     p_data\nlocal     p_longer-volume-name\n"; buf.String() != want {
		t.Errorf("table:\n%q\nwant\n%q", buf.String(), want)
	}
	buf.Reset()
	printComposeVolumes(&buf, vs[:1], "json")
	want := `{"Availability":"N/A","Driver":"local","Group":"N/A","Labels":"com.docker.compose.project=p,com.docker.compose.volume=data","Links":"N/A","Mountpoint":"disk.ext4","Name":"p_data","Scope":"local","Size":"N/A","Status":"N/A"}` + "\n"
	if buf.String() != want {
		t.Errorf("json:\n%s\nwant\n%s", buf.String(), want)
	}
	buf.Reset()
	printComposeVolumes(&buf, vs, `table {{.Name}}\t{{.Label "com.docker.compose.volume"}}`)
	// docker/cli titles .Label "k" with k's last part, as it is.
	if want := "VOLUME NAME            volume\np_data                 data\np_longer-volume-name   \n"; buf.String() != want {
		t.Errorf("template:\n%q\nwant\n%q", buf.String(), want)
	}
}
