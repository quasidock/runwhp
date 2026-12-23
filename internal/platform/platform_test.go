package platform

import (
	"errors"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"linux/amd64", "linux/amd64"},
		{"linux/x86_64", "linux/amd64"},
		{"linux/amd64/v1", "linux/amd64"},
		{"linux/amd64/v3", "linux/amd64/v3"},
		{"linux/arm64", "linux/arm64"},
		{"linux/aarch64", "linux/arm64"},
		{"linux/arm64/v8", "linux/arm64/v8"},
		{"linux/arm", "linux/arm"},
		{"linux/arm/v7", "linux/arm/v7"},
		{"linux/arm/6", "linux/arm/v6"},
		{"linux/armhf", "linux/arm"},
		{"linux/armel", "linux/arm/v6"},
		{"linux/i386", "linux/386"},
		{"linux/386", "linux/386"},
		{"LINUX/ARM64", "linux/arm64"},
		{"linux/riscv64", "linux/riscv64"},
		{"linux/bogus", "linux/bogus"},
		{"windows/amd64", "windows/amd64"},
		{"arm64", "linux/arm64"},
		{"aarch64", "linux/arm64"},
		{"s390x", "linux/s390x"},
		{"linux", "linux/amd64"},
		{"windows", "windows/amd64"},
	} {
		p, err := Parse(tc.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", tc.in, err)
			continue
		}
		if got := Format(p); got != tc.want {
			t.Errorf("Parse(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		// Docker 29's texts, as S1 recorded them.
		{"bogus", `"bogus": unknown operating system or architecture: invalid argument`},
		{"", `"" is an invalid OS component of "": OSAndVersion specifier component must match`},
		{"linux/a b", `"a b" is an invalid component of "linux/a b"`},
		{"linux/arm64/v8/x", "cannot parse platform specifier"},
		{"linux/*", "wildcards not yet supported"},
	} {
		_, err := Parse(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%q) = %v, want %q", tc.in, err, tc.want)
		}
	}
}

func p(s string) ocispec.Platform {
	parts := strings.Split(s, "/")
	out := ocispec.Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) > 2 {
		out.Variant = parts[2]
	}
	return out
}

func TestOnly(t *testing.T) {
	for _, tc := range []struct {
		want, have string
		rank       int
	}{
		{"linux/amd64", "linux/amd64", 0},
		{"linux/amd64", "linux/386", 1},
		{"linux/amd64", "linux/amd64/v2", -1},
		{"linux/amd64/v3", "linux/amd64/v3", 0},
		{"linux/amd64/v3", "linux/amd64/v2", 1},
		{"linux/amd64/v3", "linux/amd64", 2},
		{"linux/amd64/v3", "linux/386", 3},
		{"linux/amd64/v3", "linux/amd64/v4", -1},
		{"linux/arm64", "linux/arm64/v8", 0},
		{"linux/arm64/v8", "linux/arm64", 0},
		{"linux/arm64", "linux/arm/v8", 1},
		{"linux/arm64", "linux/arm/v7", 2},
		{"linux/arm64", "linux/arm/v5", 4},
		{"linux/arm/v7", "linux/arm", 0},
		{"linux/arm/v7", "linux/arm/v6", 1},
		{"linux/arm/v6", "linux/arm/v7", -1},
		{"linux/arm64", "linux/amd64", -1},
		{"linux/riscv64", "linux/riscv64", 0},
		{"linux/amd64", "windows/amd64", -1},
	} {
		if got := Only(p(tc.want)).Rank(p(tc.have)); got != tc.rank {
			t.Errorf("Only(%s).Rank(%s) = %d, want %d", tc.want, tc.have, got, tc.rank)
		}
	}
}

func TestStrict(t *testing.T) {
	for _, tc := range []struct {
		want, have string
		match      bool
	}{
		{"linux/amd64", "linux/amd64", true},
		{"linux/amd64", "linux/386", false},
		{"linux/arm64", "linux/arm64/v8", true},
		{"linux/arm64/v8", "linux/arm64", true},
		{"linux/arm64", "linux/arm/v7", false},
		{"linux/arm", "linux/arm/v7", true},
		{"linux/amd64", "linux/arm64/v8", false},
	} {
		if got := Strict(p(tc.want)).Match(p(tc.have)); got != tc.match {
			t.Errorf("Strict(%s).Match(%s) = %v", tc.want, tc.have, got)
		}
	}
}

func TestNative(t *testing.T) {
	for s, want := range map[string]bool{
		"linux/amd64": true, "linux/amd64/v3": true, "linux/386": true, "linux/x86_64": true, "freebsd/amd64": true,
		"linux/arm64": false, "linux/arm/v7": false, "linux/riscv64": false, "windows/amd64": false, "freebsd/arm64": false, "openbsd/amd64": false,
	} {
		if got := Native(p(s)); got != want {
			t.Errorf("Native(%s) = %v", s, got)
		}
	}
}

func TestHost(t *testing.T) {
	h := Host()
	if h.OS != "linux" || h.Architecture != "amd64" {
		t.Fatalf("Host() = %s", Format(h))
	}
	if !Only(h).Match(Default) || !Only(h).Match(p("linux/386")) {
		t.Errorf("Host() %s does not take linux/amd64 and linux/386", Format(h))
	}
	t.Logf("host: %s", Format(h))
}
