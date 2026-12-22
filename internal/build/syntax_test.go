package build

import (
	"context"
	"errors"
	"testing"
)

func TestSyntax(t *testing.T) {
	const body = "FROM alpine:3.20\nRUN true\n"
	for _, c := range []struct {
		dockerfile string
		arg        string
		ignore     bool
		frontend   string // refused, if set
		line       int
	}{
		{dockerfile: body},
		{dockerfile: "# syntax=docker/dockerfile:1\n" + body},
		{dockerfile: "# syntax=docker/dockerfile:1.7-labs\n" + body},
		{dockerfile: "# syntax=docker.io/docker/dockerfile-upstream:master\n" + body},
		{dockerfile: "# syntax=mirror.example.com/hub/docker/dockerfile:1@sha256:9857836c9ee4268391bb5b09f9f157f3c91bb15821bb77969642813b0d00518d\n" + body},
		{dockerfile: "# syntax=example.com/other:1\n" + body, frontend: "example.com/other:1", line: 1},
		{dockerfile: "#!/usr/bin/env x\n# syntax = other/dockerfile\n" + body, frontend: "other/dockerfile", line: 2},
		{dockerfile: "# syntax=example.com/notdocker/dockerfile\n" + body, frontend: "example.com/notdocker/dockerfile", line: 1},
		// A line after another comment is no directive.
		{dockerfile: "# a comment\n\n# syntax=example.com/other:1\n" + body},
		{dockerfile: "# syntax=example.com/other:1\n" + body, ignore: true},
		{dockerfile: "# syntax=example.com/other:1\n" + body, arg: "docker/dockerfile:1"},
		{dockerfile: body, arg: "example.com/other:2", frontend: "example.com/other:2"},
	} {
		w := newFakeWorker()
		o := Options{Dockerfile: []byte(c.dockerfile), IgnoreSyntax: c.ignore, BuildArgs: map[string]string{}}
		if c.arg != "" {
			o.BuildArgs["BUILDKIT_SYNTAX"] = c.arg
		}
		_, err := Build(context.Background(), w, newMemCache(), o)
		if c.frontend == "" {
			if err != nil {
				t.Errorf("%q, %q: %v", c.dockerfile, c.arg, err)
			}
			continue
		}
		var fe *FrontendError
		if !errors.As(err, &fe) || fe.Frontend != c.frontend {
			t.Errorf("%q, %q: %v, want frontend %s refused", c.dockerfile, c.arg, err, c.frontend)
		}
		var le *LocatedError
		if errors.As(err, &le) != (c.line > 0) || le != nil && le.Line != c.line {
			t.Errorf("%q: located %+v, want line %d", c.dockerfile, le, c.line)
		}
		if len(w.asked) != 0 {
			t.Errorf("%q: images were asked for: %v", c.dockerfile, w.asked)
		}
	}
}
