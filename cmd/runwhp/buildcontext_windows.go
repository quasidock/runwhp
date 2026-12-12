package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/build"
)

// parseBuildContexts reads --build-context NAME=VALUE flags as buildx does:
// a name is a reference, kept in its familiar form without :latest, so
// docker.io/library/alpine names alpine. A value is docker-image://REF, a
// git or URL context, fetched with fo, or a directory. The function it
// returns removes what was fetched.
func parseBuildContexts(ctx context.Context, flags []string, fo build.FetchOptions) (map[string]build.NamedContext, func(), error) {
	var fetched []*build.Remote
	closeAll := func() {
		for _, r := range fetched {
			r.Close()
		}
	}
	if len(flags) == 0 {
		return nil, closeAll, nil
	}
	m := make(map[string]build.NamedContext, len(flags))
	for _, f := range flags {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			closeAll()
			return nil, nil, fmt.Errorf("invalid context value: %s, expected key=value", f)
		}
		name, err := contextName(k)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		if build.IsRemote(v) {
			o := fo
			o.Single = true
			r, err := build.Fetch(ctx, v, o)
			if err != nil {
				closeAll()
				return nil, nil, fmt.Errorf("failed to get build context %s: %w", name, err)
			}
			fetched = append(fetched, r)
			c, err := r.Context("")
			if err != nil {
				closeAll()
				return nil, nil, err
			}
			m[name] = build.NamedContext{Dir: c}
			continue
		}
		nc, err := buildContextValue(name, v)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		m[name] = nc
	}
	return m, closeAll, nil
}

// fetchOptions are how a build with opts fetches remote contexts, into
// the store's tmp.
func fetchOptions(root string, opts *build.Options) build.FetchOptions {
	keep, _ := strconv.ParseBool(opts.BuildArgs["BUILDKIT_CONTEXT_KEEP_GIT_DIR"])
	return build.FetchOptions{TempDir: filepath.Join(root, "tmp"), KeepGitDir: keep}
}

// openRemoteContext fetches the git or URL context s for a build with
// opts, and fills its Dockerfile, data if given, or a URL's that is no
// archive, or the file dockerfile in the context, as BuildKit's -f with a
// remote context is; and its context. The function it returns removes
// what was fetched.
func openRemoteContext(ctx context.Context, opts *build.Options, root, s, dockerfile string, data []byte) (func(), error) {
	r, err := build.Fetch(ctx, s, fetchOptions(root, opts))
	if err != nil {
		return nil, err
	}
	name := path.Clean("/" + filepath.ToSlash(cmpOr(dockerfile, "Dockerfile")))[1:]
	switch {
	case data != nil:
		name = "Dockerfile"
	case r.Dockerfile != nil:
		data, name = r.Dockerfile, "Dockerfile"
	default:
		if data, err = os.ReadFile(filepath.Join(r.Dir, filepath.FromSlash(name))); err != nil {
			r.Close()
			return nil, fmt.Errorf("failed to read dockerfile: open %s: no such file or directory", name)
		}
	}
	opts.Dockerfile, opts.DockerfileName = data, path.Base(name)
	if opts.Context, err = r.Context(filepath.Join(r.Dir, filepath.FromSlash(name))); err != nil {
		r.Close()
		return nil, err
	}
	return func() { r.Close() }, nil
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
