//go:build windows && compose

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/vmm"
)

// progress writes one of Docker Compose's plain progress lines for
// something other than a container, network or volume: " web-1 Copying
// SRC to DST", " web-1 Exporting ".
func (c *composeCtx) progress(id, text, details string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.stderr, " %s %s %s\n", id, text, details)
}

const composeCpUsage = `Usage: runwhp compose cp [--index N] [--all] [-a] [-L] SERVICE:SRC_PATH DEST_PATH|-
       runwhp compose cp [--index N] [--all] [-a] [-L] SRC_PATH|- SERVICE:DEST_PATH

Copy files and directories between a service's containers and Windows, as
runwhp cp does: out of the first of its containers, or number N, and into
each of them, or number N.

      --index N       the service's container number N
      --all           one-off containers too
  -a, --archive       give what is copied in the owner of the container's user
  -L, --follow-link   always follow a symlink in SRC_PATH
`

func (c *composeCtx) cmdCp(args []string) int {
	fs := composeFlags("cp", composeCpUsage)
	var o cpOptions
	index := fs.Int("index", 0, "")
	all := fs.Bool("all", false, "")
	fs.BoolVar(&o.copyUIDGID, "a", false, "")
	fs.BoolVar(&o.copyUIDGID, "archive", false, "")
	fs.BoolVar(&o.followLink, "L", false, "")
	fs.BoolVar(&o.followLink, "follow-link", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 2 {
		fs.Usage()
		return 2
	}
	o.quiet = true
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.copy(ctx, pos[0], pos[1], *index, *all, o); err != nil {
		errorf("%v", err)
		return 1
	}
	return 0
}

// copy copies between src and dst, one of which names a service, as
// Docker Compose's cp does.
func (c *composeCtx) copy(ctx context.Context, src, dst string, index int, all bool, o cpOptions) error {
	srcService, srcPath := splitCpArg(src)
	dstService, dstPath := splitCpArg(dst)
	switch {
	case srcService != "" && dstService != "":
		return errors.New("copying between services is not supported")
	case srcService == "" && dstService == "":
		return errors.New("unknown copy direction")
	}
	service, from := dstService, false
	if srcService != "" {
		service, from = srcService, true
	}
	var targets []*container.Container
	if index > 0 {
		ct, err := c.specified(service, index, false, true)
		if err != nil {
			return err
		}
		targets = []*container.Container{ct}
	} else {
		cs, err := c.serviceContainers([]string{service}, all)
		if err != nil {
			return err
		}
		if len(cs) == 0 {
			return fmt.Errorf("no container found for service %q", service)
		}
		targets = cs
		if from {
			// Docker Compose takes whichever its daemon lists first; the
			// first by number here.
			first, err := pickSpecified(cs, service, 0, true)
			if err != nil {
				return err
			}
			targets = []*container.Container{first}
		}
	}
	// A tar on stdin is read once, and given to each container.
	var stdin io.Reader = c.stdin
	if !from && srcPath == "-" && len(targets) > 1 {
		spool, err := os.CreateTemp("", "runwhp-compose-cp-*.tar")
		if err != nil {
			return err
		}
		defer os.Remove(spool.Name())
		defer spool.Close()
		if _, err := io.Copy(spool, c.stdin); err != nil {
			return err
		}
		stdin = spool
	}
	for _, ct := range targets {
		var msg string
		co := o
		if from {
			msg = fmt.Sprintf("%s:%s to %s", ct.Name, srcPath, dstPath)
			co.source, co.destination = ct.ID+":"+srcPath, dstPath
		} else {
			msg = fmt.Sprintf("%s to %s:%s", srcPath, ct.Name, dstPath)
			co.source, co.destination = srcPath, ct.ID+":"+dstPath
		}
		if f, ok := stdin.(*os.File); ok && f != os.Stdin {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
		}
		c.progress(ct.Name, "Copying", msg)
		if err := runCopy(ctx, c.store, c.root, co, stdin, c.stdout, c.stderr); err != nil {
			return err
		}
		c.progress(ct.Name, "Copied", msg)
	}
	return nil
}

func (c *composeCtx) cmdExport(args []string) int {
	fs := composeFlags("export", `Usage: runwhp compose export [--index N] [-o FILE] SERVICE

Write a tar of the files of a service's running container, as runwhp
export does.

      --index N       the service's container number N
  -o, --output FILE   write to FILE rather than stdout
`)
	index := fs.Int("index", 0, "")
	output := fs.String("o", "", "")
	fs.StringVar(output, "output", "", "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		fs.Usage()
		return 2
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	ct, err := c.specified(pos[0], *index, true, false)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if f, ok := c.stdout.(*os.File); ok && *output == "" && vmm.IsTerminal(f) {
		errorf("output option is required when exporting to terminal")
		return 1
	}
	c.progress(ct.Name, "Exporting", "")
	argv := []string{ct.ID}
	if *output != "" {
		argv = []string{"-o", *output, ct.ID}
	}
	return cmdExport(argv, c.stdout)
}

func (c *composeCtx) cmdCommit(args []string) int {
	fs := composeFlags("commit", `Usage: runwhp compose commit [--index N] [-a AUTHOR] [-c CHANGE]... [-m MESSAGE] [-p=false]
                           SERVICE [REPOSITORY[:TAG]]

Make an image of a service's running container, as runwhp commit does.

      --index N          the service's container number N
  -a, --author AUTHOR    the image's author
  -c, --change CHANGE    a Dockerfile instruction to apply (repeatable)
  -m, --message MESSAGE  the comment of the image's new history entry
  -p, --pause            pause the container while committing (default true)
`)
	index := fs.Int("index", 0, "")
	var author, message string
	var changes listFlag
	pause := true
	fs.StringVar(&author, "a", "", "")
	fs.StringVar(&author, "author", "", "")
	fs.Var(&changes, "c", "")
	fs.Var(&changes, "change", "")
	fs.StringVar(&message, "m", "", "")
	fs.StringVar(&message, "message", "", "")
	fs.BoolVar(&pause, "p", true, "")
	fs.BoolVar(&pause, "pause", true, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) < 1 || len(pos) > 2 {
		fs.Usage()
		return 2
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	ct, err := c.specified(pos[0], *index, true, false)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	argv := []string{"-p=" + fmt.Sprint(pause)}
	if author != "" {
		argv = append(argv, "-a", author)
	}
	if message != "" {
		argv = append(argv, "-m", message)
	}
	for _, ch := range changes {
		argv = append(argv, "-c", ch)
	}
	argv = append(argv, ct.ID)
	if len(pos) == 2 {
		argv = append(argv, pos[1])
	}
	c.progress(ct.Name, "Committing", "")
	var id bytes.Buffer
	if code := cmdCommit(argv, &id); code != 0 {
		return code
	}
	c.progress(ct.Name, "Committed as "+strings.TrimSpace(id.String()), "")
	return 0
}

func (c *composeCtx) cmdWait(args []string) int {
	fs := composeFlags("wait", `Usage: runwhp compose wait [--down-project] SERVICE...

Wait for the services' containers, one-offs too, to stop, printing each
one's exit code as it does, and exit with the last one's.

      --down-project   then stop and remove the project, as down does
`)
	downProject := fs.Bool("down-project", false, "")
	services, err := parseInterspersed(fs, args)
	if err != nil || len(services) == 0 {
		fs.Usage()
		return 2
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, false); err != nil {
		errorf("%v", err)
		return 1
	}
	cs, err := c.serviceContainers(services, true)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	// The running ones; if none runs, the condition already holds for
	// each, and they answer at once.
	var running []*container.Container
	for _, ct := range cs {
		if listed(ct) {
			running = append(running, ct)
		}
	}
	if len(running) > 0 {
		cs = running
	}
	if len(cs) == 0 {
		errorf("no containers for project %q", c.name)
		return 1
	}
	type result struct {
		id   string
		code int
		err  error
	}
	results := make(chan result, len(cs))
	for _, ct := range cs {
		go func() {
			code, err := waitContainer(ctx, c.store, ct.ID)
			results <- result{ct.ID, code, err}
		}()
	}
	status := 0
	for range cs {
		r := <-results
		if ctx.Err() != nil {
			return 130
		}
		if r.err != nil {
			errorf("%v", r.err)
			return 42
		}
		c.mu.Lock()
		fmt.Fprintf(c.stdout, "container %q exited with status code %d\n", r.id, r.code)
		c.mu.Unlock()
		status = r.code
	}
	if *downProject {
		if code := c.cmdDown([]string{"--remove-orphans"}); code != 0 {
			return code
		}
	}
	return status
}

func (c *composeCtx) cmdScale(args []string) int {
	fs := composeFlags("scale", `Usage: runwhp compose scale [--no-deps] SERVICE=REPLICAS...

Run as many containers of each service as it says, making or removing
them, as up -d --scale does, and starting what they depend on.

      --no-deps   do not start what the services depend on
`)
	noDeps := fs.Bool("no-deps", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		errorf("requires at least 1 arg(s), only received 0")
		return 1
	}
	scale, err := parseScales(pos)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	ctx, second, stop := interruptibleTwice()
	defer stop()
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	services := slices.Sorted(maps.Keys(scale))
	if err := c.checkServices(services); err != nil {
		errorf("%v", err)
		return 1
	}
	return c.up(ctx, second, upOptions{detach: true, noDeps: *noDeps, scale: scale, services: services, timeout: -1})
}

// parseScales reads scale's SERVICE=REPLICAS arguments, with Docker
// Compose's errors.
func parseScales(args []string) (map[string]int, error) {
	out := map[string]int{}
	for _, a := range args {
		name, n, ok := strings.Cut(a, "=")
		if !ok || name == "" || n == "" {
			return nil, fmt.Errorf("invalid scale specifier: %s", a)
		}
		count, err := strconv.Atoi(n)
		if err != nil || count < 0 {
			return nil, fmt.Errorf("invalid scale specifier: can't parse replica value as int: %s", a)
		}
		out[name] = count
	}
	return out, nil
}

func (c *composeCtx) cmdAttach(args []string) int {
	fs := composeFlags("attach", `Usage: runwhp compose attach [--index N] [--no-stdin] [--sig-proxy=false] [--detach-keys KEYS] SERVICE

Attach this console to a service's running container, as runwhp attach
does.

      --index N            the service's container number N
      --no-stdin           do not pass input to the container
      --sig-proxy=false    detach on Ctrl+C instead of sending SIGINT
      --detach-keys KEYS   the keys that detach (default ctrl-p,ctrl-q)
`)
	index := fs.Int("index", 0, "")
	var o attachOptions
	var keys string
	attachFlags(fs, &o, &keys)
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		fs.Usage()
		return 2
	}
	if o.detachKeys, err = parseDetachKeys(keys); err != nil {
		errorf("%v", err)
		return 2
	}
	if err := c.open(context.Background(), false); err != nil {
		errorf("%v", err)
		return 1
	}
	ct, err := c.specified(pos[0], *index, true, false)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if ct.State.Paused {
		errorf("cannot attach to a paused container, unpause it first")
		return 1
	}
	code, err := attachContainer(c.store, ct, o, nil)
	if err != nil {
		errorf("%v", err)
	}
	return code
}
