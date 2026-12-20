//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/quasidock/runwhp/internal/emulator"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/kernel"
	"github.com/quasidock/runwhp/internal/platform"
)

func cmdPull(args []string) int {
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `Usage: runwhp pull [--platform P] IMAGE

Pulls the image, and runwhp's kernel if it is missing, into the local store;
for a platform the host does not run natively, QEMU's emulators too.

  --platform P   the platform's image, os/arch[/variant], such as linux/arm64
                 (default DOCKER_DEFAULT_PLATFORM, else the host's); it replaces
                 the tag's image of another platform`)
	}
	plat := fs.String("platform", "", "")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	want, err := runPlatform(*plat)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// A prune waits until the image is recorded, and keeps its layers.
	release, err := gc.Hold(root)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer release()
	store := image.Open(root)
	store.Progress = os.Stderr
	img, err := store.PullPlatform(ctx, fs.Arg(0), want)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	// One image, not an index, of another platform, as Docker's pull ends.
	if want != nil && !platform.Strict(*want).Match(img.Platform()) {
		fmt.Fprintf(os.Stderr, "WARNING: %v\n", &image.PlatformError{Ref: fs.Arg(0), Have: img.Platform(), Want: *want})
	}
	if emulator.Needed(img.Platform()) {
		pin, err := emulator.FromEnv()
		if err != nil {
			errorf("%v", err)
			return 1
		}
		es := emulator.Open(root)
		es.Progress = os.Stderr
		if _, err := es.Ensure(ctx, pin, true); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	// Also fetch the kernel if it is missing, so that a machine prepared
	// with pull can run the image offline.
	if os.Getenv("RUNWHP_KERNEL") == "" {
		kernels := kernel.Open(root)
		kernels.Progress = os.Stderr
		if _, err := kernels.Ensure(ctx, kernel.Default, true); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	fmt.Println(img.Digest)
	return 0
}
