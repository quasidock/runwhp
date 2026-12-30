//go:build windows

package install

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/quasidock/runwhp/internal/selfexe"
)

// Layout is where a runwhp is installed.
type Layout struct {
	Root string // an absolute path on a local drive
}

// DefaultRoot is where runwhp is installed unless told: with the user's
// other programs, in %LOCALAPPDATA%\Programs.
func DefaultRoot() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "Programs", "runwhp"), nil
}

// Versions is the folder of the versions' own.
func (l Layout) Versions() string { return filepath.Join(l.Root, versions) }

// Version is the folder that has version.
func (l Layout) Version(name string) string { return filepath.Join(l.Versions(), name) }

// Bin is the folder that is on PATH.
func (l Layout) Bin() string { return filepath.Join(l.Root, "bin") }

// Program is the runwhp.exe there, whichever version's it is.
func (l Layout) Program() string { return filepath.Join(l.Bin(), program) }

const (
	program  = "runwhp.exe"
	versions = "versions"
)

// Of returns the layout that the program at path is installed in, and the
// name of its version's folder.
func Of(path string) (l Layout, version string, ok bool) {
	dir := filepath.Dir(selfexe.Real(path))
	if !strings.EqualFold(filepath.Base(filepath.Dir(dir)), versions) {
		return l, "", false
	}
	l = Layout{filepath.Dir(filepath.Dir(dir))}
	if fi, err := os.Stat(l.Bin()); err != nil || !fi.IsDir() {
		return l, "", false
	}
	return l, filepath.Base(dir), true
}

// Installed is the name of the version in use, or empty.
func (l Layout) Installed() string {
	if _, err := os.Stat(l.Program()); err != nil {
		return ""
	}
	of, version, ok := Of(l.Program())
	if !ok || !strings.EqualFold(of.Root, l.Root) {
		return ""
	}
	return version
}

// Free returns an error if runwhp cannot be installed at l, as something
// else is there.
func (l Layout) Free() error {
	if !filepath.IsAbs(l.Root) || strings.HasPrefix(l.Root, `\\`) {
		return fmt.Errorf("%s is not a folder on a drive of this computer", l.Root)
	}
	entries, err := os.ReadDir(l.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && strings.EqualFold(e.Name(), versions) {
			return nil
		}
	}
	if len(entries) > 0 && !(len(entries) == 1 && entries[0].Name() == lockName) {
		return fmt.Errorf("%s has files in it that are not runwhp's: give a folder that is empty, or not there", l.Root)
	}
	return nil
}

// Lock is the file the setup that runs holds.
func (l Layout) Lock() string { return filepath.Join(l.Root, lockName) }

// lockName is the file at the root that the setup that runs holds.
const lockName = "setup.lock"

// aside is what the names begin with that bin\runwhp.exe gets as another
// version's takes its place.
const aside = "runwhp-before-"

// Use makes bin\runwhp.exe the one of version. The one before gets another
// name rather than being replaced: Windows would go on giving the path of
// the processes that run it as bin\runwhp.exe, which then is the new one's,
// while it follows a renaming. For a moment, a tenth of a millisecond, there
// is no bin\runwhp.exe.
func (l Layout) Use(version string) error {
	if l.Installed() == version {
		return nil
	}
	if err := os.MkdirAll(l.Bin(), 0o755); err != nil {
		return err
	}
	next := filepath.Join(l.Bin(), aside+rand.Text()+".exe")
	was := os.Rename(l.Program(), next)
	if was != nil && !errors.Is(was, os.ErrNotExist) {
		return was
	}
	if err := os.Link(filepath.Join(l.Version(version), program), l.Program()); err != nil {
		if was == nil {
			os.Rename(next, l.Program())
		}
		return fmt.Errorf("%w; runwhp is installed on NTFS or ReFS, as Windows itself is", err)
	}
	return nil
}

// Place copies the release in src into a folder of its own among the
// versions, and returns the folder's name: version, or if another release of
// that name is there, version.2 and on, since files are never changed where
// a runwhp may be using them. A release that is there already is left as it
// is.
func (l Layout) Place(src, version string) (string, error) {
	damage, released, err := Verify(src)
	switch {
	case err != nil:
		return "", err
	case !released:
		return "", fmt.Errorf("%s has no %s: it is not a release of runwhp", src, SumsFile)
	case len(damage) > 0:
		var says []string
		for _, d := range damage {
			says = append(says, d.Error())
		}
		return "", fmt.Errorf("%s is not whole: %s", src, strings.Join(says, ", "))
	}
	list, err := os.ReadFile(filepath.Join(src, SumsFile))
	if err != nil {
		return "", err
	}
	sums, err := parseSums(list)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(l.Versions(), 0o755); err != nil {
		return "", err
	}
	name := version
	for n := 2; ; n++ {
		err := os.Mkdir(l.Version(name), 0o755)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		there, err := os.ReadFile(filepath.Join(l.Version(name), SumsFile))
		if err == nil && string(there) == string(list) {
			if damage, _, err := Verify(l.Version(name)); err == nil && len(damage) == 0 {
				return name, nil
			}
		}
		name = fmt.Sprintf("%s.%d", version, n)
	}
	// The list goes last: a folder without one is of a setup that was cut
	// short.
	for _, s := range sums {
		if err := copyFile(filepath.Join(src, s.name), filepath.Join(l.Version(name), s.name), s.hash); err != nil {
			os.RemoveAll(l.Version(name))
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(l.Version(name), SumsFile), list, 0o644); err != nil {
		os.RemoveAll(l.Version(name))
		return "", err
	}
	return name, nil
}

// copyFile copies a file whose hash is known, checking what it copies.
func copyFile(from, to string, want [sha256.Size]byte) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.CopyBuffer(out, io.TeeReader(in, h), make([]byte, 1<<20))
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("copying %s: %w", filepath.Base(from), err)
	}
	if [sha256.Size]byte(h.Sum(nil)) != want {
		return Damage{filepath.Base(from), ErrChanged}
	}
	return nil
}

// Process is a program that runs.
type Process struct {
	Pid  int
	Path string
}

// Running lists the processes that run a program within dir, but not this
// one.
func Running(dir string) ([]Process, error) {
	prefix := strings.ToLower(strings.TrimRight(dir, `\`)) + `\`
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	var out []Process
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == uint32(os.Getpid()) {
			continue
		}
		if p := selfexe.ImagePath(int(e.ProcessID)); strings.HasPrefix(strings.ToLower(p), prefix) {
			out = append(out, Process{int(e.ProcessID), p})
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return out, nil
}

// removeSoon removes dir, trying for a moment more: an antivirus may still be
// reading what was just closed.
func removeSoon(dir string) (err error) {
	for range 20 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// Sweep removes the versions no process runs from but keep, and returns
// what it removed and what it left. The caller holds the setup's lock.
func (l Layout) Sweep(keep ...string) (removed, busy []string, err error) {
	entries, err := os.ReadDir(l.Versions())
	if err != nil {
		return nil, nil, err
	}
	running, err := Running(l.Root)
	if err != nil {
		return nil, nil, err
	}
	// The names of versions before go once nothing runs by them, and a
	// version once nothing runs from it, by whichever name.
	links, _ := filepath.Glob(filepath.Join(l.Bin(), aside+"*.exe"))
	for _, link := range links {
		if !slices.ContainsFunc(running, func(p Process) bool { return strings.EqualFold(p.Path, link) }) {
			os.Remove(link) // or next time
		}
	}
	for _, e := range entries {
		dir := l.Version(e.Name())
		if !e.IsDir() || slices.ContainsFunc(keep, func(k string) bool { return strings.EqualFold(k, e.Name()) }) {
			continue
		}
		if slices.ContainsFunc(running, func(p Process) bool { return strings.EqualFold(filepath.Dir(selfexe.Real(p.Path)), dir) }) {
			busy = append(busy, e.Name())
			continue
		}
		if err := removeSoon(dir); err != nil {
			busy = append(busy, e.Name()) // what is left goes next time
			continue
		}
		removed = append(removed, e.Name())
	}
	return removed, busy, nil
}
