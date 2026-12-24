package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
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

// plainDir is where the container's root is shown without what is mounted
// in it, once a request has come.
const plainDir = "/x"

// startRootServer serves the container's files on guestspec.RootPort, or
// logs why it cannot.
func startRootServer() {
	accept, err := listen(guestspec.RootPort)
	if err != nil {
		logf("runwhp cp and export are not available: %v", err)
		return
	}
	plain := sync.OnceFunc(func() {
		err := loadModule(guestspec.NullModule)
		if err == nil {
			err = mountAt("nullfs", "", plainDir, mntReadOnly, text("target", root))
		}
		if err != nil {
			logf("runwhp export is not available: %v", err)
		}
	})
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
					return syscall.ForkExec("/init", []string{"init", rootHelperArg, "-"}, &syscall.ProcAttr{Files: []uintptr{conn.Fd(), 1, 2}})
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
	if err := unix.Chroot(root); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	user, err := guestproc.ResolveUser("/", &spec)
	if err != nil {
		return err
	}
	s := &guestfiles.Server{Spec: &spec, User: user, Root: func() (*os.Root, func(), error) { return plain, func() {}, perr }}
	return s.Serve(conn)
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
	startRootServer()
	debugf("serving the container's root")
	ctl.send(guestspec.Event{Ready: true})
	<-ctl.shutdown
	debugf("shutting down")
	return nil
}
