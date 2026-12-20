//go:build windows && compose

package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"golang.org/x/sync/errgroup"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/vmm"
)

// confirmPrompt asks a yes or no question on out, as compose rm asks it.
func confirmPrompt(in io.Reader, out io.Writer, question string) bool {
	fmt.Fprint(out, question)
	line, _ := bufio.NewReader(in).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

// follower follows containers' logs to one place, each line prefixed.
type follower struct {
	c       *composeCtx
	prefix  *compose.Prefixer
	filter  container.LogFilter
	follow  bool
	mu      sync.Mutex
	started map[string]bool
	wg      sync.WaitGroup
}

func (c *composeCtx) newFollower(names []string, prefix bool, filter container.LogFilter, follow bool) *follower {
	filter.Follow = follow
	return &follower{c: c, prefix: compose.NewPrefixer(compose.Width(names), c.colour, prefix), filter: filter,
		follow: follow, started: map[string]bool{}}
}

// add follows a container's log, once, until ctx ends or, unless
// following for good, the container stops.
func (f *follower) add(ctx context.Context, ct *container.Container, forGood bool) {
	f.mu.Lock()
	if f.started[ct.ID] {
		f.mu.Unlock()
		return
	}
	f.started[ct.ID] = true
	f.mu.Unlock()
	name := f.c.shortName(ct)
	out, errs := f.prefix.Writer(name, f.c.stdout), f.prefix.Writer(name, f.c.stderr)
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		defer out.Close()
		defer errs.Close()
		var p *container.LogPrinter
		for p == nil {
			var err error
			if p, err = container.NewLogPrinter(ct.Dir(), out, errs, f.filter); err != nil {
				if !f.follow || ctx.Err() != nil {
					return
				}
				p = nil
				time.Sleep(100 * time.Millisecond)
			}
		}
		defer p.Close()
		for {
			if _, err := p.Copy(); err != nil {
				errorf("container %s: %v", ct.Short(), err)
				return
			}
			if !f.follow || p.Done {
				return
			}
			select {
			case <-ctx.Done():
				p.Copy()
				return
			case <-time.After(100 * time.Millisecond):
			}
			if !forGood && !ct.Locked() {
				p.Copy()
				return
			}
		}
	}()
}

// addRun follows one run of a container's log: what it wrote from since
// until the run it is in, or starts next, ends, as the store tells. done
// is closed once the last of that run's output is printed.
func (f *follower) addRun(ctx context.Context, ct *container.Container, since time.Time) (done <-chan struct{}) {
	name := f.c.shortName(ct)
	out, errs := f.prefix.Writer(name, f.c.stdout), f.prefix.Writer(name, f.c.stderr)
	filter := f.filter
	filter.Since = since
	// The run ends once the store has it finish after both since and its
	// start: a container restarting has not yet started the run.
	mark := since
	if ct.State.StartedAt.After(mark) {
		mark = ct.State.StartedAt
	}
	ch := make(chan struct{})
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		defer close(ch)
		defer out.Close()
		defer errs.Close()
		pause := func() bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(100 * time.Millisecond):
				return true
			}
		}
		var p *container.LogPrinter
		for {
			var err error
			if p, err = container.NewLogPrinter(ct.Dir(), out, errs, filter); err == nil {
				break
			}
			if _, gerr := f.c.store.Get(ct.ID); gerr != nil || !pause() {
				return
			}
		}
		defer p.Close()
		for {
			now, gerr := f.c.store.Get(ct.ID)
			ended := gerr != nil || now.State.FinishedAt.After(mark)
			if ended && gerr == nil {
				p.Filter.Until = now.State.FinishedAt
			}
			if _, err := p.Copy(); err != nil {
				errorf("container %s: %v", ct.Short(), err)
				return
			}
			if ended || p.Done || !pause() {
				if ctx.Err() != nil {
					p.Copy()
				}
				return
			}
		}
	}()
	return ch
}

// wait waits for every log followed to be done.
func (f *follower) wait() { f.wg.Wait() }

const composeLogsUsage = `Usage: runwhp compose logs [flags] [SERVICE...]

Print the output of the services' containers, each line after its
container's name.

  -f, --follow          follow the output until Ctrl+C
  -t, --timestamps      print the time each line was written
  -n, --tail N          print only the last N lines of each (default all)
      --since TIME      print lines written since TIME, a timestamp or a duration
      --until TIME      print lines written until TIME
      --index N         only container N of the service
      --no-color        do not colour the names
      --no-log-prefix   do not print the names
`

func (c *composeCtx) cmdLogs(args []string) int {
	fs := composeFlags("logs", composeLogsUsage)
	follow := fs.Bool("f", false, "")
	fs.BoolVar(follow, "follow", false, "")
	stamps := fs.Bool("t", false, "")
	fs.BoolVar(stamps, "timestamps", false, "")
	tail := fs.String("n", "all", "")
	fs.StringVar(tail, "tail", "all", "")
	since := fs.String("since", "", "")
	until := fs.String("until", "", "")
	index := fs.Int("index", 0, "")
	noColor := fs.Bool("no-color", false, "")
	noPrefix := fs.Bool("no-log-prefix", false, "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	if *noColor {
		c.colour = false
	}
	filter := container.LogFilter{Tail: -1, Timestamps: *stamps}
	var err error
	if filter.Tail, err = parseTail(*tail); err != nil {
		errorf("%v", err)
		return 2
	}
	now := time.Now()
	if *since != "" {
		if filter.Since, err = parseLogTime(*since, now); err != nil {
			errorf("%v", err)
			return 2
		}
	}
	if *until != "" {
		if filter.Until, err = parseLogTime(*until, now); err != nil {
			errorf("%v", err)
			return 2
		}
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, false); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.checkServices(fs.Args()); err != nil {
		errorf("%v", err)
		return 1
	}
	cs, err := c.serviceContainers(fs.Args(), false)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if *index > 0 {
		cs = slices.DeleteFunc(cs, func(ct *container.Container) bool { return numberOf(ct) != *index })
	}
	var names []string
	for _, ct := range cs {
		names = append(names, c.shortName(ct))
	}
	f := c.newFollower(names, !*noPrefix, filter, *follow)
	for _, ct := range cs {
		f.add(ctx, ct, true)
		if !*follow {
			f.wait() // one container after another, in name order
		}
	}
	f.wait()
	if ctx.Err() != nil {
		return 130
	}
	return 0
}

// attachedServices are the services whose output attached up follows:
// --attach's; else with --attach-dependencies every one up runs; else
// those named; else every one up runs. Less --no-attach's, and less those
// whose attach is false, unless named.
func attachedServices(plan *upPlan, o upOptions) ([]string, error) {
	var missing []string
	for _, n := range o.attach {
		if !slices.Contains(plan.names, n) {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("cannot attach to services not included in up: %s", strings.Join(missing, ","))
	}
	var out []string
	for _, n := range plan.names {
		var in bool
		switch named := slices.Contains(o.services, n); {
		case len(o.attach) > 0:
			in = slices.Contains(o.attach, n)
		case len(o.services) > 0 && !o.attachDeps:
			in = named
		default:
			in = plan.plans[n].Attach || named
		}
		if in && !slices.Contains(o.noAttach, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// attachTracker makes, of each look at the store, what attached up prints
// of its containers: whom to follow, who has stopped, who has been made
// again, as Docker Compose's up prints them.
type attachTracker struct {
	since     time.Time
	shortName func(*container.Container) string
	cts       map[string]*attachedCt // by ID
	slots     map[string]string      // service/number → the ID of its latest container
	names     map[string]string      // service/number → the short name it goes by
	looked    bool
	// stopping says up itself stops them all, so that a container stopped
	// by hand is not waited on to start again.
	stopping bool
}

type attachedCt struct {
	slot, name string
	fin        time.Time // the end of its last run, already told
	following  bool
	// from is when the run followed began, or the end of the one before.
	from     time.Time
	replaced bool
	held     int                  // the looks its end has waited, stopped by hand, to see if it starts again
	last     *container.Container // as the last look saw it
}

// attachEvent is one thing a look found: a container to follow, a line to
// print of it, the end of a run, and whether it stopped for good: neither
// started again nor replaced, which --abort-on-container-exit counts.
type attachEvent struct {
	ct     *container.Container
	name   string
	line   string
	follow bool
	from   time.Time // the output to follow, from
	exit   bool
	again  bool      // the container has started again, or is about to
	fin    time.Time // the run's end
	ended  bool
}

// holdLooks is how many looks the end of a container stopped by hand waits
// to see if it starts again, as compose restart starts it: Docker Compose
// then says it is restarting.
const holdLooks = 3

func newAttachTracker(since time.Time, shortName func(*container.Container) string) *attachTracker {
	return &attachTracker{since: since, shortName: shortName, cts: map[string]*attachedCt{},
		slots: map[string]string{}, names: map[string]string{}}
}

// tempName says whether name is the one up gives a container while it
// replaces another: the old one's ID's first 12 digits, _, the name.
func tempName(name string) bool {
	if len(name) < 14 || name[12] != '_' {
		return false
	}
	_, err := hex.DecodeString(name[:12])
	return err == nil
}

// look takes the followed services' containers as the store has them now,
// and says what happened to them since the last look, and whether any
// still runs, or is made and about to.
func (t *attachTracker) look(cs []*container.Container) (evs []attachEvent, alive bool) {
	first := !t.looked
	t.looked = true
	present := map[string]bool{}
	for _, ct := range cs {
		present[ct.ID] = true
		a := t.cts[ct.ID]
		if a == nil {
			a = &attachedCt{slot: serviceOf(ct) + "/" + strconv.Itoa(numberOf(ct))}
			t.cts[ct.ID] = a
			prev, held := t.slots[a.slot]
			switch {
			case !held, first && !tempName(ct.Name):
				t.slots[a.slot] = ct.ID
			case !first:
				if p := t.cts[prev]; p != nil {
					p.replaced = true
				}
				t.slots[a.slot] = ct.ID
				evs = append(evs, attachEvent{ct: ct, name: t.names[a.slot], line: "has been recreated"})
			}
		}
		if !tempName(ct.Name) {
			a.name = t.shortName(ct)
			t.names[a.slot] = a.name
		} else if a.name == "" {
			a.name = cmp.Or(t.names[a.slot], t.shortName(&container.Container{Name: ct.Name[13:]}))
		}
		switch {
		case !a.following && !tempName(ct.Name) && (first || !ct.State.StartedAt.IsZero()):
			a.following, a.from = true, t.since.Add(-time.Second)
			if fin := ct.State.FinishedAt; first && ct.State.Active() && fin.After(a.from) {
				// Up stopped and started it before it attached, as
				// it restarts what depends on a service it made again:
				// neither that end nor what came before it is told.
				a.fin, a.from = fin, fin
			}
			evs = append(evs, attachEvent{ct: ct, name: a.name, follow: true, from: a.from})
		case a.following && a.from.Before(a.fin) && ct.State.StartedAt.After(a.fin):
			// Started again after its end was told.
			a.from = a.fin
			evs = append(evs, attachEvent{ct: ct, name: a.name, follow: true, from: a.from})
		}
		evs = append(evs, t.exit(ct, a)...)
		a.last = ct
		alive = alive || ct.State.Active() || a.held > 0
	}
	for id, a := range t.cts {
		if !present[id] {
			if a.held > 0 {
				// Gone while its end waited: told as it was last seen.
				a.held = holdLooks
				evs = append(evs, t.exit(a.last, a)...)
			}
			delete(t.cts, id)
			if t.slots[a.slot] == id {
				delete(t.slots, a.slot)
			}
		}
	}
	return evs, alive
}

// replacing says whether a container is being replaced: one made to
// replace it, the old one's end not yet told.
func (t *attachTracker) replacing() bool {
	for _, a := range t.cts {
		if a.replaced && !a.fin.After(a.from) {
			return true
		}
	}
	return false
}

// stoppedToReplace takes a container up has stopped to replace, as it is
// now, before the store loses it.
func (t *attachTracker) stoppedToReplace(ct *container.Container) []attachEvent {
	a := t.cts[ct.ID]
	if a == nil {
		return nil
	}
	a.replaced = true
	return t.exit(ct, a)
}

// exit tells of a container's run that has ended since the last look.
func (t *attachTracker) exit(ct *container.Container, a *attachedCt) []attachEvent {
	fin := ct.State.FinishedAt
	if !fin.After(t.since) || fin.Equal(a.fin) {
		return nil
	}
	again := ct.State.Active() || ct.State.StartedAt.After(fin) // starting again, or started
	if !again && ct.State.ManuallyStopped && !a.replaced && !t.stopping && a.held < holdLooks {
		a.held++
		return nil
	}
	a.fin, a.held = fin, 0
	line := fmt.Sprintf("exited with code %d", ct.State.ExitCode)
	if again {
		line += " (restarting)"
		a.from = fin
	}
	return []attachEvent{{ct: ct, name: a.name, line: line, exit: true, again: again, fin: fin, ended: !again && !a.replaced}}
}

// attached follows the output of up's containers until they stop: by
// themselves, or stopped by Ctrl+C or, with --abort-on-container-exit,
// once one does. It follows the containers made later too: those that
// replace them, and more replicas.
func (c *composeCtx) attached(ctx context.Context, second <-chan struct{}, plan *upPlan, o upOptions, since time.Time) int {
	services, err := attachedServices(plan, o)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	containers := func() ([]*container.Container, error) {
		if len(services) == 0 {
			return nil, nil
		}
		return c.serviceContainers(services, false)
	}
	cs, err := containers()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	t := newAttachTracker(since, c.shortName)
	first, _ := t.look(cs)
	var names []string
	for _, e := range first {
		if e.follow {
			names = append(names, e.name)
		}
	}
	slices.Sort(names)
	fmt.Fprintf(c.stdout, "Attaching to %s\n", strings.Join(names, ", "))
	logCtx, stopLogs := context.WithCancel(context.Background())
	defer stopLogs()
	f := c.newFollower(names, !o.noLogPrefix, container.LogFilter{Tail: -1, Since: since.Add(-time.Second), Timestamps: o.timestamps}, true)
	if o.watch {
		f.prefix.AtLeast(6)
	}

	// show acts on what a look found, under tmu, and passes on the
	// containers that have stopped for good. Each run of a container is
	// followed on its own, so that the line of its end comes after the
	// last of its output, and before the next run's.
	var tmu sync.Mutex
	exited := make(chan *container.Container, 16)
	runs := map[string]<-chan struct{}{}
	show := func(evs []attachEvent) {
		for _, e := range evs {
			if e.follow {
				runs[e.ct.ID] = f.addRun(logCtx, e.ct, e.from)
			}
			if e.exit {
				if run := runs[e.ct.ID]; run != nil {
					select {
					case <-run:
					case <-time.After(2 * time.Second):
					}
				}
			}
			if e.line != "" {
				f.prefix.Status(c.stdout, e.name, e.line)
			}
			if e.again {
				runs[e.ct.ID] = f.addRun(logCtx, e.ct, e.fin)
			}
			if e.ended {
				select {
				case exited <- e.ct:
				case <-logCtx.Done():
				}
			}
		}
	}
	show(first)
	c.mu.Lock()
	c.replacing = func(ct *container.Container) {
		tmu.Lock()
		defer tmu.Unlock()
		show(t.stoppedToReplace(ct))
	}
	c.relook = func() {
		if cs, err := containers(); err == nil {
			tmu.Lock()
			defer tmu.Unlock()
			evs, _ := t.look(cs)
			show(evs)
		}
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.replacing, c.relook = nil, nil
		c.mu.Unlock()
	}()

	// Look again every 200 ms, until none runs; every 10 ms while a
	// container is being replaced, to see it stop before it goes.
	go func() {
		pause := 200 * time.Millisecond
		for {
			select {
			case <-logCtx.Done():
				return
			case <-time.After(pause):
			}
			cs, err := containers()
			if err != nil {
				continue
			}
			tmu.Lock()
			evs, alive := t.look(cs)
			show(evs)
			pause = 200 * time.Millisecond
			if t.replacing() {
				pause = 10 * time.Millisecond
			}
			tmu.Unlock()
			if !alive && c.changing.Load() == 0 {
				close(exited)
				return
			}
		}
	}()

	code := 0
	// drain waits for the watcher to have seen every container stop, and
	// for the last of their output.
	drain := func() {
		deadline := time.After(10 * time.Second)
		for {
			select {
			case _, ok := <-exited:
				if ok {
					continue
				}
			case <-deadline:
			}
			break
		}
		stopLogs()
		f.wait()
	}
	stopAll := func(why string) {
		tmu.Lock()
		t.stopping = true
		tmu.Unlock()
		c.mu.Lock()
		fmt.Fprintf(c.stderr, " Compose Stopping %s\n", why)
		c.mu.Unlock()
		done := make(chan struct{})
		go func() {
			cs, _ := c.serviceContainers(plan.names, false)
			c.stopServices(context.Background(), cs, o.timeout, nil)
			close(done)
		}()
		select {
		case <-done:
		case <-second:
			cs, _ := c.serviceContainers(plan.names, false)
			for _, ct := range cs {
				killAndWait(c.store, ct)
			}
			<-done
		}
		c.mu.Lock()
		fmt.Fprintln(c.stderr)
		c.mu.Unlock()
	}
	for {
		select {
		case <-ctx.Done():
			stopAll("Gracefully Stopping... press Ctrl+C again to force")
			drain()
			return 130
		case ct, ok := <-exited:
			if !ok {
				stopLogs()
				f.wait()
				return code
			}
			if o.exitCodeFrom != "" && serviceOf(ct) == o.exitCodeFrom || o.exitCodeFrom == "" && o.abort {
				code = ct.State.ExitCode
			}
			if o.abort {
				stopAll("Aborting on container exit...")
				drain()
				if o.exitCodeFrom != "" {
					if c, err := c.exitCodeOf(o.exitCodeFrom); err == nil {
						code = c
					}
				}
				return code
			}
		}
	}
}

// exitCodeOf is a service's first container's exit code.
func (c *composeCtx) exitCodeOf(service string) (int, error) {
	cs, err := c.serviceContainers([]string{service}, false)
	if err != nil || len(cs) == 0 {
		return 0, fmt.Errorf("no container of service %s", service)
	}
	return cs[0].State.ExitCode, nil
}

const composeExecUsage = `Usage: runwhp compose exec [flags] SERVICE COMMAND [ARG...]

Run a command in a service's running container.

  -d, --detach            run it in the background
  -T, --no-TTY            give it no terminal, though input is one
  -e, --env KEY[=VALUE]   set an environment variable (repeatable)
  -u, --user USER         user to run as
  -w, --workdir DIR       working directory
      --index N           container N of the service (default 1)
`

func (c *composeCtx) cmdExec(args []string) int {
	fs := composeFlags("exec", composeExecUsage)
	detach := fs.Bool("d", false, "")
	fs.BoolVar(detach, "detach", false, "")
	noTTY := fs.Bool("T", false, "")
	fs.BoolVar(noTTY, "no-TTY", false, "")
	fs.Bool("i", true, "")
	fs.Bool("interactive", true, "")
	var env listFlag
	fs.Var(&env, "e", "")
	fs.Var(&env, "env", "")
	user := fs.String("u", "", "")
	fs.StringVar(user, "user", "", "")
	workdir := fs.String("w", "", "")
	fs.StringVar(workdir, "workdir", "", "")
	index := fs.Int("index", 1, "")
	if parseFlags(fs, args) != nil || fs.NArg() < 2 {
		fs.Usage()
		return 2
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	ct, err := c.running(fs.Arg(0), *index)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	argv := []string{"-i"}
	if *detach {
		argv = []string{"-d"}
	} else if !*noTTY && vmm.IsTerminal(os.Stdin) {
		argv = append(argv, "-t")
	}
	for _, e := range env {
		argv = append(argv, "-e", e)
	}
	if *user != "" {
		argv = append(argv, "-u", *user)
	}
	if *workdir != "" {
		argv = append(argv, "-w", *workdir)
	}
	return cmdExec(append(append(argv, ct.ID), fs.Args()[1:]...))
}

const composeRunUsage = `Usage: runwhp compose run [flags] SERVICE [COMMAND [ARG...]]

Run a one-off container of a service, after starting what it depends on.

  -d, --detach            run it in the background and print its ID
      --rm                remove it when it stops
      --name NAME         name it
      --entrypoint CMD    override the entrypoint
  -e, --env KEY[=VALUE]   set an environment variable (repeatable)
  -l, --label KEY=VALUE   set a label (repeatable)
  -u, --user USER         user to run as
  -w, --workdir DIR       working directory
  -v, --volume SRC:DST    bind a host directory or a volume (repeatable)
  -p, --publish H:C       publish a port (repeatable)
  -P, --service-ports     publish the service's ports
  -T, --no-TTY            give it no terminal, though input is one
      --no-deps           do not start what it depends on
      --build             build its image first
`

func (c *composeCtx) cmdRun(args []string) int {
	fs := composeFlags("run", composeRunUsage)
	detach := fs.Bool("d", false, "")
	fs.BoolVar(detach, "detach", false, "")
	rm := fs.Bool("rm", false, "")
	name := fs.String("name", "", "")
	entrypoint := fs.String("entrypoint", "", "")
	var env, labels, volumes, publish listFlag
	fs.Var(&env, "e", "")
	fs.Var(&env, "env", "")
	fs.Var(&labels, "l", "")
	fs.Var(&labels, "label", "")
	user := fs.String("u", "", "")
	fs.StringVar(user, "user", "", "")
	workdir := fs.String("w", "", "")
	fs.StringVar(workdir, "workdir", "", "")
	fs.Var(&volumes, "v", "")
	fs.Var(&volumes, "volume", "")
	fs.Var(&publish, "p", "")
	fs.Var(&publish, "publish", "")
	servicePorts := fs.Bool("P", false, "")
	fs.BoolVar(servicePorts, "service-ports", false, "")
	noTTY := fs.Bool("T", false, "")
	fs.BoolVar(noTTY, "no-TTY", false, "")
	fs.Bool("i", true, "")
	fs.Bool("interactive", true, "")
	noDeps := fs.Bool("no-deps", false, "")
	build := fs.Bool("build", false, "")
	fs.Bool("remove-orphans", false, "")
	fs.Bool("quiet-pull", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() < 1 {
		fs.Usage()
		return 2
	}
	entrypointSet := false
	fs.Visit(func(f *flag.Flag) { entrypointSet = entrypointSet || f.Name == "entrypoint" })
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.remoteStack(ctx, false); err != nil {
		errorf("%v", err)
		return 1
	}
	service := fs.Arg(0)
	if err := c.checkServices([]string{service}); err != nil {
		errorf("%v", err)
		return 1
	}

	// What it depends on, started as up -d starts it.
	plan, err := c.plan([]string{service}, *noDeps, nil)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	// The run's container joins the service's, if they run.
	plan.extra = service
	if err := c.prepare(ctx, plan, *build, false, "", false); err != nil {
		return c.failed(ctx, err)
	}
	var deps []string
	for _, n := range plan.names {
		if n != service {
			deps = append(deps, n)
		}
	}
	if len(deps) > 0 {
		depPlan := *plan
		depPlan.names = deps
		if depPlan.project, err = plan.project.WithSelectedServices(deps, types.IgnoreDependencies); err != nil {
			errorf("%v", err)
			return 1
		}
		if err := c.converge(ctx, &depPlan, upOptions{timeout: -1}); err != nil {
			return c.failed(ctx, err)
		}
		if err := c.startServices(ctx, depPlan.project, deps); err != nil {
			return c.failed(ctx, err)
		}
	}
	s := plan.project.Services[service]
	if err := c.waitDependencies(ctx, plan.project, service, s, nil); err != nil {
		return c.failed(ctx, err)
	}

	// The one-off: the service's container, as run's flags change it.
	ct := plan.plans[service]
	if !*servicePorts {
		ct.Ports = nil
	}
	ct.Restart = "no"
	if fs.NArg() > 1 {
		ct.Command = fs.Args()[1:]
	}
	if entrypointSet {
		ct.EntrypointSet, ct.Entrypoint = true, nil
		if *entrypoint != "" {
			ct.Entrypoint = []string{*entrypoint}
		}
	}
	if *user != "" {
		ct.User = *user
	}
	if *workdir != "" {
		ct.WorkingDir = *workdir
	}
	// A one-off answers to its own name only, as Docker Compose's does.
	for i := range ct.Networks {
		ct.Networks[i].Aliases = nil
	}
	ct.StdinOpen = !*detach
	ct.TTY = !*detach && !*noTTY && vmm.IsTerminal(os.Stdin)
	var slug [32]byte
	rand.Read(slug[:])
	slugHex := hex.EncodeToString(slug[:])
	shared, err := c.sharedNetwork(s)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	l := c.labelsFor(plan, shared, 0)
	l[compose.LabelOneoff], l[compose.LabelSlug] = "True", slugHex
	spec, err := specOf(ct, l)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	withSharedNetwork(&spec, shared)
	spec.env = append(spec.env, env...)
	for _, lb := range labels {
		k, v, _ := strings.Cut(lb, "=")
		spec.labels[k] = v
	}
	extra, err := parseMountFlags(volumes, nil, nil)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	spec.mounts = append(spec.mounts, extra...)
	for _, p := range publish {
		pt, err := parsePublish(p)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		spec.network.publish = append(spec.network.publish, pt)
	}
	spec.rm = *rm
	cname := *name
	if cname == "" {
		cname = compose.OneoffName(c.name, service, slugHex)
	}
	var creds []byte
	if plan.project.Services[service].UseAPISocket {
		if creds, err = apiSocketCredentials(); err != nil {
			errorf("%v", err)
			return 1
		}
		if !*detach && creds != nil {
			// A foreground run boots its container itself, with no created
			// container to copy them into first.
			c.warn("service %q: use_api_socket: the docker CLI's credentials are given to detached runs only", service)
			creds = nil
		}
		withAPISocketConfig(&spec, creds)
	}
	c.event("Container", cname, "Creating")
	if *detach {
		rec, code, err := createContainer(ctx, c.root, &spec, createOptions{name: cname, policy: image.PullMissing})
		if err == nil {
			if err = putAPISocketConfig(ctx, c.root, rec, creds); err != nil {
				code = 1
			}
		}
		if err != nil {
			errorf("%v", err)
			return code
		}
		c.event("Container", cname, "Created")
		if err := startContainerIO(ctx, c.store, rec.ID, false); err != nil {
			errorf("%v", err)
			return 1
		}
		fmt.Fprintln(c.stdout, rec.ID)
		return 0
	}
	c.event("Container", cname, "Created")
	stop() // runForeground passes Ctrl+C on to the container
	return runForeground(&spec, cname, image.PullMissing)
}

const composeBuildUsage = `Usage: runwhp compose build [--no-cache] [--pull] [-q] [SERVICE...]

Build the images of services with a build section.
`

func (c *composeCtx) cmdBuild(args []string) int {
	fs := composeFlags("build", composeBuildUsage)
	noCache := fs.Bool("no-cache", false, "")
	pull := fs.Bool("pull", false, "")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.checkServices(fs.Args()); err != nil {
		errorf("%v", err)
		return 1
	}
	// As Docker Compose's: the services named, and those whose images
	// their builds take as contexts.
	want := map[string]bool{}
	var add func(string)
	add = func(n string) {
		if want[n] {
			return
		}
		want[n] = true
		for _, d := range contextServices(c.project.Services[n]) {
			add(d)
		}
	}
	for _, n := range fs.Args() {
		add(n)
	}
	var pr compose.Problems
	for _, n := range buildOrder(c.project) {
		if len(fs.Args()) > 0 && !want[n] {
			continue
		}
		s := c.project.Services[n]
		b := compose.TranslateBuild(c.project, s, &pr)
		if err := pr.Err(); err != nil {
			errorf("%v", err)
			return 1
		}
		if b == nil {
			continue
		}
		if *quiet {
			c.stdout = io.Discard
		}
		if err := c.buildService(ctx, compose.ImageName(c.name, s), b, *noCache, *pull); err != nil {
			return c.failed(ctx, err)
		}
	}
	for _, w := range pr.Warnings {
		c.warn("%s", w)
	}
	return 0
}

// buildService builds a service's image, with BuildKit's progress on
// stdout, as Docker Compose shows it.
func (c *composeCtx) buildService(ctx context.Context, ref string, b *compose.Build, noCache, pull bool) error {
	return c.buildServiceTo(ctx, ref, b, noCache, pull, c.stdout)
}

// buildServiceTo is buildService, with BuildKit's progress on out.
func (c *composeCtx) buildServiceTo(ctx context.Context, ref string, b *compose.Build, noCache, pull bool, out io.Writer) error {
	req, done, err := buildRequestOf(ctx, c.root, b, noCache, pull)
	if err != nil {
		return fmt.Errorf("building %s: %w", ref, err)
	}
	defer done()
	var specs []sshSpec
	for _, s := range b.SSH {
		spec, err := parseSSH(s)
		if err != nil {
			return fmt.Errorf("building %s: %w", ref, err)
		}
		specs = append(specs, spec)
	}
	agents, closeAgents, err := openSSH(specs)
	if err != nil {
		return fmt.Errorf("building %s: %w", ref, err)
	}
	defer closeAgents()
	req.opts.SSH = agents
	release, err := c.gcHold()
	if err != nil {
		return err
	}
	defer release()
	c.event("Image", ref, "Building")
	if _, err := buildImage(ctx, c.root, req, out); err != nil {
		c.event("Image", ref, "Error "+err.Error())
		return fmt.Errorf("building %s: %w", ref, err)
	}
	c.event("Image", ref, "Built")
	return nil
}

func (c *composeCtx) cmdPull(args []string) int {
	fs := composeFlags("pull", "Usage: runwhp compose pull [-q] [--ignore-buildable] [SERVICE...]\n\nPull the services' images.\n")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	ignoreBuildable := fs.Bool("ignore-buildable", false, "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.checkServices(fs.Args()); err != nil {
		errorf("%v", err)
		return 1
	}
	var items []pullItem
	for _, n := range compose.ServicesOf(c.project, fs.Args()) {
		s := c.project.Services[n]
		if s.Image == "" || s.Build != nil && *ignoreBuildable {
			continue
		}
		if item := (pullItem{ref: s.Image, platform: compose.ServicePlatform(c.project, s)}); !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	if err := c.pullImages(ctx, items, !*quiet); err != nil {
		return c.failed(ctx, err)
	}
	return 0
}

// pullItem is an image to pull: its reference, and its platform, as
// --platform takes it, if the service names one.
type pullItem struct {
	ref, platform string
}

// serves reports whether img, the tag's image, is of the item's platform,
// or the item names none.
func (p pullItem) serves(img *image.Image) bool {
	if p.platform == "" {
		return true
	}
	want, err := platform.Parse(p.platform)
	return err != nil || platform.Strict(want).Match(img.Platform())
}

// pullImages pulls images, four at a time.
func (c *composeCtx) pullImages(ctx context.Context, items []pullItem, events bool) error {
	if len(items) == 0 {
		return nil
	}
	release, err := c.gcHold()
	if err != nil {
		return err
	}
	defer release()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	for _, item := range items {
		ref := item.ref
		g.Go(func() error {
			if events {
				c.event("Image", ref, "Pulling")
			}
			want, err := parsePlatform(item.platform)
			if err == nil {
				_, err = image.Open(c.root).EnsurePlatform(gctx, ref, image.PullAlways, want)
			}
			if err != nil {
				c.event("Image", ref, "Error "+err.Error())
				return err
			}
			if events {
				c.event("Image", ref, "Pulled")
			}
			return nil
		})
	}
	return g.Wait()
}

func (c *composeCtx) cmdPush(args []string) int {
	fs := composeFlags("push", "Usage: runwhp compose push [-q] [SERVICE...]\n\nPush the images of services that have a build section and an image name.\n")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	if err := c.checkServices(fs.Args()); err != nil {
		errorf("%v", err)
		return 1
	}
	release, err := c.gcHold()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer release()
	is := image.Open(c.root)
	is.Progress = c.stderr
	for _, n := range compose.ServicesOf(c.project, fs.Args()) {
		s := c.project.Services[n]
		if s.Image == "" || s.Build == nil {
			continue
		}
		recs, err := pushRecords(is, s.Image, false)
		if err != nil {
			errorf("push: %v", err)
			return 1
		}
		c.event("Image", s.Image, "Pushing")
		out := c.stdout
		if *quiet {
			out = io.Discard
		}
		if err := pushTags(ctx, c.root, is, recs, false, false, out); err != nil {
			return c.failed(ctx, fmt.Errorf("push: %w", err))
		}
		c.event("Image", s.Image, "Pushed")
	}
	return 0
}
