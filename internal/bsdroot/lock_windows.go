package bsdroot

import (
	"context"

	"github.com/quasidock/runwhp/internal/storefile"
)

// Lock waits for its turn to make the root at path, and returns what ends
// it: of several runwhps that make containers of an image at once, one makes
// its root.
func Lock(ctx context.Context, path string) (func(), error) { return storefile.Lock(ctx, path) }
