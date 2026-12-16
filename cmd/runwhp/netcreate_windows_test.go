//go:build windows

package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"testing"

	dnetwork "github.com/moby/moby/api/types/network"

	"github.com/quasidock/runwhp/internal/network"
)

// The flags are matched to their subnets as Docker's CLI matches them, in
// its words.
func TestIPAMFlags(t *testing.T) {
	for want, f := range map[string]ipamFlags{
		"every ip-range or gateway must have a corresponding subnet":                                          {gateways: []string{"172.29.0.1"}},
		"every ip-range or gateway must have a corresponding subnet ":                                         {subnets: []string{"172.29.0.0/24"}, gateways: []string{"172.29.0.1", "172.29.0.2"}},
		`netip.ParsePrefix("foo"): no '/'`:                                                                    {subnets: []string{"foo"}},
		`invalid argument "foo" for "--gateway" flag: invalid string being converted to IP address: foo`:      {subnets: []string{"172.29.0.0/24"}, gateways: []string{"foo"}},
		`invalid argument "foo" for "--ip-range" flag: invalid string being converted to CIDR: foo`:           {subnets: []string{"172.29.0.0/24"}, ranges: []string{"foo"}},
		`ParseAddr("foo"): unable to parse IP`:                                                                {subnets: []string{"172.29.0.0/24"}, aux: []string{"a=foo"}},
		"multiple overlapping subnet configuration is not supported":                                          {subnets: []string{"172.29.0.0/16", "172.29.1.0/24"}},
		"no matching subnet for gateway 172.30.0.1":                                                           {subnets: []string{"172.29.0.0/24"}, gateways: []string{"172.30.0.1"}},
		"no matching subnet for range 172.30.0.0/28":                                                          {subnets: []string{"172.29.0.0/24"}, ranges: []string{"172.30.0.0/28"}},
		"no matching subnet for aux-address 172.30.0.2":                                                       {subnets: []string{"172.29.0.0/24"}, aux: []string{"a=172.30.0.2"}},
		"no matching subnet for aux-address 172.30.0.3":                                                       {aux: []string{"a=172.30.0.3"}},
		"cannot configure multiple ranges (172.29.0.16/28, 172.29.0.0/28) on the same subnet (172.29.0.0/24)": {subnets: []string{"172.29.0.0/24", "fd00::/64"}, ranges: []string{"172.29.0.0/28", "172.29.0.16/28"}},
	} {
		if _, err := f.consolidate(); err == nil || err.Error() != strings.TrimSpace(want) {
			t.Errorf("%+v: %v, want %q", f, err, strings.TrimSpace(want))
		}
	}
	// An unnamed aux-address is dropped, a name given twice keeps its
	// last; an IPv6 subnet makes a configuration of its own.
	cfgs, err := ipamFlags{
		subnets: []string{"172.29.0.0/24", "fd00::/64"}, ranges: []string{"172.29.0.128/25"}, gateways: []string{"fd00::1", "172.29.0.254"},
		aux: []string{"172.29.0.9", "a=172.29.0.2", "a=172.29.0.3", "b=fd00::2"},
	}.consolidate()
	if got, want := fmt.Sprint(cfgs), "[{172.29.0.0/24 172.29.0.128/25 172.29.0.254 map[a:172.29.0.3]} {fd00::/64 invalid Prefix fd00::1 map[b:fd00::2]}]"; err != nil || got != want {
		t.Errorf("consolidated: %s, %v\nwant %s", got, err, want)
	}

	// IPv6 configurations are dropped, as Docker drops them from a network
	// made without IPv6; a bridge takes one IPv4 one.
	var o network.CreateOptions
	if err := ipamOptions(&dnetwork.IPAM{Config: cfgs, Options: map[string]string{"k": "v"}}, &o); err != nil ||
		o.Subnet.String() != "172.29.0.0/24" || o.IPRange.String() != "172.29.0.128/25" || o.Gateway.String() != "172.29.0.254" ||
		fmt.Sprint(o.Aux) != "map[a:172.29.0.3]" || o.IPAMOptions["k"] != "v" {
		t.Errorf("options %+v, %v", o, err)
	}
	o = network.CreateOptions{}
	if err := ipamOptions(&dnetwork.IPAM{Config: cfgs[1:]}, &o); err != nil || o.Subnet.IsValid() || o.Gateway.IsValid() || o.Aux != nil {
		t.Errorf("IPv6 alone: %+v, %v", o, err)
	}
	// With IPv6, each family has its configuration; IPv6's given first is
	// listed first. With NoIPv4, IPv4's is dropped.
	o = network.CreateOptions{IPv6: true}
	if err := ipamOptions(&dnetwork.IPAM{Config: cfgs}, &o); err != nil || o.Subnet.String() != "172.29.0.0/24" ||
		o.Subnet6.String() != "fd00::/64" || o.Gateway6.String() != "fd00::1" || o.IPRange6.IsValid() || o.IPv6First ||
		fmt.Sprint(o.Aux) != "map[a:172.29.0.3 b:fd00::2]" {
		t.Errorf("dual-stack: %+v, %v", o, err)
	}
	o = network.CreateOptions{IPv6: true}
	if err := ipamOptions(&dnetwork.IPAM{Config: []dnetwork.IPAMConfig{cfgs[1], cfgs[0]}}, &o); err != nil || !o.IPv6First {
		t.Errorf("IPv6 first: %+v, %v", o, err)
	}
	o = network.CreateOptions{IPv6: true, NoIPv4: true}
	if err := ipamOptions(&dnetwork.IPAM{Config: cfgs}, &o); err != nil || o.Subnet.IsValid() || o.Subnet6.String() != "fd00::/64" || !o.IPv6First {
		t.Errorf("IPv6-only: %+v, %v", o, err)
	}
	two6 := []dnetwork.IPAMConfig{{Subnet: netip.MustParsePrefix("fd00::/64")}, {Subnet: netip.MustParsePrefix("fd01::/64")}}
	if err := ipamOptions(&dnetwork.IPAM{Config: two6}, &network.CreateOptions{IPv6: true}); err == nil || err.Error() != "bridge driver doesn't support multiple subnets" {
		t.Errorf("two IPv6 subnets: %v", err)
	}
	if err := ipamOptions(&dnetwork.IPAM{Config: two6}, &network.CreateOptions{}); err != nil {
		t.Errorf("two IPv6 subnets dropped: %v", err)
	}
	two := []dnetwork.IPAMConfig{{Subnet: netip.MustParsePrefix("172.29.0.0/24")}, {Subnet: netip.MustParsePrefix("172.30.0.0/24")}}
	if err := ipamOptions(&dnetwork.IPAM{Config: two}, &network.CreateOptions{}); err == nil || err.Error() != "bridge driver doesn't support multiple subnets" {
		t.Errorf("two subnets: %v", err)
	}
	if err := ipamOptions(&dnetwork.IPAM{Driver: "dhcp"}, &o); err == nil || err.Error() != `plugin "dhcp" not found` {
		t.Errorf("another driver: %v", err)
	}
	if m := optionMap([]string{"a=1", "b", "a=2", "c=x=y"}); fmt.Sprint(m) != "map[a:2 b: c:x=y]" || optionMap(nil) != nil {
		t.Errorf("options %v", m)
	}
}

// network create takes the options, and inspect shows them as Docker's
// does.
func TestNetworkCreateOptions(t *testing.T) {
	root := t.TempDir()
	store := network.Open(root)
	store.HostPrefixes = func() []netip.Prefix { return nil }
	create := func(args ...string) (string, int) {
		fs := flag.NewFlagSet("network create", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var out bytes.Buffer
		code := networkCreate(store, fs, args, &out)
		return strings.TrimSpace(out.String()), code
	}
	id, code := create("--subnet", "172.29.0.0/24", "--gateway", "172.29.0.254", "--ip-range", "172.29.0.128/25",
		"--aux-address", "r=172.29.0.130", "--internal", "-o", "com.docker.network.driver.mtu=1400", "--opt", "x=y",
		"--ipam-driver", "default", "--ipam-opt", "k=v", "--label", "l=1", "inside")
	if code != 0 {
		t.Fatalf("create: %d", code)
	}
	n, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	j := inspectNetwork(root, store, n)
	if got, want := fmt.Sprintf("%+v %v %v %v", j.IPAM, j.Internal, j.Options, j.Labels["l"]),
		"{Driver:default Options:map[k:v] Config:[{Subnet:172.29.0.0/24 IPRange:172.29.0.128/25 Gateway:172.29.0.254 AuxiliaryAddresses:map[r:172.29.0.130]}]} true map[com.docker.network.driver.mtu:1400 x:y] 1"; got != want {
		t.Errorf("inspect:\n%s\nwant\n%s", got, want)
	}
	// Kept: the subnet's own, broadcast, gateway and auxiliary addresses;
	// the range's 128 less its broadcast, gateway and auxiliary address.
	if s := j.Status.IPAM.Subnets["172.29.0.0/24"]; s.IPsInUse != 4 || s.DynamicIPsAvailable != 125 {
		t.Errorf("status %+v", s)
	}

	for _, args := range [][]string{
		{"--ipv4=false", "x4"}, {"--scope", "swarm", "xs"}, {"--config-from", "inside", "xc"}, {"-d", "overlay", "xo"},
		{"--ipam-driver", "dhcp", "xd"}, {"--gateway", "172.28.0.1", "xg"}, {"-o", "com.docker.network.driver.mtu=60", "xm"},
		{"--subnet", "172.29.0.0/25", "xp"},
	} {
		if _, code := create(args...); code != 1 {
			t.Errorf("%q: %d, want 1", args, code)
		}
	}
	if _, err := store.CreateWith("again", network.CreateOptions{Subnet: netip.MustParsePrefix("172.29.0.0/16")}); err == nil || !strings.Contains(err.Error(), "Pool overlaps") {
		t.Errorf("overlap: %v", err)
	}

	// --ipv6: both families, IPv6's given first listed first; an IPv6
	// subnet chosen if not given; --ipv4=false IPv6 alone.
	id, code = create("--ipv6", "--subnet", "fd51:7::/64", "--subnet", "172.30.0.0/24", "--aux-address", "s=fd51:7::5", "dual")
	if code != 0 {
		t.Fatalf("create --ipv6: %d", code)
	}
	if n, err = store.Get(id); err != nil {
		t.Fatal(err)
	}
	j = inspectNetwork(root, store, n)
	if got, want := fmt.Sprintf("%v %v %+v", j.EnableIPv4, j.EnableIPv6, j.IPAM.Config),
		"true true [{Subnet:fd51:7::/64 IPRange: Gateway:fd51:7::1 AuxiliaryAddresses:map[s:fd51:7::5]} {Subnet:172.30.0.0/24 IPRange: Gateway:172.30.0.1 AuxiliaryAddresses:map[]}]"; got != want {
		t.Errorf("inspect --ipv6:\n%s\nwant\n%s", got, want)
	}
	if s := j.Status.IPAM.Subnets["fd51:7::/64"]; s.IPsInUse != 3 || s.DynamicIPsAvailable != ^uint64(0)-2 {
		t.Errorf("IPv6 status %+v", s)
	}
	id, code = create("--ipv6", "--ipv4=false", "six")
	if code != 0 {
		t.Fatalf("create --ipv4=false: %d", code)
	}
	if n, err = store.Get(id); err != nil {
		t.Fatal(err)
	}
	j = inspectNetwork(root, store, n)
	if len(j.IPAM.Config) != 1 || !strings.HasPrefix(j.IPAM.Config[0].Subnet, "fd") || !strings.HasSuffix(j.IPAM.Config[0].Gateway, "::1") ||
		j.EnableIPv4 || !j.EnableIPv6 || len(j.Status.IPAM.Subnets) != 1 {
		t.Errorf("IPv6-only: %+v %+v", j, j.Status)
	}
}
