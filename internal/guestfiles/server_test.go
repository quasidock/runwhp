//go:build linux || freebsd

package guestfiles

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// exchange is a connection with one request: what the host sends, and what
// the server answers.
type exchange struct {
	io.Reader
	bytes.Buffer
}

func (e *exchange) Read(b []byte) (int, error) { return e.Reader.Read(b) }

// ask serves req, with body after it, and returns the replies and what
// follows them.
func ask(t *testing.T, s *Server, req guestspec.RootRequest, body []byte, replies int) ([]guestspec.RootReply, []byte) {
	t.Helper()
	line, _ := json.Marshal(req)
	e := &exchange{Reader: io.MultiReader(bytes.NewReader(append(line, '\n')), bytes.NewReader(body))}
	if err := s.Serve(e); err != nil {
		t.Fatalf("%+v: %v", req, err)
	}
	r := bufio.NewReader(&e.Buffer)
	var out []guestspec.RootReply
	for range replies {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("%+v: %d replies, not %d", req, len(out), replies)
		}
		var rep guestspec.RootReply
		if err := json.Unmarshal(line, &rep); err != nil {
			t.Fatal(err)
		}
		out = append(out, rep)
	}
	rest, _ := io.ReadAll(r)
	return out, rest
}

// TestServer copies files in and out, on the systems containers have.
func TestServer(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root, for the files' owners")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Spec: &guestspec.Spec{User: "7:8"}, User: passwd.User{UID: 7, GID: 8},
		Root: func() (*os.Root, func(), error) { r, err := os.OpenRoot(dir); return r, func() {}, err }}
	os.Mkdir(filepath.Join(dir, "to"), 0o755)
	os.Symlink("to", filepath.Join(dir, "link"))

	var in bytes.Buffer
	tw := tar.NewWriter(&in)
	for _, h := range []tar.Header{
		{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o750, Uid: 3, Gid: 4}, {Name: "d/f", Typeflag: tar.TypeReg, Mode: 0o4711, Size: 5, Uid: 3, Gid: 4},
		{Name: "d/l", Typeflag: tar.TypeSymlink, Linkname: "f"}, {Name: "d/h", Typeflag: tar.TypeLink, Linkname: "d/f", Mode: 0o4711, Uid: 3, Gid: 4},
		{Name: "d/p", Typeflag: tar.TypeFifo, Mode: 0o600},
	} {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			io.WriteString(tw, "hello")
		}
	}
	tw.Close()
	reps, _ := ask(t, s, guestspec.RootRequest{Op: guestspec.RootPut, Path: path.Join(dir, "link") + "/"}, in.Bytes(), 2)
	if reps[0].Error != "" || reps[1].Error != "" {
		t.Fatalf("put: %+v", reps)
	}

	reps, _ = ask(t, s, guestspec.RootRequest{Op: guestspec.RootStat, Path: path.Join(dir, "link")}, nil, 1)
	if st := reps[0].Stat; st == nil || st.LinkTarget != path.Join(dir, "to") {
		t.Errorf("stat of a link: %+v", reps[0])
	}
	if reps, _ = ask(t, s, guestspec.RootRequest{Op: guestspec.RootStat, Path: path.Join(dir, "none")}, nil, 1); !reps[0].NotFound {
		t.Errorf("stat of nothing: %+v", reps[0])
	}

	list := func(b []byte) map[string]*tar.Header {
		out := map[string]*tar.Header{}
		tr := tar.NewReader(bytes.NewReader(b))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			out[h.Name] = h
		}
	}
	_, data := ask(t, s, guestspec.RootRequest{Op: guestspec.RootGet, Path: path.Join(dir, "to/d")}, nil, 1)
	got := list(data)
	var names []string
	for n := range got {
		names = append(names, n)
	}
	slices.Sort(names)
	if strings.Join(names, " ") != "d/ d/f d/h d/l d/p" {
		t.Fatalf("got %v", names)
	}
	if f := got["d/f"]; f.Size != 5 || f.Mode&0o7777 != 0o4711 || f.Uid != 3 || f.Gid != 4 || f.Devmajor != 0 || f.Devminor != 0 {
		t.Errorf("the file is %+v", f)
	}
	if h, l := got["d/h"], got["d/l"]; h.Typeflag != tar.TypeLink || h.Linkname != "d/f" || l.Typeflag != tar.TypeSymlink || l.Linkname != "f" {
		t.Errorf("the links are %+v and %+v", h, l)
	}
	if d, p := got["d/"], got["d/p"]; d.Mode&0o777 != 0o750 || d.Devmajor != 0 || p.Typeflag != tar.TypeFifo {
		t.Errorf("the directory and the FIFO are %+v and %+v", d, p)
	}

	// As docker cp -a: the container's user owns it.
	reps, _ = ask(t, s, guestspec.RootRequest{Op: guestspec.RootPut, Path: dir, CopyUIDGID: true}, in.Bytes(), 2)
	_, data = ask(t, s, guestspec.RootRequest{Op: guestspec.RootExport}, nil, 1)
	if got = list(data); reps[1].Error != "" || got["d/f"] == nil || got["d/f"].Uid != 7 || got["d/f"].Gid != 8 || got["to/d/f"] == nil {
		t.Errorf("exported %v; %+v", got["d/f"], reps)
	}
	if reps, _ = ask(t, s, guestspec.RootRequest{Op: guestspec.RootDiff}, nil, 1); reps[0].Error == "" {
		t.Error("a diff without layers")
	}
}
