//go:build windows

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	dnetwork "github.com/moby/moby/api/types/network"

	"github.com/quasidock/runwhp/internal/network"
)

// ipamFlags are network create's address flags, as given.
type ipamFlags struct {
	subnets, ranges, gateways, aux []string
}

// consolidate matches the flags' ranges, gateways and auxiliary addresses
// to the subnets that hold them, as Docker's CLI does, in its words: each
// subnet makes one configuration. An auxiliary address not given as
// name=address is dropped, and a name given twice keeps its last address,
// as with Docker's CLI.
func (f ipamFlags) consolidate() ([]dnetwork.IPAMConfig, error) {
	if len(f.subnets) < len(f.ranges) || len(f.subnets) < len(f.gateways) {
		return nil, errors.New("every ip-range or gateway must have a corresponding subnet")
	}
	var cfgs []dnetwork.IPAMConfig
	for _, s := range f.subnets {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, err
		}
		for _, c := range cfgs {
			if c.Subnet.Overlaps(p) {
				return nil, errors.New("multiple overlapping subnet configuration is not supported")
			}
		}
		cfgs = append(cfgs, dnetwork.IPAMConfig{Subnet: p})
	}
	for _, s := range f.ranges {
		r, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("invalid argument %q for \"--ip-range\" flag: invalid string being converted to CIDR: %s", s, s)
		}
		match := false
		for i := range cfgs {
			c := &cfgs[i]
			if !c.Subnet.Contains(r.Addr()) {
				continue
			}
			if c.IPRange.IsValid() {
				return nil, fmt.Errorf("cannot configure multiple ranges (%s, %s) on the same subnet (%s)", r, c.IPRange, c.Subnet)
			}
			c.IPRange, match = r, true
		}
		if !match {
			return nil, fmt.Errorf("no matching subnet for range %s", r)
		}
	}
	for _, s := range f.gateways {
		g, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("invalid argument %q for \"--gateway\" flag: invalid string being converted to IP address: %s", s, s)
		}
		match := false
		for i := range cfgs {
			c := &cfgs[i]
			if !c.Subnet.Contains(g) {
				continue
			}
			if c.Gateway.IsValid() {
				return nil, fmt.Errorf("cannot configure multiple gateways (%s, %s) for the same subnet (%s)", g, c.Gateway, c.Subnet)
			}
			c.Gateway, match = g, true
		}
		if !match {
			return nil, fmt.Errorf("no matching subnet for gateway %s", g)
		}
	}
	aux := map[string]netip.Addr{}
	var names []string
	for _, kv := range f.aux {
		name, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		a, err := netip.ParseAddr(v)
		if err != nil {
			return nil, err
		}
		if _, seen := aux[name]; !seen {
			names = append(names, name)
		}
		aux[name] = a
	}
	for _, name := range names {
		a := aux[name]
		match := false
		for i := range cfgs {
			c := &cfgs[i]
			if !c.Subnet.Contains(a) {
				continue
			}
			if c.AuxAddress == nil {
				c.AuxAddress = map[string]netip.Addr{}
			}
			c.AuxAddress[name], match = a, true
		}
		if !match {
			return nil, fmt.Errorf("no matching subnet for aux-address %s", a)
		}
	}
	return cfgs, nil
}

// ipamOptions sets o's addresses from a network's IPAM configurations, as
// network create's flags, the Engine API or a compose file give them, once
// o says whether the network has IPv6 and IPv4. A bridge takes one
// configuration of each family at most; one of a family the network will
// not have is dropped, as Docker drops it.
func ipamOptions(ipam *dnetwork.IPAM, o *network.CreateOptions) error {
	if ipam == nil {
		return nil
	}
	if ipam.Driver != "" && ipam.Driver != "default" {
		return fmt.Errorf("plugin %q not found", ipam.Driver)
	}
	if len(ipam.Options) > 0 {
		o.IPAMOptions = ipam.Options
	}
	var v4, v6 []dnetwork.IPAMConfig
	for _, c := range ipam.Config {
		switch {
		case configIs4(c) && !o.NoIPv4:
			v4 = append(v4, c)
		case !configIs4(c) && o.IPv6:
			if len(v4) == 0 {
				o.IPv6First = true
			}
			v6 = append(v6, c)
		}
	}
	if len(v4) > 1 || len(v6) > 1 {
		return errors.New("bridge driver doesn't support multiple subnets")
	}
	if len(v6) == 0 {
		o.IPv6First = false
	}
	aux := func(c dnetwork.IPAMConfig) {
		for k, a := range c.AuxAddress {
			if o.Aux == nil {
				o.Aux = map[string]netip.Addr{}
			}
			o.Aux[k] = a.Unmap()
		}
	}
	if len(v4) == 1 {
		c := v4[0]
		o.Subnet, o.IPRange, o.Gateway = c.Subnet, c.IPRange, c.Gateway.Unmap()
		aux(c)
	}
	if len(v6) == 1 {
		c := v6[0]
		o.Subnet6, o.IPRange6, o.Gateway6 = c.Subnet, c.IPRange, c.Gateway
		aux(c)
	}
	return nil
}

// configIs4 reports whether an IPAM configuration is IPv4's: its subnet's
// family, or, with none, its gateway's or range's.
func configIs4(c dnetwork.IPAMConfig) bool {
	switch {
	case c.Subnet.IsValid():
		return c.Subnet.Addr().Unmap().Is4()
	case c.Gateway.IsValid():
		return c.Gateway.Unmap().Is4()
	case c.IPRange.IsValid():
		return c.IPRange.Addr().Unmap().Is4()
	}
	for _, a := range c.AuxAddress {
		return a.Unmap().Is4()
	}
	return true
}
