package compose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	ggcrtypes "github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"go.yaml.in/yaml/v4"
)

// The OCI versions publish --oci-version takes; "" tries 1.1, and 1.0 if
// the registry refuses it.
const (
	OCIVersion10 = "1.0"
	OCIVersion11 = "1.1"
)

// PublishLayers are the layers of the artifact publish pushes for p, as
// Docker Compose makes them: each compose file, with the env files and the
// local files it extends named by the hash of their path, then each file
// they extend, the env files if withEnv, and digests, the images pinned,
// if not nil.
func PublishLayers(ctx context.Context, p *types.Project, withEnv bool, digests []byte) ([]ocispec.Descriptor, error) {
	var layers []ocispec.Descriptor
	extFiles, envFiles := map[string]string{}, map[string]string{}
	for _, file := range p.ComposeFiles {
		data, err := publishFile(ctx, file, p, extFiles, envFiles)
		if err != nil {
			return nil, err
		}
		layers = append(layers, artifactLayer(MediaTypeFile, AnnotationFile, file, data))
	}
	// The files extended, and those they extend in turn, each once.
	done := map[string]bool{}
	for len(extFiles) > 0 {
		more := map[string]string{}
		for _, xf := range slices.Sorted(maps.Keys(extFiles)) {
			if done[xf] {
				continue
			}
			done[xf] = true
			data, err := publishFile(ctx, xf, p, more, map[string]string{})
			if err != nil {
				return nil, err
			}
			l := artifactLayer(MediaTypeFile, AnnotationFile, extFiles[xf], data)
			l.Annotations[AnnotationExtends] = "true"
			layers = append(layers, l)
		}
		extFiles = more
	}
	if withEnv {
		for _, file := range slices.Sorted(maps.Keys(envFiles)) {
			data, err := os.ReadFile(file)
			if err != nil {
				continue // as Docker Compose skips one it cannot read
			}
			layers = append(layers, artifactLayer(MediaTypeEnvFile, AnnotationEnvFile, envFiles[file], data))
		}
	}
	if digests != nil {
		layers = append(layers, artifactLayer(MediaTypeFile, AnnotationFile, "image-digests.yaml", digests))
	}
	return layers, nil
}

func artifactLayer(mediaType, annotation, path string, data []byte) ocispec.Descriptor {
	return ocispec.Descriptor{
		MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data)), Data: data,
		Annotations: map[string]string{AnnotationVersion: Version(), annotation: filepath.Base(path)},
	}
}

// publishFile is a compose file as publish pushes it: its env files and
// the local files it extends named by the hash of their path, which it
// adds to envFiles, those that exist, and extFiles.
func publishFile(ctx context.Context, file string, p *types.Project, extFiles, envFiles map[string]string) ([]byte, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	base, err := loader.LoadWithContext(ctx, types.ConfigDetails{
		WorkingDir: p.WorkingDir, Environment: p.Environment,
		ConfigFiles: []types.ConfigFile{{Filename: file, Content: data}},
	}, func(o *loader.Options) {
		o.SkipValidation, o.SkipExtends, o.SkipConsistencyCheck = true, true, true
		o.ResolvePaths, o.SkipInclude, o.Profiles = true, true, p.Profiles
	})
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(base.Services)) {
		s := base.Services[name]
		for i, ef := range s.EnvFiles {
			_, err := os.Stat(ef.Path)
			if err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("failed to access env file %s: %w", ef.Path, err)
			}
			// Named so, there or not, that the artifact never holds a
			// local path.
			hash := ArtifactFileName(ef.Path, ".env")
			if err == nil {
				envFiles[ef.Path] = hash
			}
			if data, err = replaceEnvFile(data, name, i, hash); err != nil {
				return nil, err
			}
		}
		if s.Extends == nil || s.Extends.File == "" {
			continue
		}
		if _, err := os.Stat(s.Extends.File); os.IsNotExist(err) {
			continue // not local: a remote resource
		}
		hash := ArtifactFileName(s.Extends.File, ".yaml")
		extFiles[s.Extends.File] = hash
		if data, err = replaceExtendsFile(data, name, hash); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// replaceExtendsFile names, in a compose file, the file a service extends
// anew, leaving the rest as it is.
func replaceExtendsFile(in []byte, service, value string) ([]byte, error) {
	s, err := yamlService(in, service)
	if err != nil {
		return nil, err
	}
	ext, err := yamlMapping(s, "extends")
	if err != nil {
		return nil, err
	}
	file, err := yamlMapping(ext, "file")
	if err != nil {
		return nil, err
	}
	return replaceScalar(in, file, value), nil
}

// replaceEnvFile names, in a compose file, a service's env file number i
// anew, leaving the rest as it is.
func replaceEnvFile(in []byte, service string, i int, value string) ([]byte, error) {
	s, err := yamlService(in, service)
	if err != nil {
		return nil, err
	}
	n, err := yamlMapping(s, "env_file")
	if err != nil {
		return nil, err
	}
	if n.Kind == yaml.SequenceNode {
		if i >= len(n.Content) {
			return nil, fmt.Errorf("env_file %d of service %s not found", i, service)
		}
		if n = n.Content[i]; n.Kind == yaml.MappingNode {
			if n, err = yamlMapping(n, "path"); err != nil {
				return nil, err
			}
		}
	}
	return replaceScalar(in, n, value), nil
}

func yamlService(in []byte, service string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(in, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("expected a compose file to be a mapping")
	}
	services, err := yamlMapping(doc.Content[0], "services")
	if err != nil {
		return nil, err
	}
	return yamlMapping(services, service)
}

func yamlMapping(n *yaml.Node, key string) (*yaml.Node, error) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
				return n.Content[i+1], nil
			}
		}
	}
	return nil, fmt.Errorf("key %v not found", key)
}

// replaceScalar puts value in place of the scalar n in the text it was
// read from. Docker Compose replaces to the end of the line, which breaks
// a flow mapping such as `extends: {file: base.yaml, service: base}`; the
// scalar alone is replaced here, or to the end of the line if it spans
// lines.
func replaceScalar(in []byte, n *yaml.Node, value string) []byte {
	start := 0
	for line := 1; line < n.Line; line++ {
		i := strings.IndexByte(string(in[start:]), '\n')
		if i < 0 {
			return in
		}
		start += i + 1
	}
	for col := 1; col < n.Column && start < len(in) && in[start] != '\n'; col++ {
		_, size := utf8.DecodeRune(in[start:])
		start += size
	}
	eol := len(in)
	if i := strings.IndexByte(string(in[start:]), '\n'); i >= 0 {
		eol = start + i
	}
	end := eol
	switch line := string(in[start:eol]); n.Style {
	case yaml.DoubleQuotedStyle:
		for i := 1; i < len(line); i++ {
			if line[i] == '\\' {
				i++
			} else if line[i] == '"' {
				end = start + i + 1
				break
			}
		}
	case yaml.SingleQuotedStyle:
		for i := 1; i < len(line); i++ {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				end = start + i + 1
				break
			}
		}
	case 0:
		if strings.HasPrefix(line, n.Value) {
			end = start + len(n.Value)
		}
	}
	out := append(append(slices.Clip(in[:start]), value...), in[end:]...)
	return out
}

// ImageDigests is the compose file publish --resolve-image-digests adds:
// each service's image pinned to its digest, which resolve gives.
func ImageDigests(p *types.Project, resolve func(reference.Named) (digest.Digest, error)) ([]byte, error) {
	resolved, err := p.WithImagesResolved(resolve)
	if err != nil {
		return nil, err
	}
	override := types.Project{Services: types.Services{}, Jobs: types.Jobs{}}
	for name, s := range resolved.Services {
		override.Services[name] = types.ServiceConfig{ContainerSpec: types.ContainerSpec{Image: s.Image}}
	}
	if len(resolved.Jobs) > 0 {
		// Jobs as services, through the same resolution.
		jobs := &types.Project{Services: types.Services{}}
		for name, j := range resolved.Jobs {
			jobs.Services[name] = types.ServiceConfig{Name: name, ContainerSpec: types.ContainerSpec{Image: j.Image}}
		}
		if jobs, err = jobs.WithImagesResolved(resolve); err != nil {
			return nil, err
		}
		for name, s := range jobs.Services {
			override.Jobs[name] = types.JobConfig{ContainerSpec: types.ContainerSpec{Image: s.Image}}
		}
	}
	return override.MarshalYAML()
}

// PushArtifact pushes the artifact of layers as tag, in OCI version, or
// 1.1 and 1.0 if the registry refuses it with an error that is not about
// credentials, which fellBack says. It returns the manifest's descriptor.
func PushArtifact(tag name.Reference, layers []ocispec.Descriptor, version string, opts ...remote.Option) (desc ocispec.Descriptor, fellBack bool, err error) {
	repo := tag.Context()
	if version == "" || version == OCIVersion11 {
		if err := pushBlob(repo, ocispec.DescriptorEmptyJSON, []byte("{}"), opts); err != nil {
			return desc, false, err
		}
	}
	for _, l := range layers {
		if err := pushBlob(repo, l, l.Data, opts); err != nil {
			return desc, false, err
		}
	}
	if version != "" {
		desc, err = pushArtifactManifest(tag, layers, version, opts)
		return desc, false, err
	}
	desc, err = pushArtifactManifest(tag, layers, OCIVersion11, opts)
	var te *transport.Error
	if errors.As(err, &te) && te.StatusCode >= 400 && te.StatusCode < 500 &&
		!slices.Contains([]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired}, te.StatusCode) {
		desc, err = pushArtifactManifest(tag, layers, OCIVersion10, opts)
		return desc, true, err
	}
	return desc, false, err
}

func pushBlob(repo name.Repository, d ocispec.Descriptor, data []byte, opts []remote.Option) error {
	return remote.WriteLayer(repo, static.NewLayer(data, ggcrtypes.MediaType(d.MediaType)), opts...)
}

// ArtifactManifest is the manifest of an artifact of layers, in OCI
// version, and the config it refers to.
func ArtifactManifest(layers []ocispec.Descriptor, version string, now time.Time) ([]byte, ocispec.Descriptor, error) {
	var config ocispec.Descriptor
	var artifactType string
	switch version {
	case OCIVersion10:
		data := []byte("{}")
		config = ocispec.Descriptor{MediaType: MediaTypeEmptyConfig, Digest: digest.FromBytes(data), Size: 2, Data: data}
	case OCIVersion11:
		config, artifactType = ocispec.DescriptorEmptyJSON, ArtifactTypeProject
	default:
		return nil, config, fmt.Errorf("unsupported OCI version: %s", version)
	}
	b, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageManifest,
		ArtifactType: artifactType, Config: config, Layers: layers,
		Annotations: map[string]string{"org.opencontainers.image.created": now.Format(time.RFC3339)},
	})
	return b, config, err
}

func pushArtifactManifest(tag name.Reference, layers []ocispec.Descriptor, version string, opts []remote.Option) (ocispec.Descriptor, error) {
	b, config, err := ArtifactManifest(layers, version, time.Now())
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	if version == OCIVersion10 {
		if err := pushBlob(tag.Context(), config, config.Data, opts); err != nil {
			return ocispec.Descriptor{}, err
		}
	}
	desc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(b), Size: int64(len(b)),
		Annotations: map[string]string{AnnotationVersion: Version()},
	}
	if version == OCIVersion11 {
		desc.ArtifactType = ArtifactTypeProject
	}
	return desc, remote.Put(tag, rawManifest{b, ocispec.MediaTypeImageManifest}, opts...)
}

// rawManifest is a manifest or an index for remote.Put to put as it is.
type rawManifest struct {
	b  []byte
	mt string
}

func (r rawManifest) RawManifest() ([]byte, error)            { return r.b, nil }
func (r rawManifest) MediaType() (ggcrtypes.MediaType, error) { return ggcrtypes.MediaType(r.mt), nil }

// PushAppIndex pushes, by digest, the index publish --app pushes: the
// manifests of images, copied into the artifact's repository, with the
// artifact as its subject.
func PushAppIndex(repo name.Repository, artifact ocispec.Descriptor, images []string, insecure []string, opts ...remote.Option) error {
	var manifests []ocispec.Descriptor
	for _, img := range images {
		_, src, err := ParseOCIReference(img, insecure)
		if err != nil {
			return err
		}
		d, err := remote.Get(src, opts...)
		if err != nil {
			return err
		}
		// Copied as an image or an index, which brings the blobs, mounted
		// from the image's repository where the registry is the same.
		if err := copyManifest(d, repo.Digest(d.Digest.String()), opts); err != nil {
			return err
		}
		manifests = append(manifests, ocispec.Descriptor{MediaType: string(d.MediaType), Digest: digest.Digest(d.Digest.String()), Size: d.Size})
	}
	artifact.Data = nil
	b, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests, Subject: &artifact,
		Annotations: map[string]string{AnnotationVersion: Version()},
	})
	if err != nil {
		return err
	}
	return remote.Put(repo.Digest(digest.FromBytes(b).String()), rawManifest{b, ocispec.MediaTypeImageIndex}, opts...)
}

func copyManifest(d *remote.Descriptor, dst name.Digest, opts []remote.Option) error {
	if d.MediaType.IsIndex() {
		ix, err := d.ImageIndex()
		if err != nil {
			return err
		}
		return remote.WriteIndex(dst, ix, opts...)
	}
	im, err := d.Image()
	if err != nil {
		return err
	}
	return remote.Write(dst, im, opts...)
}

// OnlyBuilt refuses a project publish cannot push: one with services or
// jobs that have a build section and no image.
func OnlyBuilt(p *types.Project) error {
	var names []string
	for _, n := range slices.Sorted(maps.Keys(p.Services)) {
		if s := p.Services[n]; s.Image == "" && s.Build != nil {
			names = append(names, n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(p.Jobs)) {
		if j := p.Jobs[n]; j.Image == "" && j.Build != nil {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("your Compose stack cannot be published as it only contains a build section for service(s):\n")
	for _, n := range names {
		fmt.Fprintf(&b, "- %q\n", n)
	}
	return errors.New(b.String())
}

// BindMountsPrompt is the question publish asks of a project with bind
// mounts, or "" for one without.
func BindMountsPrompt(p *types.Project) string {
	found := map[string][]types.ServiceVolumeConfig{}
	add := func(name string, vs []types.ServiceVolumeConfig) {
		for _, v := range vs {
			if v.Type == types.VolumeTypeBind {
				found[name] = append(found[name], v)
			}
		}
	}
	for n, s := range p.Services {
		add(n, s.Volumes)
	}
	for n, j := range p.Jobs {
		add(n, j.Volumes)
	}
	if len(found) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("you are about to publish bind mounts declaration within your OCI artifact.\n" +
		"only the bind mount declarations will be added to the OCI artifact (not content)\n" +
		"please double check that you are not mounting potential user's sensitive directories or data\n")
	for _, n := range slices.Sorted(maps.Keys(found)) {
		b.WriteString(n) // as Docker Compose writes it, without a separator
		for _, v := range found[n] {
			b.WriteString(v.String() + "\n")
		}
	}
	b.WriteString("Are you ok to publish these bind mount declarations?")
	return b.String()
}

// The keyword detector Docker Compose finds sensitive environment
// variables with: DefangLabs' secret-detector's, with its threshold 0.
// Compiled on first use, as every compose command would pay for them.
var sensitiveRE = sync.OnceValues(func() (key, value *regexp.Regexp) {
	return regexp.MustCompile(`(?m)^\s*(?i)(?:(?:var|let|set|dim|declare|export|const|readonly)[\t ]+)?(?-i)\[?[\t ]*['"]?` +
			`[\.\[~\-\w]*(?i)(?:` + strings.Join([]string{
			`api[-_]?key`, `access[-_]?key`, `auth[-_]?key`, `service[-_]?key`, `account[-_]?key`, `db[-_]?key`,
			`database[-_]?key`, `priv[-_]?key`, `private[-_]?key`, `client[-_]?key`, `db[-_]?pass`, `database[-_]?pass`,
			`key[-_]?pass`, `password`, `passwd`, `pwd`, `secret`, `token`, `contraseña`, `contrasena`,
		}, "|") + `)(?-i)[\.\[\]~\-\w]*` + `['"]?[\t ]*\]?\s*$`),
		regexp.MustCompile(`(?m)^\s*\[?[\t ]*['"]?[^${\s].+[^}\s]['"]?[\t ]*\]?[\t ]*;?\s*$`)
})

func sensitive(key, value string) bool {
	k, v := sensitiveRE()
	return k.MatchString(key) && v.MatchString(strings.ReplaceAll(value, "$$", "X"))
}

// EnvPrompts are the questions publish asks of a project's files, as
// written: of env files and literal values of sensitive-looking variables
// unless withEnv, and of literal config contents.
func EnvPrompts(ctx context.Context, p *types.Project, withEnv bool) ([]string, error) {
	type findings struct {
		envFile bool
		keys    map[string]bool
	}
	services := map[string]*findings{}
	configs := map[string]bool{}
	record := func(name string, spec types.ContainerSpec) {
		var keys []string
		for k, v := range spec.Environment {
			if v != nil && sensitive(k, *v) {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 && len(spec.EnvFiles) == 0 {
			return
		}
		f := services[name]
		if f == nil {
			f = &findings{keys: map[string]bool{}}
			services[name] = f
		}
		f.envFile = f.envFile || len(spec.EnvFiles) > 0
		for _, k := range keys {
			f.keys[k] = true
		}
	}
	seen := map[string]bool{}
	queue := slices.Clone(p.ComposeFiles)
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		raw, err := loader.LoadWithContext(ctx, types.ConfigDetails{
			WorkingDir: p.WorkingDir, Environment: p.Environment, ConfigFiles: []types.ConfigFile{{Filename: file}},
		}, func(o *loader.Options) {
			o.SkipValidation, o.SkipExtends, o.SkipConsistencyCheck = true, true, true
			o.ResolvePaths, o.SkipInclude, o.SkipInterpolation, o.SkipResolveEnvironment = true, true, true, true
			o.Profiles = p.Profiles
		})
		if err != nil {
			return nil, fmt.Errorf("failed to load compose file %s: %w", file, err)
		}
		for _, s := range raw.Services {
			record(s.Name, s.ContainerSpec)
			if s.Extends != nil && s.Extends.File != "" {
				if _, err := os.Stat(s.Extends.File); err == nil {
					queue = append(queue, s.Extends.File)
				}
			}
		}
		for n, j := range raw.Jobs {
			record(n, j.ContainerSpec)
		}
		for n, c := range raw.Configs {
			if c.Content != "" && sensitive("password", c.Content) {
				configs[n] = true
			}
		}
	}
	var prompts []string
	if !withEnv && len(services) > 0 {
		var b strings.Builder
		b.WriteString("you are about to publish env-related declarations within your OCI artifact.\n")
		b.WriteString("env_file paths and literal values for sensitive-looking keys are embedded as-is in the published YAML;\n")
		b.WriteString("interpolated values like \"${VAR}\" are kept symbolic and have already been excluded.\n")
		for _, n := range slices.Sorted(maps.Keys(services)) {
			f := services[n]
			if f.envFile {
				fmt.Fprintf(&b, "  %q: env_file declared\n", n)
			}
			if len(f.keys) > 0 {
				var quoted []string
				for _, k := range slices.Sorted(maps.Keys(f.keys)) {
					quoted = append(quoted, strconv.Quote(k))
				}
				fmt.Fprintf(&b, "  %q: literal value for %s\n", n, strings.Join(quoted, ", "))
			}
		}
		b.WriteString("Use --with-env to silence this prompt and always publish env declarations.\n")
		b.WriteString("Are you ok to publish these env declarations?")
		prompts = append(prompts, b.String())
	}
	if len(configs) > 0 {
		var b strings.Builder
		b.WriteString("you are about to publish literal inline config content within your OCI artifact.\n")
		for _, n := range slices.Sorted(maps.Keys(configs)) {
			fmt.Fprintf(&b, "  config %q\n", n)
		}
		b.WriteString("Are you ok to publish these config contents?")
		prompts = append(prompts, b.String())
	}
	return prompts, nil
}
