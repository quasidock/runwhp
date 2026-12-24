package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestfiles"
	"github.com/quasidock/runwhp/internal/guestproc"
	"github.com/quasidock/runwhp/internal/guestspec"
)

// The container's files are served to the host, for runwhp cp and export, by
// a process for each request, which has the container's root for its own: so
// paths resolve as the container's do, and what the container makes of its
// links meanwhile leads nowhere else.

const rootHelperArg = "root-helper"

const (
	// plainDir is where the container's root is shown without what is mounted
	// in it, once a request has come, and baseDir where the image's root is.
	plainDir = "/x"
	baseDir  = "/b"
)

// startRootServer serves the container's files on guestspec.RootPort, or
// logs why it cannot. base is the disk of the image's root.
func startRootServer(base string) {
	accept, err := listen(guestspec.RootPort)
	if err != nil {
		logf("runwhp cp, export, diff and commit are not available: %v", err)
		return
	}
	plain := sync.OnceFunc(func() {
		err := loadModule(guestspec.NullModule)
		if err == nil {
			err = mountAt("nullfs", "", plainDir, mntReadOnly, text("target", root))
		}
		if err != nil {
			logf("runwhp export, diff and commit are not available: %v", err)
		}
		if err := mountAt("ufs", base, baseDir, mntReadOnly|mntNoAtime); err != nil {
			logf("runwhp diff and commit are not available: %v", err)
		}
	})
	points.base = base
	hidden, _ := json.Marshal(points.made)
	go func() {
		for {
			conn, err := accept()
			if err != nil {
				logf("root server: accept: %v", err)
				return
			}
			go func() {
				defer closeSent(conn)
				plain()
				_, done, err := children.Start(func() (int, error) {
					return syscall.ForkExec("/init", []string{"init", rootHelperArg, string(hidden)}, &syscall.ProcAttr{Files: []uintptr{conn.Fd(), 1, 2}})
				})
				if err != nil {
					line, _ := json.Marshal(guestspec.RootReply{Error: fmt.Sprintf("init could not serve the container's files: %v", err)})
					conn.Write(append(line, '\n'))
					return
				}
				if code := guestproc.ExitCode(<-done); code != 0 {
					debugf("root server: a request's process exited with %d", code)
				}
			}()
		}
	}()
}

// rootHelper serves one request, on its standard input.
func rootHelper() error {
	unix.SetNonblock(0, false)
	conn := os.NewFile(0, "host")
	data, err := os.ReadFile("/" + guestspec.SpecFile)
	if err != nil {
		return err
	}
	var spec guestspec.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return err
	}
	// Opened before the container's root is this process's.
	plain, perr := os.OpenRoot(plainDir)
	if perr == nil {
		if _, err := plain.Lstat("etc"); err != nil {
			perr = errors.New("init could not mount the container's root by itself")
		}
	}
	base, err := os.OpenRoot(baseDir)
	if err != nil {
		return err
	}
	if fi, err := base.Stat("etc"); err != nil || !fi.IsDir() {
		base = nil // not mounted: the server says so
	}
	s := &guestfiles.Server{Spec: &spec, Root: func() (*os.Root, func(), error) { return plain, func() {}, perr }, Base: base}
	for p := range etcFiles(&spec) {
		if p, err := belowRoot(p); err == nil {
			s.Skip = append(s.Skip, p)
		}
	}
	if err := json.Unmarshal([]byte(os.Args[2]), &s.Hidden); err != nil {
		return err
	}
	for _, m := range spec.Mounts {
		if m.Kind == guestspec.MountAnon {
			if p, err := belowRoot(m.Target); err == nil {
				s.Anon = append(s.Anon, p)
			}
		}
	}
	if err := unix.Chroot(root); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	if s.User, err = guestproc.ResolveUser("/", &spec); err != nil {
		return err
	}
	return s.Serve(conn)
}

// belowRoot is where path p of the container is, below its root.
func belowRoot(p string) (string, error) {
	host, err := inRoot(p)
	return strings.TrimPrefix(strings.TrimPrefix(host, root), "/"), err
}

// serveRoot serves the files of a stopped container until the host has had
// what it wants.
func serveRoot(spec *guestspec.Spec, devs map[string]string, ctl *controller) error {
	if _, err := mountRoot(spec, devs); err != nil {
		return err
	}
	if err := writeEtc(spec); err != nil {
		return err
	}
	startRootServer(devs[guestspec.BaseSerial])
	debugf("serving the container's root")
	ctl.send(guestspec.Event{Ready: true})
	<-ctl.shutdown
	debugf("shutting down")
	return nil
}
