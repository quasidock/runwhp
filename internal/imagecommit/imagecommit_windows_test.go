package imagecommit

import (
	"crypto/rand"
	"debug/pe"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

const bufferSymbol = "crypto/internal/fips140/drbg.memory"

// TestLayout checks, against the symbols of a program built and linked as
// runwhp is, that Go's entropy buffer is the last bufferSize bytes of
// .data, where Release looks for it, and that the program, run, gives its
// commit back. A Go release that moves it fails here, rather than having
// Release protect other variables. go test links its own binary without
// symbols; and Windows gives the commit back only when the pages are made
// read-only early in a process's life, within some 300 ms of its start,
// which a test, run after others, cannot count on.
func TestLayout(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "layout.exe")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", exe, "./testdata/layout")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the layout program: %v\n%s", err, out)
	}
	out, err := exec.Command(exe).Output()
	if err != nil {
		t.Fatalf("running the layout program: %v", err)
	}
	var n, before, after uint64
	if _, err := fmt.Sscan(string(out), &n, &before, &after); err != nil {
		t.Fatalf("the layout program printed %q: %v", out, err)
	}
	if n < bufferSize-2*pageSize || before < after+30<<20 {
		t.Errorf("the layout program released %d bytes, and its commit went from %d MiB to %d MiB", n, before>>20, after>>20)
	}
	f, err := pe.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var sym *pe.Symbol
	for _, s := range f.Symbols {
		if s.Name == bufferSymbol {
			sym = s
		}
	}
	if sym == nil {
		t.Fatalf("%s has no %s", exe, bufferSymbol)
	}
	if int(sym.SectionNumber) < 1 || int(sym.SectionNumber) > len(f.Sections) {
		t.Fatalf("%s is in section %d", bufferSymbol, sym.SectionNumber)
	}
	data := f.Sections[sym.SectionNumber-1]
	if data.Name != ".data" {
		t.Fatalf("%s is in %s, not .data", bufferSymbol, data.Name)
	}
	if got, want := sym.Value+bufferSize, data.VirtualSize; got != want {
		t.Fatalf("%s ends at %#x of .data, which is %#x long", bufferSymbol, got, want)
	}

	// Release's reading of the headers finds the same pages.
	h := make([]byte, pageSize)
	r, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.ReadAt(h, 0); err != nil {
		t.Fatal(err)
	}
	base := uintptr(f.OptionalHeader.(*pe.OptionalHeader64).ImageBase)
	start, end, ok := bufferPages(h, base)
	symStart := base + uintptr(data.VirtualAddress) + uintptr(sym.Value)
	if !ok || start < symStart || start-symStart >= pageSize || end > symStart+bufferSize || symStart+bufferSize-end >= pageSize {
		t.Fatalf("pages %#x-%#x (%v) for a buffer at %#x", start, end, ok, symStart)
	}
}

// TestRelease checks that Release makes the buffer read-only in this
// process too, and that crypto/rand works without it.
func TestRelease(t *testing.T) {
	if n := Release(); n < bufferSize-2*pageSize {
		t.Fatalf("released %d bytes", n)
	}
	buf := make([]byte, 64)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
}
