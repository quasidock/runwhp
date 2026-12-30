//go:build windows && compose

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/buildtrace"
	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/hostcheck"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/vmm"
)

// serviceBuild is a service's image to build.
type serviceBuild struct {
	service, ref  string
	build         *compose.Build
	noCache, pull bool
}

// serviceJob is a serviceBuild ready to run: its request, and the jobs
// whose images it takes files from, by index.
type serviceJob struct {
	serviceBuild
	req   buildRequest
	after []int
	// res is the image built, and from the caches its build read.
	res  *build.Result
	from []*buildcache.Source
}

// buildServices builds services' images at once, as buildx bake does for
// Docker Compose, sharing workers and the steps they have in common, with
// BuildKit's progress on out. A build waits for those whose images it is
// built from; the first to fail ends the others.
func (c *composeCtx) buildServices(ctx context.Context, builds []serviceBuild, out io.Writer) error {
	if len(builds) == 0 {
		return nil
	}
	jobs := make([]serviceJob, len(builds))
	for i, b := range builds {
		req, done, err := c.serviceRequest(ctx, b)
		if err != nil {
			return fmt.Errorf("building %s: %w", b.ref, err)
		}
		defer done()
		jobs[i] = serviceJob{serviceBuild: b, req: req}
	}
	orderJobs(jobs)
	release, err := c.gcHold()
	if err != nil {
		return err
	}
	defer release()
	defer boottrace.Report(os.Stderr)
	defer buildtrace.Report(os.Stderr)
	if err := hostcheck.Need(); err != nil {
		return err
	}
	// Once for all of them: the first build on a store fetches the kernel.
	if _, err := vmm.ResolveKernel(ctx, c.root, vmm.ExplicitKernel(""), image.PullMissing); err != nil {
		return err
	}
	group := build.NewGroup(buildVM(c.root, jobs[0].req), buildWorkers(), build.NewProgress(out, time.Now))
	defer group.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
		done  = make([]chan struct{}, len(jobs)) // closed once built
	)
	for i := range done {
		done[i] = make(chan struct{})
	}
	for i := range jobs {
		j := &jobs[i]
		j.req.opts.Group = group
		if len(jobs) > 1 {
			j.req.opts.Name = j.service
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, a := range j.after {
				select {
				case <-done[a]:
				case <-ctx.Done():
					return
				}
			}
			c.event("Image", j.ref, "Building")
			var err error
			if j.res, j.from, err = buildInGroup(ctx, c.root, j.req); err != nil {
				once.Do(func() {
					first = fmt.Errorf("building %s: %w", j.ref, err)
					c.event("Image", j.ref, "Error "+err.Error())
					cancel()
				})
				return
			}
			c.event("Image", j.ref, "Built")
			close(done[i])
		}()
	}
	wg.Wait()
	if first != nil {
		return first
	}
	// Once no build's guest runs in this process.
	for _, j := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := exportCaches(ctx, c.root, j.req, j.res, j.from); err != nil {
			return fmt.Errorf("building %s: %w", j.ref, err)
		}
	}
	return ctx.Err()
}

// serviceRequest is b as build's request, its ssh agents open until the
// function it returns is called.
func (c *composeCtx) serviceRequest(ctx context.Context, b serviceBuild) (buildRequest, func(), error) {
	req, done, err := buildRequestOf(ctx, c.root, b.build, b.noCache, b.pull)
	if err != nil {
		return req, nil, err
	}
	var specs []sshSpec
	for _, s := range b.build.SSH {
		spec, err := parseSSH(s)
		if err != nil {
			done()
			return req, nil, err
		}
		specs = append(specs, spec)
	}
	agents, closeAgents, err := openSSH(specs)
	if err != nil {
		done()
		return req, nil, err
	}
	req.opts.SSH = agents
	return req, func() { closeAgents(); done() }, nil
}

// orderJobs has each job wait for those whose services its build's
// contexts name, and those that build an image its Dockerfile takes files
// from: Docker Compose builds at once services one of which is FROM
// another's image, and fails unless it was built before. One that would
// have two jobs wait on each other is left out, and takes the image there
// is. A Dockerfile that cannot be read fails as it is built.
func orderJobs(jobs []serviceJob) {
	byRef, byService := map[string]int{}, map[string]int{}
	for i, j := range jobs {
		byService[j.service] = i
		for _, r := range j.req.refs {
			if _, ok := byRef[r]; !ok {
				byRef[r] = i
			}
		}
	}
	var reaches func(from, to int) bool
	reaches = func(from, to int) bool {
		return from == to || slices.ContainsFunc(jobs[from].after, func(a int) bool { return reaches(a, to) })
	}
	add := func(i, d int) {
		if !slices.Contains(jobs[i].after, d) && !reaches(d, i) {
			jobs[i].after = append(jobs[i].after, d)
		}
	}
	for i, j := range jobs {
		for _, s := range j.build.After {
			if d, ok := byService[s]; ok {
				add(i, d)
			}
		}
	}
	for i, j := range jobs {
		refs, err := build.ImageRefs(j.req.opts)
		if err != nil {
			continue
		}
		for _, r := range refs {
			if n, err := image.Normalize(r); err == nil {
				if d, ok := byRef[n]; ok {
					add(i, d)
				}
			}
		}
	}
}
