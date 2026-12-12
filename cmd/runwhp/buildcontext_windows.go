package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/distribution/reference"
	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/build"
)

// parseBuildContexts reads --build-context NAME=VALUE flags as buildx does:
// a name is a reference, kept in its familiar form without :latest, so
// docker.io/library/alpine names alpine. A value is docker-image://REF,
// or a directory.
func parseBuildContexts(flags []string) (map[string]build.NamedContext, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	m := make(map[string]build.NamedContext, len(flags))
	for _, f := range flags {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return nil, fmt.Errorf("invalid context value: %s, expected key=value", f)
		}
		name, err := contextName(k)
		if err != nil {
			return nil, err
		}
		nc, err := buildContextValue(name, v)
		if err != nil {
			return nil, err
		}
		m[name] = nc
	}
	return m, nil
}

// contextName is a --build-context name as the Dockerfile matches it.
func contextName(k string) (string, error) {
	named, err := reference.ParseNormalizedNamed(k)
	if err != nil {
		return "", fmt.Errorf("invalid context name %s: %w", k, err)
	}
	return strings.TrimSuffix(reference.FamiliarString(named), ":latest"), nil
}

// buildContextValue opens a named context's value.
func buildContextValue(name, v string) (build.NamedContext, error) {
	switch {
	case strings.HasPrefix(v, "docker-image://"):
		ref := strings.TrimPrefix(v, "docker-image://")
		if _, err := reference.ParseNormalizedNamed(ref); err != nil {
			return build.NamedContext{}, fmt.Errorf("invalid context %s: %s: %w", name, ref, err)
		}
		return build.NamedContext{Image: ref}, nil
	case strings.HasPrefix(v, "oci-layout://"):
		return build.NamedContext{}, fmt.Errorf("context %s: oci-layout:// contexts are not supported", name)
	}
	fi, err := os.Stat(v)
	if err != nil {
		return build.NamedContext{}, fmt.Errorf("failed to get build context %s: stat %s: %w", name, v, unwrapPath(err))
	}
	if !fi.IsDir() {
		return build.NamedContext{}, fmt.Errorf("failed to get build context %s: %s is not a directory", name, v)
	}
	ignore, err := build.ReadIgnore(v, "")
	if err != nil {
		return build.NamedContext{}, fmt.Errorf("failed to get build context %s: %w", name, err)
	}
	c, err := build.NewContext(v, ignore)
	if err != nil {
		return build.NamedContext{}, fmt.Errorf("failed to get build context %s: %w", name, err)
	}
	return build.NamedContext{Dir: c}, nil
}

// unwrapPath is a *PathError's cause, so a message names the path once. A
// path Windows finds no file at, or can't name one by, as foo://bar, is
// one with no such file, as BuildKit says on Linux.
func unwrapPath(err error) error {
	var pe *os.PathError
	if !errors.As(err, &pe) {
		return err
	}
	if errors.Is(pe.Err, fs.ErrNotExist) || errors.Is(pe.Err, windows.ERROR_INVALID_NAME) {
		return errors.New("no such file or directory")
	}
	return pe.Err
}
