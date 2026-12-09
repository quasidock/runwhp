package layer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/quasidock/runwhp/internal/storefile"
)

// A Source is a compressed blob of a layer that a registry has, as a pull
// fetched it or a push uploaded it: what Docker's distribution metadata
// keeps. A push to that repository, or to another of the same registry,
// can then ask for the blob, or mount it, rather than rebuild and compress
// the layer to find its digest. Only a blob whose bytes were checked
// against both its digest and the layer's diffID is recorded.
type Source struct {
	Digest     string `json:"digest"`
	Size       int64  `json:"size"`
	MediaType  string `json:"mediaType"`
	Registry   string `json:"registry"`   // as a reference names it: index.docker.io, localhost:5000
	Repository string `json:"repository"` // library/alpine
}

// maxSources is how many sources a layer keeps, the latest first.
const maxSources = 32

const sourcesSuffix = ".sources.json"

// sourcesMu keeps this process's updates of sources files from losing each
// other's. Another process's may: a source lost costs a push a rebuild.
var sourcesMu sync.Mutex

// SourcesPath is where a layer's sources are kept.
func (s *Store) SourcesPath(diffID string) (string, error) { return s.file(diffID, sourcesSuffix) }

// Sources returns the blobs registries have of the layer, the latest
// recorded first.
func (s *Store) Sources(diffID string) ([]Source, error) {
	p, err := s.SourcesPath(diffID)
	if err != nil {
		return nil, err
	}
	data, err := storefile.Read(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []Source
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("the sources of layer %s: %w", diffID, err)
	}
	return out, nil
}

// AddSource records that a registry has src of the layer, which must be in
// the store. A source recorded already moves to the front.
func (s *Store) AddSource(diffID string, src Source) error {
	if !s.Has(diffID) {
		return fmt.Errorf("layer %s is not in the store", diffID)
	}
	p, err := s.SourcesPath(diffID)
	if err != nil {
		return err
	}
	sourcesMu.Lock()
	defer sourcesMu.Unlock()
	old, err := s.Sources(diffID)
	if err != nil {
		old = nil // a damaged file is replaced
	}
	out := []Source{src}
	for _, o := range old {
		if o.Digest != src.Digest || o.Registry != src.Registry || o.Repository != src.Repository {
			out = append(out, o)
		}
	}
	out = out[:min(len(out), maxSources)]
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return storefile.Replace(p, data)
}

// SourcesOf returns the layer's sources in registry, those of repository
// first.
func (s *Store) SourcesOf(diffID, registry, repository string) []Source {
	all, _ := s.Sources(diffID)
	var out []Source
	for _, src := range all {
		if src.Registry == registry {
			out = append(out, src)
		}
	}
	slices.SortStableFunc(out, func(a, b Source) int {
		switch {
		case a.Repository == repository && b.Repository != repository:
			return -1
		case b.Repository == repository && a.Repository != repository:
			return 1
		}
		return 0
	})
	return out
}
