//go:build windows

package main

import (
	"encoding/json"
	"strings"

	"github.com/quasidock/runwhp/internal/container"
)

// The labels Dev Containers' tools put on a container: those that say which
// folder it is for start with devcontainerPrefix, and devcontainerMetadata,
// the image's if it was built for the dev container, describes it.
const (
	devcontainerPrefix   = "devcontainer."
	devcontainerMetadata = "devcontainer.metadata"
)

// bindOwner is the user, as --user names one, that host files in a
// container's bind mounts belong to when they have no owner of their own,
// or "" for the container's user. labels are its own over its image's, and
// own its own alone.
//
// Without a label naming one, a dev container's files belong to its
// remoteUser, as whom the editor and its terminals run: on a Linux host,
// Dev Containers gives that user the files' owner's UID, which it cannot on
// Windows. Only for a container Dev Containers made, though: an image of
// its kind has the metadata too, and run by hand, as root, root's git would
// take the files for another user's. That owner is optional, as the image
// may lack the user, whom no one has asked runwhp for.
func bindOwner(own, labels map[string]string) (owner string, optional bool) {
	if o, ok := labels[container.BindOwnerLabel]; ok {
		return o, false
	}
	for k := range own {
		if strings.HasPrefix(k, devcontainerPrefix) {
			o := remoteUser(labels[devcontainerMetadata])
			return o, o != ""
		}
	}
	return "", false
}

// remoteUser is the remoteUser of a devcontainer.metadata label: that of the
// last of its entries to have one, as Dev Containers merges them, or "". One
// with a variable is Dev Containers' to substitute, and none here.
func remoteUser(metadata string) string {
	type entry struct {
		RemoteUser string `json:"remoteUser"`
	}
	var entries []entry
	if json.Unmarshal([]byte(metadata), &entries) != nil {
		var one entry // a single object is as good as a list of one
		if json.Unmarshal([]byte(metadata), &one) != nil {
			return ""
		}
		entries = []entry{one}
	}
	user := ""
	for _, e := range entries {
		if e.RemoteUser != "" {
			user = e.RemoteUser
		}
	}
	if strings.Contains(user, "${") {
		return ""
	}
	return user
}
