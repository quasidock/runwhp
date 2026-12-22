//go:build windows

package main

import (
	"context"
	"fmt"
	"path/filepath"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/vmm"
)

// cacheSpecs reads --cache-from's and --cache-to's values, a local cache's
// directory taken from dir, or the working directory if dir is empty.
func cacheSpecs(from, to []string, dir string) (importing, exporting []buildcache.Spec, err error) {
	read := func(vs []string, parse func(string) (buildcache.Spec, error)) ([]buildcache.Spec, error) {
		var out []buildcache.Spec
		for _, v := range vs {
			s, err := parse(v)
			if err != nil {
				return nil, err
			}
			switch s.Type {
			case "local":
				if !filepath.IsAbs(s.Dir) && dir != "" {
					s.Dir = filepath.Join(dir, s.Dir)
				}
				if s.Dir, err = filepath.Abs(s.Dir); err != nil {
					return nil, err
				}
			case "registry":
				if _, err := image.Normalize(s.Ref); err != nil {
					return nil, err
				}
			}
			out = append(out, s)
		}
		return out, nil
	}
	if importing, err = read(from, buildcache.ParseFrom); err != nil {
		return nil, nil, err
	}
	exporting, err = read(to, buildcache.ParseTo)
	return importing, exporting, err
}

// importCaches loads the caches req's build reads, each a step of its
// progress as BuildKit's. One that cannot be read is said so, and passed
// over.
func importCaches(ctx context.Context, is *image.Store, req buildRequest) []*buildcache.Source {
	if req.opts.NoCache {
		return nil
	}
	p := ocispec.Platform(platform.Default)
	if req.opts.Platform != nil {
		p = *req.opts.Platform
	}
	var out []*buildcache.Source
	for _, spec := range req.cacheFrom {
		v := req.opts.Group.Progress().Vertex(vertexName(req.opts, "importing cache manifest from "+spec.Name()))
		s, err := buildcache.Import(ctx, is, spec, p)
		if err != nil {
			err = fmt.Errorf("the build goes on without this cache: %w", err)
		} else {
			out = append(out, s)
		}
		v.End(err)
	}
	return out
}

// exportCaches writes the caches req asks for of the build that gave res,
// from being what it read. It boots guests in this process, so no build's
// may run meanwhile.
func exportCaches(ctx context.Context, root string, req buildRequest, res *build.Result, from []*buildcache.Source) error {
	for _, spec := range req.cacheTo {
		if spec.Type == "inline" {
			continue // the image has it
		}
		what := "registry"
		if spec.Type == "local" {
			what = "client directory"
		}
		is := image.Open(root)
		v := req.opts.Group.Progress().Vertex(vertexName(req.opts, "exporting cache to "+what))
		x := &buildcache.Export{Spec: spec, Images: is, Steps: res.Steps, Layers: res.Layers, From: from, Tmp: filepath.Join(root, "tmp"),
			Files: func(order []string) (image.FileSource, func()) {
				src := vmm.NewLayerServers(ctx, root, is.Layers, order, req.debug)
				return src, func() { src.Close() }
			},
			Log: v.Log}
		_, err := x.Run(ctx)
		if err != nil {
			err = fmt.Errorf("exporting the build cache to %s: %w", spec.Name(), err)
		}
		v.End(err)
		if err != nil && (!spec.IgnoreError || ctx.Err() != nil) {
			return err
		}
	}
	return nil
}

// vertexName is a vertex's name, with the build's if it is one of several.
func vertexName(o build.Options, vertex string) string {
	if o.Name != "" {
		return "[" + o.Name + "] " + vertex
	}
	return vertex
}
