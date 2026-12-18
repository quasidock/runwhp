package main

import (
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/gc"
)

// TestPruneFilterParse checks each prune's filters against Docker 29.10.2's
// answers (testdata/docker29/a-*.txt).
func TestPruneFilterParse(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		kind    pruneKind
		m       map[string][]string
		want    gc.Filter
		wantErr string
	}{
		{kindContainers, map[string][]string{"label": {"i54"}, "label!": {"tier=a"}}, gc.Filter{Labels: []string{"i54"}, NotLabels: []string{"tier=a"}}, ""},
		{kindContainers, map[string][]string{"until": {"1h"}}, gc.Filter{Until: now.Add(-time.Hour)}, ""},
		{kindContainers, map[string][]string{"until": {"1797597096"}}, gc.Filter{Until: time.Unix(1797597096, 0)}, ""},
		{kindContainers, map[string][]string{"until": {"1797597096.5"}}, gc.Filter{Until: time.Unix(1797597096, 5e8)}, ""},
		{kindContainers, map[string][]string{"until": {"0"}}, gc.Filter{Until: time.Unix(0, 0)}, ""},
		{kindContainers, map[string][]string{"until": {"2026-12-18T12:31:36Z"}}, gc.Filter{Until: time.Date(2026, 12, 18, 12, 31, 36, 0, time.UTC)}, ""},
		{kindContainers, map[string][]string{"until": {"2026-12-18T12:31:36"}}, gc.Filter{Until: time.Date(2026, 12, 18, 12, 31, 36, 0, time.Local)}, ""},
		{kindContainers, map[string][]string{"until": {"junk"}}, gc.Filter{}, `failed to parse value as time or duration: invalid seconds "junk": invalid syntax`},
		{kindContainers, map[string][]string{"until": {"1h", "2h"}}, gc.Filter{}, "more than one until filter specified"},
		{kindContainers, map[string][]string{"before": {"x"}}, gc.Filter{}, "invalid filter 'before'"},
		{kindContainers, map[string][]string{"bogus": {"1"}}, gc.Filter{}, "invalid filter 'bogus'"},
		{kindImages, map[string][]string{"until": {"junk"}}, gc.Filter{}, `invalid value for 'until' filter: failed to parse value as time or duration: invalid seconds "junk": invalid syntax`},
		{kindImages, map[string][]string{"dangling": {"false"}, "label": {"i54=1"}}, gc.Filter{Labels: []string{"i54=1"}}, ""},
		{kindNetworks, map[string][]string{"dangling": {"true"}}, gc.Filter{}, "invalid filter 'dangling'"},
		{kindNetworks, map[string][]string{"until": {"1s"}}, gc.Filter{Until: now.Add(-time.Second)}, ""},
		{kindVolumes, map[string][]string{"until": {"1h"}}, gc.Filter{}, "invalid filter 'until'"},
		{kindVolumes, map[string][]string{"all": {"true"}, "label!": {"k"}}, gc.Filter{NotLabels: []string{"k"}}, ""},
		{kindCache, map[string][]string{"bogus": {"1"}}, gc.Filter{}, "failed to prune build cache: invalid filter 'bogus'"},
		{kindCache, map[string][]string{"unused-for": {"24h"}}, gc.Filter{Until: now.Add(-24 * time.Hour)}, ""},
		{kindCache, map[string][]string{"type": {"regular"}}, gc.Filter{}, "failed to prune build cache: runwhp's build cache cannot be filtered by 'type'"},
	} {
		got, err := pruneFilters(c.m, c.kind, now)
		switch {
		case c.wantErr != "":
			if err == nil || err.Error() != c.wantErr {
				t.Errorf("%d %v: error %v, want %q", c.kind, c.m, err, c.wantErr)
			}
		case err != nil:
			t.Errorf("%d %v: %v", c.kind, c.m, err)
		case !got.Until.Equal(c.want.Until) || !slices.Equal(got.Labels, c.want.Labels) || !slices.Equal(got.NotLabels, c.want.NotLabels):
			t.Errorf("%d %v = %+v, want %+v", c.kind, c.m, got, c.want)
		}
	}
}

func TestDanglingFilter(t *testing.T) {
	for _, c := range []struct {
		values  []string
		all     bool
		wantErr string
	}{
		{nil, false, ""},
		{[]string{"true"}, false, ""},
		{[]string{"1"}, false, ""},
		{[]string{"false"}, true, ""},
		{[]string{"true", "false"}, false, "invalid filter 'dangling=[false true]'"},
		{[]string{"x"}, false, "invalid filter 'dangling=[x]'"},
	} {
		all, err := danglingFilter(c.values)
		if c.wantErr != "" {
			if err == nil || err.Error() != c.wantErr {
				t.Errorf("%q: error %v, want %q", c.values, err, c.wantErr)
			}
			continue
		}
		if err != nil || all != c.all {
			t.Errorf("%q = %v, %v; want %v", c.values, all, err, c.all)
		}
	}
}

func TestCacheSpaceParams(t *testing.T) {
	r := httptest.NewRequest("POST", "/build/prune?keep-storage=100&max-used-space=300&min-free-space=1", nil)
	s, err := cacheSpaceParams(r, t.TempDir())
	if err != nil || s.Reserved != 100 || s.MaxUsed != 300 || s.MinFree != 1 || s.Free <= 0 {
		t.Errorf("%+v, %v", s, err)
	}
	r = httptest.NewRequest("POST", "/build/prune?reserved-space=x", nil)
	if _, err := cacheSpaceParams(r, t.TempDir()); err == nil {
		t.Error("reserved-space=x taken")
	}
}
