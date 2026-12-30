//go:build windows

package install

import (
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
func (l Layout) Versions() string { return filepath.Join(l.Root, "versions") }

// Version is the folder that has version.
func (l Layout) Version(name string) string { return filepath.Join(l.Versions(), name) }

// Current is the junction that leads to the version in use.
func (l Layout) Current() string { return filepath.Join(l.Root, "current") }

// Of returns the layout that the program at path, a version's, is installed
// in, and the name of its version's folder.
func Of(path string) (l Layout, version string, ok bool) {
	dir := filepath.Dir(path)
	versions := filepath.Dir(dir)
	if !strings.EqualFold(filepath.Base(versions), "versions") {
		return l, "", false
	}
	l = Layout{filepath.Dir(versions)}
	if _, err := junctionTarget(l.Current()); err != nil {
		return l, "", false
	}
	return l, filepath.Base(dir), true
}

// Installed is the name of the version current leads to, or empty.
func (l Layout) Installed() string {
	target, err := junctionTarget(l.Current())
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

// Use has current lead to version, in a single step: a runwhp started at any
// moment is one or the other.
func (l Layout) Use(version string) error {
	if fi, err := os.Lstat(l.Current()); err == nil {
		if _, jerr := junctionTarget(l.Current()); jerr != nil {
			// An empty folder may become one, as one whose making was cut
			// short.
			if entries, err := os.ReadDir(l.Current()); !fi.IsDir() || err != nil || len(entries) > 0 {
				return fmt.Errorf("%s is there, and is not runwhp's", l.Current())
			}
		}
	}
	return setJunction(l.Current(), l.Version(version))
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
		if p := ImagePath(int(e.ProcessID)); strings.HasPrefix(strings.ToLower(p), prefix) {
			out = append(out, Process{int(e.ProcessID), p})
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return out, nil
}

// ImagePath is the program the process pid runs, or empty.
func ImagePath(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1<<15)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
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
	running, err := Running(l.Versions())
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		dir := l.Version(e.Name())
		if !e.IsDir() || slices.ContainsFunc(keep, func(k string) bool { return strings.EqualFold(k, e.Name()) }) {
			continue
		}
		if slices.ContainsFunc(running, func(p Process) bool { return strings.EqualFold(filepath.Dir(p.Path), dir) }) {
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
