package main

import (
	"net/http"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	dnetwork "github.com/moby/moby/api/types/network"

	"github.com/quasidock/runwhp/internal/network"
)

func TestParseLink(t *testing.T) {
	for in, want := range map[string]string{
		"db":             "db:db",
		"db:dbal":        "db:dbal",
		"/db:dbal":       "db:dbal",
		"/db:/app/dbal":  "db:dbal", // Docker's older inspect form
		"i54proj-db-1:d": "i54proj-db-1:d",
	} {
		if got, err := parseLink(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"":      "empty string specified for links",
		"a:b:c": "bad format for links: a:b:c",
		":x":    "bad format for links: :x",
		"x:":    "bad format for links: x:",
	} {
		if _, err := parseLink(in); err == nil || err.Error() != want {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

// --link goes with the first network, and link= with its own; runwhp's
// default network refuses links, none ignores them, and the host's and
// another container's network refuse them in Docker's words.
func TestNetworkLinks(t *testing.T) {
	root := t.TempDir()
	st := network.Open(root)
	st.HostPrefixes = func() []netip.Prefix { return nil }
	if _, err := st.Create("front"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("back"); err != nil {
		t.Fatal(err)
	}
	n, err := parseNetworkFlags(root, networkFlags{modes: []string{"front", "name=back,link=cache:c"}, links: []string{"db:dbal", "db:dbal", "web"}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, a := range n.networks {
		got[a.Name] = a.Links
	}
	if want := map[string][]string{"front": {"db:dbal", "web:web"}, "back": {"cache:c"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("links %v, want %v", got, want)
	}
	for _, c := range []struct {
		f    networkFlags
		want string
	}{
		{networkFlags{links: []string{"db"}}, errDefaultNetworkLinks.Error()},
		{networkFlags{modes: []string{"bridge"}, links: []string{"db"}}, errDefaultNetworkLinks.Error()},
		{networkFlags{modes: []string{"host"}, links: []string{"db"}}, "conflicting options: host type networking can't be used with links. This would result in undefined behavior"},
		{networkFlags{modes: []string{"container:x"}, links: []string{"db"}}, "conflicting options: container type network can't be used with links. This would result in undefined behavior"},
		{networkFlags{modes: []string{"front"}, links: []string{"a:b:c"}}, "bad format for links: a:b:c"},
	} {
		if _, err := parseNetworkFlags(root, c.f); err == nil || err.Error() != c.want {
			t.Errorf("%+v: %v, want %q", c.f, err, c.want)
		}
	}
	if n, err := parseNetworkFlags(root, networkFlags{modes: []string{"none"}, links: []string{"db"}}); err != nil || n.enabled || n.networks != nil {
		t.Errorf("none: %+v, %v", n, err)
	}
}

// The API takes HostConfig.Links for the mode's network, as Docker's
// daemon does, and each endpoint's own; Docker Compose sends both.
func TestSpecFromCreateLinks(t *testing.T) {
	req := createRun(t)
	req.HostConfig.NetworkMode = "app"
	req.HostConfig.Links = []string{"p-db-1:db", "/old:/me/legacy"}
	req.NetworkingConfig = &dnetwork.NetworkingConfig{EndpointsConfig: map[string]*dnetwork.EndpointSettings{
		"app":   {Links: []string{"p-db-1:db"}},
		"other": {Links: []string{"x:y"}},
	}}
	s, _, err := specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, w := range s.network.attach {
		got[w.name] = w.links
	}
	if want := map[string][]string{"app": {"p-db-1:db", "old:legacy"}, "other": {"x:y"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("links %v, want %v", got, want)
	}
	// On the default network, through planNetwork.
	req = createRun(t)
	req.HostConfig.Links = []string{"db"}
	s, _, err = specFromCreate(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := planNetwork(t.TempDir(), s.network); err == nil || err.Error() != errDefaultNetworkLinks.Error() {
		t.Errorf("default network: %v", err)
	}
}

func TestRemoveLinkError(t *testing.T) {
	err := removeLinkError("i54app")
	if err == nil || err.Error() != "Conflict, cannot remove the default link name of the container" || httpStatus(err) != http.StatusConflict {
		t.Errorf("%v", err)
	}
	if err := removeLinkError("i54app/dbal"); err == nil || !strings.Contains(err.Error(), "No such container: i54app/dbal") {
		t.Errorf("%v", err)
	}
}
