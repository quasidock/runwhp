package install

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// release makes a folder with a release's files, each holding its name and
// what.
func release(t *testing.T, dir, what string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var sums strings.Builder
	for _, name := range append([]string{"LICENSE"}, Programs...) {
		data := []byte(name + " " + what)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o755); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%x *%s\n", sha256.Sum256(data), name)
	}
	if err := os.WriteFile(filepath.Join(dir, SumsFile), []byte(sums.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVerify(t *testing.T) {
	dir := t.TempDir()
	release(t, dir, "1")
	if d, released, err := Verify(dir); err != nil || !released || len(d) != 0 {
		t.Fatalf("whole: %v %v %v", d, released, err)
	}
	os.WriteFile(filepath.Join(dir, "runwhp-init"), []byte("other"), 0o755)
	os.Remove(filepath.Join(dir, "runwhp.exe"))
	d, _, err := Verify(dir)
	if err != nil || len(d) != 2 || d[0].Error() != "runwhp.exe is missing" || !errors.Is(d[1].Err, ErrChanged) || d[1].Name != "runwhp-init" {
		t.Errorf("damaged: %v %v", d, err)
	}
	os.Remove(filepath.Join(dir, SumsFile))
	if d, released, err := Verify(dir); err != nil || released || len(d) != 1 || d[0].Name != "runwhp.exe" {
		t.Errorf("a build of one's own: %v %v %v", d, released, err)
	}
	line := strings.Repeat("ab", sha256.Size) + " *"
	for name, sums := range map[string]string{
		"empty":        "\n",
		"no hash":      "runwhp.exe\n",
		"short hash":   "abcd *runwhp.exe\n",
		"long hash":    "ab" + line + "runwhp.exe\n",
		"a path up":    line + "../runwhp.exe\n",
		"another path": line + `c:\windows\x` + "\n",
		"a stream":     line + "runwhp.exe:x\n",
		"no name":      line + "\n",
		"a device":     line + "NUL\n",
		"twice":        line + "a\n" + line + "A\n",
		"too few":      line + "runwhp.exe\n",
	} {
		os.WriteFile(filepath.Join(dir, SumsFile), []byte(sums), 0o644)
		if d, _, err := Verify(dir); err == nil {
			t.Errorf("%s: taken, with %v", name, d)
		}
	}
}
