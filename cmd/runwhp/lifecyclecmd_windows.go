//go:build windows

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/vmm"
)

// interruptible returns a context that ends on Ctrl+C, and its stop.
func interruptible() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigs:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(sigs); cancel() }
}

const createUsage = `Usage: runwhp create [run flags] IMAGE [COMMAND [ARG...]]

Create a container and boot it, but do not start its process until
runwhp start. Prints its ID. Takes the flags runwhp run takes, but -d.

The container runs in a runwhp process of its own, which outlives this
one and the terminal. Its output goes to the files this command's stdout
and stderr are redirected to, if they are files, and otherwise to its
log, which runwhp logs shows. With -i, its input is this command's, if
that is a file or a pipe; otherwise it comes from runwhp start -ai or
runwhp attach, and ends when the first of them ends it.
`

func cmdCreate(args []string) int {
	var o runOptions
	fs := runFlags(&o)
	fs.Usage = func() { fmt.Fprint(fs.Output(), createUsage) }
	if err := parseFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return guestspec.ExitRuntime
	}
	if o.detach {
		errorf("create: -d is for run; a created container always runs in the background")
		return guestspec.ExitRuntime
	}
	entrypointSet := false
	fs.Visit(func(f *flag.Flag) { entrypointSet = entrypointSet || f.Name == "entrypoint" })
	ctx, stop := interruptible()
	defer stop()
	rec, code, err := createDetached(ctx, &o, entrypointSet, fs.Args(), true)
	if err != nil {
		errorf("%v", err)
		return code
	}
	fmt.Println(rec.ID)
	return 0
}

// createDetached is create, and run -d up to starting the container: it
// parses their flags and has createContainer make the container. With -i
// and no file or pipe for input, the container's input is open to attached
// runwhps: for create, until the first of them ends its own, as docker
// create -i does.
func createDetached(ctx context.Context, o *runOptions, entrypointSet bool, args []string, create bool) (*container.Container, int, error) {
	const fail = guestspec.ExitRuntime
	root, err := storeRoot()
	if err != nil {
		return nil, fail, err
	}
	spec, err := parseRunOptions(o, entrypointSet, args)
	if err != nil {
		return nil, fail, err
	}
	policy, err := image.ParsePolicy(o.pull)
	if err != nil {
		return nil, fail, err
	}
	return createContainer(ctx, root, &spec, createOptions{name: o.name, policy: policy, stdinOnce: create, ownIO: true, progress: os.Stderr})
}

// createOptions say how createContainer makes a container.
type createOptions struct {
	name   string
	policy image.Policy
	// stdinOnce ends an interactive container's input with the first
	// attached runwhp's, as docker create -i does.
	stdinOnce bool
	// ownIO gives the container this process's stdout and stderr, when
	// they are files, and its stdin, when it is a file or a pipe, as run -d
	// and create do; without it, the container's output goes to its log.
	ownIO bool
	// progress is where pulls report; nil reports nothing.
	progress io.Writer
	// diag is where the kernel's last lines go when the container fails to
	// boot; nil is vmm.Diag.
	diag io.Writer
}

// createContainer makes a container and has a background runwhp boot it,
// up to the point of starting its process. It returns the exit code to
// give if it fails.
func createContainer(ctx context.Context, root string, spec *runSpec, co createOptions) (*container.Container, int, error) {
	const fail = guestspec.ExitRuntime
	diag := co.diag
	if diag == nil {
		diag = vmm.Diag
	}
	logf := func(string, ...any) {}
	if spec.debug {
		logf = func(format string, a ...any) { fmt.Fprintf(diag, "[vmm] "+format+"\n", a...) }
	}
	sweepStore(root, logf)
	// A prune waits until the container is recorded, and keeps its layers.
	release, err := gc.Hold(root)
	if err != nil {
		return nil, fail, err
	}
	cfg, err := resolveSpec(ctx, root, spec, co.policy, co.progress, logf)
	if err != nil {
		release()
		return nil, fail, err
	}
	cfg.StdinOnce = co.stdinOnce && cfg.Stdin
	store := container.Open(root)
	rec, err := store.Create(cfg, co.name)
	if err != nil {
		dropNewVolumes(store, cfg, spec)
	}
	release()
	if err != nil {
		return nil, fail, err
	}
	rep, err := spawnSupervisor(ctx, root, rec, true, co.ownIO)
	if err != nil {
		if ctx.Err() != nil {
			store.Remove(rec)
			dropNewVolumes(store, cfg, spec)
			return nil, 130, errors.New("interrupted")
		}
		return nil, fail, err
	}
	if !rep.OK {
		printConsoleTo(diag, rep.Console)
		return nil, replyCode(rep), container.ReplyError(rep)
	}
	return rec, 0, nil
}

// runDetached is run -d: create the container, print its ID, start it.
func runDetached(o *runOptions, entrypointSet bool, args []string) int {
	ctx, stop := interruptible()
	defer stop()
	rec, code, err := createDetached(ctx, o, entrypointSet, args, false)
	if err != nil {
		errorf("%v", err)
		return code
	}
	// The ID goes first, before anything the container writes to a file
	// they share.
	fmt.Println(rec.ID)
	root, _ := storeRoot()
	rep, err := container.Ask(ctx, root, rec.ID, container.Request{Op: container.OpStart})
	if err != nil {
		errorf("starting container %s: %v", rec.Short(), err)
		return guestspec.ExitRuntime
	}
	if !rep.OK {
		printConsole(rep.Console)
		errorf("%s", rep.Error)
		return replyCode(rep)
	}
	return 0
}

func replyCode(rep container.Reply) int {
	if rep.ExitCode != 0 {
		return rep.ExitCode
	}
	return guestspec.ExitRuntime
}

func printConsole(lines []string) { printConsoleTo(os.Stderr, lines) }

func printConsoleTo(w io.Writer, lines []string) {
	if len(lines) == 0 {
		return
	}
	vmm.PrintConsole(w, lines)
}

const startUsage = `Usage: runwhp start [-a [-i]] CONTAINER...

Start containers: a created one's process, or a stopped one again, in a
new VM on the writable layer it left. A container that is running is left
as it is. Its output goes as for runwhp create.

  -a, --attach            attach to the container's output, from its first
                          byte, as runwhp attach does, and exit with its exit
                          code; one container only
  -i, --interactive       with -a, attach its input as well
      --detach-keys KEYS  with -a, the keys that detach (default ctrl-p,ctrl-q)
`

func cmdStart(args []string, stdout io.Writer) int {
	fs := newFlags("start", startUsage)
	var attach, interactive bool
	var keys string
	fs.BoolVar(&attach, "a", false, "")
	fs.BoolVar(&attach, "attach", false, "")
	fs.BoolVar(&interactive, "i", false, "")
	fs.BoolVar(&interactive, "interactive", false, "")
	fs.StringVar(&keys, "detach-keys", defaultDetachKeys, "")
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	if attach && fs.NArg() > 1 {
		errorf("start -a attaches to one container at a time")
		return 2
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	ctx, stop := interruptible()
	if attach {
		o := attachOptions{noStdin: !interactive, sigProxy: true}
		var err error
		if o.detachKeys, err = parseDetachKeys(keys); err != nil {
			stop()
			errorf("%v", err)
			return 2
		}
		code, err := startAttached(ctx, stop, store, fs.Arg(0), o)
		if err != nil {
			errorf("%v", err)
		}
		return code
	}
	defer stop()
	code := 0
	for _, ref := range fs.Args() {
		if err := startContainer(ctx, store, ref); err != nil {
			errorf("%v", err)
			code = 1
			continue
		}
		fmt.Fprintln(stdout, ref)
	}
	return code
}

func startContainer(ctx context.Context, store *container.Store, ref string) error {
	return startContainerIO(ctx, store, ref, true)
}

// startContainerIO is startContainer; a stopped container's runwhp takes
// this process's output files with ownIO, as spawnSupervisor's does.
func startContainerIO(ctx context.Context, store *container.Store, ref string, ownIO bool) error {
	c, err := store.Resolve(ref)
	if err != nil {
		return err
	}
	root := store.Root()
	if c, err = settled(store, c); err != nil {
		return err
	}
	var rep container.Reply
	switch c.State.Status {
	case container.Running, container.Restarting:
		return nil // a restarting one starts again by itself
	case container.Creating:
		return container.Refuse(container.ErrBusy, "container %s is still being created", c.Short())
	case container.Created:
		if rep, err = container.Ask(ctx, root, c.ID, container.Request{Op: container.OpStart}); err != nil {
			return fmt.Errorf("starting container %s: %w", c.Short(), err)
		}
	case container.Stopped:
		if c.Config.AutoRemove {
			return fmt.Errorf("container %s was run with --rm, and cannot be started again", c.Short())
		}
		// Fetch runwhp's kernel here, should it be missing, where its
		// progress shows; the background runwhp never uses the network.
		if _, err := vmm.ResolveKernel(ctx, root, c.Config.Kernel, image.PullMissing); err != nil {
			return err
		}
		if rep, err = spawnSupervisor(ctx, root, c, false, ownIO); err != nil {
			return err
		}
		if errors.Is(errFromReply(rep), container.ErrRunning) {
			// Another runwhp started it first, or a cp, export, diff or
			// commit holds it.
			return busyOrStarted(store, c)
		}
	}
	if !rep.OK {
		printConsole(rep.Console)
		return &startFailed{short: c.Short(), err: container.ReplyError(rep)}
	}
	return nil
}

// startFailed is why a container's runwhp did not start it, which names the
// container for runwhp's own commands; the Engine API gives why alone, as
// Docker's daemon does.
type startFailed struct {
	short string
	err   error
}

func (e *startFailed) Error() string { return fmt.Sprintf("container %s: %v", e.short, e.err) }
func (e *startFailed) Unwrap() error { return e.err }

// apiStartError is err as the Engine API answers a start that failed with
// it: without the container's name, where its runwhp said why.
func apiStartError(err error) error {
	var sf *startFailed
	if errors.As(err, &sf) {
		return sf.err
	}
	return err
}

// startAttached is start -a: it boots a stopped container to wait for its
// start, attaches to it, and only then starts its process, so that none of
// its output is missed. A created container is attached to and started; a
// running one, attached to. done gives up ctx's Ctrl+C handling before the
// attach takes Ctrl+C over.
func startAttached(ctx context.Context, done func(), store *container.Store, ref string, o attachOptions) (int, error) {
	const fail = 1
	defer done()
	c, err := store.Resolve(ref)
	if err != nil {
		return fail, err
	}
	root := store.Root()
	if c, err = settled(store, c); err != nil {
		return fail, err
	}
	start := func() error {
		rep, err := container.Ask(context.Background(), root, c.ID, container.Request{Op: container.OpStart})
		if err != nil {
			return fmt.Errorf("starting container %s: %w", c.Short(), err)
		}
		if !rep.OK && !strings.HasPrefix(rep.Error, "the container exited with") {
			// The attach goes on, to report how the container ended.
			printConsole(rep.Console)
			errorf("container %s: %s", c.Short(), rep.Error)
		}
		return nil
	}
	switch c.State.Status {
	case container.Running:
		start = nil
	case container.Restarting:
		return fail, fmt.Errorf("container %s is restarting: attach once it is running", c.Short())
	case container.Creating:
		return fail, fmt.Errorf("container %s is still being created", c.Short())
	case container.Stopped:
		if c.Config.AutoRemove {
			return fail, fmt.Errorf("container %s was run with --rm, and cannot be started again", c.Short())
		}
		if _, err := vmm.ResolveKernel(ctx, root, c.Config.Kernel, image.PullMissing); err != nil {
			return fail, err
		}
		// Its input comes through the attach, not from this process.
		rep, err := spawnSupervisor(ctx, root, c, true, false)
		if err != nil {
			return fail, err
		}
		switch {
		case errors.Is(errFromReply(rep), container.ErrRunning):
			start = nil // another runwhp started it first
		case !rep.OK:
			printConsole(rep.Console)
			return replyCode(rep), fmt.Errorf("container %s: %s", c.Short(), rep.Error)
		}
	}
	done()
	return attachContainer(store, c, o, start)
}

const waitUsage = `Usage: runwhp wait CONTAINER...

Wait for containers to stop, and print each one's exit code, in order. A
container that has stopped already answers at once.
`

func cmdWait(args []string, stdout io.Writer) int {
	fs := newFlags("wait", waitUsage)
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	code := 0
	for _, ref := range fs.Args() {
		exit, err := waitContainer(ctx, store, ref)
		if ctx.Err() != nil {
			return 130
		}
		if err != nil {
			errorf("%v", err)
			code = 1
			continue
		}
		fmt.Fprintln(stdout, exit)
	}
	return code
}

// waitContainer waits for a container to stop, and returns its exit code.
func waitContainer(ctx context.Context, store *container.Store, ref string) (int, error) {
	c, err := store.Resolve(ref)
	if err != nil {
		return 0, err
	}
	if !c.State.Active() {
		return c.State.ExitCode, nil
	}
	rep, err := container.Ask(ctx, store.Root(), c.ID, container.Request{Op: container.OpWait})
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err == nil && (rep.Status == container.Stopped || rep.Status == container.Restarting) {
		// It answers before it removes a container run with --rm.
		return rep.ExitCode, nil
	}
	// Its runwhp went away without answering, or had gone already: what it
	// recorded says, or what the store records for a runwhp that died.
	if err := waitUnlocked(c, 10*time.Second); err != nil {
		return 0, err
	}
	if c, err = store.Ended(c.ID); err != nil {
		return 0, err
	}
	if c.State.Active() {
		return 0, fmt.Errorf("container %s: its runwhp did not say how it ended", c.Short())
	}
	return c.State.ExitCode, nil
}

// errFromReply is ErrRunning for a reply that refused because the
// container is running, or held, and nil otherwise.
func errFromReply(rep container.Reply) error {
	if err := container.ReplyError(rep); errors.Is(err, container.ErrRunning) {
		return container.ErrRunning
	}
	return nil
}

const killUsage = `Usage: runwhp kill [-a] CONTAINER [SIGNAL]

Send a signal to a container's process: SIGTERM unless SIGNAL names
another, by name (KILL, SIGKILL) or number. A created container ends
without starting.

  -a, --all   send it to every process in the container
`

func cmdKill(args []string) int {
	fs := newFlags("kill", killUsage)
	var all bool
	fs.BoolVar(&all, "a", false, "")
	fs.BoolVar(&all, "all", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() < 1 || fs.NArg() > 2 {
		fs.Usage()
		return 2
	}
	sig := guestspec.SIGTERM
	if fs.NArg() == 2 {
		var err error
		if sig, err = guestspec.ParseSignal(fs.Arg(1)); err != nil {
			errorf("%v", err)
			return 2
		}
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	c, err := store.Resolve(fs.Arg(0))
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if err := ask(context.Background(), store, c, container.Request{Op: container.OpKill, Signal: sig, All: all}, 10*time.Second); err != nil {
		errorf("%v", err)
		return 1
	}
	return 0
}

// ask sends a request to the runwhp running c, and waits for its answer
// until ctx ends or timeout passes.
func ask(ctx context.Context, store *container.Store, c *container.Container, req container.Request, timeout time.Duration) error {
	notRunning := container.Refuse(container.ErrNotRunning, "container %s is not running", c.Short())
	if !c.State.Active() {
		return notRunning
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rep, err := container.Ask(ctx, store.Root(), c.ID, req)
	if errors.Is(err, container.ErrNoRunwhp) {
		return notRunning
	}
	if err != nil {
		// Its runwhp hung up: if it was exiting, as one does as soon as
		// its container ends, the container is no longer running.
		if waitUnlocked(c, 2*time.Second) == nil {
			return notRunning
		}
		return fmt.Errorf("container %s: %w", c.Short(), err)
	}
	if err := container.ReplyError(rep); err != nil {
		return fmt.Errorf("container %s: %w", c.Short(), err)
	}
	return nil
}

const stopUsage = `Usage: runwhp stop [-t SECONDS] CONTAINER...

Stop containers: send each its stop signal, SIGTERM unless --stop-signal or the image says
otherwise, then SIGKILL if it has not stopped after the timeout.

  -t, --time SECONDS   how long to wait before SIGKILL (default: the container's
                       --stop-timeout, or 10)
`

func stopFlags(fs *flag.FlagSet) *int {
	t := new(int)
	// -1 is the container's --stop-timeout, or 10.
	fs.IntVar(t, "t", -1, "")
	fs.IntVar(t, "time", -1, "")
	return t
}

func cmdStop(args []string, stdout io.Writer) int {
	fs := newFlags("stop", stopUsage)
	timeout := stopFlags(fs)
	if parseFlags(fs, args) != nil || fs.NArg() == 0 || *timeout < -1 {
		fs.Usage()
		return 2
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	code := 0
	for _, ref := range fs.Args() {
		if err := stopContainer(store, ref, time.Duration(*timeout)*time.Second); err != nil {
			errorf("%v", err)
			code = 1
			continue
		}
		fmt.Fprintln(stdout, ref)
	}
	return code
}

// stopContainer stops a container, and waits for its runwhp to let it go.
func stopContainer(store *container.Store, ref string, timeout time.Duration) error {
	return stopContainerWith(context.Background(), store, ref, timeout, 0)
}

// stopContainerWith is stopContainer, sending signal sig, not the
// container's stop signal, unless sig is 0.
func stopContainerWith(ctx context.Context, store *container.Store, ref string, timeout time.Duration, sig int) error {
	c, err := store.Resolve(ref)
	if err != nil {
		return err
	}
	if !c.State.Active() {
		return nil
	}
	if timeout < 0 {
		timeout = stopTimeoutOf(c.Config)
	}
	err = ask(ctx, store, c, container.Request{Op: container.OpStop, Signal: sig, Timeout: timeout.Seconds()}, timeout+vmm.KillGrace+30*time.Second)
	if err != nil && !errors.Is(err, container.ErrNotRunning) {
		return err
	}
	return waitUnlocked(c, 10*time.Second)
}

// stopTimeoutOf is how long stop waits for a container after its stop
// signal, unless told: its --stop-timeout, or 10 s, as Docker's.
func stopTimeoutOf(cfg *container.Config) time.Duration {
	if cfg.StopTimeout != nil {
		return time.Duration(*cfg.StopTimeout) * time.Second
	}
	return 10 * time.Second
}

// waitUnlocked waits for the runwhp running c to let it go.
func waitUnlocked(c *container.Container, d time.Duration) error {
	for deadline := time.Now().Add(d); c.Locked(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("container %s is still held by runwhp's process %d", c.Short(), c.State.Pid)
		}
	}
	return nil
}

const restartUsage = `Usage: runwhp restart [-t SECONDS] CONTAINER...

Stop containers, as runwhp stop does, and start them again.

  -t, --time SECONDS   how long to wait before SIGKILL (default: the container's
                       --stop-timeout, or 10)
`

func cmdRestart(args []string, stdout io.Writer) int {
	fs := newFlags("restart", restartUsage)
	timeout := stopFlags(fs)
	if parseFlags(fs, args) != nil || fs.NArg() == 0 || *timeout < -1 {
		fs.Usage()
		return 2
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	code := 0
	for _, ref := range fs.Args() {
		c, err := store.Resolve(ref)
		if err == nil && c.Config.AutoRemove {
			err = fmt.Errorf("container %s was run with --rm, and would be gone once stopped", c.Short())
		}
		if err == nil {
			err = stopContainer(store, ref, time.Duration(*timeout)*time.Second)
		}
		if err == nil {
			err = startContainer(ctx, store, ref)
		}
		if err != nil {
			errorf("%v", err)
			code = 1
			continue
		}
		fmt.Fprintln(stdout, ref)
	}
	return code
}

const logsUsage = `Usage: runwhp logs [-f] [-t] [-n N] [--since TIME] [--until TIME] CONTAINER

Print a container's output, stdout to stdout and stderr to stderr, as its
log holds it. Every container keeps a log, but one run with --rm, with
--log-driver none, or in the background with files for its output; the
log is rotated as --log-opt says, by default at 20 MB, keeping 5 files.

  -f, --follow        keep printing what the container writes until it stops
  -t, --timestamps    print the time each line was written before it
  -n, --tail N        print only the last N lines (default all)
      --since TIME    print only lines written at or after TIME
      --until TIME    print only lines written at or before TIME

TIME is a date and time such as 2026-11-24T12:00:00Z (local time without
a zone), Unix seconds, or a duration before now, such as 10m or 1h30m.
`

func cmdLogs(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("logs", logsUsage)
	var follow bool
	var f container.LogFilter
	var tail, since, until string
	fs.BoolVar(&follow, "f", false, "")
	fs.BoolVar(&follow, "follow", false, "")
	fs.BoolVar(&f.Timestamps, "t", false, "")
	fs.BoolVar(&f.Timestamps, "timestamps", false, "")
	fs.StringVar(&tail, "n", "all", "")
	fs.StringVar(&tail, "tail", "all", "")
	fs.StringVar(&since, "since", "", "")
	fs.StringVar(&until, "until", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	var err error
	now := time.Now()
	if f.Tail, err = parseTail(tail); err != nil {
		errorf("%v", err)
		return 2
	}
	if f.Since, err = parseLogTime(since, now); err == nil {
		f.Until, err = parseLogTime(until, now)
	}
	if err != nil {
		errorf("%v", err)
		return 1
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	c, err := store.Resolve(fs.Arg(0))
	if err != nil {
		errorf("%v", err)
		return 1
	}
	return printLogs(c, f, follow, stdout, stderr)
}

// printLogs prints a container's log through f, and with follow, what it
// writes after, until it stops.
func printLogs(c *container.Container, f container.LogFilter, follow bool, stdout, stderr io.Writer) int {
	f.Follow = follow
	files, err := container.LogFiles(c.Dir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		errorf("%v", err)
		return 1
	}
	if len(files) == 0 {
		switch {
		case !c.Config.KeepsLog():
			errorf("container %s keeps no log: it was made with --log-driver none", c.Short())
		case c.State.Output == container.OutputFile:
			errorf("container %s's output goes to the files its runwhp was given, not to a log", c.Short())
		case c.State.Output == container.OutputTerminal && c.Config.AutoRemove:
			errorf("container %s's output goes to the terminal of the runwhp running it, not to a log", c.Short())
		}
		if !follow || !c.State.Active() {
			return 0
		}
	}
	p, err := container.NewLogPrinter(c.Dir(), stdout, stderr, f)
	if err != nil {
		errorf("container %s: %v", c.Short(), err)
		return 1
	}
	defer p.Close()
	for {
		if _, err := p.Copy(); err != nil {
			errorf("container %s: %v", c.Short(), err)
			return 1
		}
		if !follow || p.Done || (!f.Until.IsZero() && time.Now().After(f.Until)) {
			return 0
		}
		if !c.Locked() {
			// Stopped: whatever was written before is there now.
			if _, err := p.Copy(); err != nil {
				errorf("container %s: %v", c.Short(), err)
				return 1
			}
			return 0
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// killAndWait kills a container and waits for its runwhp to let it go,
// ending that runwhp itself if it does not.
func killAndWait(store *container.Store, c *container.Container) error {
	err := ask(context.Background(), store, c, container.Request{Op: container.OpKill, Signal: guestspec.SIGKILL}, 10*time.Second)
	if err != nil && !errors.Is(err, container.ErrNotRunning) {
		return err
	}
	if waitUnlocked(c, vmm.KillGrace+5*time.Second) == nil {
		return nil
	}
	if c.State.Pid > 0 {
		if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(c.State.Pid)); err == nil {
			windows.TerminateProcess(h, 1)
			windows.CloseHandle(h)
		}
	}
	return waitUnlocked(c, 5*time.Second)
}
