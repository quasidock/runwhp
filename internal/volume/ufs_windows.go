//go:build windows

package volume

import (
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

// WrongSystem is why a container cannot have volume v: a FreeBSD container
// needs one with UFS, or a host folder, and a Linux container one without
// UFS.
func WrongSystem(v *Volume, freebsd bool) error {
	switch {
	case freebsd && v.Kind() == KindTmpfs:
		return fmt.Errorf("volume %s is of type tmpfs, which FreeBSD containers do not take yet: use --tmpfs", v.Name)
	case freebsd && (v.Shared || v.Served):
		return fmt.Errorf("volume %s is shared by its containers, which FreeBSD containers cannot do", v.Name)
	case freebsd:
		return fmt.Errorf("volume %s is for Linux containers: a FreeBSD container takes a volume no Linux container has used, or one made with 'runwhp volume create -o type=ufs NAME'", v.Name)
	}
	return fmt.Errorf("volume %s is for FreeBSD containers: it has FreeBSD's file system, UFS", v.Name)
}

// ForFreeBSD returns the volume called name for a FreeBSD container to
// use. One made without saying what for, as Docker's clients make a
// project's volumes before its containers, has Linux's file system: while
// nothing has ever mounted it, it is made FreeBSD's.
func (s *Store) ForFreeBSD(name string) (*Volume, error) {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		v, err := s.Get(name)
		if err != nil {
			return nil, err
		}
		switch {
		case v.Kind() == KindUFS || v.Kind() == KindBind:
			return v, nil
		case v.Kind() != KindDisk || v.Shared || v.Served:
			return nil, WrongSystem(v, true)
		}
		err = s.makeUFS(v)
		if err == nil {
			return s.Get(name)
		}
		// Another container may be making it so at this moment.
		if !errors.Is(err, disk.ErrInUse) && !errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			if errors.Is(err, disk.ErrInUse) {
				err = WrongSystem(v, true)
			}
			return nil, err
		}
	}
}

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
		err = WrongSystem(v, true)
	}
	if err != nil {
		f.Close()
		return err
	}
	n := *v
	n.UFS = true
	// One left by a runwhp that died here is of no use to anybody.
	if err := os.Remove(n.Disk()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		f.Close()
		return err
	}
	err = makeDisk(&n)
	if err == nil {
		data, _ := json.MarshalIndent(&n, "", "  ")
		err = storefile.Replace(filepath.Join(v.dir, "volume.json"), append(data, '\n'))
	}
	f.Close()
	if err != nil {
		return fmt.Errorf("volume %s: %w", v.Name, err)
	}
	os.Remove(old) // else it stays, empty, until the volume goes
	return nil
}
