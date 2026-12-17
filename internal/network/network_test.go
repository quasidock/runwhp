package network

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestPickSubnet(t *testing.T) {
	p := func(s string) netip.Prefix { return netip.MustParsePrefix(s) }
	for _, c := range []struct {
		taken []netip.Prefix
		want  string
	}{
		{nil, "172.18.0.0/16"},
		{[]netip.Prefix{p("10.0.2.0/24")}, "172.18.0.0/16"},
		{[]netip.Prefix{p("172.18.0.0/16"), p("172.19.0.0/16")}, "172.20.0.0/16"},
		// WSL's vEthernet in a /20 of 172.20: that /16 is skipped.
		{[]netip.Prefix{p("172.18.0.0/16"), p("172.19.0.0/16"), p("172.20.48.0/20")}, "172.21.0.0/16"},
		// A host on 172.16.0.0/12 takes every /16.
		{[]netip.Prefix{p("172.16.0.0/12")}, "192.168.0.0/20"},
		{[]netip.Prefix{p("172.16.0.0/12"), p("192.168.2.0/24")}, "192.168.16.0/20"},
	} {
		got, err := pickSubnet(c.taken)
		if err != nil || got.String() != c.want {
			t.Errorf("taken %v: %v %v, want %s", c.taken, got, err, c.want)
		}
	}
	if _, err := pickSubnet([]netip.Prefix{p("172.16.0.0/12"), p("192.168.0.0/16")}); !errors.Is(err, ErrNoSubnet) {
		t.Errorf("all taken: %v", err)
	}
}

func TestPickAddress(t *testing.T) {
	n := &Network{Name: "n", Subnet: netip.MustParsePrefix("172.18.0.0/16"), Gateway: netip.MustParseAddr("172.18.0.1")}
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	used := map[netip.Addr]bool{a("172.18.0.2"): true, a("172.18.0.4"): true}
	if got, err := pickAddress(n, netip.Addr{}, used); err != nil || got != a("172.18.0.3") {
		t.Errorf("lowest free: %v %v", got, err)
	}
	if got, err := pickAddress(n, a("172.18.9.9"), used); err != nil || got != a("172.18.9.9") {
		t.Errorf("asked for: %v %v", got, err)
	}
	for ip, want := range map[string]string{
		"172.18.0.2":     "already in use",
		"172.18.0.1":     "already in use",
		"172.19.0.5":     "no configured subnet contains IP address 172.19.0.5",
		"172.18.0.0":     "already in use",
		"172.18.255.255": "already in use",
	} {
		if _, err := pickAddress(n, a(ip), used); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ip, err, want)
		}
	}
	small := &Network{Name: "s", Subnet: netip.MustParsePrefix("192.168.0.0/30"), Gateway: netip.MustParseAddr("192.168.0.1")}
	if got, err := pickAddress(small, netip.Addr{}, nil); err != nil || got != a("192.168.0.2") {
		t.Errorf("/30: %v %v", got, err)
	}
	if _, err := pickAddress(small, netip.Addr{}, map[netip.Addr]bool{a("192.168.0.2"): true}); err == nil ||
		!strings.Contains(err.Error(), "no available IPv4 addresses on this network's address pools: s (") {
		t.Errorf("a full /30 gave an address: %v", err)
	}
}

// As Docker's default IPAM: addresses come from the range, the gateway
// and auxiliary addresses skipped, and one asked for may lie outside the
// range; a /31 and a /32 have no own or broadcast address.
func TestPickAddressOptions(t *testing.T) {
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	p := func(s string) netip.Prefix { return netip.MustParsePrefix(s) }
	n := &Network{Name: "r", Subnet: p("172.29.0.0/24"), Gateway: a("172.29.0.128"), IPRange: p("172.29.0.128/28"),
		Aux: map[string]netip.Addr{"x": a("172.29.0.129")}}
	if got, err := pickAddress(n, netip.Addr{}, nil); err != nil || got != a("172.29.0.130") {
		t.Errorf("from the range: %v %v", got, err)
	}
	if got, err := pickAddress(n, a("172.29.0.10"), nil); err != nil || got != a("172.29.0.10") {
		t.Errorf("outside the range: %v %v", got, err)
	}
	if _, err := pickAddress(n, a("172.29.0.129"), nil); !errors.Is(err, ErrInUse) {
		t.Errorf("an auxiliary address: %v", err)
	}
	used := map[netip.Addr]bool{}
	for i := 0; i < 13; i++ { // .130 to .142: 16, less the gateway, the auxiliary address and .143
		got, err := pickAddress(n, netip.Addr{}, used)
		if err != nil {
			t.Fatalf("address %d: %v", i, err)
		}
		used[got] = true
	}
	if got, err := pickAddress(n, netip.Addr{}, used); err != nil || got != a("172.29.0.143") {
		t.Errorf("the range's last: %v %v", got, err)
	}
	used[a("172.29.0.143")] = true
	if _, err := pickAddress(n, netip.Addr{}, used); err == nil {
		t.Error("a full range gave an address")
	}
	if n.Reserved() != 4 || n.Dynamic() != 14 || n.Size() != 256 {
		t.Errorf("reserved %d dynamic %d size %d", n.Reserved(), n.Dynamic(), n.Size())
	}

	s31 := &Network{Name: "s31", Subnet: p("172.25.0.0/31"), Gateway: a("172.25.0.0")}
	if got, err := pickAddress(s31, netip.Addr{}, nil); err != nil || got != a("172.25.0.1") {
		t.Errorf("/31: %v %v", got, err)
	}
	s32 := &Network{Name: "s32", Subnet: p("172.25.0.0/32"), Gateway: a("172.25.0.0")}
	if _, err := pickAddress(s32, netip.Addr{}, nil); err == nil {
		t.Error("/32 gave an address")
	}
}

// The options are checked in Docker's words, and the gateway, given or not,
// is Docker's.
func TestCreateOptionsCheck(t *testing.T) {
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	p := func(s string) netip.Prefix { return netip.MustParsePrefix(s) }
	sub := p("172.29.0.0/24")
	for want, o := range map[string]CreateOptions{
		"every ip-range or gateway must have a corresponding subnet":                                                         {Gateway: a("172.29.0.1")},
		"every ip-range or gateway must have a corresponding subnet ":                                                        {IPRange: p("172.29.0.0/28")},
		"no matching subnet for aux-address 172.29.0.2":                                                                      {Aux: map[string]netip.Addr{"a": a("172.29.0.2")}},
		"no matching subnet for gateway 172.30.0.1":                                                                          {Subnet: sub, Gateway: a("172.30.0.1")},
		"no matching subnet for range 172.30.0.0/28":                                                                         {Subnet: sub, IPRange: p("172.30.0.0/28")},
		"no matching subnet for aux-address 172.30.0.2":                                                                      {Subnet: sub, Aux: map[string]netip.Addr{"a": a("172.30.0.2")}},
		"invalid network config:\ninvalid subnet 172.29.1.0/16: it should be 172.29.0.0/16":                                  {Subnet: p("172.29.1.0/16")},
		"invalid network config:\ninvalid ip-range 172.29.0.0/16: CIDR block is bigger than its parent subnet 172.29.0.0/24": {Subnet: sub, IPRange: p("172.29.0.0/16")},
		"failed to allocate gateway (172.29.0.0): Address already in use":                                                    {Subnet: sub, Gateway: a("172.29.0.0")},
		"failed to allocate gateway (172.29.0.255): Address already in use":                                                  {Subnet: sub, Gateway: a("172.29.0.255")},
		"failed to allocate secondary ip address (g:172.29.0.1): Address already in use":                                     {Subnet: sub, Aux: map[string]netip.Addr{"g": a("172.29.0.1")}},
		"invalid subnet: an IPv4 subnet in Subnet, and an IPv6 one in Subnet6":                                               {Subnet: p("fd00::/64")},
		"IPv4 or IPv6 must be enabled":                                                                                       {NoIPv4: true},
		"no matching subnet for gateway fd51:8::1":                                                                           {IPv6: true, Subnet6: p("fd51:7::/64"), Gateway6: a("fd51:8::1")},
		"invalid network config:\ninvalid subnet fd51:7::1/64: it should be fd51:7::/64":                                     {IPv6: true, Subnet6: p("fd51:7::1/64")},
		"no matching subnet for aux-address fd51:a::9":                                                                       {IPv6: true, Aux: map[string]netip.Addr{"a": a("fd51:a::9")}},
		"failed to allocate gateway (fd51:7::): Address already in use":                                                      {IPv6: true, Subnet6: p("fd51:7::/64"), Gateway6: a("fd51:7::")},
		"Cannot read IPv6 setup for bridge: an MTU of 1200 is below the 1280 IPv6 needs":                                     {IPv6: true, Options: map[string]string{OptMTU: "1200"}},
	} {
		want = strings.TrimSpace(want)
		if err := o.check(); err == nil || err.Error() != want {
			t.Errorf("%+v: %v, want %q", o, err, want)
		}
	}
	for _, o := range []CreateOptions{
		{}, {Subnet: sub}, {Subnet: p("172.25.0.0/31")}, {Subnet: p("172.25.0.0/32")},
		{Subnet: sub, Gateway: a("172.29.0.254"), IPRange: p("172.29.0.128/25"), Aux: map[string]netip.Addr{"r": a("172.29.0.2")}},
	} {
		if err := o.check(); err != nil {
			t.Errorf("%+v: %v", o, err)
		}
	}
	for want, n := range map[string]*Network{
		"172.29.0.1":   {Subnet: sub},
		"172.29.0.128": {Subnet: sub, IPRange: p("172.29.0.128/28")},
		"172.29.0.1 ":  {Subnet: sub, IPRange: p("172.29.0.0/30")},
		"172.25.0.0":   {Subnet: p("172.25.0.0/31")},
	} {
		if got := n.firstFree(); got.String() != strings.TrimSpace(want) {
			t.Errorf("gateway of %v %v: %v, want %s", n.Subnet, n.IPRange, got, want)
		}
	}
}

// The driver's options, checked as Docker's bridge driver checks them, and
// what runwhp makes of them.
func TestDriverOptions(t *testing.T) {
	for want, opts := range map[string]map[string]string{
		`failed to parse com.docker.network.driver.mtu value: abc (strconv.Atoi: parsing "abc": invalid syntax)`: {OptMTU: "abc"},
		"invalid argument":  {OptMTU: "60"},
		"invalid argument ": {OptMTU: "70000"},
		"com.docker.network.driver.mtu=65530: runwhp's links carry at most 65520 bytes":                                          {OptMTU: "65530"},
		"failed to parse com.docker.network.bridge.host_binding_ipv4 value: nope (nil ip)":                                       {OptHostBinding: "nope"},
		`failed to parse com.docker.network.bridge.enable_icc value: maybe (strconv.ParseBool: parsing "maybe": invalid syntax)`: {OptICC: "maybe"},
		"com.docker.network.bridge.enable_ip_masquerade=false is not supported":                                                  {optMasquerade: "false"},
		"com.docker.network.bridge.inhibit_ipv4=true is not supported":                                                           {optInhibitIPv4: "true"},
		"com.docker.network.bridge.gateway_mode_ipv4=routed is not supported":                                                    {optGatewayMode: "routed"},
		`com.docker.network.container_iface_prefix="a b": give up to 12 letters`:                                                 {OptIfacePrefix: "a b"},
	} {
		want = strings.TrimSpace(want)
		o := CreateOptions{Options: opts}
		if err := o.check(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%v: %v, want %q", opts, err, want)
		}
	}
	opts := map[string]string{
		OptMTU: "1500", OptHostBinding: "127.0.0.2", OptICC: "false", OptIfacePrefix: "net",
		optMasquerade: "true", optGatewayMode: "nat", optInhibitIPv4: "false",
		"com.docker.network.bridge.name": "br-x", "made.up": "anything",
	}
	o := CreateOptions{Options: opts}
	if err := o.check(); err != nil {
		t.Fatalf("accepted options: %v", err)
	}
	n := &Network{Options: opts}
	if b, ok := n.HostBinding(); n.MTU() != 1500 || !ok || b.String() != "127.0.0.2" || !n.Isolated() || n.IfacePrefix() != "net" {
		t.Errorf("mtu %d, binding %v %v, isolated %v, prefix %q", n.MTU(), b, ok, n.Isolated(), n.IfacePrefix())
	}
	n = &Network{}
	if _, ok := n.HostBinding(); n.MTU() != 65520 || ok || n.Isolated() || n.IfacePrefix() != "eth" {
		t.Errorf("no options: mtu %d, binding %v, isolated %v, prefix %q", n.MTU(), ok, n.Isolated(), n.IfacePrefix())
	}
}

func TestBuiltin(t *testing.T) {
	for _, name := range []string{"user", "bridge", "default"} {
		n := Builtin(name)
		if n == nil || n.Name != "user" || n.Driver != "user" || n.Subnet.String() != "10.0.2.0/24" || !n.IsBuiltin() {
			t.Errorf("%s: %+v", name, n)
		}
	}
	if n := Builtin("none"); n == nil || n.Driver != "null" || n.ID == Builtin("user").ID || len(n.ID) != 64 {
		t.Errorf("none: %+v", n)
	}
	if n := Builtin("host"); n == nil || n.Name != "host" || n.Driver != "host" || !n.IsBuiltin() || n.ID == Builtin("none").ID || n.Subnet.IsValid() {
		t.Errorf("host: %+v", n)
	}
	// Docker's names are case-sensitive: HOST is a network of the user's,
	// which predefinedError refuses to make.
	if Builtin("HOST") != nil || Builtin("mine") != nil {
		t.Error("HOST or mine is built in")
	}
	for _, name := range []string{"bridge", "Host", "none", "DEFAULT", "user"} {
		if err := predefinedError(name); !errors.Is(err, ErrPredefined) || !strings.Contains(err.Error(), "operation is not permitted on predefined "+strings.ToLower(name)+" network") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if predefinedError("mine") != nil {
		t.Error("mine is predefined")
	}
}

func TestLastAddr(t *testing.T) {
	for p, want := range map[string]string{"172.18.0.0/16": "172.18.255.255", "192.168.16.0/20": "192.168.31.255", "10.0.2.0/24": "10.0.2.255"} {
		if got := lastAddr(netip.MustParsePrefix(p)); got.String() != want {
			t.Errorf("%s: %s", p, got)
		}
	}
}
