//go:build windows

package main

import "github.com/quasidock/runwhp/internal/container"

// bindOwner is the user, as --user names one, that host files in a
// container's bind mounts belong to when they have no owner of their own,
// or "" for the container's user. labels are its own over its image's.
func bindOwner(labels map[string]string) string {
	return labels[container.BindOwnerLabel]
}
