//go:build windows

package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/hostcheck"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/vm"
	"github.com/quasidock/runwhp/internal/vmm"
	"github.com/quasidock/runwhp/internal/volume"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(s string) error { *l = append(*l, s); return nil }

type runOptions struct {
	interactive bool
	tty         bool
	entrypoint  string
	env         listFlag
	workdir     string
	user        string
	memory      string
	cpus        string
	cpusetCpus  string
	cpusetMems  string
	cpuQuota    int64
	cpuPeriod   int64
	pidsLimit   int64
	hostname    string
	domainname  string
	pull        string
	platform    string
	kernel      string
	debug       bool
	networks    listFlag
	aliases     listFlag
	links       listFlag
	ip, ip6     string
	macAddress  string
	publish     listFlag
	publishAll  bool
	expose      listFlag
	addHosts    listFlag
	dns         listFlag
	dnsSearch   listFlag
	dnsOptions  listFlag
	volumes     listFlag
	mounts      listFlag
	volumesFrom listFlag
	tmpfs       listFlag
	storageOpts listFlag
	logDriver   string
	logOpts     listFlag
	restart     string
	name        string
	rm          bool
	detach      bool
	labels      listFlag
	labelFiles  listFlag
	stopSignal  string
	stopTimeout string
	privileged  bool
	capAdd      listFlag
	capDrop     listFlag
	securityOpt listFlag
	deviceRules listFlag
	readOnly    bool
	shmSize     string
	sysctls     listFlag
	ulimits     listFlag
	groupAdd    listFlag
	init        bool

	healthCmd, healthInterval, healthTimeout              string
	healthStartPeriod, healthStartInterval, healthRetries string
	noHealthcheck                                         bool

	// Development flags, left out of the usage text.
	guestInit string
	layers    listFlag
	modules   listFlag
}

func runFlags(o *runOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.BoolVar(&o.interactive, "i", false, "")
	fs.BoolVar(&o.interactive, "interactive", false, "")
	fs.BoolVar(&o.tty, "t", false, "")
	fs.BoolVar(&o.tty, "tty", false, "")
	// The flag package does not combine short flags, and -it is how
	// everyone types it.
	both := func(string) error { o.interactive, o.tty = true, true; return nil }
	fs.BoolFunc("it", "", both)
	fs.BoolFunc("ti", "", both)
	fs.StringVar(&o.entrypoint, "entrypoint", "", "")
	fs.Var(&o.env, "e", "")
	fs.Var(&o.env, "env", "")
	fs.StringVar(&o.workdir, "w", "", "")
	fs.StringVar(&o.workdir, "workdir", "", "")
	fs.StringVar(&o.user, "u", "", "")
	fs.StringVar(&o.user, "user", "", "")
	fs.Var(&o.groupAdd, "group-add", "")
	fs.StringVar(&o.memory, "m", "", "")
	fs.StringVar(&o.memory, "memory", "", "")
	fs.StringVar(&o.cpus, "cpus", "", "")
	fs.StringVar(&o.cpusetCpus, "cpuset-cpus", "", "")
	fs.StringVar(&o.cpusetMems, "cpuset-mems", "", "")
	fs.Int64Var(&o.cpuQuota, "cpu-quota", 0, "")
	fs.Int64Var(&o.cpuPeriod, "cpu-period", 0, "")
	fs.Int64Var(&o.pidsLimit, "pids-limit", 0, "")
	fs.StringVar(&o.hostname, "hostname", "", "")
	fs.StringVar(&o.domainname, "domainname", "", "")
	fs.StringVar(&o.pull, "pull", "missing", "")
	fs.StringVar(&o.platform, "platform", "", "")
	fs.StringVar(&o.kernel, "kernel", "", "")
	fs.BoolVar(&o.debug, "debug", false, "")
	fs.Var(&o.networks, "network", "")
	fs.Var(&o.networks, "net", "")
	fs.Var(&o.aliases, "network-alias", "")
	fs.Var(&o.links, "link", "")
	fs.StringVar(&o.macAddress, "mac-address", "", "")
	fs.StringVar(&o.ip, "ip", "", "")
	fs.StringVar(&o.ip6, "ip6", "", "")
	fs.Var(&o.publish, "p", "")
	fs.Var(&o.publish, "publish", "")
	fs.BoolVar(&o.publishAll, "P", false, "")
	fs.BoolVar(&o.publishAll, "publish-all", false, "")
	fs.Var(&o.expose, "expose", "")
	fs.Var(&o.addHosts, "add-host", "")
	fs.Var(&o.dns, "dns", "")
	fs.Var(&o.dnsSearch, "dns-search", "")
	fs.Var(&o.dnsOptions, "dns-option", "")
	fs.Var(&o.dnsOptions, "dns-opt", "") // Docker's older name, hidden as Docker hides it
	fs.Var(&o.volumes, "v", "")
	fs.Var(&o.volumes, "volume", "")
	fs.Var(&o.mounts, "mount", "")
	fs.Var(&o.volumesFrom, "volumes-from", "")
	fs.Var(&o.tmpfs, "tmpfs", "")
	fs.Var(&o.storageOpts, "storage-opt", "")
	fs.StringVar(&o.restart, "restart", "no", "")
	fs.StringVar(&o.logDriver, "log-driver", "", "")
	fs.Var(&o.logOpts, "log-opt", "")
	fs.StringVar(&o.name, "name", "", "")
	fs.BoolVar(&o.rm, "rm", false, "")
	fs.BoolVar(&o.detach, "d", false, "")
	fs.BoolVar(&o.detach, "detach", false, "")
	fs.Var(&o.labels, "l", "")
	fs.Var(&o.labels, "label", "")
	fs.Var(&o.labelFiles, "label-file", "")
	fs.StringVar(&o.stopSignal, "stop-signal", "", "")
	fs.StringVar(&o.stopTimeout, "stop-timeout", "", "")
	fs.BoolVar(&o.privileged, "privileged", false, "")
	fs.Var(&o.capAdd, "cap-add", "")
	fs.Var(&o.capDrop, "cap-drop", "")
	fs.Var(&o.securityOpt, "security-opt", "")
	fs.Var(&o.deviceRules, "device-cgroup-rule", "")
	fs.BoolVar(&o.readOnly, "read-only", false, "")
	fs.StringVar(&o.shmSize, "shm-size", "", "")
	fs.Var(&o.sysctls, "sysctl", "")
	fs.Var(&o.ulimits, "ulimit", "")
	fs.StringVar(&o.healthCmd, "health-cmd", "", "")
	fs.StringVar(&o.healthInterval, "health-interval", "", "")
	fs.StringVar(&o.healthTimeout, "health-timeout", "", "")
	fs.StringVar(&o.healthStartPeriod, "health-start-period", "", "")
	fs.StringVar(&o.healthStartInterval, "health-start-interval", "", "")
	fs.StringVar(&o.healthRetries, "health-retries", "", "")
	fs.BoolVar(&o.noHealthcheck, "no-healthcheck", false, "")
	fs.BoolVar(&o.init, "init", false, "")
	fs.StringVar(&o.guestInit, "guest-init", "", "")
	fs.Var(&o.layers, "layer", "")
	fs.Var(&o.modules, "module", "")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage: runwhp run [flags] IMAGE [COMMAND [ARG...]]

Flags:
  -i, --interactive      pass this program's standard input to the container
  -t, --tty              give the container a terminal; with -i, keys go to it raw
      --entrypoint CMD   override the image's entrypoint ("" removes it)
  -e, --env KEY[=VALUE]  set an environment variable (repeatable); KEY alone copies it from here
  -w, --workdir DIR      working directory inside the container
  -u, --user USER[:GROUP]  user to run as: name or uid, optionally with a group
      --group-add GROUP  another group for the container's process and every exec, by name
                         or gid (repeatable)
  -m, --memory SIZE      guest memory, such as 512m or 16g (default: half this machine's)
      --cpus N           CPUs' worth of processor time, 1.5 say, on so many virtual
                         processors, rounded up (default: this machine's, up to 4);
                         --cpu-quota and --cpu-period give it in microseconds
      --cpuset-cpus LIST  host CPUs the virtual processors run on, 0-3,6 say: one virtual
                         processor for each, unless --cpus asks fewer
      --cpuset-mems LIST  NUMA nodes, checked against this machine's
      --pids-limit N     how many processes and threads the container may have at once
                         (default, 0 and -1: no limit)
  -d, --detach           run the container in the background and print its ID; its output
                         goes to files stdout and stderr are redirected to, else to its log
      --name NAME        name the container, as well as its ID
      --rm               remove the container when it stops; otherwise it is kept, with
                         its writable layer, until runwhp delete
      --restart POLICY   start the container again when its process ends: no (default),
                         on-failure[:N] (when it fails, at most N times), always or
                         unless-stopped (the same here), unless stopped or killed
  -l, --label KEY[=VALUE]  set a label on the container, over the image's (repeatable)
      --label-file FILE  read labels from a file of KEY=VALUE lines (repeatable)
      --stop-signal SIG  the signal stop sends first (default: the image's, or SIGTERM)
      --stop-timeout N   seconds stop waits before SIGKILL, unless told (default 10)
      --privileged       give the container its cgroup read-write, with controllers to
                         delegate, /sys read-write, and the FUSE, TUN and kmsg devices
      --cap-add CAP      give the container a capability Docker's default ones lack,
                         SYS_PTRACE or NET_ADMIN say, or ALL (repeatable)
      --cap-drop CAP     take a default capability away, or ALL (repeatable)
      --security-opt O   no-new-privileges keeps setuid programs from giving privileges;
                         seccomp=FILE gives a seccomp profile of Docker's format,
                         seccomp=unconfined none; systempaths=unconfined leaves /proc
                         and /sys unmasked and writable (repeatable)
      --device-cgroup-rule RULE  let the container make and open the devices RULE names,
                         as "c 10:229 rwm" or "b 7:* rw" (repeatable)
      --read-only        make the container's root file system read-only, but for what
                         is mounted in it, --tmpfs and volumes say
      --init             run an init as PID 1, which passes on signals and reaps
                         processes, as Docker's docker-init
      --shm-size SIZE    /dev/shm's size (default 64m)
      --sysctl NAME=VALUE  set a kernel parameter, any one, as the kernel is the
                         container's own (repeatable)
      --ulimit NAME=SOFT[:HARD]  limit what the container's process and every exec may
                         use, nofile or core say, as setrlimit does; -1 is no limit
                         (repeatable)
      --health-cmd CMD   check the container's health by running CMD in it with /bin/sh,
                         over the image's HEALTHCHECK; healthy if it exits 0
      --health-interval D  time between checks (default 30s); and --health-timeout D
                         (default 30s), --health-start-period D (failures do not count
                         while it is starting), --health-start-interval D (checks while
                         starting, default 5s), --health-retries N (failures in a row
                         that make it unhealthy, default 3)
      --no-healthcheck   run no healthcheck, though the image has one
      --hostname NAME    container hostname (default: the start of its ID)
      --domainname NAME  container domain name, which /etc/hosts gives the hostname
      --network NETWORK  user (default: outbound access through this machine, alone), none,
                         or a network made with runwhp network create, whose containers reach
                         each other by name (repeatable); NAME=N,alias=A,ip=X gives a network
                         its own alias and address (ip6=X its IPv6 address, link=C:A a link)
      --network-alias NAME  another name for the container on its first network (repeatable)
      --link NAME[:ALIAS]  ALIAS, for this container alone, names the container NAME names on
                         its first network, which runwhp network create made (repeatable)
      --mac-address MAC  the container's MAC address on its first network, as 02:00:00:aa:bb:cc
                         (NAME=N,mac-address=MAC for another)
      --ip ADDRESS       the container's address on its first network
      --ip6 ADDRESS      the container's IPv6 address on its first network, made with --ipv6
  -p, --publish [IP:][HOSTPORT:]PORT[/tcp|/udp]  forward a host port to a container port
                         (repeatable); IP defaults to RUNWHP_PUBLISH_ADDRESS or 127.0.0.1,
                         and without HOSTPORT any free port is taken, which runwhp port shows
  -P, --publish-all      publish every exposed TCP and UDP port, the image's and --expose's,
                         on a free host port
      --expose PORT[/PROTO]  a port the container listens on, published only with -P
                         (repeatable)
      --add-host NAME:IP add an /etc/hosts entry (repeatable); IP host-gateway reaches
                         this machine's 127.0.0.1
      --dns ADDRESS      a DNS server for the container (repeatable); on a user-defined
                         network, the embedded server asks it for names that are not
                         containers'
      --dns-search DOMAIN  a search domain for resolv.conf (repeatable); . for none
      --dns-option OPTION  a resolv.conf option, such as ndots:2 (repeatable)
  -v, --volume HOSTPATH:PATH[:ro]  bind a host directory or file into the container (repeatable);
                         HOSTPATH is absolute or starts with a dot, and is created if missing
  -v, --volume NAME:PATH[:ro]  mount a named volume, created if missing; PATH alone makes an
                         anonymous volume, removed with --rm, delete -v or volume prune
      --mount type=bind|volume|tmpfs,source=...,target=PATH[,readonly]  the same, Docker's long form
      --tmpfs PATH[:OPTIONS]  mount a tmpfs, by default noexec,nosuid,nodev (repeatable)
      --volumes-from CONTAINER[:ro|:rw]  mount CONTAINER's bind mounts and volumes where it
                         has them, read-only with :ro (repeatable); a volume a running
                         container has to itself is shared once it restarts
      --storage-opt size=SIZE  how large the container's writable layer may grow (default 64g)
      --log-driver local|none  keep the container's output in its log (local, the default)
                         or not; json-file is local, under Docker's name
      --log-opt max-size=SIZE|max-file=N  rotate the log as it reaches SIZE (default 20m;
                         -1 never), keeping N files (default 5) (repeatable)
      --pull POLICY      when to pull the image: missing, always or never (default missing);
                         never also keeps runwhp from fetching its own kernel
      --platform P       the image's platform, os/arch[/variant], such as linux/arm64
                         (default DOCKER_DEFAULT_PLATFORM, else the tag's image's); other
                         platforms than amd64 and 386 run under QEMU's emulation
      --kernel PATH      Linux bzImage to boot instead of runwhp's own kernel
      --debug            show the kernel console and VMM diagnostics on stderr
`)
	}
	return fs
}

func cmdRun(args []string) int {
	var o runOptions
	fs := runFlags(&o)
	if err := parseFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return guestspec.ExitRuntime
	}
	entrypointSet := false
	fs.Visit(func(f *flag.Flag) { entrypointSet = entrypointSet || f.Name == "entrypoint" })
	if o.detach {
		return runDetached(&o, entrypointSet, fs.Args())
	}
	spec, err := parseRunOptions(&o, entrypointSet, fs.Args())
	if err != nil {
		errorf("%v", err)
		return guestspec.ExitRuntime
	}
	policy, err := image.ParsePolicy(o.pull)
	if err != nil {
		errorf("%v", err)
		return guestspec.ExitRuntime
	}
	return runForeground(&spec, o.name, policy)
}

// runForeground runs a container in this process, its output on this
// console, and returns its exit code, as run without -d does.
func runForeground(spec *runSpec, name string, policy image.Policy) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxyLogf := func(string, ...any) {}
	if spec.debug {
		proxyLogf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, "[vmm] "+format+"\n", a...) }
	}
	proxy := vmm.NewSignalProxy(cancel, proxyLogf)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go proxy.Run(sigs)
	code, err := run(ctx, spec, name, policy, proxy)
	boottrace.Report(os.Stderr)
	if err != nil {
		if ctx.Err() != nil {
			errorf("interrupted")
			return 130
		}
		errorf("%v", err)
	}
	return code
}

func run(ctx context.Context, spec *runSpec, name string, policy image.Policy, proxy *vmm.SignalProxy) (int, error) {
	const fail = guestspec.ExitRuntime
	if spec.interactive && spec.tty && !vmm.IsTerminal(os.Stdin) {
		return fail, errors.New("the input device is not a TTY; if you are using mintty, try prefixing the command with 'winpty'")
	}
	root, err := storeRoot()
	if err != nil {
		return fail, err
	}
	logf := func(format string, a ...any) {}
	if spec.debug {
		logf = func(format string, a ...any) { fmt.Fprintf(os.Stderr, "[vmm] "+format+"\n", a...) }
	}
	start := time.Now()
	boottrace.Mark("run")
	// The guest's machine is made ready while the container is: its vCPUs
	// run only once it is recorded and supervised. A container that shares
	// another's network runs in that one's guest, on a writable layer the
	// other's runwhp opens.
	member := spec.network.sharesNetwork()
	spec.foreground = true
	var early *vmm.EarlyGuest
	if !member && !spec.wantsFreeBSD() {
		early = vmm.PrepareGuest(root, guestShape(spec))
	}
	defer early.Close()
	done := boottrace.Span("sweep store")
	sweepStore(root, logf)
	done()
	// A --rm container's writable layer is a scratch disk, made while the
	// image is resolved; a kept one is made in the container's directory
	// once there is one.
	var layer *vmm.PendingLayer
	if spec.rm && !member && !spec.wantsFreeBSD() {
		layer = vmm.StartLayer(vmm.ScratchPath(root), spec.storageSize, true)
		defer layer.Close()
	}
	// A prune waits until the container is recorded, and keeps its layers.
	release, err := gc.Hold(root)
	if err != nil {
		return fail, err
	}
	done = boottrace.Span("resolve spec")
	cfg, err := resolveSpec(ctx, root, spec, policy, os.Stderr, logf)
	done()
	if err != nil {
		release()
		return fail, err
	}
	store := container.Open(root)
	done = boottrace.Span("record container")
	rec, err := store.CreateWith(cfg, name, container.State{Pid: os.Getpid(), Output: container.OutputTerminal})
	done()
	if err != nil {
		dropNewVolumes(store, cfg, spec)
	}
	release()
	if err != nil {
		return fail, err
	}
	if layer == nil && !member {
		layer = vmm.LayerFor(rec)
		defer layer.Close()
	}
	done = boottrace.Span("supervise")
	sup, err := vmm.Supervise(root, store, rec, container.OutputTerminal)
	done()
	if err != nil {
		if layer != nil {
			layer.Close()
		}
		store.Remove(rec)
		dropNewVolumes(store, cfg, spec)
		return fail, err
	}
	logf("%4d ms  container %s recorded: %d layers", time.Since(start).Milliseconds(), rec.Short(), max(len(cfg.Layers), len(cfg.LayerFiles)))
	bio := vmm.ForegroundIO(cfg)
	var lw *container.LogWriter
	if !cfg.AutoRemove && cfg.KeepsLog() {
		// A kept container's output also goes to its log, as Docker keeps
		// one for every container, so that logs shows it later.
		if lw, err = container.OpenLogWriter(rec.Dir(), cfg.LogOptions(), errorf); err != nil {
			errorf("opening container %s's log: %v", rec.Short(), err)
		} else {
			defer lw.Close()
			bio.Stdout = teeWriter{bio.Stdout, lw.Stream(container.Stdout)}
			bio.Stderr = teeWriter{bio.Stderr, lw.Stream(container.Stderr)}
		}
	}
	return sup.RunForeground(ctx, vmm.Foreground{
		Layer: layer, Policy: policy, Proxy: proxy, IO: bio,
		Backoff: restartBackoff(errorf), Logf: logf, Start: start,
		BeforeHandOff: func() {
			if lw != nil {
				lw.Close()
			}
		},
		HandOff: spawnHandOff,
		Early:   early,
	})
}

// guestShape is the shape of the guest that the config resolveSpec makes of
// s boots, for run to make it ready meanwhile. A wrong guess costs only the
// time it saves.
func guestShape(s *runSpec) vmm.GuestShape {
	var cfg container.Config
	setCPUs(&cfg, s)
	shape := vmm.GuestShape{Memory: s.memory, CPUs: cfg.VCPUs(), Grow: true}
	if k := vmm.ExplicitKernel(s.kernel); k != "" {
		shape.Kernel, _ = filepath.Abs(k)
	}
	if s.guestInit != "" {
		shape.Init, _ = filepath.Abs(s.guestInit)
	}
	for _, p := range s.modules {
		shape.Modules, _ = appendAbs(shape.Modules, p)
	}
	return shape
}

// runSpec is a container to make: run's or create's flags and arguments,
// parsed, or a compose service, translated. resolveSpec turns it into the
// container's configuration.
type runSpec struct {
	image string // the image reference; empty with layers
	// platform is the image's platform asked for, with --platform or
	// DOCKER_DEFAULT_PLATFORM; nil takes the tag's image, of any platform.
	platform *ocispec.Platform
	// artifactPolicy is how runwhp's own artifacts, the emulators and
	// FreeBSD's kernel, are fetched, if not as the image is: the API's create pulls no image,
	// its client does, but fetches them. Empty means as the image.
	artifactPolicy image.Policy
	command        []string // replaces the image's Cmd when not empty
	// entrypoint replaces the image's entrypoint when entrypointSet; empty,
	// it removes it.
	entrypoint    []string
	entrypointSet bool
	env           []string // KEY=VALUE, or KEY to copy from lookupEnv
	// lookupEnv resolves a bare KEY in env: os.LookupEnv for run's and
	// compose's; nil, for the Engine API's, drops it.
	lookupEnv   func(string) (string, bool)
	workdir     string
	user        string
	hostname    string // empty: the start of the container's ID
	domainname  string
	interactive bool
	tty         bool

	memory uint64
	// memoryDefault is set when no -m was given: memory is the default,
	// which a container that shares another's network does not take.
	memoryDefault bool
	// nanoCPUs is --cpus in billionths of a CPU; 0 is the default.
	nanoCPUs int64
	// cpusetCpus and cpusetMems are --cpuset-cpus and --cpuset-mems.
	cpusetCpus, cpusetMems string
	pidsLimit              int64 // 0: none
	network                networkRequest
	mounts                 []mountSpec
	// volumesFrom are --volumes-from's sources, SRC[:ro|:rw], whose mounts
	// go before mounts.
	volumesFrom []string
	// apiPipe is the Engine API's pipe, which Docker's socket in mounts
	// reaches: the server's own, for the API's containers; empty, the
	// store's, for run's and compose's.
	apiPipe     string
	storageSize int64
	logs        logConfig
	restart     container.RestartPolicy
	rm          bool
	labels      map[string]string // over the image's
	stopSignal  string            // over the image's
	stopTimeout *int
	health      healthOverrides
	privileged  bool
	// What confines the container, unless it is privileged: see confine.
	capAdd   []string
	capDrop  []string
	security container.SecurityOpts
	// deviceCgroupRules are --device-cgroup-rule's, as given.
	deviceCgroupRules []string
	maskedPaths       []string
	readonlyPaths     []string

	readOnly bool
	shmSize  int64 // 0: the default
	sysctls  map[string]string
	ulimits  []container.Ulimit
	groupAdd []string // names or gids
	// exclusiveVolumes gives the container its volumes' disks, and never
	// shares them: the BuildKit builder's overlayfs cannot have its upper
	// layer on a shared volume's FUSE.
	exclusiveVolumes bool
	// carriedVolumes are the anonymous volumes, by target, of the container
	// this one replaces, which it mounts where it would make new ones.
	carriedVolumes map[string]string

	// init is --init.
	init bool

	// foreground is set for a container this process boots: what else needs
	// a guest waits until its boot.
	foreground bool

	// Development flags: the kernel, init and kernel modules to use, and
	// ext4 layers instead of an image.
	kernel    string
	guestInit string
	layers    []string
	modules   []string
	debug     bool
}

// parseRunOptions checks run's or create's flags and arguments, args being
// the image and the command, without yet touching the store.
func parseRunOptions(o *runOptions, entrypointSet bool, args []string) (runSpec, error) {
	s := runSpec{
		env: o.env, workdir: o.workdir, user: o.user, hostname: o.hostname, domainname: o.domainname,
		interactive: o.interactive, tty: o.tty, rm: o.rm, privileged: o.privileged, groupAdd: o.groupAdd,
		kernel: o.kernel, guestInit: o.guestInit, layers: o.layers, modules: o.modules, debug: o.debug,
		init:          o.init,
		entrypointSet: entrypointSet,
		lookupEnv:     os.LookupEnv,
	}
	if entrypointSet && o.entrypoint != "" {
		s.entrypoint = []string{o.entrypoint}
	}
	switch {
	case len(o.layers) > 0:
		s.command = args
	case len(args) == 0:
		return s, fmt.Errorf("no image given; run 'runwhp run -h' for usage")
	default:
		s.image, s.command = args[0], args[1:]
	}
	var err error
	if s.platform, err = runPlatform(o.platform); err != nil {
		return s, err
	}
	if s.memory, err = parseMemory(o.memory); err != nil {
		return s, err
	}
	s.memoryDefault = o.memory == ""
	nano, err := parseNanoCPUs(o.cpus)
	if err != nil {
		return s, err
	}
	if s.nanoCPUs, err = cpuTime(nano, o.cpuQuota, o.cpuPeriod, runtime.NumCPU()); err != nil {
		return s, err
	}
	s.pidsLimit = max(o.pidsLimit, 0)
	if s.network, err = parseNetworkRequest(networkFlags{modes: o.networks, aliases: o.aliases, links: o.links, ip: o.ip, ip6: o.ip6, mac: o.macAddress, publish: o.publish, addHosts: o.addHosts, expose: o.expose, publishAll: o.publishAll,
		dns: o.dns, dnsSearch: o.dnsSearch, dnsOptions: o.dnsOptions}); err != nil {
		return s, err
	}
	s.cpusetCpus, s.cpusetMems = o.cpusetCpus, o.cpusetMems
	if err := checkCPUSet(s.cpusetCpus, s.cpusetMems, s.network.sharesNetwork()); err != nil {
		return s, err
	}
	if s.mounts, err = parseMountFlags(o.volumes, o.mounts, o.tmpfs); err != nil {
		return s, err
	}
	for _, v := range o.volumesFrom {
		if _, _, err := parseVolumesFrom(v); err != nil {
			return s, err
		}
	}
	s.volumesFrom = o.volumesFrom
	if s.storageSize, err = parseStorageOpts(o.storageOpts); err != nil {
		return s, err
	}
	if s.logs, err = parseLogOptions(o.logDriver, o.logOpts); err != nil {
		return s, err
	}
	if s.restart, err = container.ParseRestartPolicy(o.restart); err != nil {
		return s, err
	}
	if s.restart.IsSet() && o.rm {
		return s, errors.New("conflicting options: cannot specify both --restart and --rm")
	}
	if s.labels, err = parseLabels(o.labels, o.labelFiles); err != nil {
		return s, err
	}
	if s.stopSignal, err = parseStopSignal(o.stopSignal); err != nil {
		return s, err
	}
	securityOpt, err := container.ReadSeccompProfiles(o.securityOpt, "")
	if err != nil {
		return s, err
	}
	if err = s.confine(o.capAdd, o.capDrop, securityOpt, o.deviceRules); err != nil {
		return s, err
	}
	s.readOnly = o.readOnly
	if s.shmSize, err = parseShmSize(o.shmSize); err != nil {
		return s, err
	}
	if s.sysctls, err = parseSysctls(o.sysctls); err != nil {
		return s, err
	}
	if s.ulimits, err = container.ParseUlimits(o.ulimits); err != nil {
		return s, err
	}
	if o.stopTimeout != "" {
		n, err := strconv.Atoi(o.stopTimeout)
		if err != nil || n < 0 {
			return s, fmt.Errorf("invalid --stop-timeout %q: give a whole number of seconds", o.stopTimeout)
		}
		s.stopTimeout = &n
	}
	if s.health, err = parseHealthFlags(o); err != nil {
		return s, err
	}
	return s, nil
}

// resolveSpec turns a container to make into its configuration: it
// resolves the networks it names, pulls the image if need be, writing
// progress to out, makes missing volumes and bind sources, fetches
// runwhp's kernel if it is missing, and resolves everything that depends on
// this process, such as its working directory and environment.
func resolveSpec(ctx context.Context, root string, s *runSpec, policy image.Policy, out io.Writer, logf func(string, ...any)) (_ *container.Config, err error) {
	// Before anything is downloaded for nothing.
	if err := hostcheck.Need(); err != nil {
		return nil, err
	}
	network, err := planNetwork(root, s.network)
	if err != nil {
		return nil, err
	}
	for _, w := range network.warnings {
		if out != nil {
			fmt.Fprintf(out, "WARNING: %s\n", w)
		}
	}
	if network.mode == container.NetworkHost {
		// As runc refuses them in the host's namespace; here they would
		// change only the guest's, but Docker's are refused.
		for _, name := range slices.Sorted(maps.Keys(s.sysctls)) {
			if strings.HasPrefix(name, "net.") {
				return nil, fmt.Errorf("sysctl %q not allowed in host network namespace", name)
			}
		}
	}
	if _, shared := (&container.Config{NetworkMode: network.mode}).NetworkContainer(); shared {
		switch {
		case s.hostname != "":
			return nil, errors.New("conflicting options: hostname and the network mode")
		case s.kernel != "" || len(s.modules) > 0:
			return nil, errors.New("--kernel and --module do not apply to a container that shares another's network: it runs in that one's guest")
		}
		// Without -m it shares its host's guest's memory, with no limit of
		// its own, as Docker's shares the machine's.
		if s.memoryDefault {
			s.memory = 0
		}
	}
	pipe := s.apiPipe
	if pipe == "" {
		pipe = apiPipe(root)
	}
	plan := mountPlan{apiPipe: pipe, throwaway: s.rm, carried: s.carriedVolumes}
	mounts, volumesFrom, err := withVolumesFrom(root, s.volumesFrom, s.mounts)
	if err != nil {
		return nil, err
	}
	if err := plan.add(mounts...); err != nil {
		return nil, err
	}
	if s.apiPipe == "" {
		warnUnservedPipes(out, plan.mounts)
	}
	cfg := &container.Config{
		Version: container.ConfigVersion, ID: container.NewID(), Created: time.Now().UTC(),
		Stdin: s.interactive, TTY: s.tty,
		Hosts: network.hosts, Network: network.enabled, NetworkMode: network.mode, Networks: network.networks, Publish: network.publish, HostGateway: network.hostGateway,
		MacAddress: network.mac,
		DNS:        network.dns.servers, DNSSearch: network.dns.search, DNSOptions: network.dns.options,
		Shares: plan.shares, VolumesFrom: volumesFrom,
		Memory: s.memory, StorageSize: s.storageSize, Debug: s.debug,
		LogDriver: s.logs.driver, LogMaxSize: s.logs.maxSize, LogMaxFiles: s.logs.maxFiles,
		Restart: s.restart, AutoRemove: s.rm,
	}

	// The process and its layers, from an image or (for development)
	// from ext4 files given with --layer.
	overrides := image.Overrides{
		Entrypoint: s.entrypoint, EntrypointSet: s.entrypointSet, Cmd: s.command,
		Env: s.env, Workdir: s.workdir, User: s.user, LookupEnv: s.lookupEnv,
	}
	var process image.Process
	var imageExposed map[string]struct{}
	if len(s.layers) > 0 {
		if process, err = image.BuildProcess(v1.Config{}, overrides); err != nil {
			return nil, err
		}
		cfg.Labels = withLabels(nil, s.labels)
		cfg.Healthcheck = resolveHealth(nil, s.health)
		for _, p := range s.layers {
			if cfg.LayerFiles, err = appendAbs(cfg.LayerFiles, p); err != nil {
				return nil, err
			}
		}
	} else {
		store := image.Open(root)
		store.Progress = out
		img, err := store.EnsurePlatform(ctx, s.image, policy, s.platform)
		if err != nil {
			return nil, err
		}
		if err := resolvePlatform(ctx, root, cfg, img, s.platform, cmp.Or(s.artifactPolicy, policy), out); err != nil {
			return nil, err
		}
		if cfg.FreeBSD() {
			if err := freebsdRefusal(s, network); err != nil {
				return nil, err
			}
			setFreeBSD(cfg, s)
		}
		cf, err := img.ConfigFile()
		if err != nil {
			return nil, err
		}
		if process, err = image.BuildProcess(cf.Config, overrides); err != nil {
			return nil, err
		}
		if cfg.Layers, err = img.Layers(); err != nil {
			return nil, err
		}
		cfg.Image, cfg.ImageName, cfg.ImageDigest, cfg.ImageID = s.image, img.Ref, img.Digest, img.ID()
		cfg.StopSignal = cf.Config.StopSignal
		cfg.Labels = withLabels(cf.Config.Labels, s.labels)
		cfg.Healthcheck = resolveHealth(imageHealth(img.Config), s.health)
		imageExposed = cf.Config.ExposedPorts
		if err := plan.addImageVolumes(cf.Config.Volumes, out); err != nil {
			return nil, err
		}
	}
	cfg.BindOwner, cfg.BindOwnerOptional = bindOwner(s.labels, cfg.Labels)
	cfg.Expose = exposedPorts(imageExposed, append(slices.Clone(s.network.expose), network.expose...), cfg.Publish)
	if s.network.publishAll && cfg.Network && !cfg.HostNetwork() {
		more, skipped := publishAll(cfg.Expose, cfg.Publish, network.publishAddrs)
		cfg.Publish, cfg.PublishAll = append(cfg.Publish, more...), true
		if len(skipped) > 0 && out != nil {
			fmt.Fprintf(out, "WARNING: -P publishes TCP and UDP ports only; not %s\n", strings.Join(skipped, ", "))
		}
	}
	if s.stopSignal != "" {
		cfg.StopSignal = s.stopSignal
	}
	cfg.StopTimeout = s.stopTimeout
	cfg.Privileged, cfg.Confined, cfg.CapAdd, cfg.CapDrop = s.privileged, true, s.capAdd, s.capDrop
	cfg.SecurityOpt, cfg.NoNewPrivileges = s.security.Given, s.security.NoNewPrivileges
	cfg.DeviceCgroupRules = s.deviceCgroupRules
	if !s.privileged {
		cfg.MaskedPaths, cfg.ReadonlyPaths = s.maskedPaths, s.readonlyPaths
	}
	cfg.ReadOnly, cfg.ShmSize, cfg.Sysctls, cfg.Ulimits = s.readOnly, s.shmSize, s.sysctls, s.ulimits
	cfg.Init = s.init
	setCPUs(cfg, s)
	cfg.PidsLimit = s.pidsLimit
	cfg.Args, cfg.Env, cfg.Cwd, cfg.User = process.Args, process.Env, process.Cwd, process.User
	cfg.Entrypoint, cfg.Cmd = process.Entrypoint, process.Cmd
	cfg.GroupAdd = s.groupAdd

	for {
		err := vmm.CheckDevices(cfg, len(plan.volumes))
		if err == nil {
			break
		}
		target := plan.dropImageVolume()
		if target == "" {
			return nil, err
		}
		if out != nil {
			fmt.Fprintf(out, "runwhp: warning: the image's VOLUME %s goes in the container's writable layer: a guest takes no more devices\n", target)
		}
	}
	plan.sort()
	cfg.Mounts = plan.mounts

	// Volumes are made now, as docker create makes them.
	volumes := volume.Open(root)
	defer func() {
		if err != nil {
			dropNewVolumes(container.Open(root), cfg, s)
		}
	}()
	for _, u := range plan.volumes {
		size := int64(defaultDiskSize)
		if u.size != "" {
			if size, err = parseDiskSize(u.size); err != nil {
				return nil, err
			}
		}
		if cfg.FreeBSD() && len(u.driver) == 0 {
			u.driver = map[string]string{"type": volume.KindUFS}
		}
		v, created, err := volumes.EnsureOpts(u.name, volume.Options{Size: size, Labels: u.labels, Shared: u.shared, Driver: u.driver})
		if err != nil {
			return nil, err
		}
		if cfg.FreeBSD() {
			if v, err = volumes.ForFreeBSD(v.Name); err != nil {
				return nil, err
			}
		} else if v.Kind() == volume.KindUFS {
			if v, err = vmm.ShareFresh(ctx, root, v, cfg.ID, logf); err != nil {
				return nil, err
			}
			if v.Kind() == volume.KindUFS {
				return nil, volume.ErrUFS(v)
			}
		}
		if created {
			logf("created volume %s", v.Name)
		}
		cfg.Volumes = append(cfg.Volumes, container.Volume{Name: v.Name, Size: size, Exclusive: s.exclusiveVolumes, Anonymous: u.anonymous})
	}

	// The kernel is fetched now, if it has to be, so that booting later
	// needs no network. Only a kernel named explicitly is recorded.
	if cfg.FreeBSD() {
		policy := cmp.Or(s.artifactPolicy, policy)
		if _, err := vmm.ResolveFreeBSD(ctx, root, policy); err != nil {
			return nil, err
		}
		if !s.foreground {
			if err := makeFreeBSDBase(ctx, root, cfg.Layers, policy, s.debug, out); err != nil {
				return nil, err
			}
		}
	} else if cfg.Kernel = vmm.ExplicitKernel(s.kernel); cfg.Kernel != "" {
		if cfg.Kernel, err = filepath.Abs(cfg.Kernel); err != nil {
			return nil, err
		}
	} else if _, err := vmm.ResolveKernel(ctx, root, "", policy); err != nil {
		return nil, err
	}
	if s.guestInit != "" {
		if cfg.GuestInit, err = filepath.Abs(s.guestInit); err != nil {
			return nil, err
		}
	}
	for _, p := range s.modules {
		if cfg.Modules, err = appendAbs(cfg.Modules, p); err != nil {
			return nil, err
		}
	}

	cfg.Domainname = s.domainname
	if cfg.Hostname = cmp.Or(s.hostname, network.hostname); cfg.Hostname == "" {
		cfg.Hostname = cfg.ID[:12] // as Docker names it
	}
	return cfg, nil
}

// dropNewVolumes removes the anonymous volumes made for cfg, a container
// that was not made after all, but not those it was to take over from s's.
func dropNewVolumes(store *container.Store, cfg *container.Config, s *runSpec) {
	made := *cfg
	made.Volumes = nil
	for _, v := range cfg.Volumes {
		if !slices.Contains(slices.Collect(maps.Values(s.carriedVolumes)), v.Name) {
			made.Volumes = append(made.Volumes, v)
		}
	}
	store.RemoveVolumes(&made)
}

func appendAbs(list []string, p string) ([]string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return list, err
	}
	return append(list, abs), nil
}

// parseMemory reads a size the way docker run -m does (b, k, m or g suffix,
// bytes without one) and rounds it up to 2 MiB. "" means defaultMemory.
//
// A guest takes from Windows only the memory it touches, a 2 MiB chunk at
// a time, and gives back what it frees, so a large default costs little.
// On runwhp's own kernel it boots on 256 MiB and has the rest plugged as
// it needs it; on another, it boots with it all, and its page descriptors,
// 1/64 of its RAM, are Windows' for its whole life.
func parseMemory(s string) (uint64, error) {
	if s == "" {
		return vmm.DefaultMemory(), nil
	}
	n, err := parseSize(s)
	if err != nil {
		return 0, fmt.Errorf("invalid memory size %q", s)
	}
	size := (n + (2<<20 - 1)) &^ (2<<20 - 1)
	if maxMem := vm.MaxMemory(); size < 128<<20 || size > maxMem {
		return 0, fmt.Errorf("memory must be between 128m and %dm, this machine's memory", maxMem>>20)
	}
	return size, nil
}

// defaultCPUs is how many vCPUs a container has on a host with so many
// logical processors, unless it is told.
func defaultCPUs(host int) int {
	return min(host, vm.MaxCPUs, vmm.DefaultCPUs)
}

// setCPUs gives cfg the CPUs and CPU set s asks: as many vCPUs as --cpus
// asks, but no more than --cpuset-cpus names CPUs (Config.VCPUs); by
// default one for each CPU it names, or defaultCPUs'.
func setCPUs(cfg *container.Config, s *runSpec) {
	cfg.CpusetCpus, cfg.CpusetMems = s.cpusetCpus, s.cpusetMems
	def := defaultCPUs(runtime.NumCPU())
	if n := len(cfg.CPUSet()); n > 0 {
		def = min(n, vm.MaxCPUs)
	}
	cfg.SetNanoCPUs(cmp.Or(s.nanoCPUs, int64(def)*1e9))
}

// checkCPUSet checks --cpuset-cpus and --cpuset-mems against this
// machine, as Docker's daemon does, for a container that runs in its own
// VM unless member is set.
func checkCPUSet(cpus, mems string, member bool) error {
	if err := container.CheckCPUSet(cpus, mems, vm.HostCPUs(), vm.HostNUMANodes()); err != nil {
		return err
	}
	if member && cpus != "" {
		return container.ErrMemberCPUSet
	}
	return nil
}

// parseNanoCPUs reads --cpus, a number of CPUs, in billionths of one. None,
// and 0, are 0.
func parseNanoCPUs(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.Abs(n) > 1e6 {
		return 0, fmt.Errorf("invalid --cpus %q", s)
	}
	return int64(math.Round(n * 1e9)), nil
}

// cpuTime checks the CPU time a container is to have against a host with so
// many logical processors, given as --cpus gives it, or as --cpu-quota and
// --cpu-period do, and returns it in billionths of a CPU: 0 if it is not
// limited.
func cpuTime(nano, quota, period int64, host int) (int64, error) {
	// Docker's words.
	if nano > 0 && quota > 0 {
		return 0, errors.New("conflicting options: Nano CPUs and CPU Quota cannot both be set")
	}
	if nano > 0 && period > 0 {
		return 0, errors.New("conflicting options: Nano CPUs and CPU Period cannot both be set")
	}
	if nano == 0 {
		var err error
		if nano, err = container.QuotaNanoCPUs(quota, period); err != nil || nano == 0 {
			return 0, err
		}
		// A quota is a limit, and may be above what there is.
		nano = min(max(nano, 1e7), int64(min(host, vm.MaxCPUs))*1e9)
	}
	most := min(host, vm.MaxCPUs)
	switch {
	case nano >= 1e7 && nano <= int64(most)*1e9:
		return nano, nil
	case most < host:
		return 0, fmt.Errorf("--cpus must be between 0.01 and %d", most)
	}
	return 0, fmt.Errorf("--cpus must be between 0.01 and %d, the logical processors on this machine", most)
}

// parseCPUs reads build's --cpus: a whole number of vCPUs for each RUN
// step, from 1 to the host's logical processors. Empty means defaultCPUs.
func parseCPUs(s string, host int) (int, error) {
	most := min(host, vm.MaxCPUs)
	s = strings.TrimSpace(s)
	if s == "" {
		return defaultCPUs(host), nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		if _, ferr := strconv.ParseFloat(s, 64); ferr == nil {
			return 0, fmt.Errorf("--cpus counts a RUN step's vCPUs; give a whole number, not %s", s)
		}
		return 0, fmt.Errorf("invalid --cpus %q", s)
	}
	if n < 1 || n > most {
		if most < host {
			return 0, fmt.Errorf("--cpus must be between 1 and %d", most)
		}
		return 0, fmt.Errorf("--cpus must be between 1 and %d, the logical processors on this machine", most)
	}
	return n, nil
}
