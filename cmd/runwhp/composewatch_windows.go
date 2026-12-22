//go:build windows && compose

package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"golang.org/x/sync/errgroup"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dirwatch"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/image"
	"github.com/quasidock/runwhp/internal/rootfs"
	"github.com/quasidock/runwhp/internal/storefile"
	"github.com/quasidock/runwhp/internal/vmm"
)

const composeWatchUsage = `Usage: runwhp compose watch [--no-up] [--prune] [--quiet] [SERVICE...]

Bring the services up, building their images, then follow the files their
develop.watch rules name, and sync, restart, exec or rebuild as the rules
say, until Ctrl+C. The containers go on running.

      --no-up   watch without bringing the services up first
      --prune   remove the images that rebuilds replace
      --quiet   hide the builds' output
`

// watchQuiet is how long watch waits after a change for more, before it
// acts on them all: Docker Compose's quiet period.
const watchQuiet = 500 * time.Millisecond

func (c *composeCtx) cmdWatch(args []string) int {
	fs := composeFlags("watch", composeWatchUsage)
	noUp := fs.Bool("no-up", false, "")
	prune := fs.Bool("prune", false, "")
	quiet := fs.Bool("quiet", false, "")
	if parseFlags(fs, args) != nil {
		return 2
	}
	ctx, stop := interruptible()
	defer stop()
	if err := c.open(ctx, true); err != nil {
		errorf("%v", err)
		return 1
	}
	services := fs.Args()
	if err := c.checkServices(services); err != nil {
		errorf("%v", err)
		return 1
	}
	if !*noUp {
		if code := c.up(ctx, nil, upOptions{detach: true, build: true, timeout: -1, services: services}); code != 0 {
			return code
		}
	}
	w, err := c.newWatcher(services, *prune, *quiet, nil)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	w.run(ctx)
	return 130
}

// composeWatcher acts on the changes to the files of the services'
// develop.watch rules.
type composeWatcher struct {
	c     *composeCtx
	rules []*compose.WatchRule
	prune bool
	// log writes a line of the watcher's own; build writes the builds'
	// output.
	log   func(string)
	build io.Writer
}

// newWatcher reads the services' rules, all the project's if none is
// named. Its lines go to log, or stdout if log is nil.
func (c *composeCtx) newWatcher(services []string, prune, quiet bool, log func(string)) (*composeWatcher, error) {
	names := compose.ServicesOf(c.project, services)
	if !compose.Watched(c.project, names) {
		return nil, errors.New("none of the selected services is configured for watch, consider setting a 'develop' section")
	}
	w := &composeWatcher{c: c, prune: prune, log: log, build: c.stdout}
	if w.log == nil {
		w.log = func(line string) {
			c.mu.Lock()
			defer c.mu.Unlock()
			fmt.Fprintln(c.stdout, line)
		}
	}
	if quiet {
		w.build = io.Discard
	}
	for _, n := range names {
		rules, err := compose.WatchRules(c.project.Services[n])
		if err != nil {
			return nil, err
		}
		w.rules = append(w.rules, rules...)
	}
	return w, nil
}

// run syncs what the rules with initial_sync name, then watches until ctx
// is done. It says the watch is enabled once it is, as Docker Compose does,
// so that a change made after the line is seen.
func (w *composeWatcher) run(ctx context.Context) {
	w.initialSync(ctx)
	w.watch(ctx, func() { w.log("Watch enabled") })
}

// watch acts on the changes to the rules' files until ctx is done, and
// calls armed once it watches them. While it acts, attached up goes on,
// though no container runs.
func (w *composeWatcher) watch(ctx context.Context, armed func()) {
	var roots []string
	for _, r := range w.rules {
		if !slices.ContainsFunc(roots, func(p string) bool { return strings.EqualFold(p, r.Path) }) {
			roots = append(roots, r.Path)
		}
	}
	trace := slices.Contains(strings.Split(os.Getenv("RUNWHP_TRACE"), ","), "watch")
	dirwatch.Watch(ctx, roots, watchQuiet, armed, func(evs []dirwatch.Event) {
		if trace {
			w.c.mu.Lock()
			for _, e := range evs {
				fmt.Fprintf(w.c.stderr, "[watch] %s %s %s\n", time.Now().Format("15:04:05.000"), e.Op, e.Path)
			}
			w.c.mu.Unlock()
		}
		w.c.changing.Add(1)
		defer w.c.changing.Add(-1)
		if err := w.handle(ctx, evs); err != nil && ctx.Err() == nil {
			w.c.warn("Error handling changed files: %v", err)
		}
	})
}

// watchPrefix is what Docker Compose's up --watch puts before the lines of
// its watcher, and of the builds it runs, green, as it is on a console or
// not.
const watchPrefix = "\x1b[92m        ⦿ \x1b[0m"

// watchLines is a writer that writes each line with watchPrefix before
// it, whole, under c.mu.
type watchLines struct {
	c   *composeCtx
	buf []byte
}

func (l *watchLines) Write(b []byte) (int, error) {
	l.buf = append(l.buf, b...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(b), nil
		}
		l.line(string(bytes.TrimSuffix(l.buf[:i], []byte("\r"))))
		l.buf = l.buf[i+1:]
	}
}

func (l *watchLines) line(s string) {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	io.WriteString(l.c.stdout, watchPrefix+s+"\n")
}

// mapping is a host path, and where a sync rule has it in the container.
type mapping struct {
	host, target string
	rule         *compose.WatchRule
}

// initialSync copies into the services' containers every file the rules
// with initial_sync name, as Docker Compose does as its watch starts:
// whatever their times, and removing nothing.
func (w *composeWatcher) initialSync(ctx context.Context) {
	byService := map[string][]mapping{}
	for _, r := range w.rules {
		if !r.InitialSync || !r.Syncs() {
			continue
		}
		filepath.WalkDir(r.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !r.Matches(p) {
				if d.IsDir() && p != r.Path {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				byService[r.Service] = append(byService[r.Service], mapping{host: p, target: r.TargetOf(p), rule: r})
			}
			return nil
		})
	}
	for _, s := range slices.Sorted(maps.Keys(byService)) {
		if err := w.sync(ctx, s, byService[s]); err != nil {
			w.c.warn("initial sync of service %q: %v", s, err)
		}
	}
}

// watchActions is what a batch of changes asks of the services.
type watchActions struct {
	syncs   map[string][]mapping // by service
	rebuild []string
	restart []string
	execs   map[string][]int // indexes of rules, by service
}

// actions sorts out a batch of changes by the rules they match: the files
// each service's syncs copy or remove, the services to rebuild and to
// restart, and the execs to run, each once.
func actionsOf(rules []*compose.WatchRule, evs []dirwatch.Event) watchActions {
	a := watchActions{syncs: map[string][]mapping{}, execs: map[string][]int{}}
	rebuild, restart := map[string]bool{}, map[string]bool{}
	for _, e := range evs {
		for i, r := range rules {
			paths := []string{e.Path}
			if e.Op == dirwatch.Rescan {
				// Anything under the root may have changed: the rule's
				// whole path, if it is there.
				paths = nil
				if under(r.Path, e.Path) {
					paths = []string{r.Path}
				} else if under(e.Path, r.Path) {
					paths = []string{e.Path}
				}
			}
			for _, p := range paths {
				if !r.Matches(p) {
					continue
				}
				switch r.Action {
				case types.WatchActionRebuild:
					rebuild[r.Service] = true
				case types.WatchActionRestart:
					restart[r.Service] = true
				case types.WatchActionSync, types.WatchActionSyncRestart, types.WatchActionSyncExec:
					a.syncs[r.Service] = append(a.syncs[r.Service], mapping{host: p, target: r.TargetOf(p), rule: r})
					switch r.Action {
					case types.WatchActionSyncRestart:
						restart[r.Service] = true
					case types.WatchActionSyncExec:
						if !slices.Contains(a.execs[r.Service], i) {
							a.execs[r.Service] = append(a.execs[r.Service], i)
						}
					}
				}
			}
		}
	}
	a.rebuild = slices.Sorted(maps.Keys(rebuild))
	a.restart = slices.Sorted(maps.Keys(restart))
	return a
}

// handle acts on a batch of changes as Docker Compose does: it syncs each
// service's files, rebuilds the services to be rebuilt, restarts those to
// be restarted, and runs the execs, once each.
func (w *composeWatcher) handle(ctx context.Context, evs []dirwatch.Event) error {
	a := actionsOf(w.rules, evs)
	syncs, execs := a.syncs, a.execs
	for _, s := range slices.Sorted(maps.Keys(syncs)) {
		w.log(fmt.Sprintf("Syncing service %q after %d changes were detected", s, len(syncs[s])))
		if err := w.sync(ctx, s, syncs[s]); err != nil {
			return err
		}
	}
	if len(a.rebuild) > 0 {
		if err := w.rebuild(ctx, a.rebuild); err != nil {
			return err
		}
	}
	if len(a.restart) > 0 {
		names := a.restart
		cs, err := w.c.serviceContainers(restartSelection(w.c.project, names), false)
		if err != nil {
			return err
		}
		if err := w.c.restartContainers(ctx, cs, -1); err != nil {
			return err
		}
		w.log(fmt.Sprintf("service(s) %q restarted", names))
	}
	g, gctx := errgroup.WithContext(ctx)
	for _, s := range slices.Sorted(maps.Keys(execs)) {
		for _, i := range execs[s] {
			hook := w.rules[i].Exec
			cs, err := w.running(s)
			if err != nil {
				return err
			}
			for _, ct := range cs {
				g.Go(func() error { return w.runHook(gctx, ct, hook) })
			}
		}
	}
	return g.Wait()
}

// under reports whether p is root or within it, as Windows compares names.
func under(p, root string) bool {
	p, root = filepath.Clean(p), filepath.Clean(root)
	if len(p) < len(root) || !strings.EqualFold(p[:len(root)], root) {
		return false
	}
	return len(p) == len(root) || p[len(root)] == filepath.Separator || strings.HasSuffix(root, string(filepath.Separator))
}

// running are the service's running containers.
func (w *composeWatcher) running(service string) ([]*container.Container, error) {
	cs, err := w.c.serviceContainers([]string{service}, false)
	if err != nil {
		return nil, err
	}
	var out []*container.Container
	for _, ct := range cs {
		if ct.State.Status == container.Running {
			out = append(out, ct)
		}
	}
	return out, nil
}

// sync copies the files of ms that are there into each of the service's
// running containers, and removes those that are not, as Docker Compose
// does: with rm -rf first, then a tar the container's runwhp extracts at /.
func (w *composeWatcher) sync(ctx context.Context, service string, ms []mapping) error {
	var gone []string
	var copies []mapping
	for _, m := range ms {
		if _, err := os.Lstat(m.host); errors.Is(err, fs.ErrNotExist) {
			if !slices.Contains(gone, m.target) {
				gone = append(gone, m.target)
			}
			continue
		}
		copies = append(copies, m)
	}
	cs, err := w.running(service)
	if err != nil {
		return err
	}
	var content []byte
	if len(copies) > 0 {
		var buf bytes.Buffer
		if err := writeSyncTar(&buf, copies); err != nil {
			return err
		}
		content = buf.Bytes()
	}
	g, gctx := errgroup.WithContext(ctx)
	for _, ct := range cs {
		g.Go(func() error {
			if len(gone) > 0 {
				if err := w.remove(gctx, ct, gone); err != nil {
					return fmt.Errorf("deleting paths in %s: %w", ct.ID, err)
				}
			}
			if content == nil {
				return nil
			}
			rc := pipeRoot(w.c.root, ct, ct.Name)
			defer rc.close()
			if err := rc.Put(gctx, "/", bytes.NewReader(content), rootfs.PutOptions{NoOverwriteDirNonDir: true, CopyUIDGID: true}); err != nil {
				return fmt.Errorf("copying files to %s: %w", ct.ID, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// remove runs rm -rf of paths in the container, as Docker Compose does.
func (w *composeWatcher) remove(ctx context.Context, ct *container.Container, paths []string) error {
	var stderr bytes.Buffer
	code, err := w.c.execIn(ctx, ct, &guestspec.Exec{Args: append([]string{"rm", "-rf"}, paths...)}, io.Discard, &stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit code %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// writeSyncTar writes the files of ms as a tar to extract at the
// container's /, each under its target, directories with what is in them
// that their rule matches. Entries are as Docker's client makes them from
// Windows: root's, mode 0755.
func writeSyncTar(out io.Writer, ms []mapping) error {
	tw := tar.NewWriter(out)
	seen := map[string]bool{}
	add := func(p, target string, d fs.FileInfo) error {
		name := strings.TrimPrefix(target, "/")
		if name == "" || seen[name] {
			return nil
		}
		h := &tar.Header{Name: name, Mode: 0o755, ModTime: d.ModTime().Truncate(time.Second), Format: tar.FormatPAX}
		var f *os.File
		switch {
		case d.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil // gone since
			}
			if err != nil {
				return err
			}
			h.Typeflag, h.Linkname, h.Mode = tar.TypeSymlink, filepath.ToSlash(link), 0o777
		case d.IsDir():
			h.Typeflag, h.Name = tar.TypeDir, name+"/"
		case d.Mode().IsRegular():
			// Opened before its header is written, and sharing deletes: an
			// editor saves by renaming a file over another, which fails
			// while the file is open without FILE_SHARE_DELETE, and such an
			// open fails while the rename runs.
			var err error
			if f, err = storefile.Open(p); errors.Is(err, fs.ErrNotExist) {
				return nil // gone since: renamed, or removed
			} else if err != nil {
				return err
			}
			defer f.Close()
			fi, err := f.Stat()
			if err != nil {
				return err
			}
			h.Typeflag, h.Size, h.ModTime = tar.TypeReg, fi.Size(), fi.ModTime().Truncate(time.Second)
		default:
			return nil // what Windows has besides, which a container cannot
		}
		seen[name] = true
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if f == nil {
			return nil
		}
		n, err := io.CopyN(tw, f, h.Size)
		if errors.Is(err, io.EOF) {
			// Cut short as it was read, as by a save that truncates the
			// file and writes it again: the rest is zeros until that
			// save's change syncs it again.
			_, err = io.CopyN(tw, zeros{}, h.Size-n)
		}
		return err
	}
	slices.SortFunc(ms, func(a, b mapping) int { return strings.Compare(a.target, b.target) })
	for _, m := range ms {
		fi, err := os.Lstat(m.host)
		if err != nil {
			continue // gone since
		}
		if !fi.IsDir() {
			if err := add(m.host, m.target, fi); err != nil {
				return err
			}
			continue
		}
		err = filepath.WalkDir(m.host, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if p != m.host && !m.rule.Matches(p) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			return add(p, m.rule.TargetOf(p), fi)
		})
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// zeros reads as an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// rebuild builds the services' images again, then makes their containers
// again and starts them, as Docker Compose's watch does.
func (w *composeWatcher) rebuild(ctx context.Context, services []string) error {
	c := w.c
	w.log(fmt.Sprintf("Rebuilding service(s) %q after changes were detected...", services))
	is := image.Open(c.root)
	var old []string
	var builds []serviceBuild
	for _, n := range services {
		s := c.project.Services[n]
		ref := compose.ImageName(c.name, s)
		if img, err := is.Get(ref); err == nil {
			layers, _ := img.Layers()
			old = append(old, layers...)
		}
		var pr compose.Problems
		b := compose.TranslateBuild(c.project, s, &pr)
		if err := pr.Err(); err != nil {
			w.log(fmt.Sprintf("Build failed. Error: %v", err))
			return err
		}
		builds = append(builds, serviceBuild{service: n, ref: ref, build: b})
	}
	if err := c.buildServices(ctx, builds, w.build); err != nil {
		w.log(fmt.Sprintf("Build failed. Error: %v", err))
		return err
	}
	w.log(fmt.Sprintf("service(s) %q successfully built", services))
	if err := c.recreateServices(ctx, services); err != nil {
		w.log(fmt.Sprintf("Failed to recreate and restart service(s) after update. Error: %v", err))
		return err
	}
	if w.prune {
		c.pruneReplaced(old)
	}
	return nil
}

// recreateServices makes the services' containers again, without what
// they depend on, and starts them.
func (c *composeCtx) recreateServices(ctx context.Context, services []string) error {
	plan, err := c.plan(services, true, nil)
	if err != nil {
		return err
	}
	if err := c.prepare(ctx, plan, false, true, "", true); err != nil {
		return err
	}
	if err := c.converge(ctx, plan, upOptions{forceRecreate: true, noDeps: true, timeout: -1}); err != nil {
		return err
	}
	return c.startServices(ctx, plan.project, plan.names)
}

// pruneReplaced removes the layers, of those an image rebuilt had, that
// nothing lists any more. runwhp keeps no image a name no longer has, as
// Docker keeps a dangling one, which watch --prune removes: what is left
// of it are its layers, unless the build cache keeps them.
func (c *composeCtx) pruneReplaced(diffIDs []string) {
	if len(diffIDs) == 0 {
		return
	}
	release, err := exclusive(c.root)
	if err != nil {
		c.warn("pruning: %v", err)
		return
	}
	defer release()
	_, u, ok := loadStore()
	if !ok {
		return
	}
	u.Apply(u.Unlisted(diffIDs))
}

// runHook runs a sync+exec rule's exec in a container, its output on
// compose's.
func (w *composeWatcher) runHook(ctx context.Context, ct *container.Container, hook types.ServiceHook) error {
	ex := &guestspec.Exec{Args: hook.Command, User: hook.User, Cwd: hook.WorkingDir, Privileged: hook.Privileged}
	for _, k := range slices.Sorted(maps.Keys(hook.Environment)) {
		if v := hook.Environment[k]; v != nil {
			ex.Env = append(ex.Env, k+"="+*v)
		}
	}
	code, err := w.c.execIn(ctx, ct, ex, underLock(&w.c.mu, w.c.stdout), underLock(&w.c.mu, w.c.stderr))
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s hook exited with status %d", strings.Join(hook.Command, " "), code)
	}
	return nil
}

// execIn runs ex in a running container, its output to stdout and stderr,
// and returns its exit code.
func (c *composeCtx) execIn(ctx context.Context, ct *container.Container, ex *guestspec.Exec, stdout, stderr io.Writer) (int, error) {
	sess, err := vmm.StartExec(ctx, dialExec(c.root, ct.ID), ex, vmm.ExecStreams{Stdout: stdout, Stderr: stderr})
	if err != nil {
		return guestspec.ExitRuntime, err
	}
	defer sess.Close()
	return sess.Wait()
}

// syncWriter writes to w while holding mu.
type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func underLock(mu *sync.Mutex, w io.Writer) io.Writer { return syncWriter{mu, w} }

func (s syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
