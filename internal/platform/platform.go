// Package platform parses, normalises, formats and matches the platforms of
// OCI images, as Docker does with containerd's rules. runwhp runs Linux
// images of linux/amd64 and linux/386 natively, and of other architectures
// under QEMU's user emulation.
package platform

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/sys/cpu"
)

// ErrInvalid is what Parse's errors wrap: containerd's errdefs gives the
// same text.
var ErrInvalid = errors.New("invalid argument")

var (
	osRe        = regexp.MustCompile(`^([A-Za-z0-9_-]+)(?:\(([A-Za-z0-9_.%-]*)((?:\+[A-Za-z0-9_.%-]+)*)\))?$`)
	specifierRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)
)

// Parse reads a platform as Docker's --platform takes it: os, arch,
// os/arch or os/arch/variant. One word is an operating system, of the
// host's architecture, if it names one, else an architecture of Linux, the
// operating system of runwhp's containers.
func Parse(s string) (ocispec.Platform, error) {
	if strings.Contains(s, "*") {
		return ocispec.Platform{}, fmt.Errorf("%q: wildcards not yet supported: %w", s, ErrInvalid)
	}
	parts := strings.SplitN(s, "/", 4)
	var p ocispec.Platform
	for i, part := range parts {
		if i == 0 {
			m := osRe.FindStringSubmatch(part)
			if m == nil {
				return ocispec.Platform{}, fmt.Errorf("%q is an invalid OS component of %q: OSAndVersion specifier component must match %q: %w", part, s, osRe.String(), ErrInvalid)
			}
			p.OS = normalizeOS(m[1])
			p.OSVersion = m[2]
			if m[3] != "" {
				p.OSFeatures = strings.Split(strings.TrimPrefix(m[3], "+"), "+")
			}
		} else if !specifierRe.MatchString(part) {
			return ocispec.Platform{}, fmt.Errorf("%q is an invalid component of %q: platform specifier component must match %q: %w", part, s, specifierRe.String(), ErrInvalid)
		}
	}
	switch len(parts) {
	case 1:
		if knownOS[p.OS] {
			p.Architecture = "amd64"
			return p, nil
		}
		p.Architecture, p.Variant = normalizeArch(parts[0], "")
		if p.Architecture == "arm" && p.Variant == "v7" {
			p.Variant = ""
		}
		if knownArch[p.Architecture] {
			p.OS = "linux"
			return p, nil
		}
		return ocispec.Platform{}, fmt.Errorf("%q: unknown operating system or architecture: %w", s, ErrInvalid)
	case 2:
		p.Architecture, p.Variant = normalizeArch(parts[1], "")
		if p.Architecture == "arm" && p.Variant == "v7" {
			p.Variant = ""
		}
		return p, nil
	case 3:
		p.Architecture, p.Variant = normalizeArch(parts[1], parts[2])
		if p.Architecture == "arm64" && p.Variant == "" {
			p.Variant = "v8"
		}
		return p, nil
	}
	return ocispec.Platform{}, fmt.Errorf("%q: cannot parse platform specifier: %w", s, ErrInvalid)
}

// Normalize gives p's operating system and architecture the names
// containerd matches by: arm64's v8 is no variant, arm's none is v7, an
// x86_64 is amd64.
func Normalize(p ocispec.Platform) ocispec.Platform {
	p.OS = normalizeOS(p.OS)
	p.Architecture, p.Variant = normalizeArch(p.Architecture, p.Variant)
	return p
}

func normalizeOS(os string) string {
	if os == "" {
		return "linux"
	}
	os = strings.ToLower(os)
	if os == "macos" {
		os = "darwin"
	}
	return os
}

func normalizeArch(arch, variant string) (string, string) {
	arch, variant = strings.ToLower(arch), strings.ToLower(variant)
	switch arch {
	case "i386":
		arch, variant = "386", ""
	case "x86_64", "x86-64", "amd64":
		arch = "amd64"
		if variant == "v1" {
			variant = ""
		}
	case "aarch64", "arm64":
		arch = "arm64"
		switch variant {
		case "8", "v8", "v8.0":
			variant = ""
		case "9", "9.0", "v9.0":
			variant = "v9"
		}
	case "armhf":
		arch, variant = "arm", "v7"
	case "armel":
		arch, variant = "arm", "v6"
	case "arm":
		switch variant {
		case "", "7":
			variant = "v7"
		case "5", "6", "8":
			variant = "v" + variant
		}
	}
	return arch, variant
}

var knownOS = map[string]bool{
	"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true, "hurd": true,
	"illumos": true, "ios": true, "js": true, "linux": true, "nacl": true, "netbsd": true,
	"openbsd": true, "plan9": true, "solaris": true, "windows": true, "zos": true,
}

var knownArch = map[string]bool{
	"386": true, "amd64": true, "amd64p32": true, "arm": true, "armbe": true, "arm64": true,
	"arm64be": true, "ppc64": true, "ppc64le": true, "loong64": true, "mips": true, "mipsle": true,
	"mips64": true, "mips64le": true, "mips64p32": true, "mips64p32le": true, "ppc": true,
	"riscv": true, "riscv64": true, "s390": true, "s390x": true, "sparc": true, "sparc64": true,
	"wasm": true,
}

// Format is p as Docker prints one: os[(version)]/arch[/variant], as it is,
// not normalised.
func Format(p ocispec.Platform) string {
	if p.OS == "" {
		return "unknown"
	}
	s := p.OS
	if p.OSVersion != "" {
		s += "(" + p.OSVersion + ")"
	}
	s += "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

var host = sync.OnceValue(func() ocispec.Platform {
	p := ocispec.Platform{OS: "linux", Architecture: "amd64"}
	if l := amd64Level(); l > 1 {
		p.Variant = "v" + strconv.Itoa(l)
	}
	return p
})

// Host is the platform of runwhp's guests, as Docker's daemon detects its
// own: linux/amd64, with the level of amd64 the processor has, as in
// linux/amd64/v3.
func Host() ocispec.Platform { return host() }

// Default is the platform an image is pulled for when none is asked:
// linux/amd64.
var Default = ocispec.Platform{OS: "linux", Architecture: "amd64"}

// amd64Level is the x86-64 microarchitecture level the processor has, 1 to
// 4, as Go's GOAMD64 and containerd number them.
func amd64Level() int {
	x := cpu.X86
	if !(x.HasCX16 && x.HasLAHF && x.HasPOPCNT && x.HasSSE3 && x.HasSSE41 && x.HasSSE42 && x.HasSSSE3) {
		return 1
	}
	if !(x.HasAVX && x.HasAVX2 && x.HasBMI1 && x.HasBMI2 && x.HasF16C && x.HasFMA && x.HasLZCNT && x.HasMOVBE && x.HasOSXSAVE) {
		return 2
	}
	if !(x.HasAVX512F && x.HasAVX512BW && x.HasAVX512CD && x.HasAVX512DQ && x.HasAVX512VL) {
		return 3
	}
	return 4
}

// Matcher matches the platforms of images that serve one asked for, best
// first, as containerd's Only does: an amd64 of a lower level, and 386, for
// amd64; a lower arm variant for arm; and arm for arm64.
type Matcher struct {
	vector []ocispec.Platform
}

// Only is the Matcher of p and the platforms that run on it.
func Only(p ocispec.Platform) Matcher { return Matcher{vector: vector(Normalize(p))} }

// Strict is the Matcher of p alone, as Docker holds an image found locally
// to the platform asked for.
func Strict(p ocispec.Platform) Matcher { return Matcher{vector: []ocispec.Platform{Normalize(p)}} }

// Match reports whether m takes p.
func (m Matcher) Match(p ocispec.Platform) bool { return m.Rank(p) >= 0 }

// Rank is p's place among m's platforms, 0 the best, or -1 if m does not
// take it.
func (m Matcher) Rank(p ocispec.Platform) int {
	n := Normalize(p)
	for i, v := range m.vector {
		if v.OS == n.OS && v.Architecture == n.Architecture && v.Variant == n.Variant {
			return i
		}
	}
	return -1
}

func vector(p ocispec.Platform) []ocispec.Platform {
	out := []ocispec.Platform{p}
	switch p.Architecture {
	case "amd64":
		if l, err := strconv.Atoi(strings.TrimPrefix(p.Variant, "v")); err == nil && l > 1 {
			for l--; l >= 1; l-- {
				q := p
				q.Variant = "v" + strconv.Itoa(l)
				if l == 1 {
					q.Variant = ""
				}
				out = append(out, q)
			}
		}
		out = append(out, ocispec.Platform{OS: p.OS, Architecture: "386"})
	case "arm":
		if v, err := strconv.Atoi(strings.TrimPrefix(p.Variant, "v")); err == nil && v > 5 {
			for v--; v >= 5; v-- {
				q := p
				q.Variant = "v" + strconv.Itoa(v)
				out = append(out, q)
			}
		}
	case "arm64":
		variant := p.Variant
		if variant == "" {
			variant = "v8"
		}
		out = append(out, vector(ocispec.Platform{OS: p.OS, Architecture: "arm", Variant: variant})...)
	}
	return out
}

// Native reports whether runwhp's guests run p's programs themselves,
// without an emulator: Linux's amd64 and 386, and FreeBSD's amd64, each in a
// guest of that system.
func Native(p ocispec.Platform) bool {
	n := Normalize(p)
	return n.OS == "linux" && (n.Architecture == "amd64" || n.Architecture == "386") || n.OS == "freebsd" && n.Architecture == "amd64"
}

// Buildable reports whether runwhp builds images of p, and Builds says of
// which it does.
func Buildable(p ocispec.Platform) bool {
	n := Normalize(p)
	return n.OS == "linux" || n.OS == "freebsd" && n.Architecture == "amd64"
}

const Builds = "runwhp builds images of linux and freebsd/amd64 only"
