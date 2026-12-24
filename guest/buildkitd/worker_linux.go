//go:build linux

package main

import (
	"context"
	"errors"
	"slices"

	"github.com/containerd/platforms"
	"github.com/moby/buildkit/client"
	"github.com/moby/buildkit/client/llb/sourceresolver"
	"github.com/moby/buildkit/exporter"
	"github.com/moby/buildkit/frontend"
	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/solver"
	"github.com/moby/buildkit/solver/pb"
	"github.com/moby/buildkit/worker"
	"github.com/moby/buildkit/worker/base"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"
)

// mobyExporterName is the exporter buildx's docker driver asks for, for an
// image in the daemon's store: Docker's embedded BuildKit's own.
const mobyExporterName = "moby"

// runwhpWorker is BuildKit's OCI worker with the moby exporter.
type runwhpWorker struct {
	*base.Worker
	api *dockerAPI
}

func (w *runwhpWorker) Exporter(name string, sm *session.Manager) (exporter.Exporter, error) {
	if name != mobyExporterName {
		return w.Worker.Exporter(name, sm)
	}
	image, err := w.Worker.Exporter(client.ExporterImage, sm)
	if err != nil {
		return nil, err
	}
	return &mobyExporter{image: image, content: w.ContentStore(), api: w.api}, nil
}

// ResolveSourceMetadata is the OCI worker's, with the platform being
// resolved in ctx, for the local store to serve an image only of that
// platform, as Docker's store does: BuildKit takes the image the store
// gives, whatever its platform, and fails on one of another.
func (w *runwhpWorker) ResolveSourceMetadata(ctx context.Context, op *pb.SourceOp, opt sourceresolver.Opt, sm *session.Manager, jobCtx solver.JobContext) (*sourceresolver.MetaResponse, error) {
	p := platforms.DefaultSpec()
	if opt.ImageOpt != nil && opt.ImageOpt.Platform != nil {
		p = *opt.ImageOpt.Platform
	}
	return w.Worker.ResolveSourceMetadata(withPlatform(ctx, p), op, opt, sm, jobCtx)
}

// errFreeBSDRun is what a build gets for a RUN in a FreeBSD image: BuildKit
// runs its steps here, on Linux. What only copies files can be built.
var errFreeBSDRun = errors.New("this builder runs no FreeBSD programs: for RUN in a freebsd/amd64 image, build with 'runwhp build', or with DOCKER_BUILDKIT=0 set for 'docker build' without buildx")

// ResolveOp is the OCI worker's, which would start a FreeBSD step's program
// and fail with no more than "exec format error".
func (w *runwhpWorker) ResolveOp(v solver.Vertex, s frontend.FrontendLLBBridge, sm *session.Manager, proxy worker.ProxyOpt) (solver.Op, error) {
	if op, ok := v.Sys().(*pb.Op); ok && runsFreeBSD(op) {
		return nil, errFreeBSDRun
	}
	return w.Worker.ResolveOp(v, s, sm, proxy)
}

func runsFreeBSD(op *pb.Op) bool {
	return op.GetExec() != nil && op.GetPlatform().GetOS() == "freebsd"
}

// emulators are BuildKit's bundled emulators, buildkit-qemu-NAME, as its
// exec op names them (exec_binfmt.go's qemuArchMap), with the platforms
// each runs, in the order Docker Desktop's builder lists them.
var emulators = []struct {
	name      string
	platforms []string
}{
	{"aarch64", []string{"linux/arm64"}},
	{"riscv64", []string{"linux/riscv64"}},
	{"ppc64le", []string{"linux/ppc64le"}},
	{"s390x", []string{"linux/s390x"}},
	{"i386", []string{"linux/386"}},
	{"arm", []string{"linux/arm/v7", "linux/arm/v6"}},
}

// emulatedPlatforms are the platforms that the bundled emulators lookPath
// finds run, other than native's: the worker lists them as well, as Docker
// Desktop's does, for buildx to build them. BuildKit runs their steps
// through the emulators.
func emulatedPlatforms(native []ocispecs.Platform, lookPath func(string) (string, error)) []ocispecs.Platform {
	var out []ocispecs.Platform
	have := func(p ocispecs.Platform) bool {
		same := func(q ocispecs.Platform) bool { return platforms.Format(q) == platforms.Format(p) }
		return slices.ContainsFunc(native, same) || slices.ContainsFunc(out, same)
	}
	for _, e := range emulators {
		if _, err := lookPath("buildkit-qemu-" + e.name); err != nil {
			continue
		}
		for _, s := range e.platforms {
			if p := platforms.Normalize(platforms.MustParse(s)); !have(p) {
				out = append(out, p)
			}
		}
	}
	return out
}
