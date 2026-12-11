//go:build windows && compose

package main

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
)

// service is a service of alpine named name, in the network mode given.
func service(name, mode string) types.ServiceConfig {
	var s types.ServiceConfig
	s.Name, s.Image, s.NetworkMode = name, "alpine:3.20", mode
	return s
}

// TestSharedNetwork resolves network_mode service:NAME as Docker Compose
// does as it makes a container: to NAME's first container, of the lowest
// number, not a one-off's; and hashes the service with it, so that a
// container made again under it makes its members again.
func TestSharedNetwork(t *testing.T) {
	store := container.Open(t.TempDir())
	make := func(service string, number int, oneoff bool) *container.Container {
		t.Helper()
		l := map[string]string{compose.LabelProject: "p", compose.LabelService: service, compose.LabelOneoff: "False"}
		if oneoff {
			l[compose.LabelOneoff] = "True"
		} else {
			l[compose.LabelNumber] = strconv.Itoa(number)
		}
		cfg := &container.Config{Version: container.ConfigVersion, ID: container.NewID(), Created: time.Now().UTC(),
			Image: "alpine:3.20", Args: []string{"true"}, Labels: l}
		rec, err := store.Create(cfg, "")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	make("web", 2, false)
	make("web", 0, true)
	web1 := make("web", 1, false)
	c := &composeCtx{store: store, name: "p"}

	side := service("side", "service:web")
	got, err := c.sharedNetwork(side)
	if err != nil || got.NetworkMode != "container:"+web1.ID {
		t.Fatalf("service:web: %q, %v; want container:%s", got.NetworkMode, err, web1.ID)
	}
	var spec runSpec
	withSharedNetwork(&spec, got)
	if len(spec.network.attach) != 1 || spec.network.attach[0].name != "container:"+web1.ID {
		t.Errorf("spec's network: %+v", spec.network.attach)
	}
	before := compose.ConfigHash(got)
	if _, err := deleteContainer(store, web1.ID, true, false); err != nil {
		t.Fatal(err)
	}
	again := make("web", 1, false)
	if got, err := c.sharedNetwork(side); err != nil || got.NetworkMode != "container:"+again.ID || compose.ConfigHash(got) == before {
		t.Errorf("web-1 made again: %q, %v, the hash changed: %t", got.NetworkMode, err, compose.ConfigHash(got) != before)
	}

	if _, err := c.sharedNetwork(service("side", "service:db")); err == nil ||
		err.Error() != "cannot share network namespace with service db: container missing" {
		t.Errorf("service:db without a container: %v", err)
	}
	for _, mode := range []string{"container:other", "", "none"} {
		s := service("side", mode)
		if got, err := c.sharedNetwork(s); err != nil || compose.ConfigHash(got) != compose.ConfigHash(s) {
			t.Errorf("%q: %q, %v", mode, got.NetworkMode, err)
		}
	}
}

// TestMembersSelection selects what compose starts, stops and restarts with
// a service: its members, and theirs; and for restart, what depends on it
// with restart: true, as Docker Compose's restart selects.
func TestMembersSelection(t *testing.T) {
	side, vpn, app, db := service("side", "service:web"), service("vpn", "service:side"), service("app", ""), service("db", "")
	side.DependsOn = types.DependsOnConfig{"web": {Condition: "service_started", Restart: true}}
	vpn.DependsOn = types.DependsOnConfig{"side": {Condition: "service_started", Restart: true}}
	app.DependsOn = types.DependsOnConfig{"web": {Condition: "service_started", Restart: true}, "db": {Condition: "service_started"}}
	p := &types.Project{Services: types.Services{"web": service("web", ""), "side": side, "vpn": vpn, "app": app, "db": db}}
	for _, c := range []struct {
		got, want []string
	}{
		{membersOf(p, []string{"web"}), []string{"side", "vpn"}},
		{membersOf(p, []string{"db"}), nil},
		{withMembers(p, []string{"web"}), []string{"web", "side", "vpn"}},
		{withMembers(p, nil), nil},
		{restartSelection(p, []string{"web"}), []string{"web", "app", "side", "vpn"}},
		{restartSelection(p, []string{"db"}), []string{"db"}},
		{membersOf(nil, []string{"web"}), nil},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}
