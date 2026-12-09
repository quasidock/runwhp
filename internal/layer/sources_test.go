package layer

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestSources(t *testing.T) {
	s := newStore(t)
	diffID := putTar(t, s, "a")

	if got, err := s.Sources(diffID); err != nil || len(got) != 0 {
		t.Fatalf("a new layer's sources: %v, %v", got, err)
	}
	a := Source{Digest: "sha256:aa", Size: 10, MediaType: "application/vnd.docker.image.rootfs.diff.tar.gzip", Registry: "index.docker.io", Repository: "library/alpine"}
	b := Source{Digest: "sha256:aa", Size: 10, MediaType: a.MediaType, Registry: "localhost:5000", Repository: "mine"}
	c := Source{Digest: "sha256:cc", Size: 12, MediaType: a.MediaType, Registry: "localhost:5000", Repository: "other"}
	for _, src := range []Source{a, b, c, a} {
		if err := s.AddSource(diffID, src); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Sources(diffID)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint([]Source{a, c, b}) {
		t.Errorf("sources %v, want a again first, then c and b", got)
	}
	if got := s.SourcesOf(diffID, "localhost:5000", "mine"); fmt.Sprint(got) != fmt.Sprint([]Source{b, c}) {
		t.Errorf("SourcesOf mine: %v", got)
	}
	if got := s.SourcesOf(diffID, "ghcr.io", "x"); len(got) != 0 {
		t.Errorf("SourcesOf another registry: %v", got)
	}

	for i := range 40 {
		s.AddSource(diffID, Source{Digest: fmt.Sprintf("sha256:%02d", i), Registry: "r", Repository: "x"})
	}
	if got, _ := s.Sources(diffID); len(got) != maxSources || got[0].Digest != "sha256:39" {
		t.Errorf("after 40 more, %d sources, the first %v", len(got), got[0])
	}

	p, _ := s.SourcesPath(diffID)
	os.WriteFile(p, []byte("{"), 0o644)
	if _, err := s.Sources(diffID); err == nil {
		t.Error("a damaged file read")
	}
	if err := s.AddSource(diffID, a); err != nil {
		t.Errorf("a damaged file not replaced: %v", err)
	}

	if err := s.Remove(diffID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the sources outlived their layer: %v", err)
	}
	if err := s.AddSource(diffID, a); err == nil || !strings.Contains(err.Error(), "not in the store") {
		t.Errorf("a source for a layer not there: %v", err)
	}
	if ls, _ := s.List(); len(ls) != 0 {
		t.Errorf("List: %v", ls)
	}
}
