package fuse

import (
	"slices"
	"sync"
	"time"
)

// Files is a FileSystem of a few read-only files in its root, each one's
// content made as it is opened, as the files of /proc are: their size is 0,
// so the Server serving it needs DirectIO for reads not to stop there, and
// its connection OpenNotice for sendfile's and splice's. One open reads one
// content, however it is read.
type Files struct {
	names   []string
	content []func() ([]byte, error)
	made    time.Time

	mu     sync.Mutex
	opened map[uint64][]byte
	next   uint64
}

// fileMode is the files' type and permission bits, and dirMode the root's.
const (
	fileMode = 0o100444
	dirMode  = 0o040555
)

// NewFiles makes a file system of the named files, each one's content made
// by its function as it is opened; a listing gives them in name order.
func NewFiles(files map[string]func() ([]byte, error)) *Files {
	f := &Files{made: time.Now(), opened: map[uint64][]byte{}}
	for name := range files {
		f.names = append(f.names, name)
	}
	slices.Sort(f.names)
	for _, name := range f.names {
		f.content = append(f.content, files[name])
	}
	return f
}

// OpenNotice returns what to write to the connection, before the reply,
// for a request req that opens one of a Files' files: a notification that
// stores a byte at filesSizeHint-1 in the file's page cache, which has the
// kernel take the file to be at least that long. DirectIO's reads go to the
// server whatever the file's size, but sendfile and splice read through the
// page cache, which ends at the size, 0 until then: as busybox's cat copies
// with sendfile, it gave nothing. With the notice, they ask the server, and
// the kernel takes its shorter answer as the file's size; the open drops
// the stored page. For any other request it returns nil.
func OpenNotice(req []byte) []byte {
	if len(req) < inHeaderLen || le.Uint32(req[4:]) != opOpen {
		return nil
	}
	w := &writer{}
	w.u32(outHeaderLen + 24 + 1)
	w.u32(notifyStore) // a notification's code, where a reply has its error
	w.u64(0)           // and no request's unique
	w.u64(le.Uint64(req[16:]))
	w.u64(filesSizeHint - 1)
	w.u32(1)
	w.u32(0)
	w.b = append(w.b, 0)
	return w.b
}

// notifyStore is FUSE_NOTIFY_STORE.
const notifyStore = 4

// filesSizeHint is more than a Files' file holds.
const filesSizeHint = 1 << 20

// node is file i's node id, and file the index of a node's file, or -1.
func node(i int) uint64 { return RootID + 1 + uint64(i) }

func (f *Files) file(n uint64) int {
	if n <= RootID || n > RootID+uint64(len(f.names)) {
		return -1
	}
	return int(n - RootID - 1)
}

func (f *Files) attr(n uint64) Attr {
	a := Attr{Ino: n, Atime: f.made, Mtime: f.made, Ctime: f.made, Mode: fileMode, Nlink: 1}
	if n == RootID {
		a.Mode, a.Nlink = dirMode, 2
	}
	return a
}

func (f *Files) Lookup(c Context, parent uint64, name string) (Entry, error) {
	if parent != RootID {
		return Entry{}, ENOTDIR
	}
	i, ok := slices.BinarySearch(f.names, name)
	if !ok {
		return Entry{}, ENOENT
	}
	return Entry{Node: node(i), Attr: f.attr(node(i))}, nil
}

func (f *Files) Forget(node, nlookup uint64) {}

func (f *Files) Getattr(c Context, n uint64) (Attr, error) {
	if n != RootID && f.file(n) < 0 {
		return Attr{}, ENOENT
	}
	return f.attr(n), nil
}

func (f *Files) Setattr(c Context, node uint64, in SetattrIn) (Attr, error) { return Attr{}, EROFS }
func (f *Files) Readlink(c Context, node uint64) (string, error)            { return "", EINVAL }
func (f *Files) Symlink(c Context, parent uint64, name, target string) (Entry, error) {
	return Entry{}, EROFS
}
func (f *Files) Mknod(c Context, parent uint64, name string, mode, rdev uint32) (Entry, error) {
	return Entry{}, EROFS
}
func (f *Files) Mkdir(c Context, parent uint64, name string, mode uint32) (Entry, error) {
	return Entry{}, EROFS
}
func (f *Files) Unlink(c Context, parent uint64, name string) error { return EROFS }
func (f *Files) Rmdir(c Context, parent uint64, name string) error  { return EROFS }
func (f *Files) Rename(c Context, parent uint64, name string, newParent uint64, newName string, flags uint32) error {
	return EROFS
}
func (f *Files) Link(c Context, node, newParent uint64, newName string) (Entry, error) {
	return Entry{}, EROFS
}

// Open makes the file's content, which the handle's reads read.
func (f *Files) Open(c Context, n uint64, flags uint32) (uint64, error) {
	i := f.file(n)
	if i < 0 {
		return 0, EISDIR
	}
	if flags&3 != 0 { // O_WRONLY, O_RDWR
		return 0, EACCES
	}
	data, err := f.content[i]()
	if err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.opened[f.next] = data
	return f.next, nil
}

func (f *Files) Create(c Context, parent uint64, name string, flags, mode uint32) (Entry, uint64, error) {
	return Entry{}, 0, EROFS
}

func (f *Files) Read(c Context, node, fh uint64, off int64, buf []byte) (int, error) {
	f.mu.Lock()
	data, ok := f.opened[fh]
	f.mu.Unlock()
	if !ok {
		return 0, EBADF
	}
	if off >= int64(len(data)) {
		return 0, nil
	}
	return copy(buf, data[off:]), nil
}

func (f *Files) Write(c Context, node, fh uint64, off int64, data []byte) (int, error) {
	return 0, EBADF
}

// Flush answers ENOSYS, which has the kernel stop sending FLUSH: a close
// then takes no round trip to the server.
func (f *Files) Flush(c Context, node, fh uint64) error                { return ENOSYS }
func (f *Files) Fsync(c Context, node, fh uint64, datasync bool) error { return nil }

func (f *Files) Release(node, fh uint64) {
	f.mu.Lock()
	delete(f.opened, fh)
	f.mu.Unlock()
}

func (f *Files) Opendir(c Context, n uint64) (uint64, error) {
	if n != RootID {
		return 0, ENOTDIR
	}
	return 0, nil
}

// Readdir lists ".", ".." and the files; an entry's Off is its index plus
// one.
func (f *Files) Readdir(c Context, n, fh, off uint64, plus bool, add func(DirEntry) bool) error {
	if n != RootID {
		return ENOTDIR
	}
	all := append([]string{".", ".."}, f.names...)
	for i := off; i < uint64(len(all)); i++ {
		e := DirEntry{Name: all[i], Off: i + 1}
		switch {
		case i < 2:
			e.Entry.Attr = f.attr(RootID)
		default:
			e.Entry = Entry{Node: node(int(i - 2)), Attr: f.attr(node(int(i - 2)))}
		}
		if !add(e) {
			break
		}
	}
	return nil
}

func (f *Files) Releasedir(node, fh uint64) {}

func (f *Files) Statfs(c Context, node uint64) (Statfs, error) {
	return Statfs{Bsize: pageSize, Frsize: pageSize, Namelen: 255}, nil
}

func (f *Files) Setxattr(c Context, node uint64, name string, value []byte, flags uint32) error {
	return EROFS
}
