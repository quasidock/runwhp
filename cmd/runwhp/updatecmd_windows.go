//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/vmm"
)

const updateUsage = `Usage: runwhp update [flags] CONTAINER...

Change containers' restart policy and resources, each flag as run takes it.

      --restart POLICY   no, on-failure[:N], always or unless-stopped. A running
                         container keeps running, and the new policy decides what
                         follows when it ends
      --cpus N           CPUs' worth of processor time
      --cpuset-cpus LIST  host CPUs its virtual processors run on; fewer than they are
                         leaves it as many
      --cpuset-mems LIST  NUMA nodes
      --pids-limit N     how many processes and threads; -1 is no limit
  -m, --memory SIZE      RAM

A running container's CPUs and pids change at once, and so does its memory
on runwhp's own kernel, whose guests grow as they need memory, unless it is
privileged, and so do the host CPUs its virtual processors run on. CPUs
beyond the virtual processors its VM has, and memory on
another kernel or of a privileged container, change only while it is
stopped: asked for one that runs, they are refused, and nothing changes.
`

func cmdUpdate(args []string, stdout io.Writer) int {
	fs := newFlags("update", updateUsage)
	var restart, cpus, memory, cpusetCpus, cpusetMems string
	var pids int64
	fs.StringVar(&restart, "restart", "", "")
	fs.StringVar(&cpus, "cpus", "", "")
	fs.StringVar(&cpusetCpus, "cpuset-cpus", "", "")
	fs.StringVar(&cpusetMems, "cpuset-mems", "", "")
	fs.Int64Var(&pids, "pids-limit", 0, "")
	fs.StringVar(&memory, "m", "", "")
	fs.StringVar(&memory, "memory", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	if fs.NFlag() == 0 {
		errorf("you must provide one or more flags when using this command")
		return 2
	}
	policy, res, err := updateOf(restart, cpus, memory, pids)
	if err == nil {
		res.CpusetCpus, res.CpusetMems = cpusetCpus, cpusetMems
		err = checkCPUSet(cpusetCpus, cpusetMems, false)
	}
	if err != nil {
		errorf("%v", err)
		return 2
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	code := 0
	for _, ref := range fs.Args() {
		c, err := store.Resolve(ref)
		if err == nil {
			err = updateContainer(context.Background(), store, c, res, policy)
		}
		if err != nil {
			errorf("%v", err)
			code = 1
			continue
		}
		fmt.Fprintln(stdout, ref)
	}
	return code
}

// updateOf reads update's flags. The policy is nil if none was given.
func updateOf(restart, cpus, memory string, pids int64) (*container.RestartPolicy, container.Resources, error) {
	res := container.Resources{PidsLimit: pids}
	var policy *container.RestartPolicy
	if restart != "" {
		p, err := container.ParseRestartPolicy(restart)
		if err != nil {
			return nil, res, err
		}
		policy = &p
	}
	nano, err := parseNanoCPUs(cpus)
	if err != nil {
		return nil, res, err
	}
	if res.NanoCPUs, err = cpuTime(nano, 0, 0, runtime.NumCPU()); err != nil {
		return nil, res, err
	}
	if memory != "" {
		if res.Memory, err = parseMemory(memory); err != nil {
			return nil, res, err
		}
	}
	return policy, res, nil
}

// updateContainer changes container c's resources as res says, and then its
// restart policy, unless p is nil: so a refusal changes nothing.
func updateContainer(ctx context.Context, store *container.Store, c *container.Container, res container.Resources, p *container.RestartPolicy) error {
	if p != nil && c.Config.AutoRemove && p.IsSet() {
		return fmt.Errorf("container %s: %w", c.Short(), container.ErrRestartAutoRemove)
	}
	if res != (container.Resources{}) {
		if err := updateResources(ctx, store, c, res); err != nil {
			return err
		}
	}
	if p != nil {
		return updateRestart(ctx, store, c, *p)
	}
	return nil
}

// updateRestart gives container c the restart policy p: the runwhp that
// runs it applies it from the end of the run under way.
func updateRestart(ctx context.Context, store *container.Store, c *container.Container, p container.RestartPolicy) error {
	if c.Config.AutoRemove && p.IsSet() {
		return fmt.Errorf("container %s: %w", c.Short(), container.ErrRestartAutoRemove)
	}
	req := container.Request{Op: container.OpUpdate, Restart: &p}
	return changeConfig(ctx, store, c, req, 10*time.Second, func(cfg *container.Config) (*container.Config, error) {
		n := *cfg
		n.Restart = p
		return &n, nil
	})
}

// updateResources changes container c's resources as res says.
func updateResources(ctx context.Context, store *container.Store, c *container.Container, res container.Resources) error {
	req := container.Request{Op: container.OpUpdate, Resources: &res}
	// A created container boots again.
	err := changeConfig(ctx, store, c, req, vmm.LimitsWait+30*time.Second, func(cfg *container.Config) (*container.Config, error) {
		if err := cfg.CheckFreeBSD(res); err != nil {
			return nil, err
		}
		n := cfg.With(res)
		return n, vmm.CheckDevices(n, len(n.Volumes))
	})
	if err != nil && strings.Contains(err.Error(), "an update carries no restart policy") {
		return container.Refuse(container.ErrRunning, "container %s: the runwhp that runs it is older than this one, and cannot change its resources: stop the container first", c.Short())
	}
	return err
}

// changeConfig changes container c's configuration with change under its
// lock, if no runwhp holds it, and otherwise has the runwhp that does
// answer req within wait.
func changeConfig(ctx context.Context, store *container.Store, c *container.Container, req container.Request, wait time.Duration,
	change func(*container.Config) (*container.Config, error)) error {
	// A runwhp that is ending lets go of the lock, and one starting takes
	// it: each try finds one or the other.
	var err error
	for try := 0; try < 5; try++ {
		var lock *container.Lock
		lock, err = store.Lock(c)
		if err == nil {
			defer lock.Close()
			fresh, err := store.Get(c.ID)
			if err != nil {
				return err
			}
			cfg, err := change(fresh.Config)
			if err != nil {
				return fmt.Errorf("container %s: %w", c.Short(), err)
			}
			return lock.WriteConfig(cfg)
		}
		if !errors.Is(err, container.ErrRunning) {
			return err
		}
		actx, cancel := context.WithTimeout(ctx, wait)
		var rep container.Reply
		rep, err = container.Ask(actx, store.Root(), c.ID, req)
		cancel()
		if errors.Is(err, container.ErrNoRunwhp) {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err != nil {
			return fmt.Errorf("container %s: %w", c.Short(), err)
		}
		if err := container.ReplyError(rep); err != nil {
			return fmt.Errorf("container %s: %w", c.Short(), err)
		}
		return nil
	}
	return fmt.Errorf("container %s: %w", c.Short(), err)
}
