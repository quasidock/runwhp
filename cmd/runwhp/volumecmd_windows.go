//go:build windows

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerfmt"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/volume"
)

const volumeUsage = `Usage:
  runwhp volume create [--opt size=SIZE] [--opt shared=true] [--label K=V]... [NAME]
                                                  make a volume (default size 64g, a limit, not what it takes),
                                                  shared from the start with shared=true
  runwhp volume ls [-q] [-f FILTER]... [--format FORMAT]
                                                  list volumes, or those that match name, label,
                                                  driver or dangling (true: no container uses it)
  runwhp volume inspect [-f FORMAT] NAME...       describe volumes as JSON, with runwhp's own
                                                  fields in Status
  runwhp volume rm NAME...                        remove volumes and everything in them
  runwhp volume prune [-a] [-f] [--filter F]...   remove anonymous volumes no container uses;
                                                  with -a, named ones too; F as Docker's:
                                                  label=K[=V], label!=K[=V]

A volume is an ext4 file system in a sparse file in the store's volumes
directory. Mount one with run -v NAME:PATH. A container alone on a volume
has its disk; once two containers need it at once, it is shared from then
on, served to each by a guest of its own.

ls and inspect print as Docker's: --format table, json or a Go template,
with Docker's fields and functions. inspect's Status gives the volume's
size limit (Size), what it takes on disk (OnDisk), whether a container
holds it (InUse), whether it is shared (Shared), and the containers its
server serves (Containers).
`

// cmdVolume runs runwhp volume. It returns 1 when a command fails and 2 for
// a usage error, as pull does.
func cmdVolume(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, volumeUsage)
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	store := volume.Open(root)
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("volume "+sub, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), volumeUsage) }
	switch sub {
	case "create":
		var opts, labelArgs listFlag
		fs.Var(&opts, "opt", "")
		fs.Var(&opts, "o", "")
		fs.Var(&labelArgs, "label", "")
		if parseFlags(fs, args) != nil || fs.NArg() > 1 {
			return 2
		}
		size := int64(defaultDiskSize)
		var shared bool
		for _, o := range opts {
			k, v, _ := strings.Cut(o, "=")
			switch k {
			case "size":
				if size, err = parseDiskSize(v); err != nil {
					errorf("volume create: %v", err)
					return 2
				}
			case "shared":
				if shared, err = parseShared(v); err != nil {
					errorf("volume create: %v", err)
					return 2
				}
			default:
				errorf("volume create: option %q is not supported; runwhp knows size=SIZE and shared=true", o)
				return 2
			}
		}
		labels, err := parseLabels(labelArgs, nil)
		if err != nil {
			errorf("volume create: %v", err)
			return 2
		}
		name := fs.Arg(0)
		if name == "" {
			name, labels = volume.NewName(), volume.AnonymousLabels(labels)
		}
		v, err := store.CreateOpts(name, volume.Options{Size: size, Labels: labels, Shared: shared})
		if err != nil {
			errorf("%v", err)
			return 1
		}
		fmt.Fprintln(stdout, v.Name)
	case "ls", "list":
		var quiet bool
		var format string
		var filterArgs listFlag
		fs.BoolVar(&quiet, "q", false, "")
		fs.BoolVar(&quiet, "quiet", false, "")
		fs.StringVar(&format, "format", "", "")
		fs.Var(&filterArgs, "f", "")
		fs.Var(&filterArgs, "filter", "")
		if parseFlags(fs, args) != nil || fs.NArg() > 0 {
			return 2
		}
		f, err := parseFilters(filterArgs, "name", "label", "driver", "dangling")
		if err != nil {
			errorf("%v", err)
			return 2
		}
		all, err := store.List()
		if err != nil {
			errorf("%v", err)
			return 1
		}
		var rows []any
		for _, v := range all {
			if f.matchVolume(v, len(f["dangling"]) > 0 && volumeUsers(root, v.Name) != "") {
				rows = append(rows, &dockerfmt.VolumeContext{V: dockerVolume(v)})
			}
		}
		slices.SortFunc(rows, func(a, b any) int {
			return naturalCmp(a.(*dockerfmt.VolumeContext).V.Name, b.(*dockerfmt.VolumeContext).V.Name)
		})
		if quiet {
			format = "{{.Name}}"
		}
		if err := dockerfmt.Write(stdout, dockerfmt.Or(format, dockerfmt.VolumeTable), dockerfmt.VolumeHeader, rows); err != nil {
			errorf("%v", err)
			return 1
		}
	case "inspect":
		var format string
		fs.StringVar(&format, "f", "", "")
		fs.StringVar(&format, "format", "", "")
		if parseFlags(fs, args) != nil || fs.NArg() == 0 {
			fs.Usage()
			return 2
		}
		out := []any{}
		code := 0
		for _, name := range fs.Args() {
			v, err := store.Get(name)
			if err != nil {
				errorf("%v", err)
				code = 1
				continue
			}
			onDisk, _ := v.OnDisk()
			busy, _ := v.InUse()
			var served []string
			var holder string
			if v.ThroughServer() || busy {
				if st, err := v.ServerStatus(); err == nil {
					served, holder = st.Containers, st.Holder
				}
			}
			dv := dockerVolume(v)
			// runwhp's own, where Docker's drivers put theirs.
			dv.Status = map[string]any{"Size": v.Size, "OnDisk": onDisk, "InUse": busy, "Shared": v.Shared}
			if v.Served {
				dv.Status["Served"] = true
			}
			if holder != "" {
				// A running container that has the disk serves it.
				dv.Status["ServedBy"] = holder
			}
			if served != nil {
				dv.Status["Containers"] = served
			}
			out = append(out, dv)
		}
		if err := dockerfmt.WriteObjects(stdout, format, out); err != nil {
			errorf("%v", err)
			return 1
		}
		return code
	case "rm", "remove":
		if parseFlags(fs, args) != nil || fs.NArg() == 0 {
			fs.Usage()
			return 2
		}
		code := 0
		for _, name := range fs.Args() {
			if users := volumeUsers(root, name); users != "" {
				errorf("volume %s is in use by container %s; delete the container first", name, users)
				code = 1
				continue
			}
			if err := store.Remove(name); err != nil {
				errorf("%v", err)
				code = 1
				continue
			}
			fmt.Fprintln(stdout, name)
		}
		return code
	case "prune":
		var all, force bool
		var filterArgs listFlag
		fs.BoolVar(&all, "a", false, "")
		fs.BoolVar(&all, "all", false, "")
		fs.BoolVar(&force, "f", false, "")
		fs.BoolVar(&force, "force", false, "")
		fs.Var(&filterArgs, "filter", "")
		if parseFlags(fs, args) != nil || fs.NArg() > 0 {
			return 2
		}
		// As Docker's CLI does, -a is an all=true filter.
		m, err := cliFilters(filterArgs)
		if err == nil && all {
			m["all"] = append(m["all"], "true")
		}
		var f gc.Filter
		if err == nil {
			f, err = pruneFilters(m, kindVolumes, time.Now())
		}
		if err != nil {
			errorf("%v", err)
			return 1
		}
		all = len(m["all"]) > 0 && (m["all"][0] == "true" || m["all"][0] == "1")
		warning := "This will remove the anonymous volumes no container uses, and all the data in them."
		if all {
			warning = "This will remove every volume no container uses, and all the data in them."
		}
		if !force && !confirm(stdin, warning) {
			return 0
		}
		// A run makes the volumes it names before it records its
		// container, under the store's lock.
		release, err := exclusive(root)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		defer release()
		u, err := gc.Load(root)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		r := u.Apply(u.VolumePrune(all, f))
		printSection(stdout, "Deleted Volumes:", r.Volumes)
		fmt.Fprintf(stdout, "Total reclaimed space: %s\n", humanSize(r.Freed))
		if printReport(r) > 0 {
			return 1
		}
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, volumeUsage)
	default:
		fmt.Fprintf(os.Stderr, "runwhp: unknown volume command %q\n\n%s", sub, volumeUsage)
		return 2
	}
	return 0
}

// humanSize writes a byte count in binary units, as sizes are given:
// 64GiB, 416KiB, 12B.
func humanSize(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	var num string
	switch {
	case i == 0:
		return fmt.Sprintf("%dB", n)
	case f >= 100:
		num = fmt.Sprintf("%.0f", f)
	case f >= 10:
		num = fmt.Sprintf("%.1f", f)
	default:
		num = fmt.Sprintf("%.2f", f)
	}
	if strings.Contains(num, ".") {
		num = strings.TrimRight(strings.TrimRight(num, "0"), ".")
	}
	return num + units[i]
}

// volumeUsers names the containers, running or not, that mount the named
// volume, or is empty if none does.
func volumeUsers(root, name string) string {
	cs, err := container.Open(root).Referencing(name)
	if err != nil {
		return ""
	}
	var names []string
	for _, c := range cs {
		if c.Name != "" {
			names = append(names, c.Name)
		} else {
			names = append(names, c.Short())
		}
	}
	return strings.Join(names, ", ")
}
