package compose

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/container"
)

// Container is what runwhp makes for one of a service's containers, in
// terms of run's flags, before anything is looked up in the store.
type Container struct {
	Service string
	Image   string
	// Entrypoint replaces the image's when EntrypointSet; Command its Cmd
	// when not nil.
	Entrypoint    []string
	EntrypointSet bool
	Command       []string
	Env           []string // KEY=VALUE, sorted
	WorkingDir    string
	User          string
	Hostname      string
	Domainname    string
	TTY           bool
	StdinOpen     bool

	Memory int64 // bytes; 0 is runwhp's default
	// NanoCPUs is cpus, in billionths of a CPU, or CPUQuota and CPUPeriod
	// say it in microseconds; 0 is runwhp's default.
	NanoCPUs, CPUQuota, CPUPeriod int64
	PidsLimit                     int64 // 0 and -1 are none
	// Cpuset is cpuset, the host CPUs the container's vCPUs run on.
	Cpuset string

	// NoNetwork is network_mode: none; DefaultNetwork network_mode:
	// bridge, runwhp's default network. Otherwise the container is on
	// Networks.
	NoNetwork      bool
	DefaultNetwork bool
	// SharedNetwork is network_mode service:NAME or container:NAME: the
	// container shares the network of that service's first container, or
	// of that container, rather than joining networks.
	SharedNetwork string
	// HostNetwork is network_mode: host: the container is on the host's
	// network, and publishes no ports of its own.
	HostNetwork bool
	Networks    []Attachment
	Ports       []Port
	Expose      []string // as --expose takes them
	ExtraHosts  []string // NAME:IP, as --add-host takes them
	// DNS, DNSSearch and DNSOptions are dns, dns_search and dns_opt, as
	// --dns, --dns-search and --dns-option take them.
	DNS, DNSSearch, DNSOptions []string
	Mounts                     []Mount
	// MacAddress is the service's mac_address, for a container on runwhp's
	// default network; on user-defined ones it is the first's Attachment's.
	MacAddress string
	// VolumesFrom are volumes_from's, as --volumes-from takes them: a
	// service's first container, or an external one, NAME[:ro|:rw].
	VolumesFrom []string

	Restart     string // as --restart takes it
	Health      *Health
	StopSignal  string
	StopTimeout *int // seconds
	Privileged  bool
	CapAdd      []string // as --cap-add takes them
	CapDrop     []string // as --cap-drop takes them
	SecurityOpt []string // as --security-opt takes them
	// DeviceCgroupRules are as --device-cgroup-rule takes them.
	DeviceCgroupRules []string
	ReadOnly          bool
	Init              bool  // init: true, as --init
	ShmSize           int64 // bytes; 0 is the default
	Sysctls           map[string]string
	Ulimits           []string // as --ulimit takes them
	GroupAdd          []string // as --group-add takes them
	StorageSize       string
	Labels            map[string]string // the service's own
	LogDriver         string            // local or none
	LogOpts           []string          // KEY=VALUE, as --log-opt takes them
	PullPolicy        string            // missing, always, never or build
	// Platform is the image's platform, as --platform takes it: the
	// service's, else DOCKER_DEFAULT_PLATFORM's; empty for neither.
	Platform string
	Replicas int
	Attach   bool // up follows its output
}

// Attachment is a network a container joins: its name in the store, and
// the container's aliases and addresses there.
type Attachment struct {
	Name       string
	Aliases    []string
	IPv4, IPv6 string
	// MAC is the network's mac_address, or the service's on its first
	// network.
	MAC string
	// Links are the service's links and external links, NAME:ALIAS, which
	// only its containers resolve: NAME a service, by the alias each of
	// its containers has, or an external container.
	Links []string
}

// Port is a published port.
type Port struct {
	HostIP   string // empty: runwhp's default, 127.0.0.1
	HostPort uint16 // 0: any free port, as "80" alone asks
	Target   uint16
	Protocol string // "tcp" or "udp"
}

// The kinds of Mount.
const (
	MountBind   = "bind"
	MountVolume = "volume" // named; anonymous without a source
	MountTmpfs  = "tmpfs"
)

// apiSocket is Docker's socket, which use_api_socket binds.
const apiSocket = "/var/run/docker.sock"

// Mount is a bind mount, a volume or a tmpfs.
type Mount struct {
	Kind      string
	Source    string // bind: an absolute host path; volume: its name in the store
	Target    string
	ReadOnly  bool
	Create    bool // bind: make a missing source directory
	Delegated bool // bind: consistency: delegated
	NoCopy    bool
	Options   string // tmpfs: size=...,mode=...
}

// Health is a service's healthcheck, over its image's.
type Health struct {
	Test                                          []string
	Interval, Timeout, StartPeriod, StartInterval time.Duration
	Retries                                       int
	Disable                                       bool
}

// Problems collects what is wrong with a project, and what runwhp leaves
// out of it.
type Problems struct {
	Errors   []error
	Warnings []string
}

func (p *Problems) refuse(format string, a ...any) {
	p.Errors = append(p.Errors, fmt.Errorf(format, a...))
}
func (p *Problems) warn(format string, a ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, a...))
}

// Err is the project's errors together, or nil.
func (p *Problems) Err() error { return errors.Join(p.Errors...) }

// Translate turns a service into the container runwhp makes for it,
// noting in pr what runwhp cannot do as the service asks.
// DefaultPlatformEnv is the variable, of the project's environment, whose
// platform services without one of their own take, as Docker Compose
// takes it.
const DefaultPlatformEnv = "DOCKER_DEFAULT_PLATFORM"

// ServicePlatform is the platform a service's image is of: its own, else
// DOCKER_DEFAULT_PLATFORM's; empty for neither, which is the tag's image's.
func ServicePlatform(p *types.Project, s types.ServiceConfig) string {
	return cmp.Or(s.Platform, p.Environment[DefaultPlatformEnv])
}

func Translate(p *types.Project, s types.ServiceConfig, pr *Problems) Container {
	c := Container{
		Service: s.Name, Image: ImageName(p.Name, s),
		Entrypoint: s.Entrypoint, EntrypointSet: s.Entrypoint != nil, Command: s.Command,
		WorkingDir: s.WorkingDir, User: s.User, Hostname: s.Hostname, Domainname: s.DomainName, TTY: s.Tty, StdinOpen: s.StdinOpen,
		Labels: maps.Clone(map[string]string(s.Labels)), Replicas: s.GetScale(), StopSignal: s.StopSignal,
		Attach: s.Attach == nil || *s.Attach, Privileged: s.Privileged, GroupAdd: s.GroupAdd,
	}
	for _, k := range sortedKeys(s.Environment) {
		if v := s.Environment[k]; v != nil {
			c.Env = append(c.Env, k+"="+*v)
		}
	}
	refuse := func(key, why string) { pr.refuse("service %q: %s is not supported: %s", s.Name, key, why) }
	ignore := func(key string) {
		pr.warn("service %q: %s is ignored: runwhp's containers do not have it", s.Name, key)
	}

	// What runwhp cannot do, and the service needs done.
	switch m := s.NetworkMode; {
	case m == "" || m == "default":
	case m == "none":
		c.NoNetwork = true
	case m == "bridge":
		c.DefaultNetwork, c.MacAddress = true, s.MacAddress
	case strings.HasPrefix(m, types.ContainerPrefix) || strings.HasPrefix(m, types.ServicePrefix):
		c.SharedNetwork = m
	case m == "host":
		c.HostNetwork = true
	default:
		refuse("network_mode "+m, "every container has a VM, and a network, of its own")
	}
	if len(s.Devices) > 0 {
		refuse("devices", "a container's VM has no devices of the host's")
	}
	c.DeviceCgroupRules = s.DeviceCgroupRules
	if len(s.Gpus) > 0 {
		refuse("gpus", "a container's VM has no GPU")
	}
	for _, v := range s.VolumesFrom {
		name, mode, _ := strings.Cut(v, ":")
		if name == "container" {
			name, mode, _ = strings.Cut(mode, ":")
		} else if other, ok := p.Services[name]; ok {
			name = ContainerName(p.Name, other, 1)
		} else {
			pr.refuse("service %q: volumes_from %s: there is no service %s", s.Name, v, name)
			continue
		}
		if mode != "" {
			name += ":" + mode
		}
		c.VolumesFrom = append(c.VolumesFrom, name)
	}
	if s.Ipc != "" && s.Ipc != "private" && s.Ipc != "shareable" {
		refuse("ipc "+s.Ipc, "containers' VMs share no memory")
	}
	if s.Pid != "" {
		refuse("pid "+s.Pid, "containers' VMs share no processes")
	}
	if s.Uts != "" {
		refuse("uts "+s.Uts, "a container's VM has a host name of its own")
	}
	if s.Provider != nil {
		refuse("provider", "runwhp runs containers only")
	}
	if len(s.Models) > 0 {
		refuse("models", "runwhp runs containers only")
	}
	if len(s.PreStart) > 0 || len(s.PostStart) > 0 || len(s.PreStop) > 0 {
		refuse("lifecycle hooks", "not implemented")
	}

	// What runwhp leaves out, and the service may do without.
	for _, f := range []struct {
		key string
		set bool
	}{
		{"userns_mode", s.UserNSMode != ""},
		{"oom_kill_disable", s.OomKillDisable}, {"oom_score_adj", s.OomScoreAdj != 0},
		{"cpu_shares", s.CPUShares != 0},
		{"cpu_count", s.CPUCount != 0}, {"cpu_percent", s.CPUPercent != 0}, {"cpu_rt_period", s.CPURTPeriod != 0}, {"cpu_rt_runtime", s.CPURTRuntime != 0},
		{"blkio_config", s.BlkioConfig != nil}, {"mem_reservation", s.MemReservation != 0}, {"memswap_limit", s.MemSwapLimit != 0},
		{"mem_swappiness", s.MemSwappiness != 0}, {"cgroup_parent", s.CgroupParent != ""}, {"cgroup", s.Cgroup != ""},
		{"isolation", s.Isolation != ""},

		{"credential_spec", s.CredentialSpec != nil}, {"runtime", s.Runtime != ""}, {"umask", s.Umask != nil},
	} {
		if f.set {
			ignore(f.key)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(s.Ulimits)) {
		u := s.Ulimits[name]
		soft, hard := u.Soft, u.Hard
		if u.Single != 0 {
			soft, hard = u.Single, u.Single
		}
		c.Ulimits = append(c.Ulimits, fmt.Sprintf("%s=%d:%d", name, soft, hard))
	}
	c.CapDrop = s.CapDrop
	c.ReadOnly, c.ShmSize, c.Sysctls = s.ReadOnly, int64(s.ShmSize), s.Sysctls
	c.Init = s.Init != nil && *s.Init
	for _, o := range s.SecurityOpt {
		read, err := container.ReadSeccompProfiles([]string{o}, p.WorkingDir)
		if err != nil {
			pr.refuse("service %q: security_opt: %v", s.Name, err)
			continue
		}
		o = read[0]
		if _, err := container.ParseSecurityOpts([]string{o}); err != nil {
			ignore("security_opt " + o)
			continue
		}
		c.SecurityOpt = append(c.SecurityOpt, o)
	}
	c.CapAdd = append(c.CapAdd, s.CapAdd...)

	c.Memory = int64(s.MemLimit)
	cpus := float64(s.CPUS)
	c.CPUQuota, c.CPUPeriod, c.PidsLimit, c.Cpuset = s.CPUQuota, s.CPUPeriod, s.PidsLimit, s.CPUSet
	if d := s.Deploy; d != nil {
		if d.Resources.Limits != nil {
			if c.Memory == 0 {
				c.Memory = int64(d.Resources.Limits.MemoryBytes)
			}
			if cpus == 0 {
				cpus = float64(d.Resources.Limits.NanoCPUs)
			}
			if c.PidsLimit == 0 {
				c.PidsLimit = d.Resources.Limits.Pids
			}
		}
		if d.Resources.Reservations != nil {
			ignore("deploy.resources.reservations")
		}
		if d.Mode == "global" {
			pr.warn("service %q: deploy.mode global runs one container, as replicated does with one replica", s.Name)
		}
	}
	if cpus > 0 {
		// compose-go reads it as a float32, whose digits beyond the fifth
		// are no one's.
		c.NanoCPUs = int64(math.Round(cpus*1e5)) * 1e4
	}
	if size, ok := s.StorageOpt["size"]; ok {
		c.StorageSize = size
	}
	if len(s.StorageOpt) > 1 || len(s.StorageOpt) == 1 && c.StorageSize == "" {
		ignore("storage_opt other than size")
	}

	c.Restart = restartPolicy(s, pr)
	if s.StopGracePeriod != nil {
		secs := int(math.Ceil(time.Duration(*s.StopGracePeriod).Seconds()))
		c.StopTimeout = &secs
	}
	if h := s.HealthCheck; h != nil {
		c.Health = &Health{Test: h.Test, Disable: h.Disable}
		for _, d := range []struct {
			from *types.Duration
			to   *time.Duration
		}{{h.Interval, &c.Health.Interval}, {h.Timeout, &c.Health.Timeout}, {h.StartPeriod, &c.Health.StartPeriod}, {h.StartInterval, &c.Health.StartInterval}} {
			if d.from != nil {
				*d.to = time.Duration(*d.from)
			}
		}
		if h.Retries != nil {
			c.Health.Retries = int(*h.Retries)
		}
	}
	c.LogDriver, c.LogOpts = logging(s, pr)
	c.PullPolicy = pullPolicy(s, pr)
	c.Platform = ServicePlatform(p, s)

	networks(p, s, &c, pr)
	for _, port := range s.Ports {
		pt, err := publish(port)
		if err != nil {
			pr.refuse("service %q: %v", s.Name, err)
			continue
		}
		c.Ports = append(c.Ports, pt)
	}
	if c.HostNetwork && len(c.Ports) > 0 {
		// As Docker Compose says, and keeps them exposed.
		pr.warn("service %q: Published ports are discarded when using host network mode", s.Name)
		for _, pt := range c.Ports {
			c.Expose = append(c.Expose, fmt.Sprintf("%d/%s", pt.Target, cmp.Or(pt.Protocol, "tcp")))
		}
		c.Ports = nil
	}
	c.Expose = append(c.Expose, s.Expose...)
	c.DNS, c.DNSSearch, c.DNSOptions = s.DNS, s.DNSSearch, s.DNSOpts
	for _, name := range sortedKeys(s.ExtraHosts) {
		for _, ip := range s.ExtraHosts[name] {
			c.ExtraHosts = append(c.ExtraHosts, name+":"+ip)
		}
	}
	mounts(p, s, &c, pr)
	return c
}

// restartPolicy is a service's restart policy as --restart takes it:
// restart's, or deploy.restart_policy's.
func restartPolicy(s types.ServiceConfig, pr *Problems) string {
	if s.Restart != "" {
		return s.Restart
	}
	if s.Deploy == nil || s.Deploy.RestartPolicy == nil {
		return "no"
	}
	rp := s.Deploy.RestartPolicy
	if rp.Delay != nil || rp.Window != nil {
		pr.warn("service %q: deploy.restart_policy's delay and window are ignored: runwhp waits as Docker's restart policies do", s.Name)
	}
	switch rp.Condition {
	case "none":
		return "no"
	case "on-failure":
		if rp.MaxAttempts != nil {
			return fmt.Sprintf("on-failure:%d", *rp.MaxAttempts)
		}
		return "on-failure"
	}
	return "always"
}

// logging is a service's log driver and options, as runwhp's --log-driver
// and --log-opt take them.
func logging(s types.ServiceConfig, pr *Problems) (string, []string) {
	driver, opts := s.LogDriver, s.LogOpt
	if s.Logging != nil {
		driver, opts = cmp.Or(s.Logging.Driver, driver), s.Logging.Options
	}
	switch driver {
	case "", "local", "json-file":
	case "none":
		return "none", nil
	default:
		pr.warn("service %q: logging driver %s is runwhp's local log here", s.Name, driver)
	}
	var out []string
	for _, k := range sortedKeys(opts) {
		switch k {
		case "max-size", "max-file":
			out = append(out, k+"="+opts[k])
		default:
			pr.warn("service %q: log option %s is ignored", s.Name, k)
		}
	}
	return "local", out
}

// pullPolicy is when to pull or build a service's image.
func pullPolicy(s types.ServiceConfig, pr *Problems) string {
	switch p := s.PullPolicy; {
	case p == "" || p == "missing" || p == "if_not_present":
		return "missing"
	case p == "always" || p == "never" || p == "build":
		return p
	default:
		pr.warn("service %q: pull_policy %s pulls a missing image only, here", s.Name, p)
		return "missing"
	}
}

// networks fills a container's networks: each with the service's name as
// an alias, as Docker Compose gives it, and the service's links.
func networks(p *types.Project, s types.ServiceConfig, c *Container, pr *Problems) {
	if c.NoNetwork || c.DefaultNetwork || c.SharedNetwork != "" || c.HostNetwork {
		return
	}
	var links []string
	for _, l := range append(slices.Clone(s.Links), s.ExternalLinks...) {
		name, alias, ok := strings.Cut(l, ":")
		if !ok {
			alias = name
		}
		if l := name + ":" + alias; name != "" && alias != "" && !slices.Contains(links, l) {
			links = append(links, l)
		}
	}
	for _, key := range sortedKeys(s.Networks) {
		n, ok := p.Networks[key]
		if !ok {
			pr.refuse("service %q refers to undefined network %s", s.Name, key)
			continue
		}
		a := Attachment{Name: cmp.Or(n.Name, p.Name+"_"+key)}
		sn := s.Networks[key]
		if sn == nil || sn.UseServiceNameAlias == nil || *sn.UseServiceNameAlias {
			a.Aliases = append(a.Aliases, s.Name)
		}
		if sn != nil {
			for _, al := range sn.Aliases {
				if !slices.Contains(a.Aliases, al) {
					a.Aliases = append(a.Aliases, al)
				}
			}
			a.IPv4, a.IPv6 = sn.Ipv4Address, sn.Ipv6Address
			if len(sn.LinkLocalIPs) > 0 {
				pr.refuse("service %q: network %s: link_local_ips are not supported: a container's link-local addresses follow from its MAC", s.Name, key)
			}
			a.MAC = sn.MacAddress
			if len(sn.DriverOpts) > 0 || sn.InterfaceName != "" || sn.Priority != 0 || sn.GatewayPriority != 0 {
				pr.warn("service %q: network %s: driver_opts, interface_name and priorities are ignored", s.Name, key)
			}
		}
		a.Links = links
		c.Networks = append(c.Networks, a)
	}
	if s.MacAddress != "" && len(c.Networks) > 0 && c.Networks[0].MAC == "" {
		c.Networks[0].MAC = s.MacAddress
	}
}

// publish turns a published port into runwhp's: TCP or UDP, on the host
// port given, or any free one.
func publish(p types.ServicePortConfig) (Port, error) {
	proto := strings.ToLower(p.Protocol)
	switch proto {
	case "":
		proto = "tcp"
	case "tcp", "udp":
	default:
		return Port{}, fmt.Errorf("port %d/%s cannot be published: runwhp publishes TCP and UDP ports", p.Target, p.Protocol)
	}
	var hp uint64
	if p.Published != "" {
		var err error
		if hp, err = strconv.ParseUint(p.Published, 10, 16); err != nil {
			return Port{}, fmt.Errorf("port %d: host port %q is not supported: give one port, not a range", p.Target, p.Published)
		}
	}
	if p.Target == 0 || p.Target > math.MaxUint16 {
		return Port{}, fmt.Errorf("port %d is not a port", p.Target)
	}
	return Port{HostIP: p.HostIP, HostPort: uint16(hp), Target: uint16(p.Target), Protocol: proto}, nil
}

// mounts fills a container's mounts: volumes, tmpfs, secrets and configs.
func mounts(p *types.Project, s types.ServiceConfig, c *Container, pr *Problems) {
	for _, v := range s.Volumes {
		m := Mount{Target: v.Target, ReadOnly: v.ReadOnly}
		switch v.Type {
		case types.VolumeTypeBind:
			m.Kind, m.Source, m.Create = MountBind, v.Source, true
			if v.Bind != nil {
				m.Create = bool(v.Bind.CreateHostPath) // an OptOut: true unless create_host_path: false
				if v.Bind.Propagation != "" || v.Bind.SELinux != "" {
					pr.warn("service %q: %s: bind propagation and SELinux labels are ignored", s.Name, v.Target)
				}
			}
			m.Delegated = v.Consistency == "delegated"
		case types.VolumeTypeNamedPipe:
			// A named pipe, as runwhp's run takes it: a socket in the
			// container reaching it.
			m.Kind, m.Source = MountBind, v.Source
		case types.VolumeTypeVolume:
			m.Kind = MountVolume
			if v.Source != "" {
				vc, ok := p.Volumes[v.Source]
				if !ok {
					pr.refuse("service %q refers to undefined volume %s", s.Name, v.Source)
					continue
				}
				m.Source = cmp.Or(vc.Name, p.Name+"_"+v.Source)
			}
			if v.Volume != nil {
				m.NoCopy = v.Volume.NoCopy
				if v.Volume.Subpath != "" {
					pr.refuse("service %q: %s: volume subpath is not supported", s.Name, v.Target)
				}
			}
		case types.VolumeTypeTmpfs:
			m.Kind = MountTmpfs
			var opts []string
			if v.Tmpfs != nil {
				if v.Tmpfs.Size != 0 {
					opts = append(opts, fmt.Sprintf("size=%d", v.Tmpfs.Size))
				}
				if v.Tmpfs.Mode != 0 {
					opts = append(opts, fmt.Sprintf("mode=%o", v.Tmpfs.Mode))
				}
			}
			m.Options = strings.Join(opts, ",")
		default:
			pr.refuse("service %q: %s: volumes of type %s are not supported", s.Name, v.Target, v.Type)
			continue
		}
		c.Mounts = append(c.Mounts, m)
	}
	if s.UseAPISocket && !slices.ContainsFunc(c.Mounts, func(m Mount) bool { return m.Target == apiSocket }) {
		// Docker's socket, which runwhp's run reads as its Engine API's,
		// as Docker Compose binds the daemon's.
		c.Mounts = append(c.Mounts, Mount{Kind: MountBind, Source: apiSocket, Target: apiSocket})
	}
	for _, t := range s.Tmpfs {
		target, opts, _ := strings.Cut(t, ":")
		c.Mounts = append(c.Mounts, Mount{Kind: MountTmpfs, Target: target, Options: opts})
	}
	for _, sec := range s.Secrets {
		file(s, c, pr, "secret", types.FileReferenceConfig(sec), types.FileObjectConfig(p.Secrets[sec.Source]), "/run/secrets/")
	}
	for _, cf := range s.Configs {
		file(s, c, pr, "config", types.FileReferenceConfig(cf), types.FileObjectConfig(p.Configs[cf.Source]), "/")
	}
}

// file mounts a secret or a config from a file, read-only, as Docker
// Compose binds one.
func file(s types.ServiceConfig, c *Container, pr *Problems, kind string, ref types.FileReferenceConfig, obj types.FileObjectConfig, dir string) {
	if obj.File == "" {
		pr.refuse("service %q: %s %s: only %ss from a file are supported", s.Name, kind, ref.Source, kind)
		return
	}
	target := ref.Target
	switch {
	case target == "":
		target = dir + ref.Source
	case !path.IsAbs(target):
		target = dir + target
	}
	if ref.UID != "" || ref.GID != "" || ref.Mode != nil {
		pr.warn("service %q: %s %s: uid, gid and mode are ignored", s.Name, kind, ref.Source)
	}
	c.Mounts = append(c.Mounts, Mount{Kind: MountBind, Source: obj.File, Target: target, ReadOnly: true})
}

func sortedKeys[M ~map[string]V, V any](m M) []string {
	return slices.Sorted(maps.Keys(m))
}

// remoteContext reports whether a build's context is a git or URL one,
// which compose-go leaves as it is, rather than a directory.
func remoteContext(s string) bool {
	return strings.Contains(s, "://") || strings.HasPrefix(s, "git@") || strings.HasPrefix(s, "github.com/")
}

// Build is how to build a service's image, in terms of build's flags.
type Build struct {
	Context    string // an absolute directory, or a git or URL context
	Dockerfile string // an absolute path, or empty with Inline
	Inline     string // dockerfile_inline
	Args       map[string]string
	Target     string
	NoCache    bool
	Pull       bool
	NoNetwork  bool
	Labels     map[string]string
	Hosts      []string          // NAME:IP
	Secrets    map[string]string // id, and the file that holds it
	SSH        []string          // --ssh's specs: ID, or ID=PATH
	// HostNetwork is build.network: host, and AllowNetworkHost the
	// network.host entitlement, which RUN --network=host steps need.
	HostNetwork, AllowNetworkHost bool
	// Contexts are the named contexts, as --build-context values: an
	// absolute directory, or docker-image://REF.
	Contexts map[string]string
	// After are the services whose images Contexts name, built first.
	After []string
	Tags  []string // the image's names: the service's image first
	// Platforms are the platforms to build for, as Docker Compose picks
	// them: the service's, or DOCKER_DEFAULT_PLATFORM's, alone; else
	// build.platforms. None is the host's.
	Platforms []string
	// CacheFrom and CacheTo are --cache-from's and --cache-to's values,
	// whose directories are relative to Dir, the project's.
	CacheFrom, CacheTo []string
	Dir                string
	// PlatformErr, if set, fails the build: the service's platform is not
	// among build.platforms, in Docker Compose's words.
	PlatformErr string
}

// TranslateBuild is how to build a service's image, or nil if it has no
// build section.
func TranslateBuild(p *types.Project, s types.ServiceConfig, pr *Problems) *Build {
	bc := s.Build
	if bc == nil {
		return nil
	}
	b := &Build{Context: bc.Context, Inline: bc.DockerfileInline, Target: bc.Target, NoCache: bc.NoCache, Pull: bc.Pull,
		NoNetwork: bc.Network == "none", HostNetwork: bc.Network == "host", Labels: maps.Clone(map[string]string(bc.Labels)), Args: map[string]string{}, Secrets: map[string]string{}}
	refuse := func(what string) { pr.refuse("service %q: build %s is not supported", s.Name, what) }
	for _, k := range bc.SSH {
		spec := k.ID
		if k.Path != "" {
			spec += "=" + k.Path
		}
		b.SSH = append(b.SSH, spec)
	}
	slices.Sort(b.SSH) // compose-go's order is a map's
	for _, name := range sortedKeys(bc.AdditionalContexts) {
		v := bc.AdditionalContexts[name]
		if target, ok := strings.CutPrefix(v, types.ServicePrefix); ok {
			// The loader has checked the service is there, and builds.
			t, ok := p.Services[target]
			if !ok {
				t = p.DisabledServices[target]
			}
			v = "docker-image://" + ImageName(p.Name, t)
			b.After = append(b.After, target)
		}
		if b.Contexts == nil {
			b.Contexts = map[string]string{}
		}
		b.Contexts[name] = v
	}
	b.Dir = p.WorkingDir
	for _, v := range bc.CacheFrom {
		// One there is no reading costs the build time, and nothing else.
		if _, err := buildcache.ParseFrom(v); err != nil {
			pr.warn("service %q: build cache_from %s is ignored: %v", s.Name, v, err)
			continue
		}
		b.CacheFrom = append(b.CacheFrom, v)
	}
	for _, v := range bc.CacheTo {
		if _, err := buildcache.ParseTo(v); err != nil {
			pr.refuse("service %q: build cache_to %s: %v", s.Name, v, err)
			continue
		}
		b.CacheTo = append(b.CacheTo, v)
	}
	// As Docker Compose's prepareProjectForBuild: the service's platform
	// alone, which build.platforms must list if it lists any.
	b.Platforms = slices.Clone(bc.Platforms)
	if sp := ServicePlatform(p, s); sp != "" {
		if len(bc.Platforms) > 0 && !slices.Contains(bc.Platforms, sp) {
			b.PlatformErr = fmt.Sprintf("service %q build.platforms does not support value set by DOCKER_DEFAULT_PLATFORM: %s", s.Name, sp)
		}
		b.Platforms = []string{sp}
	}
	if n := bc.Network; n != "" && n != "default" && n != "host" && n != "none" {
		refuse("network " + n)
	}
	// security.insecure is granted without asking.
	var others []string
	for _, e := range bc.Entitlements {
		switch e {
		case "network.host":
			b.AllowNetworkHost = true
		case "security.insecure":
		default:
			others = append(others, e)
		}
	}
	for _, f := range []struct {
		key string
		set bool
	}{{"entitlements", len(others) > 0}, {"privileged", bc.Privileged},
		{"shm_size", bc.ShmSize != 0}, {"ulimits", len(bc.Ulimits) > 0}, {"isolation", bc.Isolation != ""},
		{"provenance", bc.Provenance != ""}, {"sbom", bc.SBOM != ""}, {"no_cache_filter", len(bc.NoCacheFilter) > 0}} {
		if f.set {
			pr.warn("service %q: build %s is ignored", s.Name, f.key)
		}
	}
	if b.Inline == "" {
		b.Dockerfile = cmp.Or(bc.Dockerfile, "Dockerfile")
		// A git or URL context's is within it, as build's -f is then.
		if !filepath.IsAbs(b.Dockerfile) && !remoteContext(b.Context) {
			b.Dockerfile = filepath.Join(b.Context, b.Dockerfile)
		}
	}
	for _, k := range sortedKeys(bc.Args) {
		if v := bc.Args[k]; v != nil {
			b.Args[k] = *v
		}
	}
	for _, name := range sortedKeys(bc.ExtraHosts) {
		for _, ip := range bc.ExtraHosts[name] {
			b.Hosts = append(b.Hosts, name+":"+ip)
		}
	}
	for _, sec := range bc.Secrets {
		obj := types.FileObjectConfig(p.Secrets[sec.Source])
		if obj.File == "" {
			pr.refuse("service %q: build secret %s: only secrets from a file are supported", s.Name, sec.Source)
			continue
		}
		b.Secrets[cmp.Or(sec.Target, sec.Source)] = obj.File
	}
	b.Tags = append([]string{ImageName(p.Name, s)}, bc.Tags...)
	return b
}
