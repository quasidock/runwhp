//go:build windows

package main

import (
	"context"
	"fmt"
	"io"
	"os"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/emulator"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/platform"
)

// defaultPlatformEnv is the docker CLI's variable for the platform its
// commands take without --platform.
const defaultPlatformEnv = "DOCKER_DEFAULT_PLATFORM"

// runPlatform is the platform --platform asks for, else
// DOCKER_DEFAULT_PLATFORM's, as the docker CLI takes them; nil for
// neither.
func runPlatform(flag string) (*ocispec.Platform, error) {
	if flag == "" {
		flag = os.Getenv(defaultPlatformEnv)
	}
	return parsePlatform(flag)
}

// resolvePlatform records the image's platform in cfg, and for one the
// host does not run natively, fetches the emulators, as policy allows,
// and gives them to the container. Without a platform asked for, an image
// of another platform than the host's gets Docker's warning on out.
func resolvePlatform(ctx context.Context, root string, cfg *container.Config, img *image.Image, asked *ocispec.Platform, policy image.Policy, out io.Writer) error {
	p := img.Platform()
	if warning := platformWarning(p, asked); warning != "" && out != nil {
		fmt.Fprintf(out, "WARNING: %s\n", warning)
	}
	if p.OS != "linux" || p.Architecture != "amd64" || p.Variant != "" {
		cfg.Platform = platform.Format(p)
	}
	if !emulator.Needed(p) {
		return nil
	}
	pin, err := emulator.FromEnv()
	if err != nil {
		return err
	}
	es := emulator.Open(root)
	es.Progress = out
	if cfg.Emulator, err = es.Ensure(ctx, pin, policy != image.PullNever); err != nil {
		return err
	}
	return nil
}

// platformWarning is what Docker warns of when it runs an image of p's
// platform, asked for none: that the host does not run it; empty if it
// does, or if a platform was asked for.
func platformWarning(p ocispec.Platform, asked *ocispec.Platform) string {
	if asked != nil || platform.Only(platform.Host()).Match(p) {
		return ""
	}
	return fmt.Sprintf("The requested image's platform (%s) does not match the detected host platform (%s) and no specific platform was requested",
		platform.Format(p), platform.Format(platform.Host()))
}
