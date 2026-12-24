//go:build linux || freebsd

package guestfiles

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/passwd"
)

// Debugf logs each request.
var Debugf = func(format string, a ...any) {}

// Server serves the container's files, whose root is this process's: paths
// resolve as the container's do, its mounts included.
type Server struct {
	Spec *guestspec.Spec
	User passwd.User // the container's
	// Anon are the anonymous volumes' paths below the root, whose
	// contents are not the container's changes, as Docker's anonymous
	// volumes are not.
	Anon []string
	// Root opens the container's root file system with nothing mounted in
	// it, for RootExport, and Image the image's own files, for RootImage;
	// the function each returns lets go of what it took. Without one, its
	// request is refused.
	Root, Image func() (*os.Root, func(), error)
	// Upper is the container's writable layer, and Lowers the layers below
	// it, top first, for RootChanges and RootDiff.
	Upper  *os.Root
	Lowers []*os.Root
	// Base is, on FreeBSD, the container's image's files, which Root's are
	// compared with for the same, and Skip the paths below the root of files
	// that are the host's to write, and so no changes of the container's.
	Base *os.Root
	Skip []string
	// Hidden are mount points made where the image has none, and the
	// directories made for them, below the root: no changes either, unless
	// something else was put there.
	Hidden []string
}

func resolve(p string) (string, error) { return Resolve("/", p) }

// Resolve is where path p of the files under base, as their root, is, with
// the symlinks on the way, the last one's too, followed below base, but for
// what is not there.
func Resolve(base, p string) (string, error) {
	resolved := "/"
	parts := strings.Split(p, "/")
	for links := 0; len(parts) > 0; {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			resolved = path.Dir(resolved)
			continue
		}
		next := path.Join(resolved, part)
		fi, err := os.Lstat(filepath.Join(base, next))
		if os.IsNotExist(err) {
			resolved = path.Join(append([]string{next}, parts...)...)
			break
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > 40 {
			return "", unix.ELOOP
		}
		target, err := os.Readlink(filepath.Join(base, next))
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			resolved = "/"
		}
		parts = append(strings.Split(target, "/"), parts...)
	}
	return filepath.Join(base, resolved), nil
}

// Serve answers one request read from conn.
func (s *Server) Serve(conn io.ReadWriter) error {
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return err
	}
	var req guestspec.RootRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return s.reply(conn, guestspec.RootReply{Error: "bad request: " + err.Error()})
	}
	Debugf("root server: %s %q", req.Op, req.Path)
	switch req.Op {
	case guestspec.RootStat:
		st, rep := s.stat(req.Path)
		rep.Stat = st
		return s.reply(conn, rep)
	case guestspec.RootGet:
		return s.get(conn, req.Path)
	case guestspec.RootPut:
		return s.put(conn, r, req)
	case guestspec.RootGlob:
		matches, err := filepath.Glob(path.Clean("/" + req.Path))
		if err != nil {
			return s.reply(conn, guestspec.RootReply{Error: err.Error()})
		}
		slices.Sort(matches)
		return s.reply(conn, guestspec.RootReply{Matches: matches})
	case guestspec.RootExport:
		// An anonymous volume's files are in the writable layer, not, as
		// Docker's are, in a volume of their own.
		return s.tree(conn, s.Root, tarOptions{excludeBelow: s.Anon})
	case guestspec.RootImage:
		return s.tree(conn, s.Image, tarOptions{})
	case guestspec.RootChanges, guestspec.RootDiff:
		if s.Upper == nil && s.Base == nil {
			return s.reply(conn, guestspec.RootReply{Error: "init could not open the container's layers"})
		}
		return s.layers(conn, req.Op)
	}
	return s.reply(conn, guestspec.RootReply{Error: fmt.Sprintf("init does not know the request %q", req.Op)})
}

func (s *Server) reply(w io.Writer, rep guestspec.RootReply) error {
	line, _ := json.Marshal(rep)
	_, err := w.Write(append(line, '\n'))
	return err
}

// resolvePath is Docker's container ResolvePath: p, absolute, its
// trailing "/" or "/." kept, with the symlinks of its directory part
// followed in the container, and its last element left as it is.
func resolvePath(p string) (resolved, abs string, err error) {
	abs = preserveTrailingDotOrSeparator(path.Clean("/"+p), p)
	dir, base := path.Split(abs)
	rdir, err := resolve(dir)
	if err != nil {
		return "", "", err
	}
	if rdir == "/" {
		return "/" + base, abs, nil
	}
	return rdir + "/" + base, abs, nil
}

// preserveTrailingDotOrSeparator is go-archive's.
func preserveTrailingDotOrSeparator(cleaned, original string) string {
	if path.Base(cleaned) != "." && path.Base(original) == "." {
		if !strings.HasSuffix(cleaned, "/") {
			cleaned += "/"
		}
		cleaned += "."
	}
	if !strings.HasSuffix(cleaned, "/") && strings.HasSuffix(original, "/") {
		cleaned += "/"
	}
	return cleaned
}

// stat is Docker's StatPath.
func (s *Server) stat(p string) (*guestspec.PathStat, guestspec.RootReply) {
	resolved, abs, err := resolvePath(p)
	if err != nil {
		return nil, guestspec.RootReply{Error: err.Error()}
	}
	fi, err := os.Lstat(resolved)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, guestspec.RootReply{Error: err.Error(), NotFound: true}
	}
	if err != nil {
		return nil, guestspec.RootReply{Error: err.Error()}
	}
	st := &guestspec.PathStat{Name: path.Base(abs), Size: fi.Size(), Mode: fi.Mode(), Mtime: fi.ModTime()}
	if fi.Mode()&fs.ModeSymlink != 0 {
		target, err := resolve(abs)
		if err != nil {
			return nil, guestspec.RootReply{Error: err.Error()}
		}
		st.LinkTarget = path.Join("/", target)
	}
	return st, guestspec.RootReply{}
}

// get sends a tar of p, as Docker's ContainerArchivePath does.
func (s *Server) get(conn io.Writer, p string) error {
	st, rep := s.stat(p)
	if st == nil {
		return s.reply(conn, rep)
	}
	resolved, abs, _ := resolvePath(p)
	dir, base := splitPathDirEntry(resolved)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	defer root.Close()
	if err := s.reply(conn, guestspec.RootReply{Stat: st}); err != nil {
		return err
	}
	rebase := path.Base(abs)
	return writeTar(conn, root, tarOptions{include: []string{base}, includeSourceDir: true, rebase: map[string]string{base: rebase}})
}

// put extracts the tar that follows into the directory p, as Docker's
// ContainerExtractToDir does.
func (s *Server) put(conn io.Writer, r io.Reader, req guestspec.RootRequest) error {
	opts := untarOptions{noOverwriteDirNonDir: req.NoOverwriteDirNonDir, merge: req.Merge}
	switch {
	case req.Chown != "":
		owner, err := resolveChown(req.Chown)
		if err != nil {
			return s.reply(conn, guestspec.RootReply{Error: err.Error()})
		}
		opts.chown = &owner
	case req.CopyUIDGID && s.Spec.User != "":
		// docker cp -a: the container's user owns what is copied in.
		opts.chown = &[2]int{int(s.User.UID), int(s.User.GID)}
	}
	if req.ChownParents {
		opts.parentOwner = opts.chown
	}
	if req.MakeDir {
		made, err := makeDirAll(req.Path, opts.parentOwner)
		if err != nil {
			return s.reply(conn, guestspec.RootReply{Error: err.Error()})
		}
		opts.madeRoot = made
	}
	resolved, _, err := resolvePath(req.Path)
	if err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	if req.MakeDir {
		// The directory itself, its symlinks followed, as MakeDir made it
		// or found it.
		if resolved, err = resolve(resolved); err != nil {
			return s.reply(conn, guestspec.RootReply{Error: err.Error()})
		}
	}
	fi, err := os.Lstat(resolved)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s.reply(conn, guestspec.RootReply{Error: err.Error(), NotFound: true})
	case err != nil:
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	case !fi.IsDir():
		return s.reply(conn, guestspec.RootReply{Error: "extraction point is not a directory"})
	}
	if s.Spec.ReadOnly && s.onRoot(resolved) {
		return s.reply(conn, guestspec.RootReply{Error: "container rootfs is marked read-only"})
	}
	if readOnly(resolved) {
		return s.reply(conn, guestspec.RootReply{Error: "mounted volume is marked read-only"})
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	defer root.Close()
	if err := s.reply(conn, guestspec.RootReply{}); err != nil {
		return err
	}
	// The tar's end marks the end of the request: the host cannot end its
	// side of the connection alone through its pipe.
	if err := untar(r, root, opts); err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	return s.reply(conn, guestspec.RootReply{})
}

// tree sends a tar of the root open opens, which is without what is mounted
// in it.
func (s *Server) tree(conn io.Writer, open func() (*os.Root, func(), error), opts tarOptions) error {
	if open == nil {
		return s.reply(conn, guestspec.RootReply{Error: "init does not serve that of this container"})
	}
	root, done, err := open()
	if err != nil {
		return s.reply(conn, guestspec.RootReply{Error: err.Error()})
	}
	defer done()
	defer root.Close()
	if err := s.reply(conn, guestspec.RootReply{}); err != nil {
		return err
	}
	return writeTar(conn, root, opts)
}

// onRoot reports whether the directory dir is on the container's root,
// rather than on something mounted in it.
func (s *Server) onRoot(dir string) bool {
	var d, r unix.Stat_t
	return unix.Stat(dir, &d) == nil && unix.Stat("/", &r) == nil && d.Dev == r.Dev
}

// resolveChown resolves a COPY --chown user spec in the root's passwd and
// group files, as BuildKit does: a uid alone takes the same gid, a name
// alone the user's group.
func resolveChown(spec string) ([2]int, error) {
	pw, _ := os.ReadFile("/etc/passwd")
	gr, _ := os.ReadFile("/etc/group")
	userPart, groupPart, hasGroup := strings.Cut(spec, ":")
	var owner [2]int
	if id, err := strconv.ParseUint(userPart, 10, 32); err == nil {
		owner = [2]int{int(id), int(id)}
	} else {
		u, err := passwd.Resolve(userPart, pw, gr)
		if err != nil {
			return owner, err
		}
		owner = [2]int{int(u.UID), int(u.GID)}
	}
	if hasGroup {
		g, err := passwd.Resolve("0:"+groupPart, pw, gr)
		if err != nil {
			return owner, err
		}
		owner[1] = int(g.GID)
	}
	return owner, nil
}

// makeDirAll makes the directory p and those missing above it, 0755, owned
// by owner if set, else root, following the symlinks of the directories
// that exist, and reports whether p itself was made.
func makeDirAll(p string, owner *[2]int) (bool, error) {
	abs := path.Clean("/" + p)
	var missing []string
	for cur := abs; ; cur = path.Dir(cur) {
		resolved, _, err := resolvePath(cur)
		if err != nil {
			return false, err
		}
		fi, err := os.Stat(resolved)
		if err == nil {
			if !fi.IsDir() {
				return false, fmt.Errorf("%s is not a directory", cur)
			}
			if len(missing) == 0 {
				return false, nil
			}
			base, err := resolve(resolved)
			if err != nil {
				return false, err
			}
			root, err := os.OpenRoot(base)
			if err != nil {
				return false, err
			}
			defer root.Close()
			var rel string
			for i := len(missing) - 1; i >= 0; i-- {
				rel = path.Join(rel, missing[i])
				if err := mkdirOwned(root, rel, owner); err != nil {
					return false, err
				}
			}
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) || cur == "/" {
			return false, err
		}
		missing = append(missing, path.Base(cur))
	}
}

// mkdirOwned makes the directory name in root, 0755, owned by owner if
// set; one that exists already is left as it is.
func mkdirOwned(root *os.Root, name string, owner *[2]int) error {
	if err := root.Mkdir(name, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		return err
	}
	if err := root.Chmod(name, 0o755); err != nil {
		return err
	}
	if owner != nil {
		return root.Lchown(name, owner[0], owner[1])
	}
	return nil
}
