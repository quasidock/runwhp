package container

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNetworkMode(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want string
	}{
		{Config{Network: true}, "user"}, // made before iteration 18
		{Config{}, "none"},
		{Config{Network: true, NetworkMode: "user"}, "user"},
		{Config{Network: true, Networks: []Attachment{{Name: "b"}, {Name: "c"}}, NetworkMode: "c"}, "c"},
		{Config{Networks: []Attachment{{Name: "b"}}}, "b"},
		{Config{NetworkMode: "gone"}, "gone"}, // off its last network
	} {
		if got := c.cfg.Mode(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.cfg, got, c.want)
		}
	}
	// An old configuration reads as it did.
	var old Config
	json.Unmarshal([]byte(`{"version":1,"id":"x","network":true,"hostname":"h"}`), &old)
	if old.Mode() != "user" || old.Networks != nil {
		t.Errorf("old config: %+v", old)
	}
}

func TestConnectDisconnect(t *testing.T) {
	id := strings.Repeat("a", 64)
	cfg := &Config{ID: id, Network: true, NetworkMode: "front", Networks: []Attachment{{Network: "f", Name: "front"}}}
	c, err := cfg.Connect(Attachment{Network: "b", Name: "back", Aliases: []string{"db"}})
	if err != nil || len(c.Networks) != 2 || c.Networks[0].Name != "back" || c.NetworkMode != "front" || !c.Network {
		t.Fatalf("connect: %+v %v", c, err)
	}
	if len(cfg.Networks) != 1 {
		t.Error("Connect changed the original")
	}
	if _, err := c.Connect(Attachment{Network: "b", Name: "back"}); err == nil || err.Error() != "endpoint with name aaaaaaaaaaaa already exists in network back" {
		t.Errorf("twice: %v", err)
	}
	d, err := c.Disconnect("f", "front")
	if err != nil || len(d.Networks) != 1 || d.Networks[0].Name != "back" || !d.Network {
		t.Fatalf("disconnect: %+v %v", d, err)
	}
	if _, err := d.Disconnect("f", "front"); err == nil || err.Error() != "container "+id+" is not connected to network front" {
		t.Errorf("not connected: %v", err)
	}
	e, err := d.Disconnect("b", "back")
	if err != nil || e.Network || len(e.Networks) != 0 || e.Mode() != "front" {
		t.Errorf("off the last: %+v %v", e, err)
	}
	if _, err := (&Config{ID: id}).Connect(Attachment{Network: "b", Name: "back"}); err == nil || !strings.Contains(err.Error(), "private (none) mode") {
		t.Errorf("none: %v", err)
	}
	// One on the default network moves to the one it joins.
	def := &Config{ID: id, Network: true, NetworkMode: "user", Hostname: "h"}
	m, err := def.Connect(Attachment{Network: "b", Name: "back", Aliases: []string{"db"}})
	if err != nil || m.Mode() != "back" || m.NetworkMode != "back" || !m.Network || len(m.Networks) != 1 || m.Networks[0].Aliases[0] != "db" || m.Hostname != "h" {
		t.Errorf("default network: %+v %v", m, err)
	}
	if def.Mode() != "user" || def.Networks != nil {
		t.Error("Connect changed the original")
	}
	// One that shares another's network is refused in Docker's words, and
	// is on no network to leave.
	shared := &Config{ID: id, NetworkMode: NetworkContainerPrefix + strings.Repeat("b", 64)}
	if _, err := shared.Connect(Attachment{Network: "b", Name: "back"}); err != ErrSharedNetwork {
		t.Errorf("shared: %v", err)
	}
	if _, err := shared.Disconnect("b", "back"); err == nil || err.Error() != "container "+id+" is not connected to network back" {
		t.Errorf("shared, disconnect: %v", err)
	}
	// One on the host's network stays on it, and joins no other.
	host := &Config{ID: id, Network: true, NetworkMode: NetworkHost}
	if !host.HostNetwork() || host.Mode() != "host" || def.HostNetwork() || shared.HostNetwork() {
		t.Errorf("HostNetwork: %v %q", host.HostNetwork(), host.Mode())
	}
	if _, err := host.Connect(Attachment{Network: "b", Name: "back"}); err != ErrSharedNetwork {
		t.Errorf("host: %v", err)
	}
	if _, err := host.Disconnect("h", "host"); err != ErrDisconnectHost {
		t.Errorf("host, disconnect host: %v", err)
	}
	if _, err := host.Disconnect("b", "back"); err == nil || err.Error() != "container "+id+" is not connected to network back" {
		t.Errorf("host, disconnect back: %v", err)
	}
}

func TestNetworkContainer(t *testing.T) {
	a := strings.Repeat("b", 64)
	for _, c := range []struct {
		mode string
		id   string
		ok   bool
	}{
		{"container:" + a, a, true},
		{"user", "", false},
		{"", "", false},
		{"containers", "", false},
	} {
		cfg := Config{NetworkMode: c.mode}
		if id, ok := cfg.NetworkContainer(); id != c.id || ok != c.ok {
			t.Errorf("%q: %q %v", c.mode, id, ok)
		}
	}
	if m := (&Config{NetworkMode: "container:" + a}).Mode(); m != "container:"+a {
		t.Errorf("mode: %q", m)
	}
}
