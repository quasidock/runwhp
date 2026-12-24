package gc

import (
	"cmp"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/bsdroot"
	"github.com/quasidock/runwhp/internal/buildcache"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/layer"
	"github.com/quasidock/runwhp/internal/volume"
)

// Plan is what a removal will remove.
type Plan struct {
	Records      []*image.Record
	Layers       []*Layer
	Kernels      []*Kernel
	Volumes      []*Volume
	Cache        []*CacheEntry
	CacheVolumes []*Volume
	Bases        []*image.Record
}

// Report is what a removal removed.
type Report struct {
	Untagged []string // the references of the records removed, as Docker shows them
	Deleted  []string // the diffIDs of the layers removed
	Kernels  []string // the digests of the kernels and emulators removed
	Volumes  []string // the names of the volumes removed
	Cache    []string // the keys of the build cache entries removed
	Freed    int64    // bytes
	// InUse are layers and volumes a guest had open, which were left.
	InUse  []string
	Errors []error
}

// Dangling plans the removal of what no image or container can use:
// layers nothing lists, which is what an image pulled again leaves, and
// records that cannot be read or have lost layers, which Get treats as
// absent, and untagged images no container uses: those loaded or imported
// without a reference, as Docker's image prune removes them.
func (u *Usage) Dangling() *Plan { return u.ImagePrune(false, Filter{}) }

// Unused plans the removal of every image no container uses, and of every
// layer that leaves unlisted, besides what Dangling removes.
func (u *Usage) Unused() *Plan { return u.ImagePrune(true, Filter{}) }

// ImagePrune plans what Dangling removes, or with all what Unused does,
// of the images f passes: by when they were made, as their configuration
// says, and by their configuration's labels. Records that cannot be read
// have neither, and go only when f is empty; so do layers nothing lists:
// with a filter, only the layers of the images that go can go, as Docker
// frees nothing else.
func (u *Usage) ImagePrune(all bool, f Filter) *Plan {
	p := &Plan{}
	if f.Empty() {
		p.Records = append(p.Records, u.Junk...)
	}
	for _, img := range u.Images {
		unused := len(img.Containers) == 0 && (all || image.Untagged(img.Ref))
		if !img.Complete || unused {
			if f.Empty() || f.Match(img.Created(), imageLabels(img.Record)) {
				p.Records = append(p.Records, img.Record)
			}
		}
	}
	var only map[string]bool
	if !f.Empty() {
		only = layersOf(p.Records)
	}
	p.Layers = u.unrooted(p.Records, only)
	return p
}

// layersOf is the set of the layers recs list.
func layersOf(recs []*image.Record) map[string]bool {
	only := map[string]bool{}
	for _, rec := range recs {
		layers, _ := rec.Layers()
		for _, d := range layers {
			only[d] = true
		}
	}
	return only
}

// imageLabels are the labels of rec's image configuration.
func imageLabels(rec *image.Record) map[string]string {
	if cf, err := rec.ConfigFile(); err == nil {
		return cf.Config.Labels
	}
	return nil
}

// Unlisted plans the removal of the layers of diffIDs that nothing lists
// any more: what an image replaced under its name leaves, once no
// container uses it, unless the build cache keeps it.
func (u *Usage) Unlisted(diffIDs []string) *Plan {
	only := map[string]bool{}
	for _, d := range diffIDs {
		only[d] = true
	}
	return &Plan{Layers: u.unrooted(nil, only)}
}

// RemoveImages plans the removal of the images args name, by reference or
// by ID, as docker rmi removes them, and of their layers that nothing else
// lists. Without force, it refuses an image a container was made from, and
// an ID that several references name; with it, the record goes, and a
// container's configuration still keeps the layers it lists. It returns an
// error for each argument it refuses.
func (u *Usage) RemoveImages(args []string, force bool) (*Plan, []error) {
	p := &Plan{}
	var errs []error
	seen := map[string]bool{}
	for _, arg := range args {
		found, err := u.images.Find(arg)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(found) > 1 && !force {
			var refs []string
			for _, r := range found {
				refs = append(refs, image.Familiar(r.Ref))
			}
			errs = append(errs, container.Refuse(ErrConflict, "image %s is referenced by %s: remove them by name, or with -f", arg, strings.Join(refs, ", ")))
			continue
		}
		var refused error
		for _, r := range found {
			if img := u.image(r.Path); img != nil && len(img.Containers) > 0 && !force {
				refused = container.Refuse(ErrConflict, "image %s is used by container %s: delete it first, or remove the image with -f", image.Familiar(r.Ref), describe(img.Containers))
				break
			}
		}
		if refused != nil {
			errs = append(errs, refused)
			continue
		}
		for _, r := range found {
			if !seen[strings.ToLower(r.Path)] {
				seen[strings.ToLower(r.Path)] = true
				p.Records = append(p.Records, r)
			}
		}
	}
	// Only these images' layers go, not every layer nothing lists: an
	// image prune removes those.
	only := map[string]bool{}
	for _, r := range p.Records {
		if r.Image != nil {
			layers, _ := r.Layers()
			for _, d := range layers {
				only[d] = true
			}
		}
	}
	p.Layers = u.unrooted(p.Records, only)
	return p, errs
}

// OldKernels plans the removal of kernels this runwhp does not boot and no
// container was given, and of emulators this runwhp does not fetch and no
// container runs with.
func (u *Usage) OldKernels() *Plan {
	p := &Plan{}
	for _, k := range u.Kernels {
		if !k.Kept {
			p.Kernels = append(p.Kernels, k)
		}
	}
	return p
}

// UnusedVolumes plans the removal of the anonymous volumes no container
// mounts, running or not; with all, of every volume none mounts.
func (u *Usage) UnusedVolumes(all bool) *Plan { return u.VolumePrune(all, Filter{}) }

// VolumePrune is UnusedVolumes, of the volumes whose labels f passes. Docker's
// volume prune takes no until, nor does this: f.Until is not looked at.
func (u *Usage) VolumePrune(all bool, f Filter) *Plan {
	f.Until = time.Time{}
	p := &Plan{}
	for _, v := range u.Volumes {
		if len(v.Users) == 0 && (all || volume.Anonymous(v.Labels)) && f.Match(time.Time{}, v.Labels) {
			p.Volumes = append(p.Volumes, v)
		}
	}
	return p
}

// BuildCache plans the removal of the build cache: with all, every entry,
// cache mount and base record, as docker builder prune -a; without, the
// entries whose layer no image or container uses. Their layers that
// nothing else lists go with them.
func (u *Usage) BuildCache(all bool) *Plan { return u.CachePrune(all, Filter{}, CacheSpace{}) }

// CacheSpace are a build cache prune's limits, as BuildKit's: the entries
// to go go least recently used first, only until the cache takes no more
// than MaxUsed, if it is set, and the disk has MinFree free, if it is set,
// Free being free now; and never below Reserved. Reserved alone is Docker's
// keep-storage: the cache is pruned down to it. With none set, every entry
// the filters pass goes.
type CacheSpace struct {
	Reserved, MaxUsed, MinFree int64
	Free                       int64
}

func (s CacheSpace) none() bool { return s.Reserved == 0 && s.MaxUsed == 0 && s.MinFree == 0 }

// CachePrune is BuildCache, of the entries f passes, as limited by space.
// An entry was made when a build last used it; it has no labels, so a
// label filter passes none and a label! filter all. With a filter or a
// limit, only entries go: cache mounts and base records stay.
func (u *Usage) CachePrune(all bool, f Filter, space CacheSpace) *Plan {
	p := &Plan{}
	for _, e := range u.Cache {
		if (all || e.Dangling()) && (f.Empty() || f.Match(cmp.Or(e.Used, e.Created), nil)) {
			p.Cache = append(p.Cache, e)
		}
	}
	if !space.none() {
		p.Cache = u.withinSpace(p.Cache, space)
	}
	if all && f.Empty() && space.none() {
		p.CacheVolumes, p.Bases = u.CacheVolumes, u.Bases
	}
	only := map[string]bool{}
	for _, e := range p.Cache {
		if e.Layer != nil {
			only[e.DiffID] = true
		}
	}
	for _, rec := range p.Bases {
		if rec.Image != nil {
			layers, _ := rec.Layers()
			for _, d := range layers {
				only[d] = true
			}
		}
	}
	p.Layers = u.unrootedWith(p.Bases, p.Cache, only)
	return p
}

// withinSpace returns the entries of candidates that go for the cache to
// keep within space: least recently used first, while it takes more than
// the limits allow. What the cache takes is what its entries alone keep,
// and its cache mounts.
func (u *Usage) withinSpace(candidates []*CacheEntry, space CacheSpace) []*CacheEntry {
	var total int64
	for _, e := range u.Cache {
		total += e.keeps()
	}
	for _, v := range u.CacheVolumes {
		total += v.Size
	}
	target := total
	if space.MaxUsed > 0 {
		target = min(target, space.MaxUsed)
	}
	if space.MinFree > 0 && space.Free < space.MinFree {
		target = min(target, total-(space.MinFree-space.Free))
	}
	if space.MaxUsed == 0 && space.MinFree == 0 {
		target = space.Reserved
	}
	target = max(target, space.Reserved)
	lru := slices.Clone(candidates)
	sort.SliceStable(lru, func(i, j int) bool {
		return cmp.Or(lru[i].Used, lru[i].Created).Before(cmp.Or(lru[j].Used, lru[j].Created))
	})
	var out []*CacheEntry
	for _, e := range lru {
		if total <= target {
			break
		}
		out = append(out, e)
		total -= e.keeps()
	}
	return out
}

// keeps is what the entry alone keeps: its layer, if nothing else lists it.
func (e *CacheEntry) keeps() int64 {
	if e.Layer == nil || e.Layer.Used() || len(e.Layer.Bases) > 0 || len(e.Layer.Cache) > 1 {
		return 0
	}
	return e.Layer.Size
}

// unrooted returns the layers that nothing lists once the given records are
// gone, only among those named in only if it is not nil.
func (u *Usage) unrooted(removed []*image.Record, only map[string]bool) []*Layer {
	return u.unrootedWith(removed, nil, only)
}

// unrootedWith is unrooted, the given cache entries gone too.
func (u *Usage) unrootedWith(removed []*image.Record, cache []*CacheEntry, only map[string]bool) []*Layer {
	gone := map[string]bool{}
	for _, r := range removed {
		gone[strings.ToLower(r.Path)] = true
	}
	goneCache := map[string]bool{}
	for _, e := range cache {
		goneCache[e.Key] = true
	}
	var out []*Layer
	for d, l := range u.Layers {
		if only != nil && !only[d] || len(l.Containers) > 0 {
			continue
		}
		if slices.ContainsFunc(l.Cache, func(e *CacheEntry) bool { return !goneCache[e.Key] }) {
			continue // a build cache entry keeps it
		}
		kept := false
		for _, img := range l.Images {
			if !gone[strings.ToLower(img.Path)] {
				kept = true
				break
			}
		}
		for _, rec := range l.Bases {
			kept = kept || !gone[strings.ToLower(rec.Path)]
		}
		if !kept {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DiffID < out[j].DiffID })
	return out
}

func (u *Usage) image(path string) *Image {
	for _, img := range u.Images {
		if strings.EqualFold(img.Path, path) {
			return img
		}
	}
	return nil
}

// Apply removes what p plans: records first, then layers, kernels and
// volumes. Layers and volumes a guest has open are left, and reported.
func (u *Usage) Apply(p *Plan) *Report {
	r := &Report{}
	for _, rec := range p.Records {
		if err := u.images.Remove(rec); err != nil {
			r.Errors = append(r.Errors, err)
			continue
		}
		if rec.Image != nil {
			r.Untagged = append(r.Untagged, image.Familiar(rec.Ref))
		}
	}
	for _, rec := range p.Bases {
		if err := u.images.Remove(rec); err != nil {
			r.Errors = append(r.Errors, err)
		}
	}
	cache := buildcache.Open(u.Root)
	for _, e := range p.Cache {
		if err := cache.Remove(e.Key); err != nil {
			r.Errors = append(r.Errors, err)
			continue
		}
		r.Cache = append(r.Cache, e.Key)
	}
	for _, l := range p.Layers {
		err := u.images.Layers.Remove(l.DiffID)
		switch {
		case errors.Is(err, layer.ErrInUse):
			r.InUse = append(r.InUse, l.DiffID)
		case err != nil:
			r.Errors = append(r.Errors, err)
		default:
			r.Deleted = append(r.Deleted, l.DiffID)
			r.Freed += l.Size
		}
	}
	r.Freed += u.sweepBlobs(append(slices.Clip(p.Records), p.Bases...), r)
	r.Freed += u.sweepRoots(p.Records)
	for _, k := range p.Kernels {
		remove := u.kernels.Remove
		if k.Emulator {
			remove = u.emulators.Remove
		}
		if err := remove(k.Digest); err != nil {
			r.Errors = append(r.Errors, err)
			continue
		}
		r.Kernels = append(r.Kernels, k.Digest)
		r.Freed += k.Size
	}
	volumes := volume.Open(u.Root)
	for _, v := range p.Volumes {
		err := volumes.Remove(v.Name)
		switch {
		case errors.Is(err, volume.ErrInUse):
			r.InUse = append(r.InUse, v.Name)
		case err != nil:
			r.Errors = append(r.Errors, err)
		default:
			r.Volumes = append(r.Volumes, v.Name)
			r.Freed += v.Size
		}
	}
	cacheVolumes := volume.Open(cache.VolumeRoot())
	for _, v := range p.CacheVolumes {
		err := cacheVolumes.Remove(v.Name)
		switch {
		case errors.Is(err, volume.ErrInUse):
			r.InUse = append(r.InUse, v.Name)
		case err != nil:
			r.Errors = append(r.Errors, err)
		default:
			r.Freed += v.Size
		}
	}
	return r
}

// LooseRoots are the roots of FreeBSD images that no image has once the
// removed records are gone, nor any container, nor such a root lies over.
func (u *Usage) LooseRoots(removed []*image.Record) []*Root {
	if len(u.Roots) == 0 {
		return nil
	}
	kept := map[string]bool{}
	keep := func(id bsdroot.ID) {
		paths, _ := bsdroot.Chain(u.Root, id)
		for _, p := range paths {
			kept[strings.ToLower(p)] = true
		}
	}
	for _, img := range u.Images {
		if !slices.ContainsFunc(removed, func(r *image.Record) bool { return strings.EqualFold(r.Path, img.Path) }) {
			layers, _ := img.Layers()
			keep(bsdroot.Name(layers))
		}
	}
	for _, c := range u.Containers {
		keep(bsdroot.Name(c.Config.Layers))
		// One made by an older runwhp may lie over another. That of one that
		// runs is held, and cannot be removed.
		if c.Config.FreeBSD() {
			if id, err := bsdroot.Below(c.RW()); err == nil {
				keep(id)
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(u.Roots), func(r *Root) bool { return kept[strings.ToLower(r.Path)] })
}

// sweepRoots removes the loose roots, and returns what that freed. One in
// use, by a container just being made, is left.
func (u *Usage) sweepRoots(removed []*image.Record) int64 {
	var freed int64
	for _, r := range u.LooseRoots(removed) {
		if os.Remove(r.Path) == nil {
			freed += r.Size
		}
	}
	return freed
}

// sweepBlobs removes the configuration blobs no record keeps once the
// removed records are gone, and returns what that freed. A record keeps
// the blob its ID names. Blobs are a few KB each, and not reported.
func (u *Usage) sweepBlobs(removed []*image.Record, r *Report) int64 {
	gone := map[string]bool{}
	for _, rec := range removed {
		gone[strings.ToLower(rec.Path)] = true
	}
	kept := map[string]bool{}
	for _, img := range u.Images {
		if !gone[strings.ToLower(img.Path)] {
			kept[img.ID()] = true
		}
	}
	for _, rec := range u.Bases {
		if rec.Image != nil && !gone[strings.ToLower(rec.Path)] {
			kept[rec.ID()] = true
		}
	}
	// A container keeps its image's, which commit builds on, even once
	// the image is removed.
	for _, c := range u.Containers {
		if c.Config.ImageID != "" {
			kept[c.Config.ImageID] = true
		}
	}
	blobs, err := u.images.Blobs()
	if err != nil {
		r.Errors = append(r.Errors, err)
		return 0
	}
	var freed int64
	for _, d := range blobs {
		if kept[d] {
			continue
		}
		size := u.images.BlobSize(d)
		if err := u.images.RemoveBlob(d); err != nil {
			r.Errors = append(r.Errors, err)
			continue
		}
		freed += size
	}
	return freed
}

// describe names containers for a message: by name, or by short ID.
func describe(cs []*container.Container) string {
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

// AndCache adds to p what CachePrune(all, f) would remove, and plans the
// removal of every layer nothing lists once both are gone, as system
// prune removes the build cache with the rest; with a filter, of the
// layers of what goes.
func (u *Usage) AndCache(p *Plan, all bool, f Filter) *Plan {
	c := u.CachePrune(all, f, CacheSpace{})
	p.Cache, p.CacheVolumes, p.Bases = c.Cache, c.CacheVolumes, c.Bases
	removed := append(slices.Clip(p.Records), p.Bases...)
	var only map[string]bool
	if !f.Empty() {
		only = layersOf(removed)
		for _, e := range p.Cache {
			if e.Layer != nil {
				only[e.DiffID] = true
			}
		}
	}
	p.Layers = u.unrootedWith(removed, p.Cache, only)
	return p
}

// ErrConflict is what a removal refuses: an image in use, or one named
// ambiguously.
var ErrConflict = errors.New("conflict")
