//go:build windows

package main

import (
	"testing"

	"github.com/quasidock/runwhp/internal/container"
)

func TestBindOwner(t *testing.T) {
	const folder, meta, label = "devcontainer.local_folder", devcontainerMetadata, container.BindOwnerLabel
	vscode := `[{"id":"ghcr.io/devcontainers/features/git:1","customizations":{"vscode":{}}}, {"remoteUser":"vscode"}]`
	dev := map[string]string{folder: `c:\src`}
	for _, c := range []struct {
		name       string
		image, own map[string]string
		owner      string
		optional   bool
	}{
		{"no labels", nil, nil, "", false},
		{"the container's label", nil, map[string]string{label: "www-data:www-data"}, "www-data:www-data", false},
		{"the image's label", map[string]string{label: "1000"}, nil, "1000", false},
		{"the container's label over the image's", map[string]string{label: "1000"}, map[string]string{label: ""}, "", false},
		{"a dev container of its image's metadata", map[string]string{meta: vscode}, dev, "vscode", true},
		{"its own metadata", nil, map[string]string{folder: "x", meta: vscode}, "vscode", true},
		{"its own metadata alone", nil, map[string]string{meta: vscode}, "vscode", true},
		{"a label over its remoteUser", map[string]string{meta: vscode}, map[string]string{folder: "x", label: "root"}, "root", false},
		{"an empty label over its remoteUser", map[string]string{meta: vscode}, map[string]string{folder: "x", label: ""}, "", false},
		{"a dev container's image run by hand", map[string]string{meta: vscode, folder: "x"}, map[string]string{"a": "b"}, "", false},
		{"the last remoteUser", nil, map[string]string{meta: `[{"remoteUser":"a"},{"remoteUser":"b"},{"id":"c"}]`}, "b", true},
		{"an object", nil, map[string]string{meta: `{"remoteUser":"node"}`}, "node", true},
		{"no remoteUser", nil, map[string]string{meta: `[{"containerUser":"node"}]`}, "", false},
		{"a variable", nil, map[string]string{meta: `[{"remoteUser":"${localEnv:USERNAME}"}]`}, "", false},
		{"not JSON", nil, map[string]string{meta: `[{"remoteUser":`}, "", false},
		{"not a string", nil, map[string]string{meta: `[{"remoteUser":1000}]`}, "", false},
		{"no metadata", nil, dev, "", false},
	} {
		owner, optional := bindOwner(c.own, withLabels(c.image, c.own))
		if owner != c.owner || optional != c.optional {
			t.Errorf("%s: %q, optional %v; want %q, %v", c.name, owner, optional, c.owner, c.optional)
		}
	}
}
