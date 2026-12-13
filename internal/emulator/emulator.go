// Package emulator fetches the QEMU user emulators that run other
// platforms' binaries in runwhp's guests, and says how a guest's init
// registers them with binfmt_misc.
//
// The emulators are tonistiigi/binfmt's, as Docker Desktop's are: static
// qemu-* binaries in the first layer of its linux/amd64 image, pinned by
// digest. runwhp keeps that layer as an ext4 image, which a guest of
// another platform than the host's gets as one more read-only layer. Its
// init registers each handler with the F flag, so the kernel opens the
// emulator then, and the container's root never needs to hold it.
package emulator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/layer"
	"github.com/quasidock/runwhp/internal/platform"
)

// Pin names the emulators' image: its linux/amd64 manifest, by digest. The
// tag is there for people.
type Pin struct {
	Repository string // such as docker.io/tonistiigi/binfmt
	Tag        string // such as qemu-v10.2.3-68
	Digest     string // the linux/amd64 image manifest's digest
}

// Default is the emulators runwhp fetches unless RUNWHP_EMULATOR names
// others: QEMU 10.2.3, as tonistiigi/binfmt builds it.
var Default = Pin{
	Repository: "docker.io/tonistiigi/binfmt",
	Tag:        "qemu-v10.2.3-68",
	Digest:     "sha256:465d3fdd28d0f2b871ba4b4ec98bd183292e96167f00d9fd40bd249f8632d705",
}

// EnvVar names another source of the emulators: a repository that holds
// Default's image, as a mirror does, or another image by digest.
const EnvVar = "RUNWHP_EMULATOR"

func (p Pin) String() string {
	if p.Tag != "" {
		return p.Tag
	}
	return fmt.Sprintf("%.19s", p.Digest)
}

// Reference is where the pinned image is fetched from.
func (p Pin) Reference() (name.Digest, error) {
	d, err := name.NewDigest(p.Repository + "@" + p.Digest)
	if err != nil {
		return name.Digest{}, fmt.Errorf("emulators %s: %w", p, err)
	}
	return d, nil
}

// FromEnv is the pin RUNWHP_EMULATOR names, or Default.
func FromEnv() (Pin, error) {
	return Parse(os.Getenv(EnvVar))
}

// Parse reads RUNWHP_EMULATOR's value: empty for Default, a repository
// that holds Default's image, or REPOSITORY@sha256:... for another image
// (or an index holding a linux/amd64 one).
func Parse(s string) (Pin, error) {
	if s == "" {
		return Default, nil
	}
	bad := fmt.Errorf("%s=%s: name a repository that holds runwhp's emulators (%s@%s), or an image by digest, REPOSITORY@sha256:...",
		EnvVar, s, Default.Repository, Default.Digest)
	if strings.Contains(s, "@") {
		d, err := name.NewDigest(s)
		if err != nil {
			return Pin{}, bad
		}
		return Pin{Repository: d.Context().Name(), Digest: d.DigestStr()}, nil
	}
	r, err := name.NewRepository(s)
	if err != nil {
		return Pin{}, bad
	}
	return Pin{Repository: r.Name(), Tag: Default.Tag, Digest: Default.Digest}, nil
}

// maxLayer bounds the emulators' layer, which is 81 MB uncompressed.
const maxLayer = 512 << 20

// ErrNotPresent means the emulators are not in the store, and fetching them
// was not allowed.
var ErrNotPresent = errors.New("emulators not present locally")

// Store keeps fetched emulators under Root, beside kernels:
// emulators/sha256/<manifest>/, which holds emulator.json and a layer store
// of the one layer.
type Store struct {
	Root string
	// Progress receives one line per fetch step. nil discards them.
	Progress io.Writer
	// Remote options, for tests.
	RemoteOptions []remote.Option
}

// Open returns the store under root, creating nothing until it is written.
func Open(root string) *Store { return &Store{Root: root} }

// record is emulator.json: what was fetched.
type record struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest"`
	Layer      string `json:"layer"` // the layer's diffID
}

const recordName = "emulator.json"

// Dir is the directory that holds the emulators of the given manifest
// digest.
func (s *Store) Dir(digest string) (string, error) {
	h, err := v1.NewHash(digest)
	if err != nil || h.Algorithm != "sha256" {
		return "", fmt.Errorf("unsupported emulator digest %q", digest)
	}
	return filepath.Join(s.Root, "emulators", "sha256", h.Hex), nil
}

func (s *Store) layers(dir string) *layer.Store {
	return &layer.Store{Dir: dir, Tmp: filepath.Join(s.Root, "tmp")}
}

// Path is the ext4 image of p's emulators, if they are in the store.
func (s *Store) Path(p Pin) (string, error) {
	dir, err := s.Dir(p.Digest)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(dir, recordName))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("runwhp's emulators %s: %w", p, ErrNotPresent)
	} else if err != nil {
		return "", err
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Join(dir, recordName), err)
	}
	ls := s.layers(dir)
	if !ls.Has(rec.Layer) {
		return "", fmt.Errorf("runwhp's emulators %s: %w", p, ErrNotPresent)
	}
	return ls.Path(rec.Layer)
}

// Ensure returns the path of p's emulators' ext4 image, fetching them
// first if they are not in the store and allowFetch is true. Stored ones
// are never fetched again: their digest cannot change.
func (s *Store) Ensure(ctx context.Context, p Pin, allowFetch bool) (string, error) {
	if path, err := s.Path(p); err == nil || !errors.Is(err, ErrNotPresent) {
		return path, err
	}
	if !allowFetch {
		return "", fmt.Errorf("runwhp's emulators %s: %w", p, ErrNotPresent)
	}
	ref, err := p.Reference()
	if err != nil {
		return "", err
	}
	dir, err := s.Dir(p.Digest)
	if err != nil {
		return "", err
	}
	s.progressf("pulling emulators %s (%s)", p, p.Repository)
	opts := append([]remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(image.Keychain)}, s.RemoteOptions...)
	img, err := fetchImage(ref, opts)
	if err != nil {
		return "", fmt.Errorf("pulling emulators %s: %w", p, err)
	}
	cf, err := img.ConfigFile()
	if err != nil {
		return "", fmt.Errorf("pulling emulators %s: configuration: %w", p, err)
	}
	ls, err := img.Layers()
	if err != nil {
		return "", fmt.Errorf("pulling emulators %s: %w", p, err)
	}
	if len(ls) == 0 || len(cf.RootFS.DiffIDs) != len(ls) {
		return "", fmt.Errorf("pulling emulators %s: the image has no layer of emulators", p)
	}
	l, diffID := ls[0], cf.RootFS.DiffIDs[0].String()
	if size, err := l.Size(); err == nil {
		d, _ := l.Digest()
		s.progressf("  %.19s  fetching %.1f MB", d, float64(size)/1e6)
	}
	store := s.layers(dir)
	// A download cut short, as a CDN resetting the connection cuts one, is
	// tried again, as the kernel's is.
	for try := 1; ; try++ {
		err = s.fetchLayer(store, l, diffID)
		if err == nil || try == fetchTries || ctx.Err() != nil {
			break
		}
		s.progressf("  %.19s  %v; trying again", diffID, err)
		time.Sleep(time.Duration(try) * time.Second)
	}
	if err != nil {
		return "", fmt.Errorf("pulling emulators %s: %w", p, err)
	}
	data, _ := json.Marshal(record{Repository: p.Repository, Tag: p.Tag, Digest: p.Digest, Layer: diffID})
	if err := writeFile(filepath.Join(dir, recordName), data, filepath.Join(s.Root, "tmp")); err != nil {
		return "", err
	}
	s.progressf("pulled emulators %s (%s)", p, p.Digest)
	return s.Path(p)
}

// fetchTries is how many times the layer's download is tried.
const fetchTries = 3

// fetchImage is ref's image, checked against its digest; of an index, its
// linux/amd64 image.
func fetchImage(ref name.Digest, opts []remote.Option) (v1.Image, error) {
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(desc.Manifest); "sha256:"+hex.EncodeToString(sum[:]) != ref.DigestStr() {
		return nil, fmt.Errorf("the manifest does not match its digest")
	}
	if !desc.MediaType.IsIndex() {
		return desc.Image()
	}
	idx, err := desc.ImageIndex()
	if err != nil {
		return nil, err
	}
	im, err := idx.IndexManifest()
	if err != nil {
		return nil, err
	}
	for _, c := range im.Manifests {
		if c.Platform != nil && c.MediaType.IsImage() && c.Platform.OS == "linux" && c.Platform.Architecture == "amd64" {
			return idx.Image(c.Digest)
		}
	}
	return nil, &image.NoMatchError{Want: platform.Default}
}

func (s *Store) fetchLayer(store *layer.Store, l v1.Layer, diffID string) error {
	rc, err := l.Uncompressed()
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = store.Put(diffID, &limitReader{r: rc, n: maxLayer})
	return err
}

// limitReader fails a read past n bytes, rather than ending the stream
// there as io.LimitReader does.
type limitReader struct {
	r io.Reader
	n int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, fmt.Errorf("the emulators' layer is larger than %d MB", maxLayer>>20)
	}
	return n, err
}

// writeFile writes a file whole, by a rename from tmp.
func writeFile(path string, data []byte, tmp string) error {
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(tmp, "emulator-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s *Store) progressf(format string, a ...any) {
	if s.Progress != nil {
		fmt.Fprintf(s.Progress, format+"\n", a...)
	}
}

// List returns the digests of the emulators in the store, as "sha256:HEX".
func (s *Store) List() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "emulators", "sha256"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if h, err := v1.NewHash("sha256:" + e.Name()); err == nil && e.IsDir() {
			out = append(out, h.String())
		}
	}
	return out, nil
}

// Remove removes emulators from the store. A guest holding their layer
// open keeps it, and fails the removal.
func (s *Store) Remove(digest string) error {
	dir, err := s.Dir(digest)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Handler is one binfmt_misc registration: which ELF files an emulator
// runs, as tonistiigi/binfmt registers it.
type Handler struct {
	Name        string // the entry's name, the emulator's file name too
	Magic, Mask string // hex, matched against a file's first bytes
	// Architectures are the platforms' it serves.
	Architectures []string
}

// Flags are the handlers' flags: P, as this QEMU takes the program's argv0
// before its arguments; O and C, so a setuid program's credentials are its
// own; F, so the kernel opens the emulator at registration, and the
// container's root needs no copy.
const Flags = "POCF"

// Handlers are the emulators the pinned image holds, but i386's: 386 runs
// natively.
var Handlers = []Handler{
	{"qemu-aarch64", "7f454c460201010000000000000000000200b700", "ffffffffffffff00fffffffffffffffffeffffff", []string{"arm64"}},
	{"qemu-arm", "7f454c4601010100000000000000000002002800", "ffffffffffffff00fffffffffffffffffeffffff", []string{"arm"}},
	{"qemu-loongarch64", "7f454c4602010100000000000000000002000201", "fffffffffffffffc00fffffffffffffffeffffff", []string{"loong64"}},
	{"qemu-mips64", "7f454c4602020100000000000000000000020008", "ffffffffffffff0000fffffffffffffffffeffff", []string{"mips64"}},
	{"qemu-mips64el", "7f454c4602010100000000000000000002000800", "ffffffffffffff0000fffffffffffffffeffffff", []string{"mips64le"}},
	{"qemu-ppc64le", "7f454c4602010100000000000000000002001500", "ffffffffffffff00fffffffffffffffffeffff00", []string{"ppc64le"}},
	{"qemu-riscv64", "7f454c460201010000000000000000000200f300", "ffffffffffffff00fffffffffffffffffeffffff", []string{"riscv64"}},
	{"qemu-s390x", "7f454c4602020100000000000000000000020016", "ffffffffffffff00fffffffffffffffffffeffff", []string{"s390x"}},
}

// Interpreter is the emulator's path in the layer.
func (h Handler) Interpreter() string { return "/usr/bin/" + h.Name }

// Binfmt is h as init registers it.
func (h Handler) Binfmt() guestspec.Binfmt {
	return guestspec.Binfmt{Name: h.Name, Magic: h.Magic, Mask: h.Mask, Interpreter: h.Interpreter(), Flags: Flags}
}

// Binfmts are the handlers as init registers them: all of them for p nil,
// as a guest's own container has them, else those that serve p.
func Binfmts(p *ocispec.Platform) []guestspec.Binfmt {
	var out []guestspec.Binfmt
	for _, h := range Handlers {
		if p == nil || h.serves(*p) {
			out = append(out, h.Binfmt())
		}
	}
	return out
}

func (h Handler) serves(p ocispec.Platform) bool {
	p = platform.Normalize(p)
	for _, a := range h.Architectures {
		if a == p.Architecture {
			return true
		}
	}
	return false
}

// Needed reports whether a container of platform p needs the emulators:
// whether it is not one the host runs natively.
func Needed(p ocispec.Platform) bool { return !platform.Native(p) }

// Serves reports whether one of the handlers runs p's binaries.
func Serves(p ocispec.Platform) bool { return len(Binfmts(&p)) > 0 }
