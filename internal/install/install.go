// Package install puts a release of runwhp in its place, upgrades it and
// takes it away again. Each version has a folder of its own, since the
// containers of an older one go on running from it:
//
//	versions\0.63.0\   the programs, their licences and SHA256SUMS
//	current            a junction to one of them, which is on PATH
package install
