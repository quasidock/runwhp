//go:build windows

package untar

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/go-archive"
	"golang.org/x/sys/windows"
)

// testDir is a new empty directory, under RUNWHP_TEST_DIR when it is set, so
// the tests can run on another volume, such as one formatted with ReFS.
func testDir(t testing.TB) string {
	t.Helper()
	base := os.Getenv("RUNWHP_TEST_DIR")
	if base == "" {
		return t.TempDir()
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "untar")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

var (
	t0 = time.Date(2021, 3, 4, 5, 6, 7, 123456700, time.UTC)
	t1 = time.Date(2022, 6, 7, 8, 9, 10, 987654300, time.UTC)
)

type entry struct {
	tar.Header
	data string
}

// at gives n times of its own, so a wrong one shows.
func at(n int) (time.Time, time.Time) {
	d := time.Duration(n) * 1234567 * time.Microsecond
	return t0.Add(d), t1.Add(d)
}

func dirE(name string, n int) entry {
	m, a := at(n)
	return entry{Header: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755, ModTime: m, AccessTime: a}}
}

func fileE(name, data string, n int) entry {
	m, a := at(n)
	return entry{Header: tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: m, AccessTime: a}, data: data}
}

func linkE(name, target string, n int) entry {
	m, a := at(n)
	return entry{Header: tar.Header{Typeflag: tar.TypeLink, Name: name, Linkname: target, ModTime: m, AccessTime: a}}
}

func symE(name, target string, n int) entry {
	m, a := at(n)
	return entry{Header: tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777, ModTime: m, AccessTime: a}}
}

func mode(e entry, m int64) entry { e.Mode = m; return e }

func mktar(t testing.TB, es []entry) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range es {
		h := e.Header
		h.Format = tar.FormatPAX
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("%s: %v", h.Name, err)
		}
		if _, err := tw.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// node is what a test compares of an extracted name.
type node struct {
	attrs                  uint32
	size                   int64
	created, written, read int64
	data, link             string
	sameAs                 string // the first name of a file with others
}

// snapshot reads the tree at dir. Times are kept only for names timed
// lists: the others were made now.
func snapshot(t testing.TB, dir string, timed map[string]bool) map[string]node {
	t.Helper()
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return nil
	}
	var names []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			rel, _ := filepath.Rel(dir, p)
			names = append(names, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]node{}
	// Attributes and times first: reading may move access times.
	for _, n := range names {
		fi, err := os.Lstat(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		a := fi.Sys().(*syscall.Win32FileAttributeData)
		nd := node{attrs: a.FileAttributes &^ windows.FILE_ATTRIBUTE_ARCHIVE, size: fi.Size()}
		if fi.IsDir() {
			nd.size = 0
		}
		if timed[n] && a.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
			nd.created = recent(a.CreationTime.Nanoseconds())
			nd.written = recent(a.LastWriteTime.Nanoseconds())
			nd.read = recent(a.LastAccessTime.Nanoseconds())
		}
		out[n] = nd
	}
	var files []string
	for _, n := range names {
		nd := out[n]
		p := filepath.Join(dir, n)
		switch {
		case nd.attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
			nd.link, _ = os.Readlink(p)
			nd.link = strings.ReplaceAll(nd.link, strings.TrimSuffix(dir, ".out"), "DEST")
		case nd.attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0:
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			nd.data = string(b)
			files = append(files, n)
		}
		out[n] = nd
	}
	slices.Sort(files)
	first := map[uint64]string{}
	for _, n := range files {
		id, links := fileID(t, filepath.Join(dir, n))
		if links < 2 {
			continue
		}
		if m, ok := first[id]; ok {
			nd := out[n]
			nd.sameAs = m
			out[n] = nd
		} else {
			first[id] = n
		}
	}
	return out
}

// recent is -1 for a time the extraction left as it was made, later than
// any a test's tar holds; ns otherwise.
func recent(ns int64) int64 {
	if ns > time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano() {
		return -1
	}
	return ns
}

// fileID is a file's index on its volume, and its number of names.
func fileID(t testing.TB, p string) (uint64, uint32) {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &fi); err != nil {
		t.Fatal(err)
	}
	return uint64(fi.FileIndexHigh)<<32 | uint64(fi.FileIndexLow), fi.NumberOfLinks
}

// junction makes a junction at link to target, as a destination might
// already hold.
func junction(t testing.TB, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}

type unpackCase struct {
	name    string
	entries []entry
	tar     []byte // instead of entries
	// setup prepares a destination, and next to it dest+".out", which a
	// link in it may lead to.
	setup  func(t testing.TB, dest string)
	noOver bool
}

// differ extracts c with Unpack and with go-archive into destinations set
// up alike, and fails if the errors or the trees differ.
func differ(t *testing.T, c unpackCase) {
	t.Helper()
	base := testDir(t)
	raw := c.tar
	if raw == nil {
		raw = mktar(t, c.entries)
	}
	timed := map[string]bool{}
	for _, e := range c.entries {
		n := path.Clean(strings.TrimLeft(e.Name, "/"))
		timed[filepath.FromSlash(n)] = true
	}
	var errs [2]string
	var trees, outs [2]map[string]node
	for i, which := range []string{"ours", "go-archive"} {
		dest := filepath.Join(base, which)
		if err := os.Mkdir(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dest+".out", 0o755); err != nil {
			t.Fatal(err)
		}
		if c.setup != nil {
			c.setup(t, dest)
		}
		var err error
		if i == 0 {
			err = Unpack(bytes.NewReader(raw), dest, Options{NoOverwriteDirNonDir: c.noOver})
		} else {
			err = archive.Unpack(bytes.NewReader(raw), dest, &archive.TarOptions{NoLchown: true, NoOverwriteDirNonDir: c.noOver})
		}
		if err != nil {
			s := strings.ReplaceAll(err.Error(), strings.ReplaceAll(dest, `\`, `\\`), "DEST")
			errs[i] = strings.ReplaceAll(s, dest, "DEST")
		}
		trees[i] = snapshot(t, dest, timed)
		outs[i] = snapshot(t, dest+".out", timed)
	}
	if errs[0] != errs[1] {
		t.Errorf("errors differ:\n ours:       %q\n go-archive: %q", errs[0], errs[1])
	}
	compareTrees(t, "", trees[0], trees[1])
	compareTrees(t, "(outside) ", outs[0], outs[1])
}

func compareTrees(t *testing.T, what string, ours, theirs map[string]node) {
	t.Helper()
	var names []string
	for n := range ours {
		names = append(names, n)
	}
	for n := range theirs {
		if _, ok := ours[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	bad := 0
	for _, n := range names {
		a, aok := ours[n]
		b, bok := theirs[n]
		switch {
		case !aok:
			t.Errorf("%s%s: only go-archive made it", what, n)
		case !bok:
			t.Errorf("%s%s: only ours made it", what, n)
		case a != b:
			t.Errorf("%s%s differs:\n ours:       %+v\n go-archive: %+v", what, n, a, b)
		default:
			continue
		}
		if bad++; bad == 20 {
			t.Fatal("too many differences")
		}
	}
}

func TestUnpackDiffers(t *testing.T) {
	big := strings.Repeat("0123456789abcdef", smallFile/16+1000)
	cases := []unpackCase{
		{name: "tree", entries: []entry{
			dirE("a", 1), fileE("a/f", "hello", 2), fileE("a/empty", "", 3),
			mode(fileE("a/ro", "read only", 4), 0o444), fileE("a/big", big, 5),
			dirE("a/b/", 6), fileE("a/b/g", "g", 7),
			fileE("x/y/z/implied", "deep", 8),         // directories with no entries
			fileE("late/f", "f", 9), dirE("late", 10), // a directory after its files
			dirE("a", 11), // a second entry for a directory: its times win
			fileE("/abs/name", "rooted", 12), fileE("./dot/name", "dotted", 13),
			fileE("c/../c2", "cleaned", 14), fileE(`a\b`, "skipped", 15),
			linkE("h", `a\f`, 16), fileE("after", "a", 17),
		}},
		{name: "colon", entries: []entry{dirE("d", 1), fileE("d/f", "f", 2), fileE("a:b", "refused", 3)}},
		{name: "replace file", entries: []entry{fileE("f", "first", 1), fileE("f", "second", 2), mode(fileE("ro", "1", 3), 0o444), fileE("ro", "2", 4)}},
		{name: "case", entries: []entry{fileE("A", "upper", 1), fileE("a", "lower", 2), dirE("D", 3), fileE("d/f", "in D", 4)}},
		{name: "file over dir", entries: []entry{dirE("p", 1), fileE("p/c", "c", 2), fileE("p", "file", 3)}},
		{name: "file over dir refused", noOver: true, entries: []entry{dirE("p", 1), fileE("p/c", "c", 2), fileE("p", "file", 3)}},
		{name: "dir over file", entries: []entry{fileE("q", "file", 1), dirE("q", 2), fileE("q/c", "c", 3)}},
		{name: "dir over file refused", noOver: true, entries: []entry{fileE("q", "file", 1), dirE("q", 2)}},
		{name: "under a file", entries: []entry{fileE("f", "file", 1), fileE("f/g", "g", 2)}},
		{name: "escape", entries: []entry{fileE("ok", "ok", 1), fileE("../x", "x", 2)}},
		{name: "escape inside", entries: []entry{fileE("a/../../x", "x", 1)}},
		{name: "reserved", entries: []entry{fileE("nul", "x", 1)}},
		{name: "reserved with extension", entries: []entry{fileE("d/con.txt", "x", 1)}},
		{name: "odd names", entries: []entry{fileE("dot.", "x", 1), fileE("sp ", "y", 2), fileE("d./f", "z", 3), fileE("q?", "w", 4)}},
		{name: "star", entries: []entry{fileE("s*", "x", 1)}},
		{name: "hard links", entries: []entry{
			fileE("f", "data", 1), linkE("h", "f", 2), linkE("d/h2", "/f", 3), fileE("after", "a", 4),
		}},
		{name: "hard link escapes", entries: []entry{fileE("f", "data", 1), linkE("h", "../f", 2)}},
		{name: "hard link to nothing", entries: []entry{linkE("h", "missing", 1)}},
		{name: "symlinks", entries: []entry{
			dirE("d", 1), symE("l", "d", 2), fileE("l/f", "through", 3), symE("fl", "d/f", 4), fileE("after", "a", 5),
		}},
		{name: "absolute symlink", entries: []entry{dirE("d", 1), symE("abs", "/d", 2), fileE("abs/g", "g", 3)}},
		{name: "escaping symlink", entries: []entry{symE("esc", "../outside", 1), fileE("esc/h", "h", 2)}},
		{name: "symlink replaces dir", entries: []entry{dirE("d", 1), fileE("d/f", "f", 2), symE("d", "e", 3), fileE("d2/f", "f", 4)}},
		{name: "junction", setup: func(t testing.TB, dest string) { junction(t, filepath.Join(dest, "j"), dest+".out") },
			entries: []entry{fileE("j/f", "into the junction", 1), fileE("k", "k", 2)}},
		{name: "junction replaced", setup: func(t testing.TB, dest string) { junction(t, filepath.Join(dest, "j"), dest+".out") },
			entries: []entry{fileE("j", "over the junction", 1)}},
		{name: "existing", setup: func(t testing.TB, dest string) {
			os.WriteFile(filepath.Join(dest, "e"), []byte("old"), 0o444)
			os.MkdirAll(filepath.Join(dest, "ed", "sub"), 0o755)
			os.WriteFile(filepath.Join(dest, "ed", "keep"), []byte("kept"), 0o644)
		}, entries: []entry{fileE("e", "new", 1), dirE("ed", 2), fileE("ed/new", "n", 3), fileE("ed/sub/s", "s", 4)}},
		{name: "special", entries: []entry{
			fileE("f", "f", 1),
			{Header: tar.Header{Typeflag: tar.TypeFifo, Name: "fifo", Mode: 0o644, ModTime: t0}},
			fileE("g", "g", 2),
		}},
		{name: "device", entries: []entry{{Header: tar.Header{Typeflag: tar.TypeChar, Name: "dev/null", Mode: 0o666, Devmajor: 1, Devminor: 3, ModTime: t0}}}},
		{name: "unknown type", entries: []entry{fileE("f", "f", 1), {Header: tar.Header{Typeflag: 'Z', Name: "z", ModTime: t0}}}},
		{name: "xattrs", entries: []entry{func() entry {
			e := fileE("x", "x", 1)
			e.PAXRecords = map[string]string{"SCHILY.xattr.user.k": "v"}
			return e
		}(), fileE("y", "y", 2)}},
		{name: "old times", entries: []entry{func() entry {
			e := fileE("old", "o", 1)
			e.ModTime, e.AccessTime = time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{}
			return e
		}()}},
	}
	trunc := mktar(t, []entry{fileE("a", "aaaa", 1), fileE("b", strings.Repeat("b", 5000), 2)})
	cases = append(cases,
		unpackCase{name: "truncated in data", tar: trunc[:512*3+1000], entries: []entry{fileE("a", "", 1), fileE("b", "", 2)}},
		unpackCase{name: "truncated in header", tar: trunc[:512*2+100], entries: []entry{fileE("a", "", 1)}},
	)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { differ(t, c) })
	}
}

// TestUnpackMany extracts many small files, in directories with entries and
// without, and times both ways.
func TestUnpackMany(t *testing.T) {
	var es []entry
	n := 0
	for d := range 50 {
		if d%2 == 0 {
			es = append(es, dirE(fmt.Sprintf("d%d", d), n))
			n++
		}
		for f := range 100 {
			es = append(es, fileE(fmt.Sprintf("d%d/f%d", d, f), fmt.Sprintf("%d-%d\n", d, f), n))
			n++
		}
	}
	raw := mktar(t, es)
	base := testDir(t)
	var took [2]time.Duration
	for i, which := range []string{"ours", "go-archive"} {
		dest := filepath.Join(base, which)
		os.Mkdir(dest, 0o755)
		start := time.Now()
		var err error
		if i == 0 {
			err = Unpack(bytes.NewReader(raw), dest, Options{NoOverwriteDirNonDir: true})
		} else {
			err = archive.Unpack(bytes.NewReader(raw), dest, &archive.TarOptions{NoLchown: true, NoOverwriteDirNonDir: true})
		}
		took[i] = time.Since(start)
		if err != nil {
			t.Fatalf("%s: %v", which, err)
		}
	}
	t.Logf("%d files: ours %v, go-archive %v", len(es), took[0], took[1])
	timed := map[string]bool{}
	for _, e := range es {
		timed[filepath.FromSlash(e.Name)] = true
	}
	compareTrees(t, "", snapshot(t, filepath.Join(base, "ours"), timed), snapshot(t, filepath.Join(base, "go-archive"), timed))
}
