package volume

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Kinds of volume, by the type option of Docker's local driver.
const (
	// KindDisk is runwhp's own: a disk image in the store. It has no type.
	KindDisk = ""
	// KindUFS is type=ufs: a disk image in the store too, but with FreeBSD's
	// file system, for FreeBSD containers. The guest of the first container
	// that uses it makes the file system.
	KindUFS = "ufs"
	// KindBind is type=none,o=bind,device=PATH: the host folder PATH.
	KindBind = "bind"
	// KindTmpfs is type=tmpfs,device=tmpfs: memory, which a guest of the
	// volume's own holds for as long as a container uses it.
	KindTmpfs = "tmpfs"
)

// KindOf is the kind of the volume made with the driver options opts.
func KindOf(opts map[string]string) string {
	switch opts["type"] {
	case "":
		return KindDisk
	case "tmpfs":
		return KindTmpfs
	case "ufs":
		return KindUFS
	default:
		return KindBind
	}
}

// CheckDriverOptions checks the options of Docker's local driver a volume
// is made with: type, o and device, as Docker checks them at create, with
// its words. Docker checks the device only at mount: so does runwhp. Of
// the types, runwhp takes none (with o=bind) and tmpfs, and ufs, which is
// its own.
func CheckDriverOptions(opts map[string]string) error {
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		switch k {
		case "type", "o", "device":
		case "size":
			return errors.New("quota size requested but no quota support")
		default:
			return fmt.Errorf("invalid option: %q", k)
		}
	}
	if len(opts) == 0 {
		return nil
	}
	t, ok := opts["type"]
	if !ok {
		return errors.New(`missing required option: "type"`)
	}
	switch t {
	case "none":
	case KindUFS:
		for _, k := range keys {
			if k != "type" {
				return fmt.Errorf("invalid option: %q: a volume of type ufs is a disk in the store", k)
			}
		}
	case "tmpfs":
		if _, ok := opts["device"]; !ok {
			return errors.New(`missing required option: "device"`)
		}
	default:
		return fmt.Errorf("type=%s is not supported: runwhp's local volumes take type=none with o=bind and device=PATH, a host folder, type=tmpfs, and type=ufs, a disk for FreeBSD containers", t)
	}
	return nil
}

// BindSource is the host folder a bind-backed volume made with opts is,
// and whether it is read-only: what Docker finds as it mounts it, and the
// words it fails with, but for the paths, which are the host's.
func BindSource(name string, opts map[string]string) (string, bool, error) {
	device := opts["device"]
	fail := func(why string) (string, bool, error) {
		return "", false, fmt.Errorf("error while mounting volume '%s': failed to mount local volume: mount %s: %s", name, device, why)
	}
	bind, ro := false, false
	for _, o := range strings.Split(opts["o"], ",") {
		switch o {
		case "bind", "rbind":
			bind = true
		case "ro":
			ro = true
		case "rw", "", "private", "rprivate":
		default:
			return fail(fmt.Sprintf("option %s is not supported: runwhp takes bind, rbind, ro and rw", o))
		}
	}
	switch {
	case !bind:
		return fail("only o=bind is supported: a volume of type none is a host folder")
	case device == "" || !filepath.IsAbs(device):
		// As Docker, which does not resolve a relative path either.
		return fail("no such file or directory")
	}
	st, err := os.Stat(device)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fail("no such file or directory")
	case err != nil:
		return fail(err.Error())
	case !st.IsDir():
		return fail("not a directory")
	}
	return filepath.Clean(device), ro, nil
}
