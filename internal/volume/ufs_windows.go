//go:build windows

package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/quasidock/runwhp/internal/disk"
	"github.com/quasidock/runwhp/internal/ext4"
	"github.com/quasidock/runwhp/internal/storefile"
)

// sharedHint is how to make a volume that containers of both systems use, and
// several of FreeBSD's at once.
const sharedHint = "for several containers at once, or Linux ones too, make a volume with 'runwhp volume create --opt shared=true NAME'"

// ErrUFS is why a Linux container cannot have volume v, a disk with FreeBSD's
// file system, which one container uses at a time.
func ErrUFS(v *Volume) error {
	return fmt.Errorf("volume %s is one FreeBSD container's at a time: it has FreeBSD's file system, UFS; %s", v.Name, sharedHint)
}

// UFSInUse is why a second FreeBSD container cannot have volume v while
// the container called holder, if that is known, has it.
func UFSInUse(v *Volume, holder string) error {
	return &InUseError{Name: v.Name, Holder: holder, Hint: "it has FreeBSD's file system, UFS, which one container uses at a time; " + sharedHint}
}

// ForFreeBSD returns the volume called name for a FreeBSD container to
// use. One made without saying what for, as Docker's clients make a
// project's volumes before its containers, has Linux's file system: while
// nothing has ever mounted it, it is made FreeBSD's, as a disk of its own is
// faster. Any other keeps the file system it has, and the container is
// served its files.
func (s *Store) ForFreeBSD(name string) (*Volume, error) {
	unlock, err := s.lock(name)
	if err != nil {
		return nil, err
	}
	defer unlock()
	v, err := s.Get(name)
	if err != nil || v.Kind() != KindDisk || v.Shared || v.Served {
		return v, err
	}
	for deadline := time.Now().Add(heldForAMoment); ; time.Sleep(20 * time.Millisecond) {
		if err = s.makeUFS(v); !errors.Is(err, disk.ErrInUse) || time.Now().After(deadline) {
			break
		}
	}
	if errors.Is(err, disk.ErrInUse) || errors.Is(err, errUsed) {
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	return s.Get(name)
}

// heldForAMoment is how long a program that only looks at a new disk, such
// as a virus scanner, is given to let it go, rather than taken for a
// container.
const heldForAMoment = 500 * time.Millisecond

// lock holds the volume called name against others that change what it is.
func (s *Store) lock(name string) (func(), error) {
	if err := CheckName(name); err != nil {
		return nil, err
	}
	if _, err := os.Stat(s.dir(name)); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return storefile.Lock(ctx, filepath.Join(s.dir(name), "volume"))
}

// Use says that a container starts with the volume called name, which was
// made FreeBSD's when the container was made, or puts files in it. It
// reports false if the volume has been made one for several since: the
// container has to be given that.
func (s *Store) Use(name string) (bool, error) {
	unlock, err := s.lock(name)
	if err != nil {
		return false, err
	}
	defer unlock()
	v, err := s.Get(name)
	if err != nil || !v.Fresh {
		return err == nil && v.Kind() == KindUFS, err
	}
	v.Fresh = false
	return true, v.write()
}

// ShareFresh makes the volume called name, which was made FreeBSD's for the
// first container made with it, one that containers of both systems use at
// once, unless a container has used it: Docker Compose makes all of a
// project's containers before it starts any. What a container has that was
// made with it is given up: see Use. It reports whether it did.
func (s *Store) ShareFresh(name string) (*Volume, bool, error) {
	unlock, err := s.lock(name)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	v, err := s.Get(name)
	if err != nil || !v.Fresh {
		return v, false, err
	}
	old := v.Disk()
	n := *v
	n.UFS, n.Fresh, n.Served = false, false, true
	if err := os.Remove(n.Disk()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, false, err
	}
	if err = makeDisk(&n); err == nil {
		err = n.write()
	}
	if err != nil {
		return nil, false, fmt.Errorf("volume %s: %w", v.Name, err)
	}
	os.Remove(old) // or with the volume, if a container still has it
	return &n, true, nil
}

func (v *Volume) write() error {
	data, _ := json.MarshalIndent(v, "", "  ")
	return storefile.Replace(filepath.Join(v.dir, "volume.json"), append(data, '\n'))
}

// errUsed is what makeUFS gives for a volume that has been mounted.
var errUsed = errors.New("the volume has been used")

// makeUFS gives v, a volume with Linux's file system that nothing has used, a
// disk for FreeBSD's, which the first guest makes there. Holding its disk
// keeps every container from it meanwhile.
func (s *Store) makeUFS(v *Volume) error {
	old := v.Disk()
	f, err := disk.OpenOnce(old, disk.Exclusive)
	if err != nil {
		return err
	}
	st, err := ext4.ReadState(f)
	if err == nil && st.Mounted {
		err = errUsed
	}
	if err != nil {
		f.Close()
		return err
	}
	n := *v
	n.UFS, n.Fresh = true, true
	// One left by a runwhp that died here is of no use to anybody.
	if err := os.Remove(n.Disk()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		f.Close()
		return err
	}
	err = makeDisk(&n)
	if err == nil {
		err = n.write()
	}
	f.Close()
	if err != nil {
		return fmt.Errorf("volume %s: %w", v.Name, err)
	}
	os.Remove(old) // else it stays, empty, until the volume goes
	return nil
}
