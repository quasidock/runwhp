package dockerfmt

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/docker/go-units"
	dimage "github.com/moby/moby/api/types/image"
)

// ImageTable is images' table with --format table, -q's lack, --digests
// or --no-trunc, and ImageTableDigests its table with --digests.
const (
	ImageTable        = "table {{.Repository}}\t{{.Tag}}\t{{.ID}}\t{{if .CreatedSince }}{{.CreatedSince}}{{else}}N/A{{end}}\t{{.Size}}"
	ImageTableDigests = "table {{.Repository}}\t{{.Tag}}\t{{.Digest}}\t{{.ID}}\t{{if .CreatedSince }}{{.CreatedSince}}{{else}}N/A{{end}}\t{{.Size}}"
)

// ImageHeader titles an ImageContext's columns.
var ImageHeader = Header{
	"ID": "IMAGE ID", "Repository": "REPOSITORY", "Tag": "TAG", "Digest": "DIGEST",
	"CreatedSince": "CREATED", "CreatedAt": "CREATED AT", "Size": "SIZE",
	"Containers": "CONTAINERS", "SharedSize": "SHARED SIZE", "UniqueSize": "UNIQUE SIZE",
	"Pulled": "PULLED", "Complete": "COMPLETE",
}

// ImageContext is one row of images: an image under one of its names.
type ImageContext struct {
	I                 dimage.Summary
	Repo, TagName, Dg string
	Trunc             bool
	Now               time.Time
	// PulledAt and Whole are runwhp's: when the name was pulled, and
	// whether every layer is in the store.
	PulledAt time.Time
	Whole    bool
}

func (c *ImageContext) MarshalJSON() ([]byte, error) {
	return MarshalJSON(c, "Pulled", "Complete")
}

func (c *ImageContext) ID() string {
	if c.Trunc {
		return TruncateID(c.I.ID)
	}
	return c.I.ID
}

func (c *ImageContext) Repository() string { return c.Repo }
func (c *ImageContext) Tag() string        { return c.TagName }
func (c *ImageContext) Digest() string     { return c.Dg }

func (c *ImageContext) CreatedSince() string {
	if c.I.Created == 0 {
		return ""
	}
	return units.HumanDuration(cmp.Or(c.Now, time.Now()).UTC().Sub(time.Unix(c.I.Created, 0))) + " ago"
}

func (c *ImageContext) CreatedAt() string { return time.Unix(c.I.Created, 0).String() }

func (c *ImageContext) Size() string { return units.HumanSizeWithPrecision(float64(c.I.Size), 3) }

func (c *ImageContext) Containers() string {
	if c.I.Containers == -1 {
		return "N/A"
	}
	return strconv.FormatInt(c.I.Containers, 10)
}

func (c *ImageContext) SharedSize() string {
	if c.I.SharedSize == -1 {
		return "N/A"
	}
	return units.HumanSize(float64(c.I.SharedSize))
}

func (c *ImageContext) UniqueSize() string {
	if c.I.Size == -1 || c.I.SharedSize == -1 {
		return "N/A"
	}
	return units.HumanSize(float64(c.I.Size - c.I.SharedSize))
}

// Pulled is when the name was pulled, made or loaded: runwhp's.
func (c *ImageContext) Pulled() string {
	if c.PulledAt.IsZero() {
		return ""
	}
	return c.PulledAt.Local().String()
}

// Complete is whether every layer of the image is in the store: runwhp's.
func (c *ImageContext) Complete() bool { return c.Whole }

// ImageRows are the rows images lists of an image: one for each name, as
// Docker's are, and with digests for each name's digests if digests.
func ImageRows(s dimage.Summary, digests bool) []ImageContext {
	if len(s.RepoTags) == 0 && len(s.RepoDigests) == 0 {
		return []ImageContext{{I: s, Repo: "<none>", TagName: "<none>", Dg: "<none>"}}
	}
	tags := map[string][]string{}
	var repos []string
	for _, r := range s.RepoTags {
		ref, err := reference.ParseNormalizedNamed(r)
		if err != nil {
			continue
		}
		if nt, ok := ref.(reference.NamedTagged); ok {
			name := reference.FamiliarName(ref)
			if _, seen := tags[name]; !seen {
				repos = append(repos, name)
			}
			tags[name] = append(tags[name], nt.Tag())
		}
	}
	dgs := map[string][]string{}
	var digestRepos []string
	for _, r := range s.RepoDigests {
		ref, err := reference.ParseNormalizedNamed(r)
		if err != nil {
			continue
		}
		if c, ok := ref.(reference.Canonical); ok {
			name := reference.FamiliarName(ref)
			if _, seen := dgs[name]; !seen {
				digestRepos = append(digestRepos, name)
			}
			dgs[name] = append(dgs[name], c.Digest().String())
		}
	}
	var rows []ImageContext
	for _, repo := range repos {
		ds := dgs[repo]
		delete(dgs, repo)
		if !digests {
			ds = nil
		}
		for _, tag := range tags[repo] {
			if len(ds) == 0 {
				rows = append(rows, ImageContext{I: s, Repo: repo, TagName: tag, Dg: "<none>"})
				continue
			}
			for _, d := range ds {
				rows = append(rows, ImageContext{I: s, Repo: repo, TagName: tag, Dg: d})
			}
		}
	}
	for _, repo := range digestRepos {
		ds, ok := dgs[repo]
		if !ok {
			continue
		}
		if digests {
			for _, d := range ds {
				rows = append(rows, ImageContext{I: s, Repo: repo, TagName: "<none>", Dg: d})
			}
		} else {
			rows = append(rows, ImageContext{I: s, Repo: repo, TagName: "<none>"})
		}
	}
	return rows
}

// WriteImageTree prints images as Docker 29's images does by default, to
// a pipe: a row for each name, sorted, with its ID, disk usage, content
// size and U if a container uses it. runwhp keeps no content size beyond
// the layers' own, as Docker's classic store does not: 0B.
func WriteImageTree(w io.Writer, images []dimage.Summary) error {
	type row struct {
		name  string
		s     dimage.Summary
		inUse bool
	}
	var rows []row
	for _, s := range images {
		tags := slices.Sorted(slices.Values(s.RepoTags))
		if len(tags) == 0 {
			rows = append(rows, row{s: s, inUse: s.Containers > 0})
		}
		for _, t := range tags {
			rows = append(rows, row{name: t, s: s, inUse: s.Containers > 0})
		}
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		if (a.name == "") != (b.name == "") {
			if b.name == "" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	inUse := slices.ContainsFunc(rows, func(r row) bool { return r.inUse })
	extraWidth := len("Extra")
	nameWidth := len("Image")
	for _, r := range rows {
		nameWidth = max(nameWidth, len(cmp.Or(r.name, "<untagged>")))
	}
	pad := func(s string, width int, right bool) string {
		if fill := width - len([]rune(s)); fill > 0 {
			if right {
				return strings.Repeat(" ", fill) + s
			}
			return s + strings.Repeat(" ", fill)
		}
		return s
	}
	var b strings.Builder
	b.WriteString(pad("IMAGE", nameWidth, false) + "   " + pad("ID", 12, false) + "   " + pad("DISK USAGE", 10, true) + "   " +
		pad("CONTENT SIZE", 12, true) + "   " + pad("EXTRA", extraWidth, false) + "\n")
	for _, r := range rows {
		extra := ""
		if inUse {
			extra = " "
			if r.inUse {
				extra = "U"
			}
		}
		fmt.Fprintf(&b, "%s   %s   %s   %s   %s\n", pad(cmp.Or(r.name, "<untagged>"), nameWidth, false), pad(TruncateID(r.s.ID), 12, false),
			pad(units.HumanSizeWithPrecision(float64(r.s.Size), 3), 10, true), pad("0B", 12, true), pad(extra, extraWidth, false))
	}
	_, err := io.WriteString(w, b.String())
	return err
}
