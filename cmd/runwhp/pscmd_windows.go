//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerfmt"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/network"
	"github.com/quasidock/runwhp/internal/volume"
)

const psUsage = `Usage: runwhp ps [-a] [-q] [-n N] [-l] [-s] [--no-trunc] [-f FILTER]... [--format FORMAT]

List containers as Docker's ps does: the running ones, newest first.

  -a, --all          every container, whatever its state
  -q, --quiet        print only their IDs
  -n, --last N       the N newest, whatever their state
  -l, --latest       the newest, whatever its state
  -s, --size         add each one's writable layer's size, and with its
                     image's ("virtual")
      --no-trunc     do not cut IDs and commands short
  -f, --filter K=V   list only those that match, as Docker's: id, name,
                     label, label!, status, health, network, ancestor,
                     exited, volume, before, since, publish, expose, is-task
      --format FMT   table, json (an object a line) or a Go template, with
                     Docker's fields and functions

runwhp list lists every container in runwhp's own shape.
`

func cmdPs(args []string, stdout io.Writer) int {
	fs := newFlags("ps", psUsage)
	var all, quiet, latest, size, noTrunc bool
	var last int
	var format string
	var filterArgs listFlag
	fs.BoolVar(&all, "a", false, "")
	fs.BoolVar(&all, "all", false, "")
	fs.BoolVar(&quiet, "q", false, "")
	fs.BoolVar(&quiet, "quiet", false, "")
	fs.IntVar(&last, "n", -1, "")
	fs.IntVar(&last, "last", -1, "")
	fs.BoolVar(&latest, "l", false, "")
	fs.BoolVar(&latest, "latest", false, "")
	fs.BoolVar(&size, "s", false, "")
	fs.BoolVar(&size, "size", false, "")
	fs.BoolVar(&noTrunc, "no-trunc", false, "")
	fs.Var(&filterArgs, "f", "")
	fs.Var(&filterArgs, "filter", "")
	fs.StringVar(&format, "format", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 0 {
		return 2
	}
	f, err := parseContainerFilters(filterArgs)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	cs, err := store.List()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	// The Engine API's builder is the server's, as Docker's BuildKit is
	// no container of the user's.
	cs = slices.DeleteFunc(cs, isBuilder)
	if latest {
		last = 1
	}
	picked, err := pickContainers(cs, f, all, last)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	// As docker/cli's: -q and -s change only the default table.
	switch {
	case (format == "" || format == "table") && quiet:
		format = "{{.ID}}"
	case format == "" || format == "table":
		format = dockerfmt.ContainerTable
		if size {
			format = dockerfmt.ContainerTableSize
		}
	}
	size = size || strings.Contains(format, ".Size")
	now := time.Now()
	var rows []any
	for _, sum := range containerSummaries(store.Root(), picked, size) {
		rows = append(rows, &dockerfmt.ContainerContext{C: sum, Trunc: !noTrunc, Now: now})
	}
	if err := dockerfmt.Write(stdout, format, dockerfmt.ContainerHeader, rows); err != nil {
		var te *dockerfmt.TemplateError
		if errors.As(err, &te) {
			errorf("%s", te.PsText())
		} else {
			errorf("%v", err)
		}
		return 1
	}
	return 0
}

const rmUsage = `Usage: runwhp rm [-f] [-v] [-l] CONTAINER...

Remove containers, as Docker's rm does, with their writable layers and
logs, printing each as it goes.

  -f, --force     kill a running container first
  -v, --volumes   remove their anonymous volumes too, unless another container
                  mounts them
  -l, --link      remove a link: runwhp's links live on user-defined
                  networks and go with their container, so this answers as
                  Docker 29 does for those
`

func cmdRm(args []string, stdout io.Writer) int {
	fs := newFlags("rm", rmUsage)
	var force, volumes, link bool
	fs.BoolVar(&force, "f", false, "")
	fs.BoolVar(&force, "force", false, "")
	fs.BoolVar(&volumes, "v", false, "")
	fs.BoolVar(&volumes, "volumes", false, "")
	fs.BoolVar(&link, "l", false, "")
	fs.BoolVar(&link, "link", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	code := 0
	for _, ref := range fs.Args() {
		if err := rmOne(store, ref, force, volumes, link); err != nil {
			errorf("%v", err)
			code = 1
			continue
		}
		fmt.Fprintln(stdout, ref)
	}
	return code
}

// rmOne removes a container as Docker's rm does, with Docker's texts.
func rmOne(store *container.Store, ref string, force, volumes, link bool) error {
	if link {
		return removeLinkError(ref)
	}
	c, err := store.Resolve(ref)
	switch {
	case errors.Is(err, container.ErrNotFound):
		return fmt.Errorf("No such container: %s", ref)
	case errors.Is(err, container.ErrAmbiguous):
		return fmt.Errorf("multiple IDs found with provided prefix: %s", ref)
	case err != nil:
		return err
	}
	_, err = deleteContainer(store, c.ID, force, volumes)
	if errors.Is(err, container.ErrRunning) {
		return fmt.Errorf("cannot remove container %q: container is %s: stop the container before removing or force remove", containerName(c), stateWord(c.State))
	}
	return err
}

const inspectUsage = `Usage: runwhp inspect [--type TYPE] [-f FORMAT] [-s] NAME|ID...

Describe containers, images, networks and volumes as Docker's inspect
does: a JSON array, or each object through a Go template. A name is looked
up as a container, an image, a network and a volume, in that order, unless
--type says which.

      --type TYPE    container, image, network or volume
  -f, --format FMT   a Go template, with Docker's functions
  -s, --size         a container's sizes: SizeRw and SizeRootFs
`

// inspectTypes are the object types Docker's inspect knows, as its error
// lists them.
var inspectTypes = []string{"config", "container", "image", "network", "node", "plugin", "secret", "service", "task", "volume"}

func cmdInspect(args []string, stdout io.Writer) int {
	fs := newFlags("inspect", inspectUsage)
	var typ, format string
	var size bool
	fs.StringVar(&typ, "type", "", "")
	fs.StringVar(&format, "f", "", "")
	fs.StringVar(&format, "format", "", "")
	fs.BoolVar(&size, "s", false, "")
	fs.BoolVar(&size, "size", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	switch {
	case typ == "" || typ == "container" || typ == "image" || typ == "network" || typ == "volume":
	case slices.Contains(inspectTypes, typ):
		errorf("runwhp has no %ss: they are Docker swarm's", typ)
		return 1
	default:
		errorf(`unknown type: %q: must be one of "%s"`, typ, strings.Join(inspectTypes, `", "`))
		return 1
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	return inspectObjects(root, typ, fs.Args(), format, size, stdout)
}

// inspectObjects prints the objects refs name, of type typ or, if typ is
// empty, of the first type that has one, as Docker's inspect does: those
// found, then an error for each of the others.
func inspectObjects(root, typ string, refs []string, format string, size bool, stdout io.Writer) int {
	var out []any
	var missing []error
	for _, ref := range refs {
		o, err := inspectObject(root, typ, ref, size)
		if err != nil {
			missing = append(missing, err)
			continue
		}
		out = append(out, o)
	}
	code := 0
	if err := dockerfmt.WriteObjects(stdout, format, out); err != nil {
		errorf("%v", err)
		code = 1
	}
	for _, err := range missing {
		errorf("%v", err)
		code = 1
	}
	return code
}

// inspectObject is the object ref names, in Docker's inspect's shape.
func inspectObject(root, typ, ref string, size bool) (any, error) {
	if typ == "" || typ == "container" {
		c, err := container.Open(root).Resolve(ref)
		if err == nil {
			resp := containerInspect(root, c, size, nil)
			if size {
				if sums := containerSummaries(root, []*container.Container{c}, true); len(sums) == 1 {
					resp.SizeRootFs = &sums[0].SizeRootFs
				}
			}
			return resp, nil
		}
		if typ != "" {
			if errors.Is(err, container.ErrNotFound) {
				return nil, fmt.Errorf("No such container: %s", ref)
			}
			return nil, err
		}
	}
	if typ == "" || typ == "image" {
		found, err := findImageRecords(root, ref)
		if err == nil {
			// The usage gives the image its size, as image inspect has it.
			u, _ := gc.Load(root)
			return imageInspect(root, found[0], u)
		}
		if typ != "" {
			return nil, err
		}
	}
	if typ == "" || typ == "network" {
		store := network.Open(root)
		n, err := store.Resolve(ref)
		if err == nil {
			return inspectNetwork(root, store, n), nil
		}
		if typ != "" {
			if errors.Is(err, network.ErrNotFound) {
				return nil, fmt.Errorf("network %s not found", ref)
			}
			return nil, err
		}
	}
	v, err := volume.Open(root).Get(ref)
	if err == nil {
		return dockerVolume(v), nil
	}
	if typ != "" {
		if errors.Is(err, volume.ErrNotFound) {
			return nil, fmt.Errorf("get %s: no such volume", ref)
		}
		return nil, err
	}
	return nil, fmt.Errorf("no such object: %s", ref)
}

// imageRefText is an image reference as Docker's "No such image" names it:
// a name with its tag, :latest if it has none; an ID as it is.
func imageRefText(ref string) string {
	if strings.HasPrefix(ref, "sha256:") || strings.Trim(ref, "0123456789abcdef") == "" {
		return ref
	}
	return familiarRef(ref)
}
