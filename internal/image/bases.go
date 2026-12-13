package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/platform"
	"github.com/quasidock/runwhp/internal/storefile"
)

// Base records are images a build fetched for a FROM of another platform
// than its tag's image's: kept apart from the tags, in bases/, so that the
// tag's image stays the one the user pulled, as BuildKit keeps a build's
// bases apart from Docker's images. images and the Engine API do not list
// them, a run never uses them, and builder prune -a removes them.

func (s *Store) baseAt(name string, p ocispec.Platform) string {
	sum := sha256.Sum256([]byte(name + "|" + platform.Format(platform.Normalize(p))))
	return filepath.Join(s.Root, "bases", hex.EncodeToString(sum[:])+".json")
}

// EnsureBase returns the image ref names for a build's stage of platform
// want: the tag's image if it is of that platform. Else, for the host's
// platform with no image under the tag, it pulls into the tag, as Ensure
// does; otherwise it takes a base record of want's platform, pulled as
// policy allows, leaving the tag as it is.
func (s *Store) EnsureBase(ctx context.Context, ref string, policy Policy, want ocispec.Platform) (*Image, error) {
	strict := platform.Strict(want)
	host := platform.Format(platform.Normalize(want)) == platform.Format(platform.Default)
	tagged, err := s.EnsurePlatform(ctx, ref, PullNever, nil)
	switch {
	case err != nil && !errors.Is(err, ErrNotPresent):
		return nil, err
	case err == nil && strict.Match(tagged.Platform()) && policy != PullAlways:
		return tagged, nil
	case host && (err != nil || strict.Match(tagged.Platform())):
		// The tag's, as a build of the host's platform has always pulled.
		return s.EnsurePlatform(ctx, ref, policy, &want)
	}
	r, nerr := normalize(ref)
	if nerr != nil {
		return nil, nerr
	}
	at := s.baseAt(r.Name(), want)
	if policy != PullAlways {
		if img, err := s.getAt(at, ref); err == nil {
			return img, nil
		} else if !errors.Is(err, ErrNotPresent) {
			return nil, err
		}
	}
	if policy == PullNever {
		if tagged != nil {
			return nil, &PlatformError{Ref: ref, Have: tagged.Platform(), Want: want}
		}
		return nil, &notPresentError{ref}
	}
	img, err := s.pull(ctx, ref, &want, at)
	if err != nil {
		return nil, err
	}
	if !strict.Match(img.Platform()) {
		return nil, &PlatformError{Ref: ref, Have: img.Platform(), Want: want}
	}
	return img, nil
}

// getAt is the record in the file path, if it and its layers are present.
func (s *Store) getAt(path, ref string) (*Image, error) {
	data, err := storefile.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotPresent
	} else if err != nil {
		return nil, err
	}
	var img Image
	if err := json.Unmarshal(data, &img); err != nil {
		return nil, fmt.Errorf("image record for %s: %w", ref, err)
	}
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	for _, d := range layers {
		if !s.Layers.Has(d) {
			return nil, ErrNotPresent
		}
	}
	return &img, nil
}

// Bases returns the base records, as List returns tags' records.
func (s *Store) Bases() ([]*Record, error) {
	dir := filepath.Join(s.Root, "bases")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []*Record
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".json" {
			out = append(out, s.readRecord(filepath.Join(dir, e.Name())))
		}
	}
	return out, nil
}
