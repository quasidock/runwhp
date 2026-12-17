//go:build windows

package main

import (
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/container"
)

// Connecting a container to runwhp's default network leaves one that is
// not running as it is, whatever network it is on; a running one is
// refused, in Docker's words if it is on it.
func TestConnectDefault(t *testing.T) {
	id := strings.Repeat("c", 64)
	onDefault := &container.Config{ID: id, Network: true, NetworkMode: "user"}
	onUser := &container.Config{ID: id, Network: true, NetworkMode: "back", Networks: []container.Attachment{{Network: "b", Name: "back"}}}
	for _, tt := range []struct {
		cfg    *container.Config
		status container.Status
		name   string
		want   string // "" for none
	}{
		{onDefault, container.Created, "web", ""},
		{onDefault, container.Stopped, "web", ""},
		{onUser, container.Created, "web", ""},
		{onUser, container.Restarting, "web", ""},
		{onDefault, container.Running, "web", "endpoint with name web already exists in network bridge"},
		{onDefault, container.Running, "", "endpoint with name cccccccccccc already exists in network bridge"},
		{onUser, container.Running, "web", "runwhp cannot connect a running container to its default network"},
		{&container.Config{ID: id}, container.Created, "web", "private (none) mode"},
		{&container.Config{ID: id, NetworkMode: container.NetworkContainerPrefix + id}, container.Created, "web", container.ErrSharedNetwork.Error()},
		{&container.Config{ID: id, NetworkMode: container.NetworkHost, Network: true}, container.Created, "web", container.ErrSharedNetwork.Error()},
	} {
		c := &container.Container{ID: id, Name: tt.name, Config: tt.cfg, State: container.State{Status: tt.status}}
		err := connectDefault(c)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s %s %q: %v, want %q", tt.cfg.Mode(), tt.status, tt.name, err, tt.want)
		}
	}
}
