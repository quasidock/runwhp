package build

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/quasidock/runwhp/internal/rootfs"
)

// Hostname is a RUN step's, as BuildKit's.
const Hostname = "buildkitsandbox"

// pipesDir is where a heredoc with a shebang is run from, as BuildKit
// mounts it: below /dev, a tmpfs, so it is no part of the step's layer.
const pipesDir = "/dev/pipes"

// dispatchRun runs a RUN step, as BuildKit's dispatchRun.
func (b *builder) dispatchRun(ctx context.Context, s *stage, c *instructions.RunCommand, cmd command) error {
	onBuild := cmd.onBuild
	args := c.CmdLine
	name := c.String()
	var files []inlineFile
	if len(c.Files) > 0 {
		if len(args) != 1 || !c.PrependShell {
			return fmt.Errorf("parsing produced an invalid run command: %v", args)
		}
		if heredoc := parser.MustParseHeredoc(args[0]); heredoc != nil {
			data := c.Files[0].Data
			if c.Files[0].Chomp {
				data = parser.ChompHeredocContent(data)
			}
			if strings.HasPrefix(data, "#!") {
				// A single heredoc with a shebang: a file to run.
				p := path.Join(pipesDir, c.Files[0].Name)
				files = append(files, inlineFile{path: p, data: data, mode: 0o755})
				args = []string{p}
			} else {
				// A single heredoc: its contents run in the shell.
				args = []string{data}
			}
			name += fmt.Sprintf(" (%s)", summarizeHeredoc(c.Files[0].Data))
		} else {
			// Several: put back together, for the shell to read.
			var sb strings.Builder
			sb.WriteString(args[0])
			for _, f := range c.Files {
				sb.WriteByte('\n')
				sb.WriteString(f.Data)
				sb.WriteString(f.Name)
			}
			args = []string{sb.String()}
		}
	}
	if c.PrependShell {
		args = withShell(s.img, args)
	}

	network, host := !b.o.NoNetwork, b.o.HostNetwork && !b.o.NoNetwork
	switch instructions.GetNetwork(c) {
	case instructions.NetworkNone:
		network, host = false, false
	case instructions.NetworkHost:
		// As BuildKit: the step needs the network.host entitlement, which
		// --network host grants too.
		if !b.o.HostNetwork && !b.o.AllowNetworkHost {
			return ErrNetworkHost
		}
		network, host = true, true
	case instructions.NetworkDefault:
	default:
		return fmt.Errorf("RUN --network=%s is not supported by runwhp build", instructions.GetNetwork(c))
	}
	if sec := instructions.GetSecurity(c); sec != "" && sec != instructions.SecuritySandbox && sec != instructions.SecurityInsecure {
		return fmt.Errorf("RUN --security=%s is not supported", sec)
	}
	if slices.Contains(c.FlagsUsed, "device") {
		return errors.New("RUN --device is not supported by runwhp build")
	}
	if s.platform.OS == "freebsd" {
		if host {
			return errors.New("RUN --network=host is not supported for FreeBSD images")
		}
		if instructions.GetSecurity(c) == instructions.SecurityInsecure {
			return errors.New("RUN --security=insecure is not supported for FreeBSD images")
		}
	}

	env := s.env.list()
	netKey := strconv.FormatBool(network)
	if host {
		netKey = "host"
	}
	key := []string{"run", "user=" + s.img.Config.User, "cwd=" + workdirOf(s.img), "network=" + netKey}
	key = append(key, env...)
	for _, h := range b.o.Hosts {
		key = append(key, "host="+h)
	}
	for _, f := range files {
		key = append(key, "file", f.path, f.data)
	}
	mounts, mkey, extraEnv, err := b.runMounts(ctx, s, c, cmd.mounts)
	if err != nil {
		return err
	}
	key = append(key, mkey...)
	// The proxy arguments reach the process, but neither its history nor
	// its key, as with BuildKit.
	for _, kv := range b.proxy {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") }) {
			env = append(env, kv)
		}
	}
	env = append(env, extraEnv...)

	msg := "RUN " + runCommandString(args, s.args, s.env) + " # buildkit"
	v := b.progress.start(b.prefix(s, onBuildPrefix(onBuild)+name))
	step := &Step{
		Fill: func(ctx context.Context, r Root) error {
			for _, f := range files {
				if err := r.Put(ctx, path.Dir(f.path), fileTar(path.Base(f.path), f.data, f.mode), rootfs.PutOptions{MakeDir: true}); err != nil {
					return err
				}
			}
			return nil
		},
		Run: &Process{
			Args: args, Env: env, Cwd: workdirOf(s.img), User: s.img.Config.User, Hostname: Hostname,
			Network: network, HostNetwork: host, Hosts: b.o.Hosts, Mounts: mounts, Output: v,
		},
	}
	cached, err := b.layerStep(ctx, s, msg, key, step)
	var ee *ExitError
	if errors.As(err, &ee) {
		err = fmt.Errorf("process %q did not complete successfully: %w", strings.Join(args, " "), err)
	}
	v.end(err, cached)
	return err
}

// runMounts turns a RUN step's --mount flags into the worker's mounts, the
// parts of its cache key they add, and the environment its secrets give.
func (b *builder) runMounts(ctx context.Context, s *stage, c *instructions.RunCommand, from []fromSource) ([]Mount, []string, []string, error) {
	var out []Mount
	var key, env []string
	sshIndex, sshTarget := 0, ""
	bsd := s.platform.OS == "freebsd"
	for i, m := range instructions.GetMounts(c) {
		target := m.Target
		if target != "" && !path.IsAbs(target) {
			target = path.Join("/", workdirOf(s.img), target)
		}
		var src fromSource
		if i < len(from) {
			src = from[i]
		}
		if bsd {
			switch {
			case m.Type == instructions.MountTypeSSH:
				return nil, nil, nil, errors.New("RUN --mount=type=ssh is not supported for FreeBSD images")
			case m.Type == instructions.MountTypeBind && !m.ReadOnly:
				return nil, nil, nil, errors.New("RUN --mount=type=bind,rw is not supported for FreeBSD images: nothing keeps its writes from the source")
			case src.stage != nil && src.stage.platform.OS != "freebsd":
				return nil, nil, nil, errors.New("RUN --mount with from= shows FreeBSD images the files of other FreeBSD ones only: use COPY --from")
			}
		}
		switch m.Type {
		case instructions.MountTypeCache:
			if target == "" {
				return nil, nil, nil, errors.New("mount type cache requires a target")
			}
			id := m.CacheID
			if id == "" {
				id = path.Clean(target)
			}
			if src != (fromSource{}) {
				// As BuildKit's: a cache the source fills, with its owner
				// and mode, which lasts the build.
				seed, skey, err := b.mountSource(ctx, src, m.Source, true, s.platform)
				if err != nil {
					return nil, nil, nil, err
				}
				root, err := b.seededRoot()
				if err != nil {
					return nil, nil, nil, err
				}
				vol := "seeded-" + digestString(id, skey)[:24]
				out = append(out, Mount{Kind: "cache", Target: target, ID: vol, ReadOnly: m.ReadOnly, Seed: &seed, VolumeRoot: root})
				key = append(key, "cache", id, target, fmt.Sprint(m.ReadOnly), "from", skey)
				continue
			}
			vol := CacheVolume(id)
			if bsd {
				vol = CacheVolume("freebsd:" + id) // of another file system
			}
			out = append(out, Mount{Kind: "cache", Target: target, ID: vol, CacheID: id, Private: m.CacheSharing == instructions.MountSharingPrivate, ReadOnly: m.ReadOnly, UID: m.UID, GID: m.GID, Mode: m.Mode})
			key = append(key, "cache", id, target, fmt.Sprint(m.ReadOnly))
		case instructions.MountTypeTmpfs:
			if target == "" {
				return nil, nil, nil, errors.New("mount type tmpfs requires a target")
			}
			out = append(out, Mount{Kind: "tmpfs", Target: target})
			key = append(key, "tmpfs", target)
		case instructions.MountTypeBind:
			if target == "" {
				return nil, nil, nil, errors.New("mount type bind requires a target")
			}
			bm, skey, err := b.mountSource(ctx, src, m.Source, m.ReadOnly, s.platform)
			if err != nil {
				return nil, nil, nil, err
			}
			bm.Target = target
			out = append(out, bm)
			key = append(key, "bind", m.Source, target, skey)
			if !m.ReadOnly {
				key = append(key, "rw")
			}
		case instructions.MountTypeSecret:
			id := m.CacheID
			if id == "" && target != "" {
				id = path.Base(target)
			}
			if id == "" {
				return nil, nil, nil, errors.New("one of source, target required")
			}
			sec, ok := b.o.Secrets[id]
			if !ok {
				if m.Required {
					return nil, nil, nil, fmt.Errorf("secret %s: not found", id)
				}
				continue
			}
			key = append(key, "secret", id, target)
			if m.Env != nil {
				name := *m.Env
				if name == "" {
					name = id
				}
				data, err := os.ReadFile(sec.Path)
				if err != nil {
					return nil, nil, nil, fmt.Errorf("secret %s: %w", id, err)
				}
				env = append(env, name+"="+string(data))
				key = append(key, "env="+name)
				if target == "" {
					continue
				}
			}
			if target == "" {
				target = "/run/secrets/" + id
			}
			out = append(out, Mount{Kind: "secret", Target: target, Source: sec.Path, ReadOnly: true, UID: m.UID, GID: m.GID, Mode: m.Mode})
		case instructions.MountTypeSSH:
			// As BuildKit's dispatchSSH and llb's exec: the agent of --ssh's
			// id, default by default, at the target or the next
			// /run/buildkit/ssh_agent.N, root's 0600 unless asked otherwise.
			// A mount whose id --ssh did not give is left out unless
			// required, but still counts, and still names SSH_AUTH_SOCK.
			if m.Source != "" {
				return nil, nil, nil, errors.New("ssh does not support source")
			}
			id := m.CacheID
			if id == "" {
				id = "default"
			}
			if target == "" {
				target = fmt.Sprintf("/run/buildkit/ssh_agent.%d", sshIndex)
			}
			sshIndex++
			if sshTarget == "" {
				sshTarget = target
			}
			mode := uint64(0o600)
			if m.Mode != nil {
				mode = *m.Mode
			}
			key = append(key, "ssh", id, target, fmt.Sprint(derefOr(m.UID, 0), derefOr(m.GID, 0), mode))
			src, ok := b.o.SSH[id]
			if !ok {
				if m.Required {
					return nil, nil, nil, fmt.Errorf("unset ssh forward key %s", id)
				}
				continue
			}
			out = append(out, Mount{Kind: "ssh", Target: target, Source: src.Pipe, UID: m.UID, GID: m.GID, Mode: &mode})
		default:
			return nil, nil, nil, fmt.Errorf("RUN --mount=type=%s is not supported by runwhp build", m.Type)
		}
	}
	if sshTarget != "" && !slices.ContainsFunc(s.env.list(), func(e string) bool { return strings.HasPrefix(e, "SSH_AUTH_SOCK=") }) {
		env = append(env, "SSH_AUTH_SOCK="+sshTarget)
	}
	return out, key, env, nil
}

// mountSource is a bind of source in src, read-only or taking writes the
// step throws away, with no target yet; and its part of the step's key. A
// stage or an image is a layers mount of its layers; a directory, the
// build's context without from=, a host bind.
func (b *builder) mountSource(ctx context.Context, src fromSource, source string, readOnly bool, plat ocispecs.Platform) (Mount, string, error) {
	p := path.Clean("/" + source)
	switch {
	case src.stage != nil:
		return Mount{Kind: "layers", Source: p, Layers: layersOf(src.stage.img), ReadOnly: readOnly}, "stage:" + src.stage.key, nil
	case src.image != "":
		id, raw, err := b.w.Image(ctx, src.image, plat, b.lazy())
		if err != nil {
			return Mount{}, "", err
		}
		var img dockerspec.DockerOCIImage
		if err := json.Unmarshal(raw, &img); err != nil {
			return Mount{}, "", err
		}
		return Mount{Kind: "layers", Source: p, Layers: layersOf(img), ReadOnly: readOnly}, "image:" + id, nil
	}
	c := b.o.Context
	if src.local != nil {
		c = src.local
	}
	if c == nil {
		return Mount{}, "", errors.New("RUN --mount=type=bind needs a build context")
	}
	host, err := c.hostPath(source)
	if err != nil {
		return Mount{}, "", err
	}
	sum, err := c.hash(p)
	if err != nil {
		return Mount{}, "", err
	}
	return Mount{Kind: "bind", Source: host, ReadOnly: readOnly}, sum, nil
}

// seededRoot is the store of the build's seeded cache volumes, made the
// first time one is asked for.
func (b *builder) seededRoot() (string, error) {
	b.seededMu.Lock()
	defer b.seededMu.Unlock()
	if b.seeded == "" {
		dir, err := os.MkdirTemp(b.o.TempDir, "cachefrom-")
		if err != nil {
			return "", err
		}
		b.seeded = dir
		// Once the workers are done with them.
		b.group.mu.Lock()
		b.group.atClose = append(b.group.atClose, func() { os.RemoveAll(dir) })
		b.group.mu.Unlock()
	}
	return b.seeded, nil
}

// derefOr is *p, or def if p is nil.
func derefOr(p *uint64, def uint64) uint64 {
	if p == nil {
		return def
	}
	return *p
}

// CacheVolume names the volume of a cache mount's id.
func CacheVolume(id string) string { return "cache-" + digestString(id)[:24] }

// inlineFile is a heredoc to put in place before a step runs.
type inlineFile struct {
	path, data string
	mode       int64
}

// fileTar is a tar of one file.
func fileTar(name, data string, mode int64) *bytes.Buffer {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(data))})
	tw.Write([]byte(data))
	tw.Close()
	return &buf
}

// runCommandString is BuildKit's: the arguments in scope, then args.
func runCommandString(args []string, buildArgs []instructions.KeyValuePairOptional, env shell.EnvGetter) string {
	var tmp []string
	idx := map[string]int{}
	for _, arg := range buildArgs {
		v, ok := env.Get(arg.Key)
		if !ok {
			v = arg.ValueString()
		}
		if i, ok := idx[arg.Key]; ok {
			tmp[i] = arg.Key + "=" + v
		} else {
			idx[arg.Key] = len(tmp)
			tmp = append(tmp, arg.Key+"="+v)
		}
	}
	if len(tmp) > 0 {
		tmp = append([]string{fmt.Sprintf("|%d", len(tmp))}, tmp...)
	}
	return strings.Join(append(tmp, args...), " ")
}

// summarizeHeredoc is BuildKit's: a heredoc's first line.
func summarizeHeredoc(doc string) string {
	doc = strings.TrimSpace(doc)
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	summary := lines[0]
	if len(lines) > 1 {
		summary += "..."
	}
	return summary
}

// workdirOf is an image's working directory, / if it has none.
func workdirOf(img dockerspec.DockerOCIImage) string {
	if wd := img.Config.WorkingDir; wd != "" {
		return wd
	}
	return "/"
}

func onBuildPrefix(onBuild bool) string {
	if onBuild {
		return "ONBUILD "
	}
	return ""
}
