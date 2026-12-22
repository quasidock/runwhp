package build

import (
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
)

// FrontendError refuses a Dockerfile whose # syntax= line, or
// BUILDKIT_SYNTAX, names a frontend other than Dockerfile's own: BuildKit
// would run that image to build it, and runwhp's builder is a Dockerfile
// frontend itself.
type FrontendError struct{ Frontend string }

func (e *FrontendError) Error() string {
	return fmt.Sprintf("frontend %s is not runwhp build's own: build this file with docker buildx build, whose BuildKit runwhp's Engine API gives (runwhp docker-api start)", e.Frontend)
}

// checkSyntax refuses the Dockerfile if it asks for another frontend.
func (b *builder) checkSyntax() error {
	if b.o.IgnoreSyntax {
		return nil
	}
	if v := b.o.BuildArgs["BUILDKIT_SYNTAX"]; v != "" {
		ref, _, _ := strings.Cut(strings.TrimSpace(v), " ")
		if !dockerfileFrontend(ref) {
			return &FrontendError{ref}
		}
		return nil
	}
	ref, _, loc, ok := parser.DetectSyntax(b.o.Dockerfile)
	if !ok || dockerfileFrontend(ref) {
		return nil
	}
	return parser.WithLocation(&FrontendError{ref}, loc)
}

// dockerfileFrontend reports whether ref is Docker's Dockerfile frontend,
// of any version, as Docker Hub or a mirror of it names it.
func dockerfileFrontend(ref string) bool {
	r, err := name.ParseReference(ref)
	if err != nil {
		return false
	}
	repo := "/" + r.Context().RepositoryStr()
	return strings.HasSuffix(repo, "/docker/dockerfile") || strings.HasSuffix(repo, "/docker/dockerfile-upstream")
}
