//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/bsdroot"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/vmm"
)

// The root of a FreeBSD image is made by a guest, and a process runs one
// guest at a time, the Engine API's server none: so a container made in the
// background, which may be one of several a compose makes at once, has a
// runwhp __freebsd-base of its own make it.

// freebsdBaseJob is what runwhp __freebsd-base reads from its input.
type freebsdBaseJob struct {
	Root   string       `json:"root"`
	Layers []string     `json:"layers"`
	Policy image.Policy `json:"policy"`
	Debug  bool         `json:"debug,omitempty"`
}

// makeFreeBSDBase makes the root of the image with layers, unless the store
// at root has it. progress, if not nil, takes what is said meanwhile.
func makeFreeBSDBase(ctx context.Context, root string, layers []string, policy image.Policy, debug bool, progress io.Writer) error {
	path, _ := bsdroot.Path(root, layers)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if root, err = filepath.Abs(root); err != nil {
		return err
	}
	job, _ := json.Marshal(freebsdBaseJob{Root: root, Layers: layers, Policy: policy, Debug: debug})
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(exe), "runwhp.exe"), "__freebsd-base")
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(job)
	var failure bytes.Buffer
	cmd.Stdout = &failure
	cmd.Stderr = progress
	// The caller may have no console; without this, Windows would make one.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if msg := strings.TrimSpace(failure.String()); err != nil && msg != "" {
		return errors.New(msg)
	}
	if err != nil {
		return fmt.Errorf("preparing the image's FreeBSD root: %w", err)
	}
	return nil
}

func cmdFreeBSDBase() int {
	var job freebsdBaseJob
	if err := json.NewDecoder(os.Stdin).Decode(&job); err != nil {
		fmt.Println(err)
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	if _, err := vmm.EnsureFreeBSDBase(ctx, job.Root, job.Layers, job.Policy, job.Debug, os.Stderr); err != nil {
		fmt.Println(err)
		return 1
	}
	return 0
}
