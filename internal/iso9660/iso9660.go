// Package iso9660 makes small ISO 9660 images in memory, of files and empty
// directories in the root directory: what a FreeBSD guest boots from, as its
// stock kernel mounts such a disk with no module, and takes no initramfs.
//
// Names are ISO 9660's own, with no extension: FreeBSD shows them in lower
// case, without the version, and gives every file mode 0555 and root for its
// owner.
package iso9660

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	sectorSize = 2048
	// The volume descriptors follow a system area of 16 sectors, and the
	// path tables, one for each byte order, the descriptors.
	pvdSector   = 16
	pathSector  = 18
	pathSectorM = 19
	rootSector  = 20
)

// ErrReadOnly is what writing to an Image gives.
var ErrReadOnly = errors.New("the ISO 9660 image is read-only")

// File is a file, or with Dir an empty directory, in the root directory.
type File struct {
	Name string // of a to z, 0 to 9, - _ and one dot
	Dir  bool
	Data []byte
}

// Image is an ISO 9660 image, read from the Data of its files, which must
// not change while it is used.
type Image struct {
	size  int64
	parts []part
}

type part struct {
	off  int64
	data []byte
}

// New lays files out as an image, with now for its times.
func New(label string, files []File, now time.Time) (*Image, error) {
	files = slices.Clone(files)
	for i := range files {
		f := &files[i]
		if !validName(f.Name) {
			return nil, fmt.Errorf("%q cannot be a name in the image", f.Name)
		}
		if f.Dir && len(f.Data) > 0 {
			return nil, fmt.Errorf("directory %s has contents", f.Name)
		}
		if int64(len(f.Data)) > 1<<32-1 {
			return nil, fmt.Errorf("%s is too large for the image", f.Name)
		}
		f.Name = strings.ToUpper(f.Name)
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Name, b.Name) })
	for i := 1; i < len(files); i++ {
		if files[i].Name == files[i-1].Name {
			return nil, fmt.Errorf("two files are named %s", strings.ToLower(files[i].Name))
		}
	}

	// The root directory's size decides where the files go, and records do
	// not cross sectors.
	used := recordLen(1) * 2
	for _, f := range files {
		n := recordLen(len(f.identifier()))
		if used%sectorSize+n > sectorSize {
			used = roundUp(used)
		}
		used += n
	}
	rootLen := roundUp(used)
	next := rootSector + rootLen/sectorSize
	at := make([]int, len(files)) // each one's first sector
	for i, f := range files {
		at[i] = next
		if f.Dir {
			next++
		} else {
			next += roundUp(len(f.Data)) / sectorSize
		}
	}

	head := make([]byte, (rootSector*sectorSize)+rootLen)
	root := head[rootSector*sectorSize:]
	w := putRecord(root, "\x00", rootSector, rootLen, true, now)
	w += putRecord(root[w:], "\x01", rootSector, rootLen, true, now)
	paths := []pathEntry{{"\x00", rootSector}}
	img := &Image{size: int64(next) * sectorSize, parts: []part{{0, head}}}
	for i, f := range files {
		if w%sectorSize+recordLen(len(f.identifier())) > sectorSize {
			w = roundUp(w)
		}
		n := len(f.Data)
		if f.Dir {
			n = sectorSize
			dir := make([]byte, sectorSize)
			d := putRecord(dir, "\x00", at[i], sectorSize, true, now)
			putRecord(dir[d:], "\x01", rootSector, rootLen, true, now)
			img.parts = append(img.parts, part{int64(at[i]) * sectorSize, dir})
			paths = append(paths, pathEntry{f.Name, at[i]})
		} else if n > 0 {
			img.parts = append(img.parts, part{int64(at[i]) * sectorSize, f.Data})
		}
		w += putRecord(root[w:], f.identifier(), at[i], n, f.Dir, now)
	}
	pathLen := putPaths(head[pathSector*sectorSize:pathSectorM*sectorSize], binary.LittleEndian, paths)
	if pathLen < 0 {
		return nil, fmt.Errorf("%d directories are too many for the image", len(paths)-1)
	}
	putPaths(head[pathSectorM*sectorSize:rootSector*sectorSize], binary.BigEndian, paths)

	d := head[pvdSector*sectorSize:]
	copy(d, "\x01CD001\x01")
	pad(d[8:40], "")
	pad(d[40:72], strings.ToUpper(label))
	both32(d[80:], next)
	both16(d[120:], 1)
	both16(d[124:], 1)
	both16(d[128:], sectorSize)
	both32(d[132:], pathLen)
	binary.LittleEndian.PutUint32(d[140:], pathSector)
	binary.BigEndian.PutUint32(d[148:], pathSectorM)
	putRecord(d[156:], "\x00", rootSector, rootLen, true, now)
	pad(d[190:813], "") // the volume set, publisher and so on: none
	stamp := now.UTC().Format("20060102150405") + "00\x00"
	copy(d[813:], stamp)
	copy(d[830:], stamp)
	none := strings.Repeat("0", 16) + "\x00"
	copy(d[847:], none)
	copy(d[864:], none)
	d[881] = 1
	copy(head[(pvdSector+1)*sectorSize:], "\xffCD001\x01")
	return img, nil
}

func validName(s string) bool {
	if s == "" || len(s) > 30 || strings.Count(s, ".") > 1 || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
	})
}

// identifier is the file's name in its directory's record: a file's has a
// version, and always a dot.
func (f *File) identifier() string {
	switch {
	case f.Dir:
		return f.Name
	case strings.Contains(f.Name, "."):
		return f.Name + ";1"
	}
	return f.Name + ".;1"
}

func roundUp(n int) int { return (n + sectorSize - 1) / sectorSize * sectorSize }

// recordLen is the length of a directory record whose identifier is n
// bytes: always even.
func recordLen(n int) int { return (33 + n + 1) &^ 1 }

func putRecord(b []byte, id string, sector, size int, dir bool, now time.Time) int {
	n := recordLen(len(id))
	b[0] = byte(n)
	both32(b[2:], sector)
	both32(b[10:], size)
	t := now.UTC()
	copy(b[18:], []byte{byte(t.Year() - 1900), byte(t.Month()), byte(t.Day()), byte(t.Hour()), byte(t.Minute()), byte(t.Second()), 0})
	if dir {
		b[25] = 2
	}
	both16(b[28:], 1)
	b[32] = byte(len(id))
	copy(b[33:], id)
	return n
}

type pathEntry struct {
	id     string
	sector int
}

// putPaths writes a path table, of directories all in the root, and returns
// its length, or -1 if it does not fit.
func putPaths(b []byte, order binary.ByteOrder, paths []pathEntry) int {
	at := 0
	for _, p := range paths {
		n := 8 + (len(p.id)+1)&^1
		if at+n > len(b) {
			return -1
		}
		b[at] = byte(len(p.id))
		order.PutUint32(b[at+2:], uint32(p.sector))
		order.PutUint16(b[at+6:], 1)
		copy(b[at+8:], p.id)
		at += n
	}
	return at
}

func both16(b []byte, v int) {
	binary.LittleEndian.PutUint16(b, uint16(v))
	binary.BigEndian.PutUint16(b[2:], uint16(v))
}

func both32(b []byte, v int) {
	binary.LittleEndian.PutUint32(b, uint32(v))
	binary.BigEndian.PutUint32(b[4:], uint32(v))
}

func pad(b []byte, s string) {
	for i := copy(b, s); i < len(b); i++ {
		b[i] = ' '
	}
}

// Size is the image's size in bytes, whole sectors.
func (m *Image) Size() int64 { return m.size }

// ReadAt reads the image.
func (m *Image) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= m.size {
		return 0, io.EOF
	}
	short := int64(len(p)) > m.size-off
	if short {
		p = p[:m.size-off]
	}
	clear(p)
	end := off + int64(len(p))
	for _, q := range m.parts {
		from, to := max(off, q.off), min(end, q.off+int64(len(q.data)))
		if from < to {
			copy(p[from-off:], q.data[from-q.off:to-q.off])
		}
	}
	if short {
		return len(p), io.EOF
	}
	return len(p), nil
}

// WriteAt refuses: the image is read-only.
func (m *Image) WriteAt(p []byte, off int64) (int, error) { return 0, ErrReadOnly }

// Sync does nothing: there is nothing to write.
func (m *Image) Sync() error { return nil }
