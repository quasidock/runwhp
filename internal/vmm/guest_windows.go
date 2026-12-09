//go:build windows

package vmm

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/quasidock/runwhp/internal/boot"
	"github.com/quasidock/runwhp/internal/boottrace"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/storefile"
)

// guestBoot is what every guest boots from, a container's or one runwhp
// boots for itself: a kernel, and an initramfs of init, its spec and any
// modules.
type guestBoot struct {
	kernel  *boot.Kernel
	init    []byte
	modules []boot.File
	// base is the initramfs but for the spec: init, its directories and
	// the modules, made as the guest is made ready.
	base []byte
	// own is whether the kernel is runwhp's own, from the store.
	own bool
	// plug is how the guest boots if it grows.
	plug hotplug
}

// openKernel reads the bzImage at path, runwhp's own kernel from the store
// if own. The guest boots runwhp's own without its decompressor: the vmlinux
// the bzImage decompresses to is kept beside it, made the first time, and
// read straight into guest memory as the kernel is placed. Until then the
// file stays open: the caller calls done once it is.
func openKernel(path string, own bool) (k *boot.Kernel, done func(), err error) {
	defer boottrace.Span("open kernel")()
	done = func() {}
	vmlinuxPath := filepath.Join(filepath.Dir(path), "vmlinux")
	if own {
		if k, done, err := openVmlinux(path, vmlinuxPath); err == nil {
			return k, done, nil
		}
	}
	image, err := storefile.Read(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the kernel: %w", err)
	}
	if k, err = boot.ParseKernel(image); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if own {
		// Should this fail, the guest boots the bzImage as it is.
		if data, err := k.Decompress(); err == nil && k.UseVmlinuxBytes(data) == nil {
			storefile.Create(vmlinuxPath, data) // the next boot's
		}
	}
	return k, done, nil
}

// openVmlinux reads the setup of the bzImage at path, and the headers of
// the vmlinux kept beside it, if there is one. A vmlinux that is not what
// it should be is removed, to be made again.
func openVmlinux(path, vmlinuxPath string) (*boot.Kernel, func(), error) {
	f, err := storefile.Open(vmlinuxPath)
	if err != nil {
		return nil, nil, err
	}
	bz, err := storefile.Open(path)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	head := make([]byte, boot.SetupSize)
	n, err := io.ReadFull(bz, head)
	bz.Close()
	if err != nil && err != io.ErrUnexpectedEOF {
		f.Close()
		return nil, nil, err
	}
	k, err := boot.ParseSetup(head[:n])
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if err := k.UseVmlinux(f); err != nil {
		f.Close()
		os.Remove(vmlinuxPath)
		return nil, nil, err
	}
	return k, func() { f.Close() }, nil
}

// makeBase makes the initramfs's archive of init, its directories and the
// modules, which every boot of the guest shares.
func (g *guestBoot) makeBase() {
	files := []boot.File{
		{Name: "dev", Mode: boot.ModeDir | 0o755},
		{Name: "proc", Mode: boot.ModeDir | 0o755},
		{Name: "sys", Mode: boot.ModeDir | 0o755},
		{Name: "init", Mode: boot.ModeFile | 0o755, Data: g.init},
		{Name: "runwhp", Mode: boot.ModeDir | 0o755},
	}
	g.base = boot.CPIO(append(files, g.modules...))
	// The archive has its own copies; the files need not last as long as
	// the machine.
	g.init, g.modules = nil, nil
}

// initramfs is the guest's initramfs, which gives init spec: the base, and
// an archive of the spec after it, as Linux unpacks one after another.
func (g *guestBoot) initramfs(spec *guestspec.Spec) ([][]byte, error) {
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	parts := [][]byte{g.base, boot.CPIO([]boot.File{{Name: guestspec.SpecPath, Mode: boot.ModeFile | 0o644, Data: specJSON}})}
	// Once loaded, the guest's memory has it: the machine lets go of the
	// parts, and so does g.
	g.base = nil
	return parts, nil
}

// guestCmdline is the kernel's command line: quiet unless debug. With debug
// or a boot trace, RUNWHP_KERNEL_ARGS adds to it, initcall_debug say.
//
// Every driver of runwhp's own kernel probes asynchronously; of another
// kernel, only virtio's: WSL's 6.6 panics now and then when the serial
// port's two drivers probe it at once.
func guestCmdline(debug, own bool) string {
	line := baseCmdline + " driver_async_probe=" + virtioDrivers
	if own {
		line = baseCmdline + " driver_async_probe=*"
	}
	if debug {
		line += " loglevel=7"
	} else {
		line += " quiet loglevel=3"
	}
	if extra := os.Getenv("RUNWHP_KERNEL_ARGS"); extra != "" && (debug || boottrace.On) {
		line += " " + extra
	}
	return line
}
