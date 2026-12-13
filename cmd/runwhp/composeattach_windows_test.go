//go:build windows && compose

package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
)

func TestAttachedServices(t *testing.T) {
	plan := &upPlan{names: []string{"db", "side", "web", "quiet"}, plans: map[string]compose.Container{
		"db": {Attach: true}, "side": {Attach: true}, "web": {Attach: true}, "quiet": {},
	}}
	for _, tc := range []struct {
		o    upOptions
		want []string
		err  string
	}{
		{o: upOptions{}, want: []string{"db", "side", "web"}},
		{o: upOptions{noAttach: []string{"db"}}, want: []string{"side", "web"}},
		{o: upOptions{attach: []string{"db"}}, want: []string{"db"}},
		{o: upOptions{attach: []string{"quiet"}}, want: []string{"quiet"}},
		{o: upOptions{services: []string{"web"}}, want: []string{"web"}},
		{o: upOptions{services: []string{"quiet"}}, want: []string{"quiet"}},
		{o: upOptions{services: []string{"web"}, attachDeps: true}, want: []string{"db", "side", "web"}},
		{o: upOptions{services: []string{"web"}, attachDeps: true, noAttach: []string{"side"}}, want: []string{"db", "web"}},
		{o: upOptions{attach: []string{"db", "nope", "gone"}}, err: "cannot attach to services not included in up: nope,gone"},
	} {
		got, err := attachedServices(plan, tc.o)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("%+v: err %v, want %s", tc.o, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v: %v, %v; want %v", tc.o, got, err, tc.want)
		}
	}
}

// fakeCt is a container of service s, number n, as the store would have it.
func fakeCt(id, name, s string, n int, st container.State) *container.Container {
	return &container.Container{ID: id, Name: name, State: st, Config: &container.Config{Labels: map[string]string{
		compose.LabelService: s, compose.LabelNumber: fmt.Sprint(n)}}}
}

// said is what a look's events would print, and whom they follow, in one
// line each: "+web-1" to follow, "web-1 exited with code 0!" for one that
// ended for good.
func said(evs []attachEvent) []string {
	var out []string
	for _, e := range evs {
		if e.follow {
			out = append(out, "+"+e.name)
		}
		if e.line != "" {
			s := e.name + " " + e.line
			if e.ended {
				s += "!"
			}
			out = append(out, s)
		}
	}
	return out
}

func TestAttachTracker(t *testing.T) {
	since := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return since.Add(time.Duration(s) * time.Second) }
	running := func(start int) container.State {
		return container.State{Status: container.Running, StartedAt: at(start)}
	}
	stopped := func(start, end, code int) container.State {
		return container.State{Status: container.Stopped, StartedAt: at(start), FinishedAt: at(end), ExitCode: code}
	}
	const old, fresh = "aaaaaaaaaaaa1111", "bbbbbbbbbbbb2222"
	tr := newAttachTracker(since, func(ct *container.Container) string { return strings.TrimPrefix(ct.Name, "p-") })
	look := func(want []string, wantAlive bool, cs ...*container.Container) {
		t.Helper()
		evs, alive := tr.look(cs)
		if got := said(evs); !reflect.DeepEqual(got, want) || alive != wantAlive {
			t.Errorf("look: %q alive %v; want %q alive %v", got, alive, want, wantAlive)
		}
	}
	db := func(st container.State) *container.Container { return fakeCt("d1", "p-db-1", "db", 1, st) }
	// An earlier run's end is not told.
	look([]string{"+db-1", "+web-1"}, true, db(running(1)),
		fakeCt(old, "p-web-1", "web", 1, container.State{Status: container.Running, StartedAt: at(1), FinishedAt: since.Add(-time.Hour)}))

	// A restart: told as such, not as an end.
	look([]string{"db-1 exited with code 0 (restarting)"}, true, db(container.State{Status: container.Running, StartedAt: at(3), FinishedAt: at(2)}),
		fakeCt(old, "p-web-1", "web", 1, running(1)))
	// ... and seen as it starts again, before it runs.
	look([]string{"db-1 exited with code 0 (restarting)"}, true, db(container.State{Status: container.Creating, FinishedAt: at(2).Add(time.Millisecond)}),
		fakeCt(old, "p-web-1", "web", 1, running(1)))

	// Replaced: the new one made under a temporary name, then stopped
	// to replace it, the old one is told of by the hook.
	newTemp := fakeCt(fresh, old[:12]+"_p-web-1", "web", 1, container.State{Status: container.Created})
	look([]string{"web-1 has been recreated"}, true, db(running(3)), fakeCt(old, "p-web-1", "web", 1, running(1)), newTemp)
	if !tr.replacing() {
		t.Errorf("not replacing, the new one made")
	}
	if got := said(tr.stoppedToReplace(fakeCt(old, "p-web-1", "web", 1, stopped(1, 4, 137)))); !reflect.DeepEqual(got, []string{"web-1 exited with code 137"}) {
		t.Errorf("stoppedToReplace: %q", got)
	}
	if tr.replacing() {
		t.Errorf("still replacing, the old one's end told")
	}
	// The look after: the old one gone, the new one renamed and started:
	// followed, and the old one's end not told again.
	look([]string{"+web-1"}, true, db(running(3)), fakeCt(fresh, "p-web-1", "web", 1, running(5)))

	// A replica more is followed once it starts.
	look(nil, true, db(running(3)), fakeCt(fresh, "p-web-1", "web", 1, running(5)), fakeCt("c3", "p-web-2", "web", 2, container.State{Status: container.Created}))
	look([]string{"+web-2"}, true, db(running(3)), fakeCt(fresh, "p-web-1", "web", 1, running(5)), fakeCt("c3", "p-web-2", "web", 2, running(6)))

	// Stopped by hand, as compose restart stops it: its end waits to see
	// whether it starts again.
	web1, web2 := fakeCt(fresh, "p-web-1", "web", 1, running(5)), fakeCt("c3", "p-web-2", "web", 2, running(6))
	byHand := func(st container.State) container.State { st.ManuallyStopped = true; return st }
	look(nil, true, db(byHand(stopped(3, 7, 0))), web1, web2)
	look([]string{"db-1 exited with code 0 (restarting)"}, true, db(container.State{Status: container.Running, StartedAt: at(8), FinishedAt: at(7)}), web1, web2)
	// ... and is told as ended after holdLooks looks if it does not; then
	// it alone keeps the look alive.
	for range holdLooks {
		look(nil, true, db(byHand(stopped(8, 9, 0))), web1, web2)
	}
	look([]string{"db-1 exited with code 0!"}, true, db(byHand(stopped(8, 9, 0))), web1, web2)
	// Up stopping them all waits on none.
	tr.stopping = true
	look([]string{"db-1 exited with code 0!"}, true, db(byHand(stopped(9, 10, 0))), web1, web2)
	tr.stopping = false
	// Started again after its end was told: its new run followed.
	look([]string{"+db-1"}, true, db(running(11)), web1, web2)
	look(nil, true, db(running(11)), web1, web2)
	// Gone while its end waited: told as last seen.
	look(nil, true, db(byHand(stopped(11, 12, 5))), web1, web2)
	look([]string{"db-1 exited with code 5!"}, true, web1, web2)

	// Ends for good, each told once.
	look([]string{"web-1 exited with code 0!"}, true, fakeCt(fresh, "p-web-1", "web", 1, stopped(5, 13, 0)), web2)
	look([]string{"web-2 exited with code 0!"}, false, fakeCt(fresh, "p-web-1", "web", 1, stopped(5, 13, 0)), fakeCt("c3", "p-web-2", "web", 2, stopped(6, 14, 0)))
}

// TestAttachFirstLook: of the containers up has started, one that up
// stopped and started again before it attached is followed from then on,
// its end not told; one that has already ended by itself is.
func TestAttachFirstLook(t *testing.T) {
	since := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	tr := newAttachTracker(since, func(ct *container.Container) string { return strings.TrimPrefix(ct.Name, "p-") })
	restarted := container.State{Status: container.Running, StartedAt: since.Add(2 * time.Second), FinishedAt: since.Add(time.Second)}
	quick := container.State{Status: container.Stopped, StartedAt: since.Add(time.Second), FinishedAt: since.Add(2 * time.Second), ExitCode: 2}
	evs, alive := tr.look([]*container.Container{fakeCt("w1", "p-web-1", "web", 1, restarted), fakeCt("j1", "p-job-1", "job", 1, quick)})
	if got := said(evs); !reflect.DeepEqual(got, []string{"+web-1", "+job-1", "job-1 exited with code 2!"}) || !alive {
		t.Errorf("first look: %q alive %v", got, alive)
	}
	if !evs[0].from.Equal(restarted.FinishedAt) || !evs[1].from.Equal(since.Add(-time.Second)) {
		t.Errorf("followed from %v and %v", evs[0].from, evs[1].from)
	}
}

func TestTempName(t *testing.T) {
	for name, want := range map[string]bool{"0123456789ab_p-web-1": true, "p-web-1": false, "0123456789ab_": false, "0123456789xy_p-web-1": false} {
		if tempName(name) != want {
			t.Errorf("tempName(%q) = %v", name, !want)
		}
	}
}
