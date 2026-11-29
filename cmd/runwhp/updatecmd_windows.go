//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/quasidock/runwhp/internal/container"
)

const updateUsage = `Usage: runwhp update --restart POLICY CONTAINER...

Change containers' restart policy: no, on-failure[:N], always or
unless-stopped, as --restart gives it to run. A running container keeps
running, and the new policy decides what follows when it ends. runwhp can
change nothing else of a container once it is made.

      --restart POLICY   the restart policy to give the containers
`

func cmdUpdate(args []string, stdout io.Writer) int {
	fs := newFlags("update", updateUsage)
	var restart string
	var given bool
	fs.Func("restart", "", func(s string) error { restart, given = s, true; return nil })
	if fs.Parse(args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	if !given {
		errorf("you must provide one or more flags when using this command")
		return 2
	}
	policy, err := container.ParseRestartPolicy(restart)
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
			err = updateRestart(context.Background(), store, c, policy)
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

// updateRestart gives container c the restart policy p: under its lock,
// if no runwhp holds it, and otherwise through the runwhp that does, which
// applies it from the end of the run under way.
func updateRestart(ctx context.Context, store *container.Store, c *container.Container, p container.RestartPolicy) error {
	if c.Config.AutoRemove && p.IsSet() {
		return fmt.Errorf("container %s: %w", c.Short(), container.ErrRestartAutoRemove)
	}
	req := container.Request{Op: container.OpUpdate, Restart: &p}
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
			cfg := *fresh.Config
			cfg.Restart = p
			return lock.WriteConfig(&cfg)
		}
		if !errors.Is(err, container.ErrRunning) {
			return err
		}
		actx, cancel := context.WithTimeout(ctx, 10*time.Second)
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
