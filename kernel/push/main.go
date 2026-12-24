// Command push publishes a kernel build as runwhp's kernel artifact. CI runs
// it (see .github/workflows/kernel.yml) on the output of kernel/Dockerfile's
// release target:
//
//	go run ./kernel/push -dir out/release [-repo ghcr.io/quasidock/runwhp-kernel] [-dry-run]
//
// The artifact is tagged VERSION-REVISION from build-info.json. A tag is
// never moved: if it already names a different manifest, push fails and asks
// for a new KERNEL_REVISION; if it names the same one, there is nothing to
// do. The manifest depends only on the build, so a rebuild that reproduces
// the same bytes has the same digest.
//
// With -freebsd it publishes FreeBSD's kernel, as freebsd/fetch.sh leaves it
// in -dir, in the same way: see .github/workflows/freebsd.yml.
//
// On success it prints tag=, digest= and ref= lines, the format of
// $GITHUB_OUTPUT; everything else goes to stderr.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/quasidock/runwhp/internal/kernel"
)

// buildInfo is build-info.json, written by kernel/build.sh.
type buildInfo struct {
	Version      string `json:"version"`
	Revision     string `json:"revision"`
	Release      string `json:"release"`
	Created      string `json:"created"`
	Source       string `json:"source"`
	SourceSHA256 string `json:"sourceSHA256"`
	Builder      string `json:"builder"`
	Snapshot     string `json:"snapshot"`
}

func main() {
	dir := flag.String("dir", "out/release", "directory holding the release target's output")
	repo := flag.String("repo", kernel.Default.Repository, "repository to push to (default with -freebsd: "+kernel.FreeBSDDefault.Repository+")")
	project := flag.String("project", "https://github.com/quasidock/runwhp", "URL of the project that builds the kernel")
	dryRun := flag.Bool("dry-run", false, "check the tag and print the digest, but push nothing")
	freebsd := flag.Bool("freebsd", false, "publish FreeBSD's kernel, which freebsd/fetch.sh left in -dir, instead of runwhp's own")
	flag.Parse()
	publish := run
	if *freebsd {
		publish = runFreeBSD
		if *repo == kernel.Default.Repository {
			*repo = kernel.FreeBSDDefault.Repository
		}
	}
	if err := publish(*dir, *repo, *project, *dryRun); err != nil {
		fmt.Fprintln(os.Stderr, "push:", err)
		os.Exit(1)
	}
}

func run(dir, repo, project string, dryRun bool) error {
	var info buildInfo
	if err := readJSON(filepath.Join(dir, "build-info.json"), &info); err != nil {
		return err
	}
	if info.Version == "" || info.Revision == "" || info.Release == "" {
		return fmt.Errorf("build-info.json lacks the version, revision or release")
	}
	a := &kernel.Artifact{SourceName: "linux-" + info.Version + ".tar.xz"}
	for _, f := range []struct {
		name string
		dst  *[]byte
	}{
		{"bzImage", &a.BzImage},
		{"config", &a.Config},
		{"build.tar", &a.Build},
		{a.SourceName, &a.Source},
	} {
		data, err := os.ReadFile(filepath.Join(dir, f.name))
		if err != nil {
			return err
		}
		*f.dst = data
	}
	if sum := sha256.Sum256(a.Source); hex.EncodeToString(sum[:]) != info.SourceSHA256 {
		return fmt.Errorf("%s does not have the checksum build-info.json records", a.SourceName)
	}

	tagName := info.Version + "-" + info.Revision
	tag, err := name.NewTag(repo + ":" + tagName)
	if err != nil {
		return err
	}
	const ns = "io.github.quasidock.runwhp.kernel."
	a.Annotations = map[string]string{
		"org.opencontainers.image.title":       "runwhp kernel",
		"org.opencontainers.image.description": "Linux " + info.Release + ", the guest kernel runwhp boots",
		"org.opencontainers.image.version":     tagName,
		"org.opencontainers.image.created":     info.Created,
		"org.opencontainers.image.source":      project,
		"org.opencontainers.image.licenses":    "GPL-2.0-only",
		ns + "release":                         info.Release,
		ns + "source.url":                      info.Source,
		ns + "source.sha256":                   info.SourceSHA256,
		ns + "builder":                         info.Builder,
		ns + "snapshot":                        info.Snapshot,
	}
	fmt.Fprintf(os.Stderr, "kernel %s: bzImage %d bytes\n", tagName, len(a.BzImage))
	return push(tag, a, dryRun, "raise KERNEL_REVISION in kernel/Dockerfile", nil)
}

// artifact is what push publishes: a kernel.Artifact or FreeBSDArtifact.
type artifact interface {
	Manifest() ([]byte, []v1.Layer, error)
}

// push publishes a as tag, unless it is there: the same manifest, or one
// whose annotations named by same are the same. A tag that names another
// build is an error, which how says how to resolve.
func push(tag name.Tag, a artifact, dryRun bool, how string, same []string) error {
	raw, _, err := a.Manifest()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	digest := v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(sum[:])}
	fmt.Fprintf(os.Stderr, "%s: manifest %s\n", tag, digest)
	opts := []remote.Option{remote.WithAuthFromKeychain(authn.DefaultKeychain)}
	existing, err := remote.Get(tag, opts...)
	switch {
	case err == nil && existing.Digest != digest && sameBuild(raw, existing.Manifest, same):
		// Its files are the same, compressed by another Go: it stays.
		fmt.Fprintf(os.Stderr, "%s already names this build, as %s; nothing to push\n", tag, existing.Digest)
		digest, dryRun = existing.Digest, true
	case err == nil && existing.Digest == digest:
		fmt.Fprintf(os.Stderr, "%s already names this build; nothing to push\n", tag)
		dryRun = true
	case err == nil:
		return fmt.Errorf("%s already names %s, a different build; %s", tag, existing.Digest, how)
	case isStatus(err, http.StatusNotFound):
		// A new tag.
	case isStatus(err, http.StatusUnauthorized), isStatus(err, http.StatusForbidden):
		// ghcr.io refuses to say anything about a package that does not
		// exist yet, or that these credentials cannot read; credentials
		// that can push can also read, so the tag is new to them.
		fmt.Fprintf(os.Stderr, "%s is not visible (%v); taking the tag as new\n", tag, err)
	case dryRun:
		fmt.Fprintf(os.Stderr, "could not check %s (%v); it may be private or not exist yet\n", tag, err)
	default:
		return fmt.Errorf("checking %s: %w", tag, err)
	}

	if !dryRun {
		pushed, err := kernel.Push(tag, a, opts...)
		if err != nil {
			return fmt.Errorf("pushing %s: %w", tag, err)
		}
		if pushed != digest {
			return fmt.Errorf("pushed %s, expected %s", pushed, digest)
		}
		fmt.Fprintf(os.Stderr, "pushed %s@%s\n", tag, digest)
	}
	fmt.Printf("tag=%s\ndigest=%s\nref=%s@%s\n", tag.TagStr(), digest, tag.Context().Name(), digest)
	return nil
}

// sameBuild reports whether two manifests have the same values for the
// annotations keys, of which there has to be one.
func sameBuild(a, b []byte, keys []string) bool {
	var x, y v1.Manifest
	if len(keys) == 0 || json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	for _, k := range keys {
		if x.Annotations[k] == "" || x.Annotations[k] != y.Annotations[k] {
			return false
		}
	}
	return true
}

// freebsdInfo is build-info.json, written by freebsd/fetch.sh.
type freebsdInfo struct {
	Release  string `json:"release"`
	Revision string `json:"revision"`
	Created  string `json:"created"`
	Source   string `json:"source"`
	// The SHA-256 of the release's sets, which its MANIFEST has.
	KernelSet string `json:"kernelSet"`
	BaseSet   string `json:"baseSet"`
	SourceSet string `json:"sourceSet"`
}

// runFreeBSD publishes the files freebsd/fetch.sh took from a release of
// FreeBSD.
func runFreeBSD(dir, repo, project string, dryRun bool) error {
	var info freebsdInfo
	if err := readJSON(filepath.Join(dir, "build-info.json"), &info); err != nil {
		return err
	}
	if info.Release == "" || info.Revision == "" {
		return fmt.Errorf("build-info.json lacks the release or revision")
	}
	a := &kernel.FreeBSDArtifact{}
	for _, f := range []struct {
		name string
		dst  *[]byte
	}{{kernel.FreeBSDKernel, &a.Kernel}, {kernel.FreeBSDRescue, &a.Rescue}, {kernel.FreeBSDFuse, &a.Fuse}, {kernel.FreeBSDNull, &a.Null},
		{"COPYRIGHT", &a.Licence}, {"src.txz", &a.Source}} {
		data, err := os.ReadFile(filepath.Join(dir, f.name))
		if err != nil {
			return err
		}
		*f.dst = data
	}
	if sum := sha256.Sum256(a.Source); hex.EncodeToString(sum[:]) != info.SourceSet {
		return fmt.Errorf("src.txz does not have the checksum build-info.json records")
	}
	tagName := info.Release + "-" + info.Revision
	tag, err := name.NewTag(repo + ":" + tagName)
	if err != nil {
		return err
	}
	const ns = "io.github.quasidock.runwhp.freebsd."
	a.Annotations = map[string]string{
		"org.opencontainers.image.title":       "FreeBSD kernel for runwhp",
		"org.opencontainers.image.description": "FreeBSD " + info.Release + "-RELEASE's GENERIC kernel, two of its modules and the rescue program, unchanged, which runwhp's FreeBSD guests boot",
		"org.opencontainers.image.version":     tagName,
		"org.opencontainers.image.created":     info.Created,
		"org.opencontainers.image.source":      project,
		"org.opencontainers.image.licenses":    "BSD-2-Clause AND CDDL-1.0",
		ns + "release.url":                     info.Source,
		ns + "kernel.txz.sha256":               info.KernelSet,
		ns + "base.txz.sha256":                 info.BaseSet,
		ns + "src.txz.sha256":                  info.SourceSet,
	}
	return push(tag, a, dryRun, "raise REVISION in freebsd/release", kernel.FreeBSDSums)
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func isStatus(err error, code int) bool {
	var terr *transport.Error
	return errors.As(err, &terr) && terr.StatusCode == code
}
