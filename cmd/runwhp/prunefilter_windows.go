//go:build windows

package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"
	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/dockerapi"
	"github.com/quasidock/runwhp/internal/gc"
)

// pruneKind is what a prune removes, for the filters it takes.
type pruneKind int

const (
	kindContainers pruneKind = iota
	kindImages
	kindNetworks
	kindVolumes
	kindCache
)

// pruneKeys are the filters Docker 29's daemon takes for each prune.
// dangling and all are the image and volume prunes' callers' to read.
var pruneKeys = map[pruneKind][]string{
	kindContainers: {"label", "label!", "until"},
	kindImages:     {"dangling", "label", "label!", "until"},
	kindNetworks:   {"label", "label!", "until"},
	kindVolumes:    {"label", "label!", "all"},
	kindCache:      {"label", "label!", "until", "unused-for"},
}

// cacheKeysUnfiltered are build cache filters BuildKit takes that runwhp's
// build cache keeps nothing to match.
var cacheKeysUnfiltered = []string{"id", "parent", "type", "description", "inuse", "shared", "private"}

// pruneFilters reads a prune's filters as Docker's daemon does for kind:
// the keys it takes, until as a time before now, and Docker's texts.
func pruneFilters(m map[string][]string, kind pruneKind, now time.Time) (gc.Filter, error) {
	if kind == kindCache {
		for _, k := range cacheKeysUnfiltered {
			if len(m[k]) > 0 {
				return gc.Filter{}, fmt.Errorf("failed to prune build cache: runwhp's build cache cannot be filtered by '%s'", k)
			}
		}
		if err := dockerapi.CheckFilterKeys(m, pruneKeys[kind]...); err != nil {
			return gc.Filter{}, fmt.Errorf("failed to prune build cache: %w", err)
		}
	} else if err := dockerapi.CheckFilterKeys(m, pruneKeys[kind]...); err != nil {
		return gc.Filter{}, err
	}
	f := gc.Filter{Labels: m["label"], NotLabels: m["label!"]}
	until := append(append([]string(nil), m["until"]...), m["unused-for"]...)
	switch {
	case len(until) > 1:
		return f, fmt.Errorf("more than one until filter specified")
	case len(until) == 1:
		t, err := untilTime(until[0], now)
		if err != nil {
			if kind == kindImages {
				return f, fmt.Errorf("invalid value for 'until' filter: %w", err)
			}
			return f, err
		}
		f.Until = t
	}
	return f, nil
}

// cliFilters reads --filter flags as Docker's CLI sends them, for a
// prune to read as Docker's daemon does.
func cliFilters(args []string) (map[string][]string, error) {
	m := map[string][]string{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return nil, errors.New("bad format of filter (expected name=value)")
		}
		m[k] = append(m[k], v)
	}
	return m, nil
}

// cliPruneFilter reads a prune's --filter flags as Docker's daemon reads
// them for kind, printing what is wrong.
func cliPruneFilter(args []string, kind pruneKind) (gc.Filter, bool) {
	m, err := cliFilters(args)
	var f gc.Filter
	if err == nil {
		f, err = pruneFilters(m, kind, time.Now())
	}
	if err != nil {
		errorf("%v", err)
		return f, false
	}
	return f, true
}

// bytesFlag is a size flag as buildx's: bytes, or with a unit, 10GB, which
// is binary, as Docker's RAMInBytes reads it.
type bytesFlag int64

func (b *bytesFlag) String() string { return strconv.FormatInt(int64(*b), 10) }

func (b *bytesFlag) Set(v string) error {
	n, err := units.RAMInBytes(v)
	if err != nil || n < 0 {
		return fmt.Errorf("invalid size %q", v)
	}
	*b = bytesFlag(n)
	return nil
}

// danglingFilter reads an image prune's dangling filter, as Docker's
// daemon does, and returns whether every unused image is to go: dangling
// false. docker image prune -a sends that, so a dangling=true beside -a
// gives two values, which Docker refuses.
func danglingFilter(values []string) (all bool, err error) {
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) > 1:
		sorted := slices.Sorted(slices.Values(values))
		return false, fmt.Errorf("invalid filter 'dangling=[%s]'", strings.Join(sorted, " "))
	}
	b, err := strconv.ParseBool(values[0])
	if err != nil {
		return false, fmt.Errorf("invalid filter 'dangling=[%s]'", values[0])
	}
	return !b, nil
}

// cacheSpaceParams reads a build cache prune's space limits: keep-storage,
// which Docker's daemon takes as reserved-space, reserved-space,
// max-used-space and min-free-space, in bytes.
func cacheSpaceParams(r *http.Request, root string) (gc.CacheSpace, error) {
	var s gc.CacheSpace
	q := r.URL.Query()
	for _, p := range []struct {
		name string
		to   *int64
	}{{"keep-storage", &s.Reserved}, {"reserved-space", &s.Reserved}, {"max-used-space", &s.MaxUsed}, {"min-free-space", &s.MinFree}} {
		v := q.Get(p.name)
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return s, fmt.Errorf("invalid %s %q: give a number of bytes", p.name, v)
		}
		if n > 0 {
			*p.to = n
		}
	}
	return cacheSpace(s, root)
}

// cacheSpace is s with the free space of root's volume, if s asks for
// some to be left free.
func cacheSpace(s gc.CacheSpace, root string) (gc.CacheSpace, error) {
	if s.MinFree > 0 {
		var free uint64
		dir, err := windows.UTF16PtrFromString(root)
		if err != nil {
			return s, err
		}
		if err := windows.GetDiskFreeSpaceEx(dir, &free, nil, nil); err != nil {
			return s, fmt.Errorf("the free space of %s: %w", root, err)
		}
		s.Free = int64(min(free, 1<<62))
	}
	return s, nil
}

// untilTime reads an until filter as Docker's daemon does: a duration
// before now, Unix seconds, or a date and time, local if it has no zone.
func untilTime(v string, now time.Time) (time.Time, error) {
	v = strings.TrimSpace(v)
	if d, err := time.ParseDuration(v); err == nil && v != "0" {
		return now.Add(-d), nil
	}
	if sec, frac, ok := strings.Cut(v, "."); isDigits(sec) && (!ok || isDigits(frac)) {
		// Unix seconds, 0 among them: the start of 1970, before everything.
		n, err := strconv.ParseInt(sec, 10, 64)
		if err == nil {
			var ns int64
			if ok {
				ns, _ = strconv.ParseInt((frac + "000000000")[:9], 10, 64)
			}
			return time.Unix(n, ns), nil
		}
	} else if t, err := parseLogTime(v, now); err == nil && !t.IsZero() {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("failed to parse value as time or duration: invalid seconds %q: invalid syntax", v)
}
