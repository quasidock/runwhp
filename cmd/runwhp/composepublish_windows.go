//go:build windows && compose

package main

import (
	"fmt"
	"maps"
	"slices"

	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/opencontainers/go-digest"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/image"
)

const composePublishUsage = `Usage: runwhp compose publish [flags] REPOSITORY[:TAG]

Push the project's compose files to a registry as an OCI artifact, as
Docker Compose publishes them, for compose -f oci://REPOSITORY[:TAG] to
run. The images of services that have a build section and an image name
are pushed first.

      --with-env               include the env files the services name
      --resolve-image-digests  pin each image to its digest
      --app                    also copy the images into the repository, with
                               an index that refers to them and the project
      --oci-version 1.0|1.1    the artifact's OCI version; 1.1, else 1.0 if
                               the registry refuses it, by default
  -y, --yes                    answer yes to every question
`

func (c *composeCtx) cmdPublish(args []string) int {
	fs := composeFlags("publish", composePublishUsage)
	resolve := fs.Bool("resolve-image-digests", false, "")
	ociVersion := fs.String("oci-version", "", "")
	withEnv := fs.Bool("with-env", false, "")
	yes := fs.Bool("y", false, "")
	fs.BoolVar(yes, "yes", false, "")
	app := fs.Bool("app", false, "")
	insecure := fs.Bool("insecure-registry", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		errorf("'compose publish' requires 1 argument")
		fmt.Fprint(c.stderr, "\n"+composePublishUsage)
		return 1
	}
	repository := pos[0]
	switch *ociVersion {
	case "", compose.OCIVersion10, compose.OCIVersion11:
	default:
		errorf("unsupported OCI version: %s", *ociVersion)
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	localIncludes := false
	c.load.Includes = func(paths []string) {
		for _, p := range paths {
			localIncludes = localIncludes || !c.load.OCI.Accept(p)
		}
	}
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	if localIncludes {
		errorf("cannot publish compose file with local includes")
		return 1
	}
	p, err := c.project.WithProfiles([]string{"*"})
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if err := compose.OnlyBuilt(p); err != nil {
		errorf("%v", err)
		return 1
	}
	prompts, err := compose.EnvPrompts(ctx, p, *withEnv)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if q := compose.BindMountsPrompt(p); q != "" {
		prompts = append([]string{q}, prompts...)
	}
	for _, q := range prompts {
		if !*yes && !c.confirm(q, false) {
			return 130
		}
	}

	// What the project builds goes first, as compose push pushes it; a
	// failure is only reported.
	release, err := c.gcHold()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	is := image.Open(c.root)
	is.Progress = c.stderr
	for _, n := range slices.Sorted(maps.Keys(p.Services)) {
		s := p.Services[n]
		if s.Build == nil || s.Image == "" {
			c.progress(n, "Skipped", "")
			continue
		}
		recs, err := pushRecords(is, s.Image, false)
		if err == nil {
			c.event("Image", s.Image, "Pushing")
			if err = pushTags(ctx, c.root, is, recs, false, false, c.stdout); err == nil {
				c.event("Image", s.Image, "Pushed")
			}
		}
		if err != nil {
			c.warn("push %s: %v", s.Image, err)
		}
	}
	release()

	var hosts []string
	named, err := reference.ParseDockerRef(repository)
	if err == nil && *insecure {
		hosts = append(hosts, reference.Domain(named))
	}
	hosts = append(hosts, c.load.OCI.Insecure...)
	opts := append([]remote.Option{remote.WithContext(ctx)}, c.load.OCI.Remote...)
	var digests []byte
	if *resolve || *app {
		digests, err = compose.ImageDigests(p, func(n reference.Named) (digest.Digest, error) {
			_, ref, err := compose.ParseOCIReference(n.String(), hosts)
			if err != nil {
				return "", err
			}
			d, err := remote.Head(ref, opts...)
			if err != nil {
				return "", err
			}
			return digest.Digest(d.Digest.String()), nil
		})
		if err != nil {
			errorf("%v", err)
			return 1
		}
	}
	layers, err := compose.PublishLayers(ctx, p, *withEnv, digests)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	c.progress(repository, "publishing", "")
	_, tag, err := compose.ParseOCIReference(repository, hosts)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	desc, fellBack, err := compose.PushArtifact(tag, layers, *ociVersion, opts...)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if *app {
		var images []string
		for _, n := range slices.Sorted(maps.Keys(p.Services)) {
			images = append(images, p.Services[n].Image)
		}
		for _, n := range slices.Sorted(maps.Keys(p.Jobs)) {
			images = append(images, p.Jobs[n].Image)
		}
		if err := compose.PushAppIndex(tag.Context(), desc, images, hosts, opts...); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	text := "published"
	if fellBack {
		text = "published (registry rejected OCI 1.1; fell back to OCI 1.0)"
	}
	c.progress(repository, text, "")
	return 0
}
