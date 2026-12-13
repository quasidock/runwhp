//go:build windows

package main

import (
	"cmp"
	"encoding/json"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/platform"
)

// apiPlatform reads a platform parameter of the Engine API's: os[/arch
// [/variant]], as create, pull and build take it, or an OCI platform in
// JSON, as load and save take it; nil for none.
func apiPlatform(s string) (*ocispec.Platform, error) {
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "{") {
		var p ocispec.Platform
		if err := json.Unmarshal([]byte(s), &p); err != nil {
			return nil, badRequest("invalid platform %s: %v", s, err)
		}
		if p.OS == "" && p.Architecture == "" {
			return nil, nil
		}
		s = platform.Format(ocispec.Platform{OS: cmp.Or(p.OS, "linux"), Architecture: p.Architecture, Variant: p.Variant})
	}
	p, err := parsePlatform(s)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	return p, nil
}

// apiPlatforms reads a repeatable platform parameter, as load and save
// take it: runwhp keeps one platform per image, and takes one.
func apiPlatforms(ss []string) (*ocispec.Platform, error) {
	switch len(ss) {
	case 0:
		return nil, nil
	case 1:
		return apiPlatform(ss[0])
	}
	return nil, badRequest("runwhp keeps one platform of an image, and takes one platform, not %d", len(ss))
}
