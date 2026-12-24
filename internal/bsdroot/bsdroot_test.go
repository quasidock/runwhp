package bsdroot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPath(t *testing.T) {
	root := t.TempDir()
	if got, err := List(root); err != nil || got != nil {
		t.Errorf("an empty store has roots %v, %v", got, err)
	}
	ida, idb := Name([]string{"sha256:a", "sha256:b"}), Name([]string{"sha256:b", "sha256:a"})
	a, b := Path(root, ida), OverPath(root, idb)
	if ida == idb {
		t.Error("the order of the layers makes no difference")
	}
	if Name([]string{"sha256:a", "sha256:b"}) != ida {
		t.Error("the same layers have two names")
	}
	os.MkdirAll(filepath.Dir(a), 0o755)
	for _, p := range []string{a, b, filepath.Join(filepath.Dir(a), "other")} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := List(root); err != nil || len(got) != 2 {
		t.Errorf("the store has roots %v, %v", got, err)
	}
}
