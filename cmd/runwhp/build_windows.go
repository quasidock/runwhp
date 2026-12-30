//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/buildtrace"
	"github.com/quasidock/runwhp/internal/hostcheck"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/vmm"
)

const buildUsage = `Usage: runwhp build [flags] PATH | -

Build an image from a Dockerfile, as docker build does, running each RUN,
COPY and ADD in a guest of its own. PATH is the build context, a directory;
- reads the Dockerfile from stdin, with no context.

  -t, --tag NAME         name the image (repeatable); untagged without one
  -f, --file FILE        the Dockerfile; PATH\Dockerfile by default, - for stdin
      --build-arg K[=V]  set a build argument; K alone takes it from the
                         environment (repeatable)
      --target STAGE     build this stage, and the stages it needs
      --no-cache         run every step, though the cache has it
      --pull             pull every FROM image, though it is in the store
  -q, --quiet            print only the image ID
      --iidfile FILE     write the image ID to FILE
      --network MODE     RUN steps' network: default (runwhp's user
                         network), host (whose localhost is the host's)
                         or none
      --allow network.host
                         let RUN --network=host steps run on the host's
                         network (repeatable)
      --add-host NAME:IP add an /etc/hosts entry to RUN steps (repeatable)
      --label K=V        set a label on the image (repeatable)
      --secret id=ID[,src=FILE|,env=VAR]
                         a secret for RUN --mount=type=secret (repeatable)
      --ssh ID[=PATH[,PATH]]
                         an agent for RUN --mount=type=ssh: an agent's named
                         pipe, or key files; default alone is SSH_AUTH_SOCK's,
                         or Windows's OpenSSH agent (repeatable)
      --build-context NAME=VALUE
                         a context FROM NAME, COPY --from=NAME and RUN
                         --mount from=NAME take, before a stage or image
                         of that name: a directory, docker-image://REF, or
                         a git or URL context (repeatable)
  -o, --output DEST|type=local,dest=DIR|type=tar,dest=FILE|-
                         write the image's files to a directory, or a tar
                         (- for stdout), and record no image unless
                         type=image is asked too (repeatable)
      --cache-from REF|type=registry,ref=REF|type=local,src=DIR[,tag=TAG]
                         read steps' results from a cache --cache-to wrote, or
                         from an image built with an inline one; one that
                         cannot be read is passed over (repeatable)
      --cache-to type=registry,ref=REF|type=local,dest=DIR[,tag=TAG]|type=inline
                         write the build's steps' results and their layers
                         to a registry or a directory, or the results alone
                         into the image. mode=min, the default, holds the
                         image's layers, mode=max every step's;
                         ignore-error=true has a failure not fail the
                         build (repeatable)
      --platform P       the image's platform, as os/arch[/variant]; the
                         host's, or DOCKER_DEFAULT_PLATFORM's, by default.
                         RUN steps of another run under QEMU
  -m, --memory SIZE      each RUN step's memory; half this machine's by default,
                         and 2g for a FreeBSD image
      --cpus N           each RUN step's vCPUs; the host's, up to 4, by default
      --progress MODE    plain (the default), auto, or quiet, as -q
      --debug            the guests' kernel consoles and runwhp's steps
`

// buildEntitlements reads --allow's entitlements, each comma-separated, as
// buildx does: whether network.host is among them. security.insecure is
// taken, as runwhp grants RUN --security=insecure without it.
func buildEntitlements(allow []string) (networkHost bool, err error) {
	for _, a := range allow {
		for e := range strings.SplitSeq(a, ",") {
			switch e = strings.TrimSpace(e); e {
			case "network.host":
				networkHost = true
			case "security.insecure":
			default:
				return false, fmt.Errorf("invalid value %s: unknown entitlement %s", a, e)
			}
		}
	}
	return networkHost, nil
}

func cmdBuild(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlags("build", buildUsage)
	var tags, buildArgs, hosts, labels, secrets, sshs, contexts, outputs, allow, cacheFrom, cacheTo listFlag
	fs.Var(&tags, "t", "")
	fs.Var(&tags, "tag", "")
	file := fs.String("f", "", "")
	fs.StringVar(file, "file", "", "")
	fs.Var(&buildArgs, "build-arg", "")
	target := fs.String("target", "", "")
	noCache := fs.Bool("no-cache", false, "")
	pull := fs.Bool("pull", false, "")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	iidfile := fs.String("iidfile", "", "")
	network := fs.String("network", "default", "")
	fs.Var(&allow, "allow", "")
	fs.Var(&hosts, "add-host", "")
	fs.Var(&labels, "label", "")
	fs.Var(&secrets, "secret", "")
	fs.Var(&sshs, "ssh", "")
	fs.Var(&contexts, "build-context", "")
	fs.Var(&outputs, "o", "")
	fs.Var(&outputs, "output", "")
	fs.Var(&cacheFrom, "cache-from", "")
	fs.Var(&cacheTo, "cache-to", "")
	platform := fs.String("platform", "", "")
	memory := fs.String("m", "", "")
	fs.StringVar(memory, "memory", "", "")
	cpus := fs.String("cpus", "", "")
	progressMode := fs.String("progress", "plain", "")
	debug := fs.Bool("debug", false, "")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		errorf("build takes exactly one PATH, or -")
		fs.Usage()
		return 2
	}
	switch *progressMode {
	case "plain", "auto", "tty":
	case "quiet":
		*quiet = true
	default:
		errorf("--progress %s: want plain, auto or quiet", *progressMode)
		return 2
	}
	if *platform == "" {
		*platform = os.Getenv(defaultPlatformEnv)
	}
	targetPlatform, err := buildPlatform(*platform)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	var noNetwork, hostNetwork bool
	switch *network {
	case "default", "user", "":
	case "host":
		hostNetwork = true
	case "none":
		noNetwork = true
	default:
		errorf("--network %s: want default, host or none", *network)
		return 2
	}
	allowHost, err := buildEntitlements(allow)
	if err != nil {
		errorf("%v", err)
		return 2
	}
	opts := build.Options{Target: *target, NoCache: *noCache, NoNetwork: noNetwork, HostNetwork: hostNetwork, AllowNetworkHost: allowHost,
		Hosts: hosts, Platform: targetPlatform, BuildArgs: map[string]string{}, Labels: map[string]string{}, Secrets: map[string]build.Secret{}}
	for _, a := range buildArgs {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			if v, ok = os.LookupEnv(k); !ok {
				continue // as Docker's client: unset, so not passed
			}
		}
		opts.BuildArgs[k] = v
	}
	for _, l := range labels {
		k, v, _ := strings.Cut(l, "=")
		opts.Labels[k] = v
	}
	var refs []string
	for _, t := range tags {
		n, err := image.Normalize(t)
		if err != nil {
			errorf("invalid argument %q for \"-t, --tag\" flag: %v", t, err)
			return 2
		}
		if strings.Contains(t, "@") {
			errorf("invalid argument %q for \"-t, --tag\" flag: a tag cannot name a digest", t)
			return 2
		}
		refs = append(refs, n)
	}
	mem, err := parseMemory(*memory)
	if err != nil {
		errorf("%v", err)
		return 2
	}
	ncpu, err := parseCPUs(*cpus, runtime.NumCPU())
	if err != nil {
		errorf("%v", err)
		return 2
	}

	outs, err := parseOutputs(outputs, isConsole(stdout))
	if err != nil {
		errorf("%v", err)
		return 2
	}
	importing, exporting, err := cacheSpecs(cacheFrom, cacheTo, "")
	if err != nil {
		errorf("%v", err)
		return 2
	}

	// The Dockerfile and the context; a remote one is fetched once the
	// store is open.
	path := fs.Arg(0)
	var remoteDockerfile []byte
	switch {
	case build.IsRemote(path):
		if *file == "-" {
			var err error
			if remoteDockerfile, err = io.ReadAll(stdin); err != nil {
				errorf("reading the Dockerfile from stdin: %v", err)
				return 1
			}
		}
	case path == "-":
		if *file != "" && *file != "-" {
			errorf("a Dockerfile from stdin takes no -f")
			return 2
		}
		data, err := io.ReadAll(stdin)
		if err != nil {
			errorf("reading the Dockerfile from stdin: %v", err)
			return 1
		}
		opts.Dockerfile, opts.DockerfileName = data, "Dockerfile"
	default:
		dockerfile := *file
		var data []byte
		if dockerfile == "-" {
			var err error
			if data, err = io.ReadAll(stdin); err != nil {
				errorf("reading the Dockerfile from stdin: %v", err)
				return 1
			}
		}
		var err error
		if err = openBuildContext(&opts, path, dockerfile, data); err != nil {
			errorf("%v", err)
			return 1
		}
	}

	root, release, ok := hold()
	if !ok {
		return 1
	}
	defer release()
	sweepStore(root, func(string, ...any) {})
	ctx, stop := interruptible()
	defer stop()

	for _, s := range secrets {
		sec, cleanup, err := parseSecret(root, s)
		if err != nil {
			errorf("%v", err)
			return 2
		}
		defer cleanup()
		opts.Secrets[sec.id] = build.Secret{Path: sec.path}
	}
	var specs []sshSpec
	for _, s := range sshs {
		spec, err := parseSSH(s)
		if err != nil {
			errorf("%v", err)
			return 2
		}
		specs = append(specs, spec)
	}
	agents, closeAgents, err := openSSH(specs)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer closeAgents()
	opts.SSH = agents
	if build.IsRemote(path) {
		dockerfile := *file
		if dockerfile == "-" {
			dockerfile = ""
		}
		closeRemote, err := openRemoteContext(ctx, &opts, root, path, dockerfile, remoteDockerfile)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		defer closeRemote()
	}
	var closeContexts func()
	if opts.Contexts, closeContexts, err = parseBuildContexts(ctx, contexts, fetchOptions(root, &opts)); err != nil {
		errorf("%v", err)
		return 1
	}
	defer closeContexts()

	out := io.Writer(stderr)
	if *quiet {
		out = nil
	}
	res, err := buildImage(ctx, root, buildRequest{opts: opts, refs: refs, pull: *pull, memory: mem, memoryGiven: *memory != "", cpus: ncpu, debug: *debug,
		outputs: outs, stdout: stdout, cacheFrom: importing, cacheTo: exporting}, out)
	if err != nil {
		if ctx.Err() != nil {
			errorf("build cancelled")
			return 130
		}
		var le *build.LocatedError
		var re recordError
		switch {
		case errors.As(err, &re):
			errorf("%v", re.err)
		case errors.As(err, &le):
			fmt.Fprintln(stderr, le.Excerpt())
			fallthrough
		default:
			fmt.Fprintf(stderr, "ERROR: failed to build: failed to solve: %v\n", err)
		}
		return 1
	}
	if !recordsImage(outs) {
		// No image to name: as buildx, neither --iidfile nor -q's ID.
		if len(res.Warnings) > 0 && !*quiet {
			fmt.Fprintf(stderr, "\n %d warning%s found:\n", len(res.Warnings), plural(len(res.Warnings)))
			for _, w := range res.Warnings {
				fmt.Fprintf(stderr, " - %s\n", w)
			}
		}
		return 0
	}
	if *iidfile != "" {
		if err := writeFileAtomically(*iidfile, func(w io.Writer) error {
			_, err := io.WriteString(w, res.ID)
			return err
		}); err != nil {
			errorf("writing %s: %v", *iidfile, err)
			return 1
		}
	}
	if len(res.Warnings) > 0 && !*quiet {
		fmt.Fprintf(stderr, "\n %d warning%s found:\n", len(res.Warnings), plural(len(res.Warnings)))
		for _, w := range res.Warnings {
			fmt.Fprintf(stderr, " - %s\n", w)
		}
	}
	if *quiet {
		fmt.Fprintln(stdout, res.ID)
	}
	return 0
}

// openBuildContext fills a build's Dockerfile and context from the
// directory path: the Dockerfile is data, if given, or the file dockerfile,
// relative to the working directory, or path\Dockerfile if empty.
func openBuildContext(opts *build.Options, path, dockerfile string, data []byte) error {
	switch {
	case data != nil:
		dockerfile = ""
	case dockerfile == "":
		dockerfile = filepath.Join(path, "Dockerfile")
	}
	if dockerfile != "" {
		var err error
		if data, err = os.ReadFile(dockerfile); err != nil {
			return fmt.Errorf("failed to read dockerfile: %w", err)
		}
	}
	opts.Dockerfile = data
	opts.DockerfileName = cmpOr(filepath.Base(dockerfile), "Dockerfile")
	ignore, err := build.ReadIgnore(path, dockerfile)
	if err != nil {
		return fmt.Errorf("reading .dockerignore: %w", err)
	}
	opts.Context, err = build.NewContext(path, ignore)
	return err
}

// buildRequest is a build to run: what build's flags ask for, or a compose
// service's build section.
type buildRequest struct {
	opts   build.Options
	refs   []string // the names to give the image, normalized
	pull   bool     // pull every FROM image, though it is in the store
	memory uint64   // each step's guest
	// memoryGiven says that memory was asked for, and is not the default,
	// which a FreeBSD step's guest has another of.
	memoryGiven bool
	cpus        int
	debug       bool
	// outputs are -o's; stdout is where a tar to stdout goes.
	outputs []buildOutput
	stdout  io.Writer
	// cacheFrom and cacheTo are the caches to read and to write.
	cacheFrom, cacheTo []buildcache.Spec
}

// recordError is a failure to record a built image, which build reports
// as one of runwhp's own errors rather than as a failed solve.
type recordError struct{ err error }

func (e recordError) Error() string { return e.err.Error() }
func (e recordError) Unwrap() error { return e.err }

// buildImage builds an image and records it under its names, or untagged,
// writing BuildKit's plain progress to out, or nothing if out is nil. The
// caller holds the store from prunes.
func buildImage(ctx context.Context, root string, req buildRequest, out io.Writer) (*build.Result, error) {
	defer boottrace.Report(os.Stderr)
	defer buildtrace.Report(os.Stderr)
	if err := hostcheck.Need(); err != nil {
		return nil, recordError{err}
	}
	if _, err := vmm.ResolveKernel(ctx, root, vmm.ExplicitKernel(""), image.PullMissing); err != nil {
		return nil, recordError{err}
	}
	group := build.NewGroup(buildVM(root, req), buildWorkers(), build.NewProgress(out, time.Now))
	defer group.Close()
	req.opts.Group = group
	res, from, err := buildInGroup(ctx, root, req)
	if err != nil {
		return nil, err
	}
	return res, exportCaches(ctx, root, req, res, from)
}

// buildVM is the worker of the build req asks for.
func buildVM(root string, req buildRequest) *build.VM {
	policy := image.PullMissing
	if req.pull {
		policy = image.PullAlways
	}
	var bsd uint64
	if req.memoryGiven {
		bsd = req.memory
	}
	return &build.VM{Root: root, Images: image.Open(root), Policy: policy, Memory: req.memory, FreeBSDMemory: bsd, CPUs: req.cpus,
		StorageSize: defaultDiskSize, Kernel: vmm.ExplicitKernel(""), Debug: req.debug,
		Spawn: func(ctx context.Context) (build.GuestHost, error) { return spawnBuildWorker(ctx, root) }}
}

// buildInGroup is buildImage for one build of req.opts.Group's, whose
// kernel is in the store. It leaves the caches to write to exportCaches,
// and returns those it read.
func buildInGroup(ctx context.Context, root string, req buildRequest) (*build.Result, []*buildcache.Source, error) {
	opts := req.opts
	progress := opts.Group.Progress()
	opts.TempDir = filepath.Join(root, "tmp")
	if err := os.MkdirAll(opts.TempDir, 0o755); err != nil {
		return nil, nil, recordError{err}
	}
	worker := buildVM(root, req)
	is := worker.Images
	from := importCaches(ctx, is, req)
	for _, s := range from {
		opts.CacheFrom = append(opts.CacheFrom, s)
	}
	for _, s := range req.cacheTo {
		opts.InlineCache = opts.InlineCache || s.Type == "inline"
	}
	res, err := build.Build(ctx, worker, buildcache.Open(root), opts)
	if err != nil {
		return nil, nil, err
	}
	if err := exportOutputs(ctx, worker, progress, res.Config, req.outputs, req.stdout); err != nil {
		return nil, nil, err
	}
	if !recordsImage(req.outputs) {
		return res, from, nil
	}

	rec := buildtrace.Begin("exporting to image")
	defer rec.End()
	v := progress.Vertex(vertexName(opts, "exporting to image"))
	v.Log("exporting layers done")
	if opts.InlineCache {
		v.Log("preparing layers for inline cache done")
	}
	if len(req.refs) == 0 {
		if _, err := is.Record("", res.Config); err != nil {
			v.End(err)
			return nil, nil, recordError{err}
		}
		v.Log("writing image %s done", res.ID)
	} else {
		v.Log("writing image %s done", res.ID)
		for _, r := range req.refs {
			if _, err := is.Record(r, res.Config); err != nil {
				v.End(err)
				return nil, nil, recordError{err}
			}
			v.Log("naming to %s done", r)
		}
	}
	v.End(nil)
	return res, from, nil
}

// buildWorkers is how many guests a build runs at once, each in a process
// of its own: RUNWHP_BUILD_WORKERS, or one for every four logical
// processors, from one to four, as each guest has up to four vCPUs.
func buildWorkers() int {
	if n, err := strconv.Atoi(os.Getenv("RUNWHP_BUILD_WORKERS")); err == nil && n > 0 {
		return n
	}
	return min(4, max(1, runtime.NumCPU()/4))
}

// buildSecret is a --secret: its id, and the file that holds it.
type buildSecret struct{ id, path string }

// parseSecret reads --secret id=ID[,src=FILE|,env=VAR][,type=file|env]. A
// secret from the environment is written to a file in the store's tmp,
// which cleanup removes.
func parseSecret(root, s string) (buildSecret, func(), error) {
	var sec buildSecret
	var env string
	for _, f := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return sec, nil, fmt.Errorf("--secret %s: want KEY=VALUE fields", s)
		}
		switch strings.ToLower(k) {
		case "id":
			sec.id = v
		case "src", "source":
			sec.path = v
		case "env":
			env = v
		case "type":
			if v != "file" && v != "env" {
				return sec, nil, fmt.Errorf("--secret %s: unsupported type %q", s, v)
			}
		default:
			return sec, nil, fmt.Errorf("--secret %s: unexpected key %q", s, k)
		}
	}
	if sec.id == "" {
		return sec, nil, fmt.Errorf("--secret %s: id is required", s)
	}
	if sec.path == "" && env == "" {
		env = sec.id // as Docker's client: the environment variable of that name
		if _, ok := os.LookupEnv(env); !ok {
			sec.path = sec.id
		}
	}
	if sec.path != "" {
		abs, err := filepath.Abs(sec.path)
		if err != nil {
			return sec, nil, err
		}
		sec.path = abs
		if _, err := os.Stat(abs); err != nil {
			return sec, nil, fmt.Errorf("--secret %s: %w", s, err)
		}
		return sec, func() {}, nil
	}
	v, ok := os.LookupEnv(env)
	if !ok {
		return sec, nil, fmt.Errorf("--secret %s: environment variable %s is not set", s, env)
	}
	dir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return sec, nil, err
	}
	f, err := os.CreateTemp(dir, "secret-*")
	if err != nil {
		return sec, nil, err
	}
	_, err = io.Copy(f, bytes.NewBufferString(v))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return sec, nil, err
	}
	sec.path = f.Name()
	return sec, func() { os.Remove(f.Name()) }, nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
