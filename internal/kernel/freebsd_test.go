package kernel

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// fakePVH returns a minimal kernel that boot.ParsePVH accepts.
func fakePVH() []byte {
	le := binary.LittleEndian
	img := make([]byte, 64+2*56)
	copy(img, "\x7fELF")
	img[4], img[5], img[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), 1
	le.PutUint16(img[16:], uint16(elf.ET_EXEC))
	le.PutUint16(img[18:], uint16(elf.EM_X86_64))
	le.PutUint32(img[20:], 1)
	le.PutUint64(img[32:], 64)
	le.PutUint16(img[52:], 64)
	le.PutUint16(img[54:], 56)
	le.PutUint16(img[56:], 2)
	note := []byte("\x04\x00\x00\x00\x04\x00\x00\x00\x12\x00\x00\x00Xen\x00\x00\x00\x20\x00")
	for i, p := range [][5]uint64{{uint64(elf.PT_LOAD), 176, 0x200000, 64, 64}, {uint64(elf.PT_NOTE), 240, 0, uint64(len(note)), uint64(len(note))}} {
		h := img[64+56*i:]
		le.PutUint32(h, uint32(p[0]))
		le.PutUint64(h[8:], p[1])
		le.PutUint64(h[24:], p[2])
		le.PutUint64(h[32:], p[3])
		le.PutUint64(h[40:], p[4])
	}
	return append(append(img, bytes.Repeat([]byte{0x90}, 64)...), note...)
}

func testFreeBSD() *FreeBSDArtifact {
	return &FreeBSDArtifact{Kernel: fakePVH(), Rescue: bytes.Repeat([]byte("rescue "), 1000), Fuse: []byte("fuse"), Null: []byte("null"),
		Licence: []byte("COPYRIGHT"), Source: []byte("src"), Annotations: map[string]string{"org.opencontainers.image.version": "15.2-2"}}
}

func publishFreeBSD(t *testing.T, host string, a *FreeBSDArtifact) Pin {
	t.Helper()
	tag, err := name.NewTag(host + "/runwhp-freebsd:15.2-2")
	if err != nil {
		t.Fatal(err)
	}
	d, err := Push(tag, a)
	if err != nil {
		t.Fatal(err)
	}
	return Pin{Repository: host + "/runwhp-freebsd", Tag: "15.2-2", Digest: d.String()}
}

func TestEnsureFreeBSD(t *testing.T) {
	t.Setenv(FreeBSDEnv, "")
	host, requests := testRegistry(t, nil)
	a := testFreeBSD()
	pin := publishFreeBSD(t, host, a)
	s := Open(t.TempDir())
	ctx := context.Background()
	if _, err := s.EnsureFreeBSD(ctx, pin, false); !errors.Is(err, ErrNotPresent) {
		t.Errorf("without a fetch: %v", err)
	}
	f, err := s.EnsureFreeBSD(ctx, pin, true)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string][]byte{f.Kernel: a.Kernel, f.Rescue: a.Rescue, f.Fuse: a.Fuse, f.Null: a.Null} {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is not what was published: %v", p, err)
		}
	}
	was := requests.Load()
	if again, err := s.EnsureFreeBSD(ctx, pin, false); err != nil || *again != *f || requests.Load() != was {
		t.Errorf("the second time: %+v, %v, %d more requests", again, err, requests.Load()-was)
	}
	// A prune lists and removes it as it does a kernel.
	if ds, err := s.List(); err != nil || len(ds) != 1 || ds[0] != pin.Digest {
		t.Errorf("the store lists %v, %v", ds, err)
	}
	// A build that lacks a file is fetched again.
	for _, p := range []string{f.Kernel, f.Rescue, f.Fuse, f.Null} {
		os.Remove(p)
		if _, err := s.EnsureFreeBSD(ctx, pin, true); err != nil || !fileExists(p) {
			t.Errorf("%s was not fetched again: %v", filepath.Base(p), err)
		}
	}
	// Its own kernel's store takes no artifact of the other kind.
	if _, err := s.Ensure(ctx, pin, true); err == nil {
		t.Error("FreeBSD's artifact was taken for runwhp's kernel")
	}
	if _, err := s.EnsureFreeBSD(ctx, publish(t, host, testArtifact()), true); err == nil {
		t.Error("runwhp's kernel was taken for FreeBSD's artifact")
	}
}

// TestEnsureFreeBSDTampered has a registry change a blob, and an artifact
// say another checksum than its files have.
func TestEnsureFreeBSDTampered(t *testing.T) {
	t.Setenv(FreeBSDEnv, "")
	tamper := false
	host, _ := testRegistry(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !tamper || r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/blobs/") {
				h.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			body[len(body)/2] ^= 1
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			w.Write(body)
		})
	})
	pin := publishFreeBSD(t, host, testFreeBSD())
	tamper = true
	s := Open(t.TempDir())
	if f, err := s.EnsureFreeBSD(context.Background(), pin, true); err == nil {
		t.Errorf("changed files were taken: %+v", f)
	}
	if fileExists(filepath.Join(s.Root, "kernels", "sha256", strings.TrimPrefix(pin.Digest, "sha256:"), FreeBSDKernel)) {
		t.Error("a changed kernel was stored")
	}
	if _, err := gunzip([]byte("not gzip"), ""); err == nil {
		t.Error("what is not gzipped was taken")
	}
}

func TestFreeBSDManifest(t *testing.T) {
	raw, blobs, err := testFreeBSD().Manifest()
	if err != nil {
		t.Fatal(err)
	}
	again, _, _ := testFreeBSD().Manifest()
	var m v1.Manifest
	if err := json.Unmarshal(raw, &m); err != nil || !bytes.Equal(raw, again) || len(m.Layers) != 6 || len(blobs) != 7 {
		t.Errorf("%d layers, %d blobs, %v", len(m.Layers), len(blobs), err)
	}
	for _, k := range FreeBSDSums {
		if len(m.Annotations[k]) != 64 {
			t.Errorf("annotation %s is %q", k, m.Annotations[k])
		}
	}
	bad := testFreeBSD()
	bad.Kernel = []byte("no kernel")
	if _, _, err := bad.Manifest(); err == nil {
		t.Error("what is no kernel was taken")
	}
	for _, drop := range []func(*FreeBSDArtifact){func(a *FreeBSDArtifact) { a.Source = nil }, func(a *FreeBSDArtifact) { a.Fuse = nil }, func(a *FreeBSDArtifact) { a.Null = nil }} {
		bad = testFreeBSD()
		drop(bad)
		if _, _, err := bad.Manifest(); err == nil {
			t.Error("an artifact that lacks a file was taken")
		}
	}
}

func TestFreeBSDEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(FreeBSDEnv, dir)
	s := Open(t.TempDir())
	if _, err := s.EnsureFreeBSD(context.Background(), FreeBSDDefault, true); err == nil {
		t.Error("an empty directory was taken")
	}
	for _, n := range []string{FreeBSDKernel, FreeBSDRescue, FreeBSDFuse, FreeBSDNull} {
		if _, err := s.EnsureFreeBSD(context.Background(), FreeBSDDefault, false); err == nil {
			t.Errorf("a directory without %s was taken", n)
		}
		os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
	}
	f, err := s.EnsureFreeBSD(context.Background(), FreeBSDDefault, false)
	if err != nil || f.Kernel != filepath.Join(dir, FreeBSDKernel) {
		t.Errorf("%+v, %v", f, err)
	}
	if _, err := FreeBSDDefault.Reference(); err != nil {
		t.Errorf("the pin: %v", err)
	}
}
