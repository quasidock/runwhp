//go:build windows && compose

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strconv"

	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/network"
)

// specOf turns the container compose makes for a service into the spec
// run would make of the same flags, with the same checks.
func specOf(c compose.Container, labels map[string]string) (runSpec, error) {
	s := runSpec{
		via:   "compose",
		image: c.Image, command: c.Command, entrypoint: c.Entrypoint, entrypointSet: c.EntrypointSet,
		env: c.Env, workdir: c.WorkingDir, user: c.User, hostname: c.Hostname, domainname: c.Domainname, interactive: c.StdinOpen, tty: c.TTY,
		labels:    withLabels(c.Labels, labels),
		lookupEnv: os.LookupEnv,
	}
	var err error
	if s.platform, err = parsePlatform(c.Platform); err != nil {
		return s, err
	}
	memory := ""
	if c.Memory > 0 {
		memory = strconv.FormatInt(c.Memory, 10)
	}
	if s.memory, err = parseMemory(memory); err != nil {
		return s, err
	}
	s.memoryDefault = memory == ""
	if s.nanoCPUs, err = cpuTime(c.NanoCPUs, c.CPUQuota, c.CPUPeriod, numCPU()); err != nil {
		return s, err
	}
	s.pidsLimit = max(c.PidsLimit, 0)
	if s.network, err = networkOf(c); err != nil {
		return s, err
	}
	s.cpusetCpus = c.Cpuset
	if err := checkCPUSet(s.cpusetCpus, "", s.network.sharesNetwork()); err != nil {
		return s, err
	}
	for _, m := range c.Mounts {
		ms, err := mountOf(m)
		if err != nil {
			return s, err
		}
		s.mounts = append(s.mounts, ms)
	}
	for _, v := range c.VolumesFrom {
		if _, _, err := parseVolumesFrom(v); err != nil {
			return s, fmt.Errorf("volumes_from %s: %w", v, err)
		}
	}
	s.volumesFrom = c.VolumesFrom
	var storage []string
	if c.StorageSize != "" {
		storage = []string{"size=" + c.StorageSize}
	}
	if s.storageSize, err = parseStorageOpts(storage); err != nil {
		return s, err
	}
	if s.logs, err = parseLogOptions(c.LogDriver, c.LogOpts); err != nil {
		return s, err
	}
	if s.restart, err = container.ParseRestartPolicy(c.Restart); err != nil {
		return s, err
	}
	if s.stopSignal, err = parseStopSignal(c.StopSignal); err != nil {
		return s, err
	}
	s.stopTimeout = c.StopTimeout
	s.privileged, s.groupAdd = c.Privileged, c.GroupAdd
	if err = s.confine(c.CapAdd, c.CapDrop, c.SecurityOpt, c.DeviceCgroupRules); err != nil {
		return s, err
	}
	if err = checkSysctls(c.Sysctls); err != nil {
		return s, err
	}
	s.readOnly, s.shmSize, s.sysctls = c.ReadOnly, c.ShmSize, c.Sysctls
	s.init = c.Init
	if s.ulimits, err = container.ParseUlimits(c.Ulimits); err != nil {
		return s, err
	}
	if h := c.Health; h != nil {
		s.health = healthOverrides{test: h.Test, interval: h.Interval, timeout: h.Timeout, startPeriod: h.StartPeriod,
			startInterval: h.StartInterval, retries: h.Retries, disable: h.Disable}
		if err := s.health.check(); err != nil {
			return s, err
		}
	}
	return s, nil
}

// networkOf is what a compose container asks of the network.
func networkOf(c compose.Container) (networkRequest, error) {
	var r networkRequest
	switch {
	case c.NoNetwork:
		r.attach = []networkWant{{name: network.None}}
	case c.SharedNetwork != "":
		// service:NAME is the container's to resolve as it is made, by
		// withSharedNetwork.
		r.attach = []networkWant{{name: c.SharedNetwork}}
	case c.HostNetwork:
		r.attach = []networkWant{{name: network.Host}}
	case c.DefaultNetwork:
		if c.MacAddress != "" {
			mac, err := parseMACAddress(c.MacAddress)
			if err != nil {
				return r, fmt.Errorf("mac_address: %w", err)
			}
			r.attach = []networkWant{{name: network.User, mac: mac}}
		}
	default:
		for _, a := range c.Networks {
			w := networkWant{name: a.Name, ip: a.IPv4, ip6: a.IPv6, aliases: a.Aliases, links: a.Links}
			if a.MAC != "" {
				var err error
				if w.mac, err = parseMACAddress(a.MAC); err != nil {
					return r, fmt.Errorf("network %s: mac_address: %w", a.Name, err)
				}
			}
			r.attach = append(r.attach, w)
		}
	}
	for _, p := range c.Ports {
		var ip netip.Addr // left out: planNetwork's addresses
		var err error
		if p.HostIP != "" {
			if ip, err = netip.ParseAddr(p.HostIP); err != nil {
				return r, fmt.Errorf("port %d: %q is not an IP address", p.Target, p.HostIP)
			}
		}
		proto, err := netstack.ParseProto(p.Protocol)
		if err != nil {
			return r, fmt.Errorf("port %d: %v", p.Target, err)
		}
		r.publish = append(r.publish, netstack.Port{Host: netip.AddrPortFrom(ip, p.HostPort), Guest: p.Target, Proto: proto})
	}
	for _, e := range c.Expose {
		ps, err := parseExpose(e)
		if err != nil {
			return r, err
		}
		r.expose = append(r.expose, ps...)
	}
	for _, h := range c.ExtraHosts {
		line, gateway, err := netstack.HostsLine(h)
		if err != nil {
			return r, err
		}
		r.hosts = append(r.hosts, line)
		r.hostGateway = r.hostGateway || gateway
	}
	var err error
	r.dns, err = parseDNS(c.DNS, c.DNSSearch, c.DNSOptions)
	return r, err
}

// mountOf is a compose mount as run's flags would give it.
func mountOf(m compose.Mount) (mountSpec, error) {
	if m.Kind == compose.MountTmpfs {
		s := m.Target
		if m.Options != "" {
			s += ":" + m.Options
		}
		return parseTmpfs(s)
	}
	target, err := bindTarget(m.Source, m.Target)
	if err != nil {
		return mountSpec{}, err
	}
	switch m.Kind {
	case compose.MountBind:
		if pipe, ok := socketSource(m.Source); ok {
			return mountSpec{kind: guestspec.MountSocket, source: m.Source, pipe: pipe, target: target, readOnly: m.ReadOnly}, nil
		}
		if kind, guest, ok := guestSource(m.Source); ok {
			return mountSpec{kind: kind, source: guest, target: target, readOnly: m.ReadOnly || kind == guestspec.MountModules}, nil
		}
		return mountSpec{kind: guestspec.MountBind, source: m.Source, target: target, readOnly: m.ReadOnly, create: m.Create, delegated: m.Delegated}, nil
	case compose.MountVolume:
		return mountSpec{kind: guestspec.MountVolume, source: m.Source, target: target, readOnly: m.ReadOnly, noCopy: m.NoCopy}, nil
	}
	return mountSpec{}, fmt.Errorf("%s: mounts of kind %s are not supported", m.Target, m.Kind)
}

// buildRequestOf turns a service's build into build's request, fetching
// remote contexts into the store at root. The function it returns removes
// what was fetched.
func buildRequestOf(ctx context.Context, root string, b *compose.Build, noCache, pull bool) (_ buildRequest, done func(), err error) {
	var closers []func()
	closeAll := func() {
		for _, c := range closers {
			c()
		}
	}
	defer func() {
		if err != nil {
			closeAll() // done is nil by then
		}
	}()
	if b.PlatformErr != "" {
		return buildRequest{}, nil, errors.New(b.PlatformErr)
	}
	plat, err := buildPlatform(b.Platforms...)
	if err != nil {
		return buildRequest{}, nil, err
	}
	opts := build.Options{Target: b.Target, NoCache: b.NoCache || noCache, NoNetwork: b.NoNetwork, HostNetwork: b.HostNetwork,
		AllowNetworkHost: b.AllowNetworkHost, Hosts: b.Hosts, Platform: plat,
		BuildArgs: b.Args, Labels: b.Labels, Secrets: map[string]build.Secret{}}
	if opts.Labels == nil {
		opts.Labels = map[string]string{}
	}
	var data []byte
	if b.Inline != "" {
		data = []byte(b.Inline)
	}
	if build.IsRemote(b.Context) {
		closeRemote, err := openRemoteContext(ctx, &opts, root, b.Context, b.Dockerfile, data)
		if err != nil {
			return buildRequest{}, nil, err
		}
		closers = append(closers, closeRemote)
	} else {
		if _, err := os.Stat(b.Context); err != nil {
			return buildRequest{}, nil, fmt.Errorf("build context %s: %w", b.Context, err)
		}
		if err := openBuildContext(&opts, b.Context, b.Dockerfile, data); err != nil {
			return buildRequest{}, nil, err
		}
	}
	for id, path := range b.Secrets {
		opts.Secrets[id] = build.Secret{Path: path}
	}
	var contexts []string
	for _, name := range slices.Sorted(maps.Keys(b.Contexts)) {
		contexts = append(contexts, name+"="+b.Contexts[name])
	}
	var closeContexts func()
	if opts.Contexts, closeContexts, err = parseBuildContexts(ctx, contexts, fetchOptions(root, &opts)); err != nil {
		return buildRequest{}, nil, err
	}
	closers = append(closers, closeContexts)
	var refs []string
	for _, t := range b.Tags {
		n, err := image.Normalize(t)
		if err != nil {
			return buildRequest{}, nil, fmt.Errorf("image name %q: %w", t, err)
		}
		refs = append(refs, n)
	}
	mem, err := parseMemory("")
	if err != nil {
		return buildRequest{}, nil, err
	}
	ncpu, err := parseCPUs("", numCPU())
	if err != nil {
		return buildRequest{}, nil, err
	}
	from, to, err := cacheSpecs(b.CacheFrom, b.CacheTo, b.Dir)
	if err != nil {
		return buildRequest{}, nil, err
	}
	return buildRequest{opts: opts, refs: refs, pull: b.Pull || pull, memory: mem, cpus: ncpu, cacheFrom: from, cacheTo: to}, closeAll, nil
}
