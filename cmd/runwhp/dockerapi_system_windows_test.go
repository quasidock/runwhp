//go:build windows

package main

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/moby/moby/api/types/system"

	"github.com/quasidock/runwhp/internal/dockerapi"
)

// /version and /info give the Docker Engine release whose API runwhp
// serves as the engine's version, which clients compare with Docker's;
// runwhp's own version is its component's.
func TestAPIVersionAndInfo(t *testing.T) {
	s, err := newAPIServer(t.TempDir(), "", io.Discard, false)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, v any) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	var v system.VersionResponse
	get("/version", &v)
	if v.Version != dockerapi.EngineRelease || v.APIVersion != dockerapi.APIVersion || v.Platform.Name != "runwhp" {
		t.Errorf("version %q, API %q, platform %q", v.Version, v.APIVersion, v.Platform.Name)
	}
	components := map[string]string{}
	for _, c := range v.Components {
		components[c.Name] = c.Version
	}
	if components["Engine"] != dockerapi.EngineRelease || components["runwhp"] != versionString() {
		t.Errorf("components %v", components)
	}
	var info system.Info
	get("/info", &info)
	if info.ServerVersion != dockerapi.EngineRelease {
		t.Errorf("ServerVersion %q", info.ServerVersion)
	}
}
