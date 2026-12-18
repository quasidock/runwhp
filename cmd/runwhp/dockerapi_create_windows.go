//go:build windows

package main

import (
	"fmt"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"

	dcontainer "github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	dnetwork "github.com/moby/moby/api/types/network"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerapi"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/netstack"
	"github.com/quasidock/runwhp/internal/network"
)

// specFromCreate turns a container create request into the spec run
// would make of the same flags, with run's checks. What runwhp cannot do as
// asked is refused, each thing named, before anything is made; what it
// leaves out without changing what the container does is warned of.
func specFromCreate(req dcontainer.CreateRequest) (runSpec, []string, error) {
	var s runSpec
	var warnings []string
	warn := func(format string, a ...any) { warnings = append(warnings, fmt.Sprintf(format, a...)) }
	cfg := req.Config
	if cfg == nil {
		return s, nil, badRequest("config cannot be empty in order to create a container")
	}
	hc := req.HostConfig
	if hc == nil {
		hc = &dcontainer.HostConfig{}
	}
	if cfg.Image == "" {
		return s, nil, badRequest("no image given: Config.Image is empty")
	}
	if err := refuseUnsupported(cfg, hc); err != nil {
		return s, nil, err
	}

	s = runSpec{
		image: cfg.Image, command: cfg.Cmd,
		env: cfg.Env, workdir: cfg.WorkingDir, user: cfg.User, hostname: cfg.Hostname,
		interactive: cfg.OpenStdin, tty: cfg.Tty, rm: hc.AutoRemove,
		labels: cfg.Labels, stopTimeout: cfg.StopTimeout, privileged: hc.Privileged, groupAdd: hc.GroupAdd,
	}
	// A bare KEY in Env is the client's to resolve; one it did not is
	// dropped, as no environment of the client's is here.
	if cfg.Entrypoint != nil {
		s.entrypointSet = true
		if !(len(cfg.Entrypoint) == 1 && cfg.Entrypoint[0] == "") {
			s.entrypoint = cfg.Entrypoint
		}
	}
	var err error
	if s.stopSignal, err = parseStopSignal(cfg.StopSignal); err != nil {
		return s, nil, badRequest("%v", err)
	}
	if err = s.confine(hc.CapAdd, hc.CapDrop, hc.SecurityOpt, hc.DeviceCgroupRules); err != nil {
		return s, nil, badRequest("%v", err)
	}
	// Null means Docker's defaults. The docker CLI sends two empty lists
	// for --security-opt systempaths=unconfined.
	if hc.MaskedPaths != nil {
		s.maskedPaths = hc.MaskedPaths
	}
	if hc.ReadonlyPaths != nil {
		s.readonlyPaths = hc.ReadonlyPaths
	}
	if hc.ShmSize < 0 {
		return s, nil, badRequest("SHM size can not be less than 0")
	}
	if err = checkSysctls(hc.Sysctls); err != nil {
		return s, nil, badRequest("%v", err)
	}
	s.readOnly, s.shmSize, s.sysctls = hc.ReadonlyRootfs, hc.ShmSize, hc.Sysctls
	var ulimits []string
	for _, u := range hc.Ulimits {
		ulimits = append(ulimits, u.String())
	}
	if s.ulimits, err = container.ParseUlimits(ulimits); err != nil {
		return s, nil, badRequest("%v", err)
	}
	if cfg.StopTimeout != nil && *cfg.StopTimeout < 0 {
		// Docker's -1 waits forever; runwhp's stop always ends.
		return s, nil, badRequest("StopTimeout %d: runwhp waits a whole number of seconds, 0 or more", *cfg.StopTimeout)
	}
	if h := cfg.Healthcheck; h != nil {
		ho := healthOverrides{test: h.Test, interval: h.Interval, timeout: h.Timeout, startPeriod: h.StartPeriod,
			startInterval: h.StartInterval, retries: h.Retries}
		if len(h.Test) == 1 && h.Test[0] == "NONE" {
			ho = healthOverrides{disable: true}
		}
		if err := ho.check(); err != nil {
			return s, nil, badRequest("%v", err)
		}
		s.health = ho
	}

	memory := ""
	if hc.Memory > 0 {
		memory = strconv.FormatInt(hc.Memory, 10)
	}
	if s.memory, err = parseMemory(memory); err != nil {
		return s, nil, badRequest("%v", err)
	}
	s.memoryDefault = memory == ""
	nano := hc.NanoCPUs
	if nano == 0 && hc.CPUCount > 0 {
		nano = min(hc.CPUCount, 1e6) * 1e9
	}
	if s.nanoCPUs, err = cpuTime(nano, hc.CPUQuota, hc.CPUPeriod, runtime.NumCPU()); err != nil {
		return s, nil, badRequest("%v", err)
	}
	if hc.PidsLimit != nil {
		s.pidsLimit = max(*hc.PidsLimit, 0)
	}

	if s.network, err = networkFromCreate(cfg, hc, req.NetworkingConfig); err != nil {
		return s, nil, err
	}
	s.cpusetCpus, s.cpusetMems = hc.CpusetCpus, hc.CpusetMems
	if err := checkCPUSet(s.cpusetCpus, s.cpusetMems, s.network.sharesNetwork()); err != nil {
		return s, nil, badRequest("%v", err)
	}
	if string(hc.NetworkMode) == network.Host && len(s.network.publish) > 0 {
		// Docker's daemon's words, which planHostNetwork's warning repeats.
		warn("Published ports are discarded when using host network mode")
	}
	if s.mounts, err = mountsFromCreate(cfg, hc); err != nil {
		return s, nil, err
	}
	for _, v := range hc.VolumesFrom {
		if _, _, err := parseVolumesFrom(v); err != nil {
			return s, nil, badRequest("%v", err)
		}
	}
	s.volumesFrom = hc.VolumesFrom

	var storage []string
	for k, v := range hc.StorageOpt {
		storage = append(storage, k+"="+v)
	}
	if s.storageSize, err = parseStorageOpts(storage); err != nil {
		return s, nil, badRequest("%v", err)
	}
	driver := hc.LogConfig.Type
	if driver == "" {
		// Docker's daemon's default, which the API reports runwhp's own
		// log as: it reads back as json-file's does.
		driver = container.LogDriverJSONFile
	}
	var logOpts []string
	for k, v := range hc.LogConfig.Config {
		logOpts = append(logOpts, k+"="+v)
	}
	sort.Strings(logOpts)
	if s.logs, err = parseLogOptions(driver, logOpts); err != nil {
		return s, nil, badRequest("%v", err)
	}
	if s.restart, err = apiRestartPolicy(hc.RestartPolicy); err != nil {
		return s, nil, err
	}
	if s.restart.IsSet() && s.rm {
		return s, nil, badRequest("conflicting options: cannot specify both --restart and --rm")
	}

	s.init = hc.Init != nil && *hc.Init

	if hc.OomScoreAdj != 0 {
		warn("--oom-score-adj: the container is the only tenant of its VM")
	}
	if hc.MemorySwap != 0 && hc.MemorySwap != hc.Memory && hc.MemorySwap != -1 {
		warn("--memory-swap is ignored: the guest has no swap")
	}
	if hc.CPUShares != 0 || hc.BlkioWeight != 0 {
		warn("--cpu-shares and --blkio-weight are ignored: each container has a VM of its own")
	}
	if hc.CgroupnsMode != "" && hc.CgroupnsMode != "private" {
		warn("--cgroupns %s: the container's cgroup namespace is always its own", hc.CgroupnsMode)
	}
	return s, warnings, nil
}

// refuseUnsupported refuses settings runwhp cannot honour, each named as
// the docker CLI names it.
func refuseUnsupported(cfg *dcontainer.Config, hc *dcontainer.HostConfig) error {
	var refused []string
	add := func(cond bool, what string) {
		if cond {
			refused = append(refused, what)
		}
	}

	add(len(hc.Devices) > 0, "--device")
	add(len(hc.DeviceRequests) > 0, "--gpus")

	add(hc.PidMode != "" && hc.PidMode != "private", "--pid "+string(hc.PidMode))
	add(hc.IpcMode != "" && hc.IpcMode != "private" && hc.IpcMode != "shareable", "--ipc "+string(hc.IpcMode))
	add(hc.UTSMode != "", "--uts "+string(hc.UTSMode))
	add(hc.UsernsMode != "", "--userns "+string(hc.UsernsMode))

	add(hc.VolumeDriver != "" && hc.VolumeDriver != "local", "--volume-driver "+hc.VolumeDriver)

	add(hc.CPURealtimePeriod != 0 || hc.CPURealtimeRuntime != 0, "--cpu-rt-period and --cpu-rt-runtime")

	add(hc.Runtime != "" && hc.Runtime != "runwhp" && hc.Runtime != "runc", "--runtime "+hc.Runtime)

	add(hc.CgroupParent != "", "--cgroup-parent")
	add(hc.Isolation != "" && hc.Isolation != "default", "--isolation "+string(hc.Isolation))
	add(cfg.Domainname != "", "--domainname")
	if len(refused) == 0 {
		return nil
	}
	return badRequest("runwhp cannot run this container as asked: %s %s not supported", strings.Join(refused, ", "), pluralIs(len(refused)))
}

func pluralIs(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// networkFromCreate reads a create request's network mode, endpoints,
// published ports and extra hosts as run reads --network, -p and
// --add-host.
func networkFromCreate(cfg *dcontainer.Config, hc *dcontainer.HostConfig, nc *dnetwork.NetworkingConfig) (networkRequest, error) {
	// --link's: Docker's daemon gives them to the endpoint of the mode's
	// network, beside any that endpoint has.
	f := networkFlags{links: hc.Links}
	mode := string(hc.NetworkMode)
	if cfg.NetworkDisabled {
		mode = "none"
	}
	if mode == container.NetworkContainerPrefix {
		return networkRequest{}, badRequest("invalid network mode: invalid container format container:<name|id>")
	}
	var endpoints map[string]*dnetwork.EndpointSettings
	if nc != nil {
		endpoints = nc.EndpointsConfig
	}
	if strings.HasPrefix(mode, container.NetworkContainerPrefix) || mode == network.Host {
		// The container shares another's network, or the host's: Docker's
		// daemon looks only at the endpoint named as the mode, and ignores
		// others and a MAC address.
		want := "name=" + mode
		if e := endpoints[mode]; e != nil {
			if len(e.Aliases) > 0 {
				return networkRequest{}, badRequest("invalid config for network %s: invalid endpoint settings:\nnetwork-scoped aliases are only supported for user-defined networks", mode)
			}
			if e.IPAMConfig != nil && e.IPAMConfig.IPv4Address.IsValid() {
				want += ",ip=" + e.IPAMConfig.IPv4Address.String()
			}
			if e.IPAMConfig != nil && e.IPAMConfig.IPv6Address.IsValid() {
				want += ",ip6=" + e.IPAMConfig.IPv6Address.String()
			}
		}
		f.modes = []string{want}
		endpoints = nil
	}
	names := make([]string, 0, len(endpoints)+1)
	if mode != "" && mode != "default" && len(f.modes) == 0 {
		names = append(names, mode)
	}
	for name := range endpoints {
		// The mode's endpoint is named first, but for the default
		// network's, where the docker CLI puts --ip and --ip6 given no
		// --network, which is named only here.
		if !strings.EqualFold(name, mode) || mode == "default" {
			names = append(names, name)
		}
	}
	sort.Strings(names[min(1, len(names)):])
	for _, name := range names {
		var want []string
		builtin := name == "none" || name == "bridge" || name == "default" || strings.EqualFold(name, network.User)
		want = append(want, "name="+name)
		if e := endpoints[name]; e != nil {
			for _, l := range e.Links {
				want = append(want, "link="+l)
			}
			if mac := e.MacAddress.String(); mac != "" {
				want = append(want, "mac-address="+mac)
			}
			if e.IPAMConfig != nil {
				if len(e.IPAMConfig.LinkLocalIPs) > 0 {
					return networkRequest{}, badRequest("--link-local-ip is not supported: a container's link-local addresses follow from its MAC")
				}
				if e.IPAMConfig.IPv4Address.IsValid() {
					want = append(want, "ip="+e.IPAMConfig.IPv4Address.String())
				}
				if e.IPAMConfig.IPv6Address.IsValid() {
					want = append(want, "ip6="+e.IPAMConfig.IPv6Address.String())
				}
			}
			for _, a := range e.Aliases {
				if builtin {
					break
				}
				want = append(want, "alias="+a)
			}
		}
		if name == "bridge" || name == "default" {
			if len(want) == 1 {
				continue // runwhp's default network
			}
			want[0] = "name=" + network.User
		}
		if len(want) == 1 {
			f.modes = append(f.modes, name)
		} else {
			f.modes = append(f.modes, strings.Join(want, ","))
		}
	}
	for port, bindings := range hc.PortBindings {
		if _, err := netstack.ParseProto(string(port.Proto())); err != nil {
			return networkRequest{}, badRequest("-p %s: %v", port, err)
		}
		// A port with no bindings is only exposed, as Docker's daemon
		// takes it, unless -P publishes it below.
		for _, b := range bindings {
			host := "" // the server's RUNWHP_PUBLISH_ADDRESS, as parsePublish takes it
			if b.HostIP.IsValid() {
				host = b.HostIP.String()
				if b.HostIP.Is6() {
					host = "[" + host + "]"
				}
			}
			// An empty host port, or 0, is a random one.
			f.publish = append(f.publish, fmt.Sprintf("%s:%s:%d/%s", host, b.HostPort, port.Num(), port.Proto()))
		}
		f.expose = append(f.expose, port.String())
	}
	if cfg != nil {
		for port := range cfg.ExposedPorts {
			f.expose = append(f.expose, port.String())
		}
	}
	f.publishAll = hc.PublishAllPorts
	sort.Strings(f.publish)
	f.addHosts = dockerapi.ExtraHosts(hc.ExtraHosts)
	for _, a := range hc.DNS {
		f.dns = append(f.dns, a.String())
	}
	f.dnsSearch, f.dnsOptions = hc.DNSSearch, hc.DNSOptions
	r, err := parseNetworkRequest(f)
	if err != nil {
		return r, badRequest("%v", err)
	}
	return r, nil
}

// mountsFromCreate reads Binds, Mounts, Tmpfs and the anonymous volumes
// Config.Volumes asks for, as run reads -v, --mount and --tmpfs, with no
// working directory to resolve relative paths against.
func mountsFromCreate(cfg *dcontainer.Config, hc *dcontainer.HostConfig) ([]mountSpec, error) {
	var specs []mountSpec
	targets := map[string]bool{}
	addSpec := func(m mountSpec) {
		specs = append(specs, m)
		targets[m.target] = true
	}
	for _, b := range hc.Binds {
		m, err := parseVolume(b, "")
		if err != nil {
			return nil, badRequest("%v", err)
		}
		addSpec(m)
	}
	for _, mt := range hc.Mounts {
		m, err := mountFromAPI(mt)
		if err != nil {
			return nil, badRequest("%v", err)
		}
		addSpec(m)
	}
	tmpfs := make([]string, 0, len(hc.Tmpfs))
	for target := range hc.Tmpfs {
		tmpfs = append(tmpfs, target)
	}
	sort.Strings(tmpfs)
	for _, target := range tmpfs {
		spec := target
		if opts := hc.Tmpfs[target]; opts != "" {
			spec += ":" + opts
		}
		m, err := parseTmpfs(spec)
		if err != nil {
			return nil, badRequest("%v", err)
		}
		addSpec(m)
	}
	anon := make([]string, 0, len(cfg.Volumes))
	for target := range cfg.Volumes {
		anon = append(anon, target)
	}
	sort.Strings(anon)
	for _, target := range anon {
		t, err := containerPath(target)
		if err != nil {
			return nil, badRequest("-v %s: %v", target, err)
		}
		if targets[t] {
			continue
		}
		addSpec(mountSpec{kind: guestspec.MountVolume, target: t})
	}
	return specs, nil
}

// mountFromAPI reads one of HostConfig.Mounts as --mount would.
func mountFromAPI(mt mount.Mount) (mountSpec, error) {
	what := fmt.Sprintf("--mount type=%s,target=%s", mt.Type, mt.Target)
	if mt.Target == "" {
		return mountSpec{}, fmt.Errorf("%s: target is required", what)
	}
	target, err := bindTarget(mt.Source, mt.Target)
	if err != nil {
		return mountSpec{}, fmt.Errorf("%s: %w", what, err)
	}
	m := mountSpec{target: target, readOnly: mt.ReadOnly, delegated: mt.Consistency == mount.ConsistencyDelegated}
	switch mt.Type {
	case mount.TypeBind, mount.TypeNamedPipe:
		if mt.Source == "" {
			return mountSpec{}, fmt.Errorf("%s: source is required", what)
		}
		if pipe, ok := socketSource(mt.Source); ok {
			m.kind, m.source, m.pipe, m.delegated = guestspec.MountSocket, mt.Source, pipe, false
			break
		}
		if kind, guest, ok := guestSource(mt.Source); ok && mt.Type == mount.TypeBind {
			m.kind, m.source, m.delegated = kind, guest, false
			break
		}
		if mt.Type == mount.TypeNamedPipe {
			return mountSpec{}, fmt.Errorf("%s: source %s is not a named pipe, such as //./pipe/docker_engine", what, mt.Source)
		}
		m.kind = guestspec.MountBind
		if m.source, err = hostPath(mt.Source, ""); err != nil {
			return mountSpec{}, fmt.Errorf("%s: %w", what, err)
		}
		if o := mt.BindOptions; o != nil {
			if o.Propagation != "" && o.Propagation != mount.PropagationPrivate && o.Propagation != mount.PropagationRPrivate {
				return mountSpec{}, fmt.Errorf("%s: bind-propagation=%s is not supported", what, o.Propagation)
			}
			m.create = o.CreateMountpoint
		}
	case mount.TypeVolume:
		m.kind = guestspec.MountVolume
		m.source = mt.Source
		if o := mt.VolumeOptions; o != nil {
			m.noCopy = o.NoCopy
			// Given to the volume if it is made now, as Docker gives them;
			// Testcontainers' Ryuk finds its volumes by them.
			m.labels = o.Labels
			if o.Subpath != "" {
				return mountSpec{}, fmt.Errorf("%s: volume-subpath is not supported", what)
			}
			if d := o.DriverConfig; d != nil {
				if d.Name != "" && d.Name != "local" {
					return mountSpec{}, fmt.Errorf("%s: volume-driver=%s is not supported", what, d.Name)
				}
				for k, v := range d.Options {
					switch k {
					case "size":
						m.size = v
					case "shared":
						shared, err := parseShared(v)
						if err != nil {
							return mountSpec{}, fmt.Errorf("%s: %v", what, err)
						}
						m.shared = shared
					default:
						return mountSpec{}, fmt.Errorf("%s: volume-opt=%s is not supported; runwhp knows volume-opt=size=SIZE and volume-opt=shared=true", what, k)
					}
				}
			}
		}
	case mount.TypeTmpfs:
		if mt.Source != "" {
			return mountSpec{}, fmt.Errorf("%s: a tmpfs has no source", what)
		}
		m.kind = guestspec.MountTmpfs
		var opts []string
		if o := mt.TmpfsOptions; o != nil {
			if o.SizeBytes > 0 {
				opts = append(opts, fmt.Sprintf("size=%d", o.SizeBytes))
			}
			if o.Mode != 0 {
				opts = append(opts, fmt.Sprintf("mode=%o", o.Mode.Perm()|o.Mode&(1<<9)))
			}
			for _, kv := range o.Options {
				opts = append(opts, strings.Join(kv, "="))
			}
		}
		if m.options, err = tmpfsOptions(opts, mt.ReadOnly); err != nil {
			return mountSpec{}, fmt.Errorf("%s: %w", what, err)
		}
	default:
		return mountSpec{}, fmt.Errorf("%s: type %s is not supported; use bind, volume, tmpfs or npipe", what, mt.Type)
	}
	if m.kind == guestspec.MountVolume && m.source != "" && path.IsAbs(m.source) {
		return mountSpec{}, fmt.Errorf("%s: %q is not a volume name", what, m.source)
	}
	return m, nil
}

// apiRestartPolicy reads the Engine API's restart policy: none given is
// "no".
func apiRestartPolicy(rp dcontainer.RestartPolicy) (container.RestartPolicy, error) {
	name := string(rp.Name)
	if name == "" {
		return container.RestartPolicy{}, nil
	}
	if rp.MaximumRetryCount > 0 {
		name += ":" + strconv.Itoa(rp.MaximumRetryCount)
	}
	p, err := container.ParseRestartPolicy(name)
	if err != nil {
		return p, badRequest("%v", err)
	}
	return p, nil
}
