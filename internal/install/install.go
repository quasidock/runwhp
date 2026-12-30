// Package install puts a release of runwhp in its place, upgrades it and
// takes it away again. Each version has a folder of its own, since the
// containers of an older one go on running from it:
//
//	bin\runwhp.exe     what is on PATH: a link to a version's
//	versions\0.63.0\   the programs, their licences and SHA256SUMS
//	uninstall.ps1      removes all of it
//
// The link is a hard one. A junction to the version in use would do without
// one, but Windows takes 3 ms longer to start a program through a junction,
// an eighth of what an exec takes in all.
package install
