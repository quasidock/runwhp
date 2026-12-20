//go:build windows && compose

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/docker/go-units"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerfmt"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/vmm"
)

const composeUsage = `Usage: runwhp compose [-f FILE]... [-p NAME] [--project-directory DIR]
                      [--profile PROFILE]... [--env-file FILE]... COMMAND [ARGS...]

Run a compose.yaml's services as Docker Compose runs them: each container
in a runwhp of its own, in the background, on the project's networks,
named and labelled as Docker Compose names and labels its own.

Commands:
  up [flags] [SERVICE...]          create and start the services' containers, and follow
                                   their output unless -d
  down [flags]                     stop and remove the project's containers and networks
  create [flags] [SERVICE...]      create the containers, ready to start
  start | stop | restart | kill | pause | unpause [SERVICE...]
  rm [-f] [-s] [SERVICE...]        remove stopped containers
  ps [flags] [SERVICE...]          list the project's containers
  logs [flags] [SERVICE...]        print the containers' output
  exec [flags] SERVICE COMMAND...  run a command in a service's container
  run [flags] SERVICE [COMMAND...] run a one-off container of a service
  build [flags] [SERVICE...]       build the services' images
  pull [SERVICE...]                pull the services' images
  push [SERVICE...]                push the images built for services
  config [flags]                   print the project as it is read
  images [SERVICE...]              list the images the containers use
  port [--index N] SERVICE PORT    print the host address of a published port
  top [SERVICE...]                 list the processes of the running containers
  stats [flags] [SERVICE]          show what the containers use
  cp [flags] SERVICE:SRC DEST      copy files out of a service's container, or into
                                   its containers (and the other way round)
  export [flags] SERVICE           write a tar of a service container's files
  commit [flags] SERVICE [REPO]    make an image of a service's container
  attach [flags] SERVICE           attach to a service's container
  wait [--down-project] SERVICE... wait for the services' containers to stop
  scale [--no-deps] SERVICE=N...   run N containers of each service
  volumes [-q] [SERVICE...]        list the project's volumes
  events [--json] [SERVICE...]     print what happens to the containers as it happens
  publish [flags] REPOSITORY[:TAG] push the project's compose files as an OCI artifact,
                                   which -f oci://REPOSITORY[:TAG] reads
  ls [-a] [-q] [--format FMT]      list projects
  watch [flags] [SERVICE...]       bring the services up, then sync, restart or rebuild them
                                   as their develop.watch rules say when their files change
  version                          print the version

Run 'runwhp compose COMMAND -h' for a command's flags. The project is
the compose.yaml (or compose.yml, docker-compose.yaml, docker-compose.yml)
in this directory or the nearest above it, or the files -f or COMPOSE_FILE
name; its name is -p's, COMPOSE_PROJECT_NAME's, the files', or the
directory's.
`

func numCPU() int { return runtime.NumCPU() }

// composeBuild says this is runwhp-compose.exe, which runs compose for
// runwhp.exe, apart from it: compose-go's dependencies take some 8 ms to
// start, which no other runwhp process should pay.
const composeBuild = true

// composeCtx is a compose command's project and where it writes.
type composeCtx struct {
	root           string
	load           compose.LoadOptions
	stdin          io.Reader
	stdout, stderr io.Writer
	store          *container.Store
	// project is nil when the command found no compose file and works on
	// the containers labelled with name alone.
	project *types.Project
	name    string
	colour  bool
	mu      sync.Mutex // orders progress lines

	// replacing, while attached up follows output, hears of each container
	// that up or watch has stopped to replace it, and relook has it look at
	// the store at once, as one is made to replace another; changing counts
	// the changes watch has under way, during which attached up goes on
	// though no container runs.
	replacing func(*container.Container)
	relook    func()
	changing  atomic.Int32
}

// madeToReplace has attached up look at the store, so that it tells of a
// container made to replace another before the other stops, as Docker
// Compose does.
func (c *composeCtx) madeToReplace() {
	c.mu.Lock()
	h := c.relook
	c.mu.Unlock()
	if h != nil {
		h()
	}
}

// stoppedToReplace tells attached up of a container stopped to be replaced.
func (c *composeCtx) stoppedToReplace(ct *container.Container) {
	c.mu.Lock()
	h := c.replacing
	c.mu.Unlock()
	if h == nil {
		return
	}
	if fresh, err := c.store.Get(ct.ID); err == nil {
		h(fresh)
	}
}

// cmdCompose runs runwhp compose. It returns 1 when a command fails, 2 for
// a usage error, and a container's exit code where Docker Compose does.
func cmdCompose(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlags("compose", composeUsage)
	var files, profiles, envFiles, insecure listFlag
	var name, dir, ansi, progress string
	fs.Var(&files, "f", "")
	fs.Var(&files, "file", "")
	fs.StringVar(&name, "p", "", "")
	fs.StringVar(&name, "project-name", "", "")
	fs.StringVar(&dir, "project-directory", "", "")
	fs.Var(&profiles, "profile", "")
	fs.Var(&envFiles, "env-file", "")
	fs.StringVar(&ansi, "ansi", "auto", "")
	fs.StringVar(&progress, "progress", "", "")
	fs.Var(&insecure, "insecure-registry", "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprint(stderr, composeUsage)
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	c := &composeCtx{root: root, stdin: stdin, stdout: stdout, stderr: stderr, store: container.Open(root),
		load: compose.LoadOptions{Files: files, ProjectDir: dir, Name: name, Profiles: profiles, EnvFiles: envFiles, Warnings: stderr,
			OCI: &compose.OCILoader{Cache: filepath.Join(root, "compose", "oci"), Insecure: insecure,
				Remote: []remote.Option{remote.WithAuthFromKeychain(image.Keychain)}}}}
	switch ansi {
	case "always":
		c.colour = true
	case "never":
	default:
		c.colour = vmm.IsTerminal(os.Stdout)
	}
	sub, rest := fs.Arg(0), fs.Args()[1:]
	switch sub {
	case "up":
		return c.cmdUp(rest, false)
	case "create":
		return c.cmdUp(rest, true)
	case "down":
		return c.cmdDown(rest)
	case "start", "stop", "restart", "kill", "pause", "unpause":
		return c.cmdLifecycle(sub, rest)
	case "rm":
		return c.cmdRm(rest)
	case "ps":
		return c.cmdPs(rest)
	case "logs":
		return c.cmdLogs(rest)
	case "exec":
		return c.cmdExec(rest)
	case "run":
		return c.cmdRun(rest)
	case "build":
		return c.cmdBuild(rest)
	case "pull":
		return c.cmdPull(rest)
	case "push":
		return c.cmdPush(rest)
	case "config":
		return c.cmdConfig(rest)
	case "images":
		return c.cmdImages(rest)
	case "port":
		return c.cmdPort(rest)
	case "top":
		return c.cmdTop(rest)
	case "stats":
		return c.cmdStats(rest)
	case "cp":
		return c.cmdCp(rest)
	case "export":
		return c.cmdExport(rest)
	case "commit":
		return c.cmdCommit(rest)
	case "attach":
		return c.cmdAttach(rest)
	case "wait":
		return c.cmdWait(rest)
	case "scale":
		return c.cmdScale(rest)
	case "volumes":
		return c.cmdVolumes(rest)
	case "events":
		return c.cmdEvents(rest)
	case "publish":
		return c.cmdPublish(rest)
	case "ls":
		return c.cmdLs(rest)
	case "watch":
		return c.cmdWatch(rest)
	case "version":
		fmt.Fprintf(stdout, "runwhp compose version %s (compose-go)\n", compose.Version())
		return 0
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, composeUsage)
		return 0
	}
	fmt.Fprintf(stderr, "runwhp: unknown compose command %q\n\n%s", sub, composeUsage)
	return 2
}

// open loads the project. Without a compose file, a command that may work
// on labels alone does, if it has a project name.
func (c *composeCtx) open(ctx context.Context, needFile bool) error {
	p, err := compose.Load(ctx, c.load)
	if err == nil {
		c.project, c.name = p, p.Name
		return nil
	}
	if !needFile && strings.Contains(err.Error(), "no configuration file provided") {
		name := c.load.Name
		if name == "" {
			name = os.Getenv("COMPOSE_PROJECT_NAME")
		}
		if name != "" {
			c.name = name
			return nil
		}
	}
	return err
}

// printErr reports an error, each of several joined on a line of its own.
func printErr(err error) {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			printErr(e)
		}
		return
	}
	errorf("%v", err)
}

// event writes a progress line, as Docker Compose writes them when its
// output is not a console: " Container app-1 Started ".
func (c *composeCtx) event(kind, name, status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.stderr, " %s %s %s \n", kind, name, status)
}

// warn writes a warning, as compose-go's are written.
func (c *composeCtx) warn(format string, a ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.stderr, "runwhp: compose: warning: "+format+"\n", a...)
}

// projectContainers are the project's containers, found by their labels,
// one-offs too if oneoff, by name.
func (c *composeCtx) projectContainers(oneoff bool) ([]*container.Container, error) {
	all, err := c.store.List()
	if err != nil {
		return nil, err
	}
	var out []*container.Container
	for _, ct := range all {
		l := ct.Config.Labels
		if l[compose.LabelProject] != c.name || !oneoff && l[compose.LabelOneoff] == "True" {
			continue
		}
		out = append(out, ct)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// serviceContainers are the containers of services, all if none is named,
// by name.
func (c *composeCtx) serviceContainers(services []string, oneoff bool) ([]*container.Container, error) {
	cs, err := c.projectContainers(oneoff)
	if err != nil || len(services) == 0 {
		return cs, err
	}
	var out []*container.Container
	for _, ct := range cs {
		if slices.Contains(services, serviceOf(ct)) {
			out = append(out, ct)
		}
	}
	return out, nil
}

// checkServices refuses services the project does not have.
func (c *composeCtx) checkServices(names []string) error {
	if c.project == nil {
		return nil
	}
	for _, n := range names {
		if _, ok := c.project.Services[n]; !ok {
			return fmt.Errorf("no such service: %s", n)
		}
	}
	return nil
}

func serviceOf(ct *container.Container) string { return ct.Config.Labels[compose.LabelService] }

func numberOf(ct *container.Container) int {
	n, _ := strconv.Atoi(ct.Config.Labels[compose.LabelNumber])
	return n
}

// shortName is a container's name less its project's, as Docker Compose
// prefixes its output with it: web-1.
func (c *composeCtx) shortName(ct *container.Container) string {
	return strings.TrimPrefix(ct.Name, c.name+"-")
}

// composeFlags makes a compose command's flag set.
func composeFlags(name, usage string) *flag.FlagSet { return newFlags("compose "+name, usage) }

// interruptibleTwice returns a context that ends on Ctrl+C, a channel that
// is closed on a second, and the stop.
func interruptibleTwice() (context.Context, <-chan struct{}, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan struct{})
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigs:
			cancel()
		case <-ctx.Done():
			return
		}
		select {
		case <-sigs:
			close(second)
		case <-time.After(24 * time.Hour):
		}
	}()
	return ctx, second, func() { signal.Stop(sigs); cancel() }
}

func (c *composeCtx) cmdPs(args []string) int {
	fs := composeFlags("ps", `Usage: runwhp compose ps [-a] [-q] [--services] [--status STATUS]... [--no-trunc] [--format FORMAT] [SERVICE...]

List the project's containers: running ones, or all with -a. --format
takes table, json (an object a line) or a Go template, with Docker
Compose's fields.
`)
	all := fs.Bool("a", false, "")
	fs.BoolVar(all, "all", false, "")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	services := fs.Bool("services", false, "")
	noTrunc := fs.Bool("no-trunc", false, "")
	var statuses listFlag
	fs.Var(&statuses, "status", "")
	format := fs.String("format", "", "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	ctx := context.Background()
	if err := c.open(ctx, false); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.checkServices(fs.Args()); err != nil {
		errorf("%v", err)
		return 1
	}
	cs, err := c.serviceContainers(fs.Args(), true)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	var shown []*container.Container
	for _, ct := range cs {
		word := stateWord(ct.State)
		switch {
		case len(statuses) > 0 && !slices.Contains(statuses, word):
		case len(statuses) == 0 && !*all && word != "running" && word != "paused" && word != "restarting":
		default:
			shown = append(shown, ct)
		}
	}
	now := time.Now()
	switch {
	case *services:
		var names []string
		for _, ct := range shown {
			if s := serviceOf(ct); !slices.Contains(names, s) {
				names = append(names, s)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintln(c.stdout, n)
		}
	default:
		if *quiet {
			*format = "{{.ID}}"
			*noTrunc = true
		}
		var rows []any
		for _, ct := range shown {
			rows = append(rows, &composePsRow{ct: ct, project: c.name, now: now, trunc: !*noTrunc})
		}
		if err := dockerfmt.Write(c.stdout, dockerfmt.Or(*format, composePsTable), composePsHeader, rows); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	return 0
}

// composePsTable is Docker Compose's ps table.
const composePsTable = "table {{.Name}}\t{{.Image}}\t{{.Command}}\t{{.Service}}\t{{.RunningFor}}\t{{.Status}}\t{{.Ports}}"

var composePsHeader = dockerfmt.Header{
	"ID": "CONTAINER ID", "Name": "NAME", "Names": "NAMES", "Project": "PROJECT", "Service": "SERVICE",
	"Image": "IMAGE", "Command": "COMMAND", "CreatedAt": "CREATED AT", "RunningFor": "CREATED",
	"Status": "STATUS", "Size": "SIZE", "Labels": "LABELS", "State": "STATE", "Health": "HEALTH",
	"ExitCode": "EXIT CODE", "Publishers": "PORTS", "Ports": "PORTS", "LocalVolumes": "LOCAL VOLUMES",
	"Mounts": "MOUNTS", "Networks": "NETWORKS",
}

// composePsRow is a container as Docker Compose's ps formats it.
type composePsRow struct {
	ct      *container.Container
	project string
	now     time.Time
	trunc   bool
}

// composePublisher is a published port as Docker Compose's ps shows it.
type composePublisher struct {
	URL           string
	TargetPort    uint16
	PublishedPort uint16
	Protocol      string
}

func (p composePublisher) String() string {
	return fmt.Sprintf("%d/%s -> %s:%d", p.TargetPort, p.Protocol, p.URL, p.PublishedPort)
}

func (r *composePsRow) ID() string {
	if r.trunc {
		return r.ct.Short()
	}
	return r.ct.ID
}

func (r *composePsRow) Name() string    { return r.ct.Name }
func (r *composePsRow) Names() string   { return r.ct.Name }
func (r *composePsRow) Service() string { return serviceOf(r.ct) }
func (r *composePsRow) Image() string   { return imageOf(r.ct.Config) }
func (r *composePsRow) Project() string { return r.project }
func (r *composePsRow) Size() string    { return "0B" }
func (r *composePsRow) State() string   { return stateWord(r.ct.State) }
func (r *composePsRow) ExitCode() int   { return r.ct.State.ExitCode }
func (r *composePsRow) Ports() string   { return portsOf(r.ct) }

func (r *composePsRow) Command() string {
	if r.trunc {
		return commandOf(r.ct.Config, 20)
	}
	return strconv.Quote(strings.Join(r.ct.Config.Args, " "))
}

func (r *composePsRow) CreatedAt() string {
	return r.ct.Config.Created.Local().Format("2006-01-02 15:04:05 -0700 MST")
}

func (r *composePsRow) RunningFor() string { return ago(r.now, r.ct.Config.Created) }
func (r *composePsRow) Status() string     { return statusText(r.ct.State, r.now) }

func (r *composePsRow) Health() string {
	if r.ct.State.Health != nil {
		return r.ct.State.Health.Status
	}
	return ""
}

func (r *composePsRow) Publishers() []composePublisher {
	out := []composePublisher{}
	for _, p := range container.Published(r.ct.Config, r.ct.State) {
		out = append(out, composePublisher{p.Host.Addr().String(), p.Guest, p.Host.Port(), p.Protocol()})
	}
	return out
}

func (r *composePsRow) LocalVolumes() string { return strconv.Itoa(len(r.ct.Config.Volumes)) }

func (r *composePsRow) Labels() string {
	var labels []string
	for _, k := range slices.Sorted(maps.Keys(r.ct.Config.Labels)) {
		labels = append(labels, k+"="+r.ct.Config.Labels[k])
	}
	return strings.Join(labels, ",")
}

func (r *composePsRow) Label(name string) string { return r.ct.Config.Labels[name] }

func (r *composePsRow) Networks() string {
	var names []string
	for _, a := range r.ct.Config.Networks {
		names = append(names, a.Name)
	}
	return strings.Join(names, ",")
}

func (r *composePsRow) Mounts() string {
	var names []string
	for _, v := range r.ct.Config.Volumes {
		names = append(names, v.Name)
	}
	return strings.Join(names, ",")
}

// MarshalJSON gives Docker Compose's ps --format json object, which,
// unlike the docker CLI's, escapes nothing for HTML.
func (r *composePsRow) MarshalJSON() ([]byte, error) {
	m := map[string]any{
		"Command": r.Command(), "CreatedAt": r.CreatedAt(), "Engine": "", "ExitCode": r.ExitCode(), "Health": r.Health(),
		"ID": r.ID(), "Image": r.Image(), "Labels": r.Labels(), "LocalVolumes": r.LocalVolumes(), "Mounts": r.Mounts(),
		"Name": r.Name(), "Names": r.Names(), "Networks": r.Networks(), "Ports": r.Ports(), "Project": r.Project(),
		"Publishers": r.Publishers(), "RunningFor": r.RunningFor(), "Service": r.Service(), "Size": r.Size(),
		"State": r.State(), "Status": r.Status(),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(m)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), err
}

func (c *composeCtx) cmdLs(args []string) int {
	fs := composeFlags("ls", `Usage: runwhp compose ls [-a] [-q] [--format table|json]

List projects: those with running containers, or all with -a.
`)
	all := fs.Bool("a", false, "")
	fs.BoolVar(all, "all", false, "")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	format := fs.String("format", "table", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 0 {
		return 2
	}
	if !composeTableOrJSON(*format) {
		return 1
	}
	cs, err := c.store.List()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	type project struct {
		Name, Status, ConfigFiles string
		counts                    map[string]int
	}
	byName := map[string]*project{}
	for _, ct := range cs {
		name := ct.Config.Labels[compose.LabelProject]
		if name == "" {
			continue
		}
		p := byName[name]
		if p == nil {
			p = &project{Name: name, ConfigFiles: ct.Config.Labels[compose.LabelConfigFiles], counts: map[string]int{}}
			byName[name] = p
		}
		p.counts[stateWord(ct.State)]++
	}
	var list []project
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		p := byName[name]
		if !*all && p.counts["running"] == 0 {
			continue
		}
		var parts []string
		for _, w := range slices.Sorted(maps.Keys(p.counts)) {
			parts = append(parts, fmt.Sprintf("%s(%d)", w, p.counts[w]))
		}
		p.Status = strings.Join(parts, ", ")
		list = append(list, *p)
	}
	switch {
	case *quiet:
		for _, p := range list {
			fmt.Fprintln(c.stdout, p.Name)
		}
	case *format == "json":
		out := []map[string]string{}
		for _, p := range list {
			out = append(out, map[string]string{"Name": p.Name, "Status": p.Status, "ConfigFiles": p.ConfigFiles})
		}
		data, _ := json.Marshal(out)
		fmt.Fprintln(c.stdout, string(data))
	default:
		tw := tabwriter.NewWriter(c.stdout, 20, 1, 3, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSTATUS\tCONFIG FILES")
		for _, p := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, p.Status, p.ConfigFiles)
		}
		tw.Flush()
	}
	return 0
}

func (c *composeCtx) cmdConfig(args []string) int {
	fs := composeFlags("config", `Usage: runwhp compose config [-q] [--services] [--volumes] [--networks] [--images] [--format yaml|json]

Print the project as it is read: interpolated, merged and normalized.
`)
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	services := fs.Bool("services", false, "")
	volumes := fs.Bool("volumes", false, "")
	networks := fs.Bool("networks", false, "")
	images := fs.Bool("images", false, "")
	format := fs.String("format", "yaml", "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	if err := c.open(context.Background(), true); err != nil {
		errorf("%v", err)
		return 1
	}
	p := c.project
	switch {
	case *quiet:
	case *services:
		for _, n := range dependencyOrder(p) {
			fmt.Fprintln(c.stdout, n)
		}
	case *volumes:
		for _, n := range slices.Sorted(maps.Keys(p.Volumes)) {
			fmt.Fprintln(c.stdout, n)
		}
	case *networks:
		for _, n := range slices.Sorted(maps.Keys(p.Networks)) {
			fmt.Fprintln(c.stdout, n)
		}
	case *images:
		for _, n := range dependencyOrder(p) {
			fmt.Fprintln(c.stdout, compose.ImageName(p.Name, p.Services[n]))
		}
	default:
		var data []byte
		var err error
		if *format == "json" {
			data, err = p.MarshalJSON()
		} else {
			data, err = p.MarshalYAML()
		}
		if err != nil {
			errorf("%v", err)
			return 1
		}
		c.stdout.Write(data)
	}
	return 0
}

// dependencyOrder is the project's services, each after what it depends
// on, by name otherwise, as config --services lists them.
func dependencyOrder(p *types.Project) []string {
	return orderBy(p, func(s types.ServiceConfig) []string { return slices.Sorted(maps.Keys(s.DependsOn)) })
}

// buildOrder is dependencyOrder, with each service also after those whose
// images its build's additional_contexts name as service:NAME.
func buildOrder(p *types.Project) []string {
	return orderBy(p, func(s types.ServiceConfig) []string {
		deps := slices.Sorted(maps.Keys(s.DependsOn))
		return append(deps, contextServices(s)...)
	})
}

// contextServices are the services s's build names as service:NAME
// contexts, in context-name order.
func contextServices(s types.ServiceConfig) []string {
	if s.Build == nil {
		return nil
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(s.Build.AdditionalContexts)) {
		if t, ok := strings.CutPrefix(s.Build.AdditionalContexts[k], types.ServicePrefix); ok {
			out = append(out, t)
		}
	}
	return out
}

// orderBy is the project's services, each after those deps names for it,
// by name otherwise.
func orderBy(p *types.Project, deps func(types.ServiceConfig) []string) []string {
	var out []string
	seen := map[string]bool{}
	var visit func(string)
	visit = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		s, ok := p.Services[n]
		if !ok {
			return
		}
		for _, d := range deps(s) {
			visit(d)
		}
		out = append(out, n)
	}
	for _, n := range slices.Sorted(maps.Keys(p.Services)) {
		visit(n)
	}
	return out
}

func (c *composeCtx) cmdImages(args []string) int {
	fs := composeFlags("images", `Usage: runwhp compose images [-q] [--format table|json] [SERVICE...]

List the images the project's containers use.
`)
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	format := fs.String("format", "table", "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	if !composeTableOrJSON(*format) {
		return 1
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	cs, err := c.serviceContainers(fs.Args(), true)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	imgs := map[string]*gc.Image{}
	if _, u, ok := loadStore(); ok {
		for _, img := range u.Images {
			imgs[img.ID()] = img
		}
	}
	// As Docker Compose's: by container name, an image once with -q.
	slices.SortFunc(cs, func(a, b *container.Container) int { return cmp.Compare(a.Name, b.Name) })
	type row struct {
		ID, ContainerName, Repository, Tag, Platform string
		Size                                         int64
		Created                                      time.Time
	}
	var rows []row
	for _, ct := range cs {
		r := row{ID: ct.Config.ImageID, ContainerName: ct.Name, Repository: "<none>", Tag: "<none>"}
		if ct.Config.ImageName != "" {
			r.Repository, r.Tag = image.Display(ct.Config.ImageName)
		}
		if img := imgs[ct.Config.ImageID]; img != nil {
			p := img.Platform()
			r.Platform = strings.Trim(p.OS+"/"+p.Architecture+"/"+p.Variant, "/")
			r.Size, r.Created = img.Size, img.Created()
		}
		rows = append(rows, r)
	}
	switch {
	case *quiet:
		var seen []string
		for _, r := range rows {
			if id := strings.TrimPrefix(r.ID, "sha256:"); !slices.Contains(seen, id) {
				seen = append(seen, id)
				fmt.Fprintln(c.stdout, id)
			}
		}
	case strings.EqualFold(*format, "json"):
		if rows == nil {
			rows = []row{}
		}
		data, _ := json.Marshal(rows)
		fmt.Fprintln(c.stdout, string(data))
	default:
		now := time.Now()
		tw := tabwriter.NewWriter(c.stdout, 20, 1, 3, ' ', 0)
		fmt.Fprintln(tw, "CONTAINER\tREPOSITORY\tTAG\tPLATFORM\tIMAGE ID\tSIZE\tCREATED")
		for _, r := range rows {
			created := ""
			if !r.Created.IsZero() {
				created = units.HumanDuration(now.Sub(r.Created)) + " ago"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.12s\t%s\t%s\n", r.ContainerName, r.Repository, r.Tag, r.Platform,
				strings.TrimPrefix(r.ID, "sha256:"), units.HumanSizeWithPrecision(float64(r.Size), 3), created)
		}
		tw.Flush()
	}
	return 0
}

// composeTableOrJSON reports whether format is table or json, which
// Docker Compose's ls and images take, and says why not as Docker Compose
// does if it is neither.
func composeTableOrJSON(format string) bool {
	switch strings.ToLower(format) {
	case "table", "json":
		return true
	}
	errorf("format value %q could not be parsed: parsing failed", format)
	return false
}

func (c *composeCtx) cmdPort(args []string) int {
	fs := composeFlags("port", `Usage: runwhp compose port [--index N] [--protocol tcp|udp] SERVICE PRIVATE_PORT

Print the host address a container's port is published on.
`)
	index := fs.Int("index", 1, "")
	protocol := fs.String("protocol", "tcp", "")
	if parseFlags(fs, args) != nil || fs.NArg() != 2 {
		fs.Usage()
		return 2
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	service, private := fs.Arg(0), fs.Arg(1)
	ct, err := c.running(service, *index)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	port, _, _ := strings.Cut(private, "/")
	proto := strings.ToLower(*protocol)
	var listed []string
	for _, p := range container.Published(ct.Config, ct.State) {
		if strconv.Itoa(int(p.Guest)) == port && p.Protocol() == proto {
			fmt.Fprintln(c.stdout, p.Host.String())
			return 0
		}
		listed = append(listed, fmt.Sprintf("%d/%s", p.Guest, p.Protocol()))
	}
	errorf("no port %s/%s for container %s: %s", port, proto, ct.Name, strings.Join(listed, ", "))
	return 1
}

// running is a service's running container number index.
func (c *composeCtx) running(service string, index int) (*container.Container, error) {
	cs, err := c.serviceContainers([]string{service}, false)
	if err != nil {
		return nil, err
	}
	for _, ct := range cs {
		if numberOf(ct) == index && ct.State.Status == container.Running {
			return ct, nil
		}
	}
	return nil, fmt.Errorf("service %q is not running", service)
}
