package buildcache

import (
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
)

// Spec is one --cache-from or --cache-to: a cache in a registry, in a
// directory, or in the image built.
type Spec struct {
	Type string // "registry", "local" or "inline"
	Ref  string // registry's
	Dir  string // local's src or dest
	Tag  string // local's; latest if empty
	// Max exports the layers of every step, as mode=max, and not only the
	// image's.
	Max bool
	// IgnoreError has a failed export not fail the build.
	IgnoreError bool
}

// Name is what the cache is called in a build's progress.
func (s Spec) Name() string {
	if s.Type == "local" {
		return s.Dir
	}
	return s.Ref
}

// ParseFrom reads a --cache-from, as buildx does: TYPE's fields, or an
// image's reference alone.
func ParseFrom(v string) (Spec, error) { return parseSpec(v, false) }

// ParseTo reads a --cache-to.
func ParseTo(v string) (Spec, error) { return parseSpec(v, true) }

func parseSpec(v string, export bool) (Spec, error) {
	var s Spec
	fields, err := csv.NewReader(strings.NewReader(v)).Read()
	if err != nil {
		return s, fmt.Errorf("invalid value %q: %w", v, err)
	}
	what, dirKey := "importer", "src"
	if export {
		what, dirKey = "exporter", "dest"
	}
	if len(fields) == 1 && !strings.Contains(fields[0], "=") {
		if fields[0] == "inline" && export {
			return Spec{Type: "inline"}, nil
		}
		return Spec{Type: "registry", Ref: fields[0]}, nil
	}
	attrs := map[string]string{}
	for _, f := range fields {
		k, val, ok := strings.Cut(f, "=")
		if !ok {
			return s, fmt.Errorf("invalid value %s", f)
		}
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "type" {
			s.Type = val
			continue
		}
		attrs[k] = val
	}
	switch s.Type {
	case "":
		return s, fmt.Errorf("type required for %q", v)
	case "registry", "local":
	case "inline":
		if !export {
			return s, fmt.Errorf("unknown cache importer: inline: name the image, as type=registry,ref=IMAGE")
		}
	case "gha", "s3", "azblob":
		return s, fmt.Errorf("cache type %s is not supported by runwhp build, whose types are registry, local and inline", s.Type)
	default:
		return s, fmt.Errorf("unknown cache %s: %s", what, s.Type)
	}
	for k, val := range attrs {
		bad := func(want string) error {
			return fmt.Errorf("invalid %s %q for the cache %s: want %s", k, val, what, want)
		}
		switch {
		case k == "ref" && s.Type == "registry":
			s.Ref = val
		case k == dirKey && s.Type == "local":
			s.Dir = val
		case k == "tag" && s.Type == "local":
			s.Tag = val
		case k == "mode" && export:
			switch val {
			case "min", "max":
				s.Max = val == "max"
			default:
				return s, bad("min or max")
			}
		case k == "ignore-error" && export:
			if s.IgnoreError, err = strconv.ParseBool(val); err != nil {
				return s, bad("true or false")
			}
		case k == "compression" && export:
			if val != "gzip" {
				return s, fmt.Errorf("compression %s is not supported by runwhp build, whose caches are gzipped", val)
			}
		case (k == "oci-mediatypes" || k == "image-manifest") && export:
			// They are so in any case.
			if b, err := strconv.ParseBool(val); err != nil {
				return s, bad("true or false")
			} else if !b {
				return s, fmt.Errorf("%s=false is not supported by runwhp build", k)
			}
		default:
			return s, fmt.Errorf("%s is not supported by runwhp build for a cache %s of type %s", k, what, s.Type)
		}
	}
	switch {
	case s.Type == "registry" && s.Ref == "":
		return s, fmt.Errorf("registry cache %s requires ref", what)
	case s.Type == "local" && s.Dir == "":
		return s, fmt.Errorf("local cache %s requires %s", what, dirKey)
	}
	return s, nil
}
