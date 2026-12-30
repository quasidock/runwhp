// Pack finishes a release: in the folder with runwhp's programs it writes the
// licences of all they are built from and SHA256SUMS, and makes a zip of it.
// The same files give the same zip, wherever it runs: see release/build.sh.
//
//	go run ./release/pack -dir DIR -zip FILE -time RFC3339
//	go run ./release/pack -sums DIR
//
// The second form writes the SHA256SUMS of the files a release publishes.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/quasidock/runwhp/internal/install"
)

const (
	notices = "THIRD-PARTY-NOTICES.txt"
	folder  = "runwhp" // in the zip
)

// builds are what the programs are built from: the module's folder, the
// system, the tags and the packages.
var builds = []struct{ dir, goos, tags, pkg string }{
	{".", "windows", "", "./cmd/..."},
	{".", "windows", "compose", "./cmd/runwhp"},
	{".", "linux", "", "./guest/init"},
	{".", "freebsd", "", "./guest/init-freebsd"},
	{"guest/buildkitd", "linux", "", "."},
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("pack: ")
	dir := flag.String("dir", "", "the folder with the programs")
	out := flag.String("zip", "", "the zip to write")
	at := flag.String("time", "", "when the release's commit was made, which the zip's files are of")
	sums := flag.String("sums", "", "write this folder's SHA256SUMS instead")
	flag.Parse()
	if *sums != "" {
		if err := writeSums(*sums); err != nil {
			log.Fatal(err)
		}
		return
	}
	when, err := time.Parse(time.RFC3339, *at)
	if *dir == "" || *out == "" || err != nil {
		flag.Usage()
		os.Exit(2)
	}
	text, err := licences()
	if err == nil {
		err = os.WriteFile(filepath.Join(*dir, notices), crlf(text), 0o644)
	}
	if err == nil {
		err = writeSums(*dir)
	}
	if err == nil {
		err = check(*dir)
	}
	if err == nil {
		err = writeZip(*out, *dir, when)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// check has setup's own eyes look at the release.
func check(dir string) error {
	damage, released, err := install.Verify(dir)
	if err != nil {
		return err
	}
	if !released || len(damage) > 0 {
		return fmt.Errorf("setup would refuse %s: %v", dir, damage)
	}
	return nil
}

func crlf(text []byte) []byte {
	text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(text, []byte("\n"), []byte("\r\n"))
}

func files(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return nil, fmt.Errorf("%s is not a file", filepath.Join(dir, e.Name()))
		}
		names = append(names, e.Name())
	}
	return names, nil // sorted, as ReadDir gives them
}

func writeSums(dir string) error {
	names, err := files(dir)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, name := range names {
		if name == install.SumsFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%x *%s\n", sha256.Sum256(data), name)
	}
	return os.WriteFile(filepath.Join(dir, install.SumsFile), []byte(b.String()), 0o644)
}

func writeZip(path, dir string, when time.Time) error {
	names, err := files(dir)
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	z := zip.NewWriter(f)
	for _, name := range names {
		h := &zip.FileHeader{Name: folder + "/" + name, Method: zip.Deflate, Modified: when.UTC()}
		h.SetMode(0o644)
		w, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		in, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		_, err = io.Copy(w, in)
		in.Close()
		if err != nil {
			return err
		}
	}
	return errors.Join(z.Close(), f.Close())
}

// pkg is what go list says of a package.
type pkg struct {
	ImportPath, Dir string
	Standard        bool
	Module          *struct {
		Path, Version, Dir string
		Main               bool
	}
}

var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)([.-].*)?$`)

// licences is the text of the licences of the modules the programs link, and
// of Go: each module's, and those of the folders of it that packages come
// from, as some modules keep others' code under licences of its own.
func licences() ([]byte, error) {
	texts := map[string]map[string]string{} // by module, then by file
	add := func(module, root, dir string) error {
		if texts[module] == nil {
			texts[module] = map[string]string{}
		}
		for {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if !e.Type().IsRegular() || !licenceFile.MatchString(e.Name()) || strings.HasSuffix(e.Name(), ".go") {
					continue
				}
				path := filepath.Join(dir, e.Name())
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				texts[module][filepath.ToSlash(rel)] = strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
			}
			if rel, err := filepath.Rel(root, dir); err != nil || rel == "." || !filepath.IsLocal(rel) {
				return nil
			}
			dir = filepath.Dir(dir)
		}
	}
	for _, b := range builds {
		cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Dir,Standard,Module", "-tags", b.tags, b.pkg)
		cmd.Dir = filepath.FromSlash(b.dir)
		cmd.Env = append(os.Environ(), "GOOS="+b.goos, "GOARCH=amd64", "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list %s in %s: %w", b.pkg, b.dir, err)
		}
		for d := json.NewDecoder(bytes.NewReader(out)); ; {
			var p pkg
			if err := d.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if p.Standard || p.Module == nil || p.Module.Main || strings.HasPrefix(p.Module.Path, "github.com/quasidock/runwhp") {
				continue
			}
			if err := add(p.Module.Path+" "+p.Module.Version, p.Module.Dir, p.Dir); err != nil {
				return nil, err
			}
		}
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, err
	}
	root := strings.TrimSpace(string(goroot))
	if err := add("Go, its standard library and runtime", root, root); err != nil {
		return nil, err
	}

	var b bytes.Buffer
	b.WriteString("runwhp's programs are built from these, whose licences follow.\n")
	modules := make([]string, 0, len(texts))
	for m := range texts {
		modules = append(modules, m)
	}
	slices.Sort(modules)
	for _, m := range modules {
		fmt.Fprintf(&b, "  %s\n", m)
	}
	for _, m := range modules {
		names := make([]string, 0, len(texts[m]))
		for name := range texts[m] {
			names = append(names, name)
		}
		if !slices.ContainsFunc(names, func(n string) bool {
			return !strings.Contains(n, "/") && !strings.HasPrefix(strings.ToLower(n), "notice")
		}) {
			return nil, fmt.Errorf("%s has no licence: it cannot be in a release", m)
		}
		slices.Sort(names)
		for _, name := range names {
			fmt.Fprintf(&b, "\n%s\n%s: %s\n%[1]s\n\n%[4]s\n", strings.Repeat("=", 78), m, name, texts[m][name])
		}
	}
	return b.Bytes(), nil
}
