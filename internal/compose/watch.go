package compose

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

// WatchRule is one of a service's develop.watch rules, as compose watch
// applies it.
type WatchRule struct {
	Service string
	// Path is the rule's path on the host, absolute: a directory or a file.
	Path string
	// Target is where Path is in the container, for the actions that sync.
	Target      string
	Action      types.WatchAction
	Exec        types.ServiceHook
	InitialSync bool

	ignore  *patternmatcher.PatternMatcher // the rule's, from Path
	include *patternmatcher.PatternMatcher // the rule's, from Path
	// context and dockerignore are the service's build context, and what
	// its .dockerignore excludes, from it.
	context      string
	dockerignore *patternmatcher.PatternMatcher
}

// ephemeral are the files editors and tools make for a moment, which
// Docker Compose's watch ignores wherever they are: GoLand's, Emacs's,
// Vim's, Kate's, and those Go makes to learn the umask.
var ephemeral = mustMatcher([]string{
	"**/*___jb_old___", "**/*___jb_tmp___", "**/.idea/**",
	"**/.#*", "**/#*#",
	"**/4913", "**/*~", "**/.*.swp", "**/.*.swx", "**/.*.swo", "**/.*.swn",
	"**/.*.kate-swp",
	"**/*-go-tmp-umask",
})

func mustMatcher(patterns []string) *patternmatcher.PatternMatcher {
	pm, err := patternmatcher.New(patterns)
	if err != nil {
		panic(err)
	}
	return pm
}

// Watched reports whether any of the services has develop.watch rules.
func Watched(p *types.Project, services []string) bool {
	for _, n := range services {
		if s, ok := p.Services[n]; ok && s.Develop != nil && len(s.Develop.Watch) > 0 {
			return true
		}
	}
	return false
}

// WatchRules are the service's develop.watch rules, refused as Docker
// Compose refuses them.
func WatchRules(s types.ServiceConfig) ([]*WatchRule, error) {
	if s.Develop == nil {
		return nil, nil
	}
	var dockerignore *patternmatcher.PatternMatcher
	var context string
	if s.Build != nil {
		context = s.Build.Context
		dockerfile := s.Build.Dockerfile
		if dockerfile != "" && !filepath.IsAbs(dockerfile) {
			dockerfile = filepath.Join(context, dockerfile)
		}
		patterns, err := readIgnore(context, dockerfile)
		if err != nil {
			return nil, fmt.Errorf("service %q: reading the .dockerignore: %w", s.Name, err)
		}
		if len(patterns) > 0 {
			if dockerignore, err = patternmatcher.New(patterns); err != nil {
				return nil, fmt.Errorf("service %q: the .dockerignore: %w", s.Name, err)
			}
		}
	}
	var rules []*WatchRule
	for _, t := range s.Develop.Watch {
		if t.Action == types.WatchActionRebuild && s.Build == nil {
			return nil, fmt.Errorf("can't watch service %q with action %s without a build context", s.Name, t.Action)
		}
		r := &WatchRule{Service: s.Name, Path: filepath.Clean(t.Path), Target: t.Target, Action: t.Action,
			Exec: t.Exec, InitialSync: t.InitialSync, context: context, dockerignore: dockerignore}
		var err error
		if len(t.Ignore) > 0 {
			if r.ignore, err = patternmatcher.New(t.Ignore); err != nil {
				return nil, fmt.Errorf("service %q: watch %s: ignore: %w", s.Name, t.Path, err)
			}
		}
		if len(t.Include) > 0 {
			if r.include, err = patternmatcher.New(t.Include); err != nil {
				return nil, fmt.Errorf("service %q: watch %s: include: %w", s.Name, t.Path, err)
			}
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// readIgnore reads a build's ignore patterns: the Dockerfile's own,
// <Dockerfile>.dockerignore, else the context's .dockerignore.
func readIgnore(dir, dockerfile string) ([]string, error) {
	paths := []string{filepath.Join(dir, ".dockerignore")}
	if dockerfile != "" {
		paths = append([]string{dockerfile + ".dockerignore"}, paths...)
	}
	for _, p := range paths {
		f, err := os.Open(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return ignorefile.ReadAll(f)
	}
	return nil, nil
}

// relUnder is p relative to base, with the host's separators, if p is base
// or within it, as Windows compares names: without regard to case.
func relUnder(base, p string) (string, bool) {
	base, p = filepath.Clean(base), filepath.Clean(p)
	if len(p) < len(base) || !strings.EqualFold(p[:len(base)], base) {
		return "", false
	}
	rest := p[len(base):]
	switch {
	case rest == "":
		return ".", true
	case rest[0] == filepath.Separator:
		return rest[1:], true
	case strings.HasSuffix(base, string(filepath.Separator)):
		return rest, true
	}
	return "", false
}

// matches reports whether pm matches rel, or a directory it is in.
func matches(pm *patternmatcher.PatternMatcher, rel string) bool {
	if pm == nil || rel == "." {
		return false
	}
	ok, _ := pm.MatchesOrParentMatches(rel)
	return ok
}

// Matches reports whether a change to p, a host path, concerns the rule:
// p is its path or within it, and nothing ignores it.
func (r *WatchRule) Matches(p string) bool {
	rel, ok := relUnder(r.Path, p)
	if !ok {
		return false
	}
	if rel != "." && slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(e string) bool { return strings.EqualFold(e, ".git") }) {
		return false
	}
	if matches(ephemeral, rel) || matches(r.ignore, rel) {
		return false
	}
	if r.dockerignore != nil {
		if crel, ok := relUnder(r.context, p); ok && matches(r.dockerignore, crel) {
			return false
		}
	}
	if r.include != nil && rel != "." && !matches(r.include, rel) {
		return false
	}
	return true
}

// TargetOf is where p, a host path the rule matches, is in the container.
func (r *WatchRule) TargetOf(p string) string {
	rel, ok := relUnder(r.Path, p)
	if !ok || rel == "." {
		return r.Target
	}
	return path.Join(r.Target, filepath.ToSlash(rel))
}

// Syncs reports whether the rule copies changes into the containers.
func (r *WatchRule) Syncs() bool {
	switch r.Action {
	case types.WatchActionSync, types.WatchActionSyncRestart, types.WatchActionSyncExec:
		return true
	}
	return false
}
