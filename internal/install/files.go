package install

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Programs are the files runwhp is made of, all in one folder.
var Programs = []string{"runwhp.exe", "runwhp-compose.exe", "containerd-shim-runwhp-v1.exe", "runwhp-init", "runwhp-init-freebsd", "runwhp-buildkitd"}

// SumsFile lists a release's files, as sha256sum writes them.
const SumsFile = "SHA256SUMS"

// ErrChanged is a file that is not as it was released.
var ErrChanged = errors.New("not as it was released")

// Damage is a file of a release's that is missing or changed.
type Damage struct {
	Name string
	Err  error // os.ErrNotExist or ErrChanged, or why it could not be read
}

func (d Damage) Error() string {
	if errors.Is(d.Err, os.ErrNotExist) {
		return d.Name + " is missing"
	}
	return fmt.Sprintf("%s: %v", d.Name, d.Err)
}

// sum is a line of SHA256SUMS.
type sum struct {
	name string
	hash [sha256.Size]byte
}

// parseSums reads what SHA256SUMS holds. A name is a plain file's: the list
// comes with a download, and must not reach outside its folder.
func parseSums(data []byte) ([]sum, error) {
	var sums []sum
	seen := map[string]bool{}
	for in := bufio.NewScanner(bytes.NewReader(data)); in.Scan(); {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		h, name, ok := strings.Cut(line, " ")
		name = strings.TrimPrefix(strings.TrimPrefix(name, " "), "*")
		var s sum
		if n, err := hex.Decode(s.hash[:], []byte(h[:min(len(h), 2*sha256.Size)])); !ok || err != nil || n != sha256.Size || len(h) != 2*sha256.Size {
			return nil, fmt.Errorf("%s: %q is not a line of checksums", SumsFile, line)
		}
		if name == "" || strings.ContainsAny(name, `/\:`) || name == "." || name == ".." || !filepath.IsLocal(name) {
			return nil, fmt.Errorf("%s: %q is not a file's name", SumsFile, name)
		}
		if k := strings.ToLower(name); seen[k] {
			return nil, fmt.Errorf("%s lists %s twice", SumsFile, name)
		} else {
			seen[k] = true
		}
		s.name = name
		sums = append(sums, s)
	}
	if len(sums) == 0 {
		return nil, fmt.Errorf("%s is empty", SumsFile)
	}
	return sums, nil
}

// Verify compares the files in dir with its SHA256SUMS, and returns those
// that are missing or changed. released is false if it has none, as a build
// of one's own, whose programs are only looked for.
func Verify(dir string) (damage []Damage, released bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, SumsFile))
	if errors.Is(err, os.ErrNotExist) {
		for _, name := range Programs {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				damage = append(damage, Damage{name, err})
			}
		}
		return damage, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	sums, err := parseSums(data)
	if err != nil {
		return nil, true, err
	}
	have := map[string]bool{}
	for _, s := range sums {
		have[s.name] = true
	}
	for _, name := range Programs {
		if !have[name] {
			return nil, true, fmt.Errorf("%s does not list %s", SumsFile, name)
		}
	}
	errs := make([]error, len(sums))
	var wg sync.WaitGroup
	for i, s := range sums {
		wg.Go(func() {
			got, err := hashFile(filepath.Join(dir, s.name))
			if err == nil && got != s.hash {
				err = ErrChanged
			}
			errs[i] = err
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			damage = append(damage, Damage{sums[i].name, err})
		}
	}
	return damage, true, nil
}

func hashFile(path string) (h [sha256.Size]byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return h, err
	}
	defer f.Close()
	w := sha256.New()
	if _, err := io.Copy(w, f); err != nil {
		return h, err
	}
	w.Sum(h[:0])
	return h, nil
}
