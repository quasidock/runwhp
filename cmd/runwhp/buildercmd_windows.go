//go:build windows

package main

import (
	"fmt"
	"io"
	"os"

	"github.com/quasidock/runwhp/internal/gc"
)

const builderUsage = `Usage:
  runwhp builder prune [-a] [-f] [--filter F]... [--reserved-space N] [--max-used-space N] [--min-free-space N]
                                   remove build cache

builder prune removes the build cache entries whose layers no image or
container uses, and those layers; with -a, every entry, and the volumes
RUN --mount=type=cache mounts.

  --filter until=TIME    entries a build last used before TIME: a date,
                         Unix seconds, or a duration back (unused-for too);
                         entries have no labels, so label=K passes none
  --reserved-space N     keep the most recently used entries within N
                         (--keep-storage too), such as 10GB
  --max-used-space N     remove the least recently used until the cache
                         takes at most N
  --min-free-space N     remove the least recently used until the store's
                         volume has N free

With a filter or a limit, only entries go: cache mounts stay.
`

// cmdBuilder runs runwhp builder.
func cmdBuilder(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, builderUsage)
		return 2
	}
	switch args[0] {
	case "prune":
		return cmdBuilderPrune(args[1:], stdin, stdout)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, builderUsage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "runwhp: unknown builder command %q\n\n%s", args[0], builderUsage)
	return 2
}

func cmdBuilderPrune(args []string, stdin io.Reader, stdout io.Writer) int {
	fs := newFlags("builder prune", builderUsage)
	var all, force bool
	var filterArgs listFlag
	var space gc.CacheSpace
	fs.BoolVar(&all, "a", false, "")
	fs.BoolVar(&all, "all", false, "")
	fs.BoolVar(&force, "f", false, "")
	fs.BoolVar(&force, "force", false, "")
	fs.Var(&filterArgs, "filter", "")
	fs.Var((*bytesFlag)(&space.Reserved), "keep-storage", "")
	fs.Var((*bytesFlag)(&space.Reserved), "reserved-space", "")
	fs.Var((*bytesFlag)(&space.MaxUsed), "max-used-space", "")
	fs.Var((*bytesFlag)(&space.MinFree), "min-free-space", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 0 {
		return 2
	}
	f, ok := cliPruneFilter(filterArgs, kindCache)
	if !ok {
		return 1
	}
	warning := "This will remove all dangling build cache."
	if all {
		warning = "This will remove all build cache."
	}
	if !force && !confirm(stdin, warning) {
		return 0
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	release, err := exclusive(root)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer release()
	_, u, ok := loadStore()
	if !ok {
		return 1
	}
	if space, err = cacheSpace(space, root); err != nil {
		errorf("%v", err)
		return 1
	}
	r := u.Apply(u.CachePrune(all, f, space))
	printSection(stdout, "Deleted build cache objects:", shortKeys(r.Cache))
	fmt.Fprintf(stdout, "Total reclaimed space: %s\n", humanSize(r.Freed))
	if printReport(r) > 0 {
		return 1
	}
	return 0
}

// shortKeys shortens build cache keys as docker builder prune shows its
// objects' IDs.
func shortKeys(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k[:min(len(k), 25)]
	}
	return out
}
