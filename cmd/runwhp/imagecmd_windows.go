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

	dimage "github.com/moby/moby/api/types/image"

	"github.com/quasidock/runwhp/internal/dockerfmt"
	"github.com/quasidock/runwhp/internal/gc"
	"github.com/quasidock/runwhp/internal/image"
)

const imageUsage = `Usage:
  runwhp image ls [-a] [-q] [--digests] [--no-trunc] [-f FILTER]... [--format FORMAT] [REPOSITORY[:TAG]]
                                                                            list images (also: runwhp images)
  runwhp image inspect [-f FORMAT] IMAGE...                                 describe images as JSON, as Docker's
  runwhp image rm [-f] IMAGE...                                             remove images (also: runwhp rmi)
  runwhp image prune [-a] [-f] [--filter F]...                              remove dangling images, or with -a unused ones; F as Docker's:
                                                                            until=TIME, label=K[=V], label!=K[=V]
  runwhp image tag SOURCE TARGET                                            name an image anew (also: runwhp tag)
  runwhp image history [-H=false] [--no-trunc] [-q] [--format table|json] IMAGE   show how an image was built (also: runwhp history)
  runwhp image load [-i FILE] [-q]                                           load images from an archive (also: runwhp load)
  runwhp image import [-c CHANGE]... [-m MESSAGE] FILE|- [REPOSITORY[:TAG]]   make an image from a root file system tar (also: runwhp import)
  runwhp image save [-o FILE] IMAGE...                                       write images to an archive docker load takes (also: runwhp save)
  runwhp image build [flags] PATH|-                                         build an image from a Dockerfile (also: runwhp build)
  runwhp image push [-a] [-q] NAME[:TAG]                                    push an image to its registry (also: runwhp push)
  runwhp image pull [--platform P] NAME[:TAG]                               pull an image into the local store (also: runwhp pull)

images prints as Docker's does: by default a row for each name, with its
disk use and U for one a container uses; with --format table, -q,
--digests or --no-trunc, Docker's older table. --format json prints each
row as a JSON object, and any other format is a Go template, as Docker's:
table TEMPLATE prints a table, and runwhp adds the fields .Pulled, when the
name was pulled, and .Complete, whether every layer is in the store. -f
takes Docker's filters: reference, dangling, label, before, since and
until. Untagged images are listed with -a, or -f dangling=true.

An image is named by its reference, as pulled, or by its ID or a unique
prefix of it. Its layers are shared with other images and with containers
made from it, and go once nothing lists them: a container keeps the layers
it was made from, even once its image is removed or pulled again.
`

// cmdImage runs runwhp image. It returns 1 when a command fails and 2 for
// a usage error, as volume does.
func cmdImage(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, imageUsage)
		return 2
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "ls", "list":
		return cmdImages(args, stdout)
	case "rm", "remove":
		return cmdRmi(args, stdout)
	case "inspect":
		return cmdImageInspect(args, stdout)
	case "tag":
		return cmdTag(args)
	case "history":
		return cmdHistory(args, stdout)
	case "load":
		return cmdLoad(args, stdin, stdout)
	case "import":
		return cmdImport(args, stdin, stdout)
	case "save":
		return cmdSave(args, stdout)
	case "build":
		return cmdBuild(args, stdin, stdout, os.Stderr)
	case "pull":
		return cmdPull(args)
	case "push":
		return cmdPush(args, stdout)
	case "prune":
		return cmdImagePrune(args, stdin, stdout)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, imageUsage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "runwhp: unknown image command %q\n\n%s", sub, imageUsage)
	return 2
}

func imageFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), imageUsage) }
	return fs
}

// loadStore reads what the store holds, reporting a failure.
func loadStore() (string, *gc.Usage, bool) {
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return "", nil, false
	}
	u, err := gc.Load(root)
	if err != nil {
		errorf("%v", err)
		return "", nil, false
	}
	return root, u, true
}

// shortID is an image ID as Docker lists it: its first 12 hex digits.
func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

func cmdImages(args []string, stdout io.Writer) int {
	fs := imageFlags("images")
	var quiet, digests, noTrunc, all bool
	var format string
	var filterArgs listFlag
	fs.BoolVar(&quiet, "q", false, "")
	fs.BoolVar(&quiet, "quiet", false, "")
	fs.BoolVar(&all, "a", false, "")
	fs.BoolVar(&all, "all", false, "")
	fs.BoolVar(&digests, "digests", false, "")
	fs.BoolVar(&noTrunc, "no-trunc", false, "")
	fs.StringVar(&format, "format", "", "")
	fs.Var(&filterArgs, "f", "")
	fs.Var(&filterArgs, "filter", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 1 {
		return 2
	}
	m, err := parseFilters(filterArgs, "reference", "dangling", "label", "before", "since", "until")
	if err != nil {
		errorf("%v", err)
		return 1
	}
	if fs.NArg() == 1 {
		m["reference"] = append(m["reference"], fs.Arg(0))
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	listed, err := listImages(root, m, true)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	// Untagged images only with -a or a dangling filter but false, as
	// Docker's.
	if d, ok := m["dangling"]; !all && (!ok || slices.Contains(d, "false")) {
		listed = slices.DeleteFunc(listed, func(l listedImage) bool { return len(l.RepoTags) == 0 })
	}
	if format == "" && !quiet && !noTrunc && !digests {
		var sums []dimage.Summary
		for _, l := range listed {
			sums = append(sums, l.Summary)
		}
		if err := dockerfmt.WriteImageTree(stdout, sums); err != nil {
			errorf("%v", err)
			return 1
		}
		return 0
	}
	switch {
	case quiet:
		format = "{{.ID}}"
	case format == "" || format == "table":
		format = dockerfmt.ImageTable
		if digests {
			format = dockerfmt.ImageTableDigests
		}
	case dockerfmt.IsTable(format) && digests && !strings.Contains(format, "{{.Digest}}"):
		format += "\t{{.Digest}}"
	}
	withDigests := digests || strings.Contains(format, "{{.Digest}}")
	var rows []any
	now := time.Now()
	for _, l := range listed {
		for _, r := range dockerfmt.ImageRows(l.Summary, withDigests) {
			r.Trunc, r.Now, r.Whole = !noTrunc, now, true
			for _, img := range l.group.imgs {
				r.Whole = r.Whole && img.Complete
				if image.Familiar(img.Ref) == r.Repo+":"+r.TagName {
					r.PulledAt = img.Pulled
				}
			}
			rows = append(rows, &r)
		}
	}
	if err := dockerfmt.Write(stdout, format, dockerfmt.ImageHeader, rows); err != nil {
		errorf("%v", err)
		return 1
	}
	return 0
}

func cmdRmi(args []string, stdout io.Writer) int {
	fs := imageFlags("rmi")
	var force bool
	fs.BoolVar(&force, "f", false, "")
	fs.BoolVar(&force, "force", false, "")
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	release, err := exclusive(root)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer release()
	_, u, ok := loadStore()
	if !ok {
		return 1
	}
	p, errs := u.RemoveImages(fs.Args(), force)
	r := u.Apply(p)
	for _, ref := range r.Untagged {
		fmt.Fprintf(stdout, "Untagged: %s\n", ref)
	}
	for _, d := range r.Deleted {
		fmt.Fprintf(stdout, "Deleted: %s\n", d)
	}
	for _, err := range errs {
		errorf("%v", err)
	}
	if printReport(r) > 0 || len(errs) > 0 {
		return 1
	}
	return 0
}

func cmdImageInspect(args []string, stdout io.Writer) int {
	fs := imageFlags("image inspect")
	var format string
	fs.StringVar(&format, "f", "", "")
	fs.StringVar(&format, "format", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	root, u, ok := loadStore()
	if !ok {
		return 1
	}
	out := []any{}
	code := 0
	for _, arg := range fs.Args() {
		found, err := findImageRecords(root, arg)
		if err == nil {
			var resp dimage.InspectResponse
			if resp, err = imageInspect(root, found[0], u); err == nil {
				out = append(out, resp)
				continue
			}
		}
		errorf("%v", err)
		code = 1
	}
	if err := dockerfmt.WriteObjects(stdout, format, out); err != nil {
		errorf("%v", err)
		return 1
	}
	return code
}

func cmdImagePrune(args []string, stdin io.Reader, stdout io.Writer) int {
	fs := imageFlags("image prune")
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
	// As Docker's CLI does, -a is a dangling=false filter.
	m, err := cliFilters(filterArgs)
	if err == nil && all {
		m["dangling"] = append(m["dangling"], "false")
	}
	var f gc.Filter
	if err == nil {
		f, err = pruneFilters(m, kindImages, time.Now())
	}
	if err == nil {
		all, err = danglingFilter(m["dangling"])
	}
	if err != nil {
		errorf("%v", err)
		return 1
	}
	warning := "This will remove all dangling images: layers no image or container lists, and images whose layers are gone."
	if all {
		warning = "This will remove all images without at least one container associated to them."
	}
	if !force && !confirm(stdin, warning) {
		return 0
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	release, err := exclusive(root)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	defer release()
	_, u, ok := loadStore()
	if !ok {
		return 1
	}
	r := u.Apply(u.ImagePrune(all, f))
	printSection(stdout, "Deleted Images:", imageLines(r))
	fmt.Fprintf(stdout, "Total reclaimed space: %s\n", humanSize(r.Freed))
	if printReport(r) > 0 {
		return 1
	}
	return 0
}

// imageLines are a prune's removed images and layers, as docker's prunes
// list them.
func imageLines(r *gc.Report) []string {
	var out []string
	for _, ref := range r.Untagged {
		out = append(out, "untagged: "+ref)
	}
	for _, d := range r.Deleted {
		out = append(out, "deleted: "+d)
	}
	return out
}
