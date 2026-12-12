//go:build windows

// Package untar extracts a tar stream into a directory on Windows as
// go-archive's Unpack does with NoLchown, in far fewer system calls.
//
// go-archive extracts through os.Root, which walks every name from the root
// on each call: a small file costs about eight opens and closes, and they
// run one after another. Here each directory is opened once, relative to its
// parent, and kept; a file is created relative to its directory's handle,
// and written, timed and closed on the same handle by one of several
// workers. 10,000 small files take 1.9 s rather than go-archive's 5.1 s.
//
// Unless Defender scans the process: it then scans each new file as it is
// closed, about 0.8 ms for a small one, one at a time however many threads
// close them, and that is most of the cost (8.1 s against 11.1 s).
//
// Only directories and regular files with plain names, in directories that
// are no links, take that path. Every other entry, and every entry whose
// name is taken or that a link is in the way of, is extracted by go-archive
// itself, once the workers are done: so links are never followed here, and
// what go-archive refuses is refused with its words.
package untar

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/containerd/log"
	"github.com/moby/go-archive"
	"golang.org/x/sys/windows"
)

// Options are the go-archive TarOptions Unpack takes: NoLchown is implied.
type Options struct {
	// NoOverwriteDirNonDir refuses to replace a directory with a
	// non-directory, or the reverse.
	NoOverwriteDirNonDir bool
	// Header, if set, sees each entry's header, its name made local,
	// before the entry is extracted, and may change it: as a remote build
	// context records what each file is and makes a symlink a file.
	Header func(*tar.Header)
}

const (
	workers = 8
	// smallFile is the largest file read whole and handed to a worker;
	// the reader writes a larger one itself.
	smallFile = 1 << 20
	// inflight bounds the bytes read and not yet written.
	inflight = 64 << 20
)

// Unpack extracts the uncompressed tar r into the directory dest.
func Unpack(r io.Reader, dest string, o Options) error {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	rh, err := openRoot(dest)
	if err != nil {
		return err
	}
	u := &unpacker{dest: dest, root: root, opts: o, dirs: map[string]windows.Handle{"": rh}}
	u.cond = sync.NewCond(&u.mu)
	u.jobs = make(chan job, 256)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(u.work)
	}
	err = u.run(tar.NewReader(r))
	close(u.jobs)
	wg.Wait()
	if err == nil {
		err = u.failed()
	}
	if err == nil {
		err = u.dirTimes()
	}
	u.closeDirs()
	windows.CloseHandle(u.dirs[""])
	return err
}

// closeDirs closes the handles on directories below dest.
func (u *unpacker) closeDirs() {
	for k, h := range u.dirs {
		if k != "" {
			windows.CloseHandle(h)
			delete(u.dirs, k)
		}
	}
}

type unpacker struct {
	dest string
	root *os.Root
	opts Options
	// dirs holds a handle on each directory opened, by its path from
	// dest; "" is dest. Each was reached through directories that are no
	// links.
	dirs map[string]windows.Handle
	// times are the directories' entries, in order, to time once the
	// files in them are written, as go-archive does.
	times []dirTime
	// big is the reader's buffer for files larger than smallFile.
	big []byte

	jobs    chan job
	pending sync.WaitGroup

	mu    sync.Mutex
	cond  *sync.Cond
	bytes int64 // read and not yet written
	err   error // the first worker's error
}

type dirTime struct {
	name         string // native, from dest
	atime, mtime int64
	// fast is whether this extracted the directory, rather than
	// go-archive.
	fast bool
}

// job is a created file for a worker to write, time and close.
type job struct {
	h            windows.Handle
	name         string
	data         []byte
	atime, mtime int64
}

func (u *unpacker) work() {
	for j := range u.jobs {
		err := write(j.h, j.data)
		if err == nil {
			err = setTimes(j.h, j.atime, j.mtime)
		}
		if cerr := windows.CloseHandle(j.h); err == nil {
			err = cerr
		}
		u.mu.Lock()
		u.bytes -= int64(len(j.data))
		if err != nil && u.err == nil {
			u.err = &os.PathError{Op: "write", Path: filepath.Join(u.dest, j.name), Err: err}
		}
		u.cond.Broadcast()
		u.mu.Unlock()
		u.pending.Done()
	}
}

func (u *unpacker) failed() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.err
}

// buffer returns n bytes to read a file into, once fewer than inflight are
// waiting to be written.
func (u *unpacker) buffer(n int64) []byte {
	u.mu.Lock()
	for u.bytes > 0 && u.bytes+n > inflight {
		u.cond.Wait()
	}
	u.bytes += n
	u.mu.Unlock()
	return make([]byte, n)
}

func (u *unpacker) run(tr *tar.Reader) error {
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := u.failed(); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			log.G(context.TODO()).Debugf("PAX Global Extended Headers found for %s and ignored", hdr.Name)
			continue
		}
		// go-archive's checks on the name, in its order and words.
		name := path.Clean(strings.TrimLeft(hdr.Name, "/"))
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("invalid entry name %q", hdr.Name)
		}
		hdr.Name = name
		if u.opts.Header != nil {
			u.opts.Header(hdr)
		}
		if err := unrepresentable(hdr); err != nil {
			log.G(context.TODO()).Warnf("Windows: ignoring entry: %v", err)
			continue
		}
		done, err := u.fast(hdr, tr)
		if err != nil {
			return err
		}
		if !done {
			if err := u.slow(hdr, tr); err != nil {
				return err
			}
		}
	}
}

// fast extracts a directory or a regular file with handles, if nothing is
// in its way. It reports false, having changed nothing go-archive would not
// change for the entry too, if go-archive must extract it.
func (u *unpacker) fast(hdr *tar.Header, r io.Reader) (bool, error) {
	if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir {
		return false, nil
	}
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "SCHILY.xattr.") {
			return false, nil
		}
	}
	parts := strings.Split(hdr.Name, "/")
	for _, p := range parts {
		if !plain(p) {
			return false, nil
		}
	}
	atime := filetime(boundTime(latestTime(hdr.AccessTime, hdr.ModTime)))
	mtime := filetime(boundTime(hdr.ModTime))
	if hdr.Typeflag == tar.TypeDir {
		// An existing directory is merged into, as go-archive does.
		if _, ok := u.dir(parts); !ok {
			return false, nil
		}
		// go-archive times it at once, as any entry, and again at the end:
		// if a later entry fails, the first times stay. On a handle of its
		// own, as go-archive's are.
		parent := u.dirs[strings.Join(parts[:len(parts)-1], `\`)]
		h, err := openAt(parent, parts[len(parts)-1], windows.FILE_WRITE_ATTRIBUTES, windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_OPEN, 0)
		if err != nil {
			return true, err
		}
		err = setTimes(h, atime, mtime)
		windows.CloseHandle(h)
		if err != nil {
			return true, err
		}
		u.times = append(u.times, dirTime{strings.Join(parts, `\`), atime, mtime, true})
		return true, nil
	}
	// The parents are opened, or made as go-archive makes implied
	// directories. They are made only where nothing is: so if the entry
	// itself turns out to be in the way of something, go-archive would have
	// found them all there too.
	parent, ok := u.dir(parts[:len(parts)-1])
	if !ok {
		return false, nil
	}
	h, err := createFile(parent, parts[len(parts)-1], hdr.Mode)
	if err != nil {
		// Taken, or refused: go-archive replaces it or says why not.
		return false, nil
	}
	j := job{h: h, name: filepath.FromSlash(hdr.Name), atime: atime, mtime: mtime}
	if hdr.Size <= smallFile {
		j.data = u.buffer(hdr.Size)
		n, err := io.ReadFull(r, j.data)
		if err != nil {
			// Write what there was, as go-archive's copy would have.
			u.mu.Lock()
			u.bytes -= hdr.Size
			u.mu.Unlock()
			werr := write(h, j.data[:n])
			windows.CloseHandle(h)
			if werr != nil {
				return true, werr
			}
			return true, err
		}
	} else {
		if u.big == nil {
			u.big = make([]byte, 1<<20)
		}
		if _, err := io.CopyBuffer(handleWriter(h), r, u.big); err != nil {
			windows.CloseHandle(h)
			return true, err
		}
	}
	u.pending.Add(1)
	u.jobs <- j
	return true, nil
}

// dir returns a handle on the directory parts names, opening each missing
// handle relative to its parent's and making a missing directory. It
// reports false if a component is not a directory or is a link.
func (u *unpacker) dir(parts []string) (windows.Handle, bool) {
	key := strings.Join(parts, `\`)
	if h, ok := u.dirs[key]; ok {
		return h, true
	}
	parent, ok := u.dir(parts[:len(parts)-1])
	if !ok {
		return windows.InvalidHandle, false
	}
	h, err := openDir(parent, parts[len(parts)-1])
	if err != nil {
		return windows.InvalidHandle, false
	}
	u.dirs[key] = h
	return h, true
}

// slow has go-archive extract the entry, once every file before it is
// written: a tar of the entry alone, unpacked into dest.
func (u *unpacker) slow(hdr *tar.Header, r io.Reader) error {
	u.pending.Wait()
	if err := u.failed(); err != nil {
		return err
	}
	// go-archive may remove or replace directories, through links too:
	// open them again from dest as they are needed.
	u.closeDirs()
	pr, pw := io.Pipe()
	encoded := make(chan error, 1)
	go func() {
		err := encode(pw, hdr, r)
		pw.CloseWithError(err)
		encoded <- err
	}()
	err := archive.Unpack(pr, u.dest, &archive.TarOptions{NoLchown: true, NoOverwriteDirNonDir: u.opts.NoOverwriteDirNonDir})
	if err == nil {
		io.Copy(io.Discard, pr) // what is left of the trailer
	}
	pr.CloseWithError(errors.New("untar: entry not read"))
	eerr := <-encoded
	if err != nil {
		return err
	}
	if eerr != nil {
		return eerr
	}
	if hdr.Typeflag == tar.TypeDir {
		u.times = append(u.times, dirTime{
			name:  filepath.FromSlash(hdr.Name),
			atime: filetime(boundTime(latestTime(hdr.AccessTime, hdr.ModTime))),
			mtime: filetime(boundTime(hdr.ModTime)),
		})
	}
	return nil
}

// encode writes a tar of the entry hdr, with its contents from r. PAX keeps
// every time and name exactly; of the PAX records go-archive reads only the
// extended attributes, and the others would conflict with hdr's changed
// name.
func encode(w io.Writer, hdr *tar.Header, r io.Reader) error {
	h := *hdr
	h.Format = tar.FormatPAX
	h.Xattrs = nil //nolint:staticcheck // the records carry them
	h.PAXRecords = nil
	for k, v := range hdr.PAXRecords {
		if strings.HasPrefix(k, "SCHILY.xattr.") {
			if h.PAXRecords == nil {
				h.PAXRecords = map[string]string{}
			}
			h.PAXRecords[k] = v
		}
	}
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&h); err != nil {
		return err
	}
	if h.Size > 0 {
		if _, err := io.Copy(tw, r); err != nil {
			return err
		}
	}
	return tw.Close()
}

// dirTimes times the directories, in their entries' order, as go-archive
// does once everything is extracted, and by the same path: through
// os.Root, which follows links, as go-archive's own entries may have
// been made through one.
func (u *unpacker) dirTimes() error {
	u.closeDirs()
	for _, d := range u.times {
		err := chtimes(u.root, d.name, d.atime, d.mtime)
		// go-archive times a directory it extracts at once too, and on
		// the path it resolved, which a link may make differ from the
		// name: only the time it lost to files made in it since is at
		// stake then.
		if err != nil && d.fast {
			return err
		}
	}
	return nil
}

// plain reports whether a name is one Windows keeps as it is: not cleaned
// of trailing dots and spaces, not a device's, with no character NTFS
// refuses. os.Root treats others in ways of its own, so go-archive gets
// them.
func plain(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	if c := name[len(name)-1]; c == '.' || c == ' ' {
		return false
	}
	for _, c := range name {
		if c < 0x20 || strings.ContainsRune(`<>:"/\|?*`, c) {
			return false
		}
	}
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if r := []rune(base); len(r) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		return false
	}
	return true
}

// unrepresentable is go-archive's unrepresentableOnWindows.
func unrepresentable(hdr *tar.Header) error {
	if strings.ContainsAny(hdr.Name, `:\`) {
		return fmt.Errorf("entry name %q contains a character Windows cannot represent in a path", hdr.Name)
	}
	if hdr.Typeflag == tar.TypeLink && strings.ContainsAny(hdr.Linkname, `:\`) {
		return fmt.Errorf("hardlink target %q contains a character Windows cannot represent in a path", hdr.Linkname)
	}
	return nil
}

var (
	minTime = time.Unix(0, 0)
	maxTime = time.Unix(0, 1<<63-1)
)

// boundTime and latestTime are go-archive's.
func boundTime(t time.Time) time.Time {
	if t.Before(minTime) || t.After(maxTime) {
		return minTime
	}
	return t
}

func latestTime(t1, t2 time.Time) time.Time {
	if t1.Before(t2) {
		return t2
	}
	return t1
}
