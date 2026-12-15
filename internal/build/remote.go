package build

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/quasidock/runwhp/internal/untar"
)

// IsURL reports whether s is a URL context, as Docker's urlutil says: an
// http or https URL.
func IsURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// gitSuffix is a URL's path ending in .git, before a fragment or query.
var gitSuffix = regexp.MustCompile(`\.git(?:[?#].*)?$`)

// IsGitURL reports whether s is a git context, as Docker's urlutil and
// BuildKit's gitutil say: an http(s) URL whose path ends in .git, or one
// of git://, ssh://, git@ and github.com/.
func IsGitURL(s string) bool {
	if IsURL(s) && gitSuffix.MatchString(s) {
		return true
	}
	for _, p := range []string{"git://", "ssh://", "git@", "github.com/"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// IsRemote reports whether s is a git or URL context, not a directory.
func IsRemote(s string) bool { return IsURL(s) || IsGitURL(s) }

// gitRef is a git context's parts, as BuildKit's gitutil parses them: the
// repository, and from #REF:SUBDIR or ?ref=&subdir=&submodules=
// &keep-git-dir=, what to check out.
type gitRef struct {
	remote, ref, subdir string
	noSubmodules        bool
	keepGitDir          bool
}

// parseGitRef splits a git context's URL into its parts.
func parseGitRef(s string) (gitRef, error) {
	var g gitRef
	s, frag, _ := strings.Cut(s, "#")
	if base, query, ok := strings.Cut(s, "?"); ok && !strings.HasPrefix(s, "git@") {
		q, err := url.ParseQuery(query)
		if err != nil {
			return g, fmt.Errorf("invalid git URL %s: %w", s, err)
		}
		for k, vs := range q {
			v := vs[len(vs)-1]
			switch k {
			case "ref":
				g.ref = v
			case "subdir":
				g.subdir = v
			case "submodules":
				g.noSubmodules = v == "false" || v == "0"
			case "keep-git-dir":
				g.keepGitDir = v == "true" || v == "1"
			default:
				return g, fmt.Errorf("unexpected query %q in git URL %s", k, s)
			}
		}
		s = base
	}
	if frag != "" {
		ref, sub, _ := strings.Cut(frag, ":")
		if ref != "" {
			g.ref = ref
		}
		if sub != "" {
			g.subdir = sub
		}
	}
	if strings.HasPrefix(s, "github.com/") {
		s = "https://" + s
	}
	g.remote = s
	g.subdir = strings.Trim(path.Clean("/"+filepath.ToSlash(g.subdir)), "/")
	return g, nil
}

// fileMeta is a remote context file's own type, mode and owner, as Linux
// has them, where the host's copy cannot keep them: a symlink is an empty
// or plain file on the host.
type fileMeta struct {
	mode     int64
	uid, gid int
	link     string // a symlink's target
	isLink   bool
}

// Remote is a git or URL context, fetched into a directory of the store's
// tmp: Dir, or for a URL that is no archive, Dockerfile, with no files.
type Remote struct {
	Dir        string
	Dockerfile []byte
	meta       map[string]fileMeta
	// root is the clone a subdir's Dir is in.
	root string
}

// Close removes what Fetch fetched.
func (r *Remote) Close() error {
	if r.root != "" {
		return os.RemoveAll(r.root)
	}
	return os.RemoveAll(r.Dir)
}

// Context is r's directory as a build context, less what its
// .dockerignore, or dockerfile's own, excludes.
func (r *Remote) Context(dockerfile string) (*Context, error) {
	ignore, err := ReadIgnore(r.Dir, dockerfile)
	if err != nil {
		return nil, err
	}
	c, err := NewContext(r.Dir, ignore)
	if err != nil {
		return nil, err
	}
	c.meta = r.meta
	if c.meta == nil {
		c.meta = map[string]fileMeta{}
	}
	return c, nil
}

// FetchOptions say how to fetch a remote context.
type FetchOptions struct {
	// TempDir is where it goes: the store's tmp.
	TempDir string
	// KeepGitDir keeps a git context's .git, as BUILDKIT_CONTEXT_KEEP_GIT_DIR
	// does.
	KeepGitDir bool
	// Single keeps a URL's file as it is, the context's one file, named
	// as the URL's path ends, as a named context's is: not unpacked, nor
	// taken for the Dockerfile.
	Single bool
}

// Fetch fetches the git or URL context s, as BuildKit does: a repository
// cloned at its ref, with its submodules, its subdir the context; a tar,
// compressed or not, unpacked; anything else, the Dockerfile.
func Fetch(ctx context.Context, s string, o FetchOptions) (*Remote, error) {
	if o.TempDir != "" {
		if err := os.MkdirAll(o.TempDir, 0o755); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp(o.TempDir, "remote-context-*")
	if err != nil {
		return nil, err
	}
	r := &Remote{Dir: dir}
	if IsGitURL(s) {
		err = r.fetchGit(ctx, s, o.KeepGitDir)
	} else if IsURL(s) {
		err = r.fetchURL(ctx, s, o.Single)
	} else {
		err = fmt.Errorf("%s is no git or URL context", s)
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// fetchGit clones the repository s names into r.Dir with git, at its ref,
// with LF line ends and symlinks as files, and takes each file's mode and
// symlink from git's index. Without its .git, unless asked; the subdir,
// if any, becomes the context.
func (r *Remote) fetchGit(ctx context.Context, s string, keepGitDir bool) error {
	g, err := parseGitRef(s)
	if err != nil {
		return err
	}
	keepGitDir = keepGitDir || g.keepGitDir
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("a git context needs git, and there is none on PATH")
	}
	repo := r.Dir
	git := func(args ...string) ([]byte, error) {
		for try := 1; ; try++ {
			cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.autocrlf=false", "-c", "core.symlinks=false",
				"-c", "advice.detachedHead=false", "-c", "init.defaultBranch=main"}, args...)...)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err == nil {
				return out, nil
			}
			msg := strings.TrimSpace(stderr.String())
			if try < gitTries && heldConfig(msg) && ctx.Err() == nil {
				time.Sleep(time.Duration(try) * 250 * time.Millisecond)
				continue
			}
			return out, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
	}
	if _, err := git("init", "-q"); err != nil {
		return err
	}
	if _, err := git("remote", "add", "origin", g.remote); err != nil {
		return err
	}
	ref := g.ref
	if ref == "" {
		ref = "HEAD"
	}
	// Shallow where the server allows it, as a dumb HTTP server does not;
	// a commit is fetched by name only where the server allows that:
	// otherwise, everything, and the commit checked out of it.
	if _, err := git("fetch", "-q", "--depth=1", "--no-tags", "origin", ref); err == nil {
		if _, err := git("checkout", "-q", "FETCH_HEAD"); err != nil {
			return err
		}
	} else if _, err := git("fetch", "-q", "--no-tags", "origin", ref); err == nil {
		if _, err := git("checkout", "-q", "FETCH_HEAD"); err != nil {
			return err
		}
	} else if !isCommit(ref) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("repository does not contain ref %s, output: %q", ref, gitOutput(err))
	} else {
		if _, err := git("fetch", "-q", "--no-tags", "origin"); err != nil {
			return err
		}
		if _, err := git("checkout", "-q", ref); err != nil {
			return fmt.Errorf("repository does not contain ref %s, output: %q", ref, gitOutput(err))
		}
	}
	if !g.noSubmodules {
		if err := updateSubmodules(ctx, git); err != nil {
			return err
		}
	}
	out, err := git("ls-files", "-s", "-z", "--recurse-submodules")
	if err != nil {
		return err
	}
	if g.subdir != "" {
		sub := filepath.Join(repo, filepath.FromSlash(g.subdir))
		fi, err := os.Lstat(sub)
		if err != nil {
			return fmt.Errorf("invalid subdir %s: failed to lstat %q: statat %s: no such file or directory", g.subdir, g.subdir, g.subdir)
		}
		if !fi.IsDir() {
			return fmt.Errorf("invalid subdir %s: not a directory", g.subdir)
		}
	}
	r.meta = map[string]fileMeta{}
	prefix := ""
	if g.subdir != "" {
		prefix = g.subdir + "/"
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		info, name, ok := strings.Cut(rec, "\t")
		if !ok || !strings.HasPrefix(name, prefix) {
			continue
		}
		mode, _, _ := strings.Cut(info, " ")
		rel := strings.TrimPrefix(name, prefix)
		switch mode {
		case "100644":
			r.meta[rel] = fileMeta{mode: 0o644}
		case "100755":
			r.meta[rel] = fileMeta{mode: 0o755}
		case "120000":
			target, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(name)))
			if err != nil {
				return err
			}
			r.meta[rel] = fileMeta{mode: 0o777, isLink: true, link: string(target)}
		}
	}
	if !keepGitDir {
		if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
			return err
		}
	}
	if g.subdir != "" {
		r.Dir = filepath.Join(repo, filepath.FromSlash(g.subdir))
		// Close removes the whole clone.
		r.root = repo
	}
	return nil
}

// gitTries is how many times a git command that could not write its
// repository's config is run.
const gitTries = 3

// updateSubmodules checks out a cloned repository's submodules with git.
func updateSubmodules(ctx context.Context, git func(args ...string) ([]byte, error)) error {
	update := func() error {
		if _, err := git("submodule", "update", "-q", "--init", "--recursive", "--depth=1"); err != nil {
			// A submodule's commit that is not its branch's head is not
			// fetched by depth.
			_, err = git("submodule", "update", "-q", "--init", "--recursive")
			return err
		}
		return nil
	}
	err := update()
	if err == nil || ctx.Err() != nil {
		return err
	}
	// Once in the e2e matrix, git took a submodule's relative URL against
	// the repository's directory, as it does for a repository without an
	// origin, though origin had just been fetched from: sync takes the
	// URLs from .gitmodules and origin again, and the update is tried once
	// more.
	time.Sleep(250 * time.Millisecond)
	if _, serr := git("submodule", "sync", "-q", "--recursive"); serr != nil {
		return err
	}
	return update()
}

// heldConfig reports whether git's error says it could not write or lock
// the repository's config. Under load, something holding the files git has
// just written, Windows Defender scanning them say, keeps git from
// replacing its config with the new one, as it does runwhp's store renames;
// the command is safe to run again.
func heldConfig(stderr string) bool {
	return strings.Contains(stderr, "could not write config file") || strings.Contains(stderr, "could not lock config file")
}

// isCommit reports whether ref looks like a commit's name, in full or in
// part.
func isCommit(ref string) bool {
	if len(ref) < 7 || len(ref) > 64 {
		return false
	}
	for _, c := range ref {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// gitOutput is what git said, from a git error.
func gitOutput(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 {
		return s[i+2:]
	}
	return s
}

// fetchURL gets the URL s: a tar, compressed with gzip, bzip2, xz or zstd
// or not, is unpacked into r.Dir, its entries' modes, owners and symlinks
// kept in r.meta; anything else is the Dockerfile.
func (r *Remote) fetchURL(ctx context.Context, s string, single bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("invalid response status %d", resp.StatusCode)
	}
	if single {
		// As BuildKit's http source names it, less Content-Disposition.
		name := "index"
		if u, err := url.Parse(s); err == nil && path.Base(u.Path) != "/" && path.Base(u.Path) != "." {
			name = path.Base(u.Path)
		}
		f, err := os.Create(filepath.Join(r.Dir, name))
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, resp.Body); err != nil {
			f.Close()
			return err
		}
		r.meta = map[string]fileMeta{name: {mode: 0o644}}
		return f.Close()
	}
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	body, compressed, err := decompress(br)
	if err != nil {
		return err
	}
	tbr := bufio.NewReaderSize(body, 64<<10)
	head, _ := tbr.Peek(512)
	if !compressed && !isTar(head) {
		data, err := io.ReadAll(io.LimitReader(tbr, 16<<20))
		if err != nil {
			return err
		}
		r.Dockerfile = data
		return nil
	}
	r.meta = map[string]fileMeta{}
	return untar.Unpack(tbr, r.Dir, untar.Options{Header: func(hdr *tar.Header) {
		m := fileMeta{mode: hdr.Mode & 0o7777, uid: hdr.Uid, gid: hdr.Gid}
		if hdr.Typeflag == tar.TypeSymlink {
			// The host keeps an empty file in its place.
			m.isLink, m.link = true, hdr.Linkname
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeReg, "", 0
		}
		r.meta[hdr.Name] = m
	}})
}

// decompress is r decompressed, as it starts: with gzip, bzip2, xz or
// zstd; or r itself.
func decompress(r *bufio.Reader) (io.Reader, bool, error) {
	magic, _ := r.Peek(6)
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		zr, err := gzip.NewReader(r)
		return zr, true, err
	case bytes.HasPrefix(magic, []byte("BZh")):
		return bzip2.NewReader(r), true, nil
	case bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		xr, err := xz.NewReader(r)
		return xr, true, err
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, false, err
		}
		return zr.IOReadCloser(), true, nil
	}
	return r, false, nil
}

// isTar reports whether head, a file's first 512 bytes, is a tar header.
func isTar(head []byte) bool {
	if len(head) < 512 {
		return false
	}
	_, err := tar.NewReader(bytes.NewReader(head)).Next()
	return err == nil || errors.Is(err, io.ErrUnexpectedEOF)
}
