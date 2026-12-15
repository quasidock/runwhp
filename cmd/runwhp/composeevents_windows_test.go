//go:build windows && compose

package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerapi"
)

func TestComposeEvents(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local)
	snap := func(id, service, oneoff string, running bool) dockerapi.ContainerSnap {
		s := dockerapi.ContainerSnap{
			ID: id, Name: "p-" + service + "-1", Image: "alpine:3.20", Created: t0, StartedAt: t0.Add(time.Second),
			Labels:  map[string]string{compose.LabelProject: "p", compose.LabelService: service, compose.LabelOneoff: oneoff},
			Running: running,
		}
		if !running {
			s.FinishedAt, s.ExitCode = t0.Add(2*time.Second), 3
		}
		return s
	}
	cur := map[string]dockerapi.ContainerSnap{
		"a": snap("a", "web", "False", true),
		"b": snap("b", "db", "False", false),
		"c": snap("c", "web", "True", true),
	}
	// --since replays from nothing: what each state shows, in time order.
	all := composeEvents(dockerapi.ContainerEvents(nil, cur, t0.Add(time.Minute)), nil)
	var got []string
	for _, m := range all {
		got = append(got, m.Actor.ID+" "+string(m.Action))
	}
	want := []string{"a create", "b create", "a start", "b start", "b die"}
	if len(got) != len(want) {
		t.Fatalf("replay: %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("replay: %q, want %q", got, want)
		}
	}
	if web := composeEvents(all, []string{"web"}); len(web) != 2 {
		t.Errorf("web's events: %d, want 2", len(web))
	}

	var buf bytes.Buffer
	writeComposeEvent(&buf, all[4], false)
	if want := "2026-12-15 10:00:02.000000 container die b (exitCode=3, image=alpine:3.20, name=p-db-1)\n\n"; buf.String() != want {
		t.Errorf("text:\n%q\nwant\n%q", buf.String(), want)
	}
	buf.Reset()
	writeComposeEvent(&buf, all[4], true)
	var j struct {
		Time       time.Time
		Type       string
		Service    string
		ID         string
		Action     string
		Attributes map[string]string
	}
	if err := json.Unmarshal(buf.Bytes(), &j); err != nil {
		t.Fatalf("json %q: %v", buf.String(), err)
	}
	if !j.Time.Equal(t0.Add(2*time.Second)) || j.Type != "container" || j.Service != "db" || j.ID != "b" || j.Action != "die" ||
		len(j.Attributes) != 3 || j.Attributes["exitCode"] != "3" {
		t.Errorf("json: %s", buf.String())
	}
}

// A container stopped and booted again between two looks dies when the look
// sees it booting, and starts when it runs.
func TestWatchedSnapRestart(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	ct := &container.Container{ID: "a", Name: "p-db-1", Config: &container.Config{Created: t0}}
	look := func(prev map[string]dockerapi.ContainerSnap) (map[string]dockerapi.ContainerSnap, []string) {
		cur := map[string]dockerapi.ContainerSnap{}
		if s, ok := watchedSnap(prev, ct); ok {
			cur[ct.ID] = s
		}
		var got []string
		if prev != nil {
			for _, m := range dockerapi.ContainerEvents(prev, cur, t0.Add(time.Hour)) {
				got = append(got, string(m.Action))
			}
		}
		return cur, got
	}
	ct.State = container.State{Status: container.Running, StartedAt: t0.Add(time.Second)}
	prev, _ := look(nil)
	// Stopped, and booting again: dies now.
	ct.State = container.State{Status: container.Creating, StartedAt: t0.Add(time.Second), FinishedAt: t0.Add(2 * time.Second), ExitCode: 143}
	prev, got := look(prev)
	if len(got) != 1 || got[0] != "die" {
		t.Fatalf("booting again: %q, want die", got)
	}
	if prev, got = look(prev); len(got) != 0 {
		t.Fatalf("still booting: %q, want nothing", got)
	}
	ct.State = container.State{Status: container.Running, StartedAt: t0.Add(3 * time.Second), FinishedAt: t0.Add(2 * time.Second), ExitCode: 143}
	if _, got = look(prev); len(got) != 1 || got[0] != "start" {
		t.Fatalf("running: %q, want start", got)
	}
	// One being made is not there until it is.
	ct.State = container.State{Status: container.Creating}
	if _, ok := watchedSnap(nil, ct); ok {
		t.Error("a container being made is seen")
	}
}
