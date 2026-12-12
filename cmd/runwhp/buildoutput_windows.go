package main

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	"golang.org/x/term"

	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/untar"
)

// buildOutput is an -o, --output: the built root's files to a directory
// (local), or a tar (tar), a file or stdout; or the image (image), as
// without -o.
type buildOutput struct {
	kind string // "local", "tar" or "image"
	dest string // a tar's "" is stdout
}

// parseOutputs reads -o flags as buildx does: DEST alone is a local
// output, - a tar on stdout, and anything else type=TYPE,dest=DEST.
// console says whether stdout is a terminal, which a tar may not go to.
func parseOutputs(flags []string, console bool) ([]buildOutput, error) {
	var outs []buildOutput
	for _, f := range flags {
		var o buildOutput
		switch {
		case f == "-":
			o = buildOutput{kind: "tar"}
		case !strings.Contains(f, "="):
			o = buildOutput{kind: "local", dest: f}
		default:
			for _, field := range strings.Split(f, ",") {
				k, v, _ := strings.Cut(field, "=")
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "type":
					o.kind = v
				case "dest":
					o.dest = v
				}
			}
			if o.kind == "" {
				o.kind = "local"
			}
		}
		switch o.kind {
		case "local":
			if o.dest == "" {
				return nil, errors.New("dest is required for local exporter")
			}
		case "tar":
			if o.dest == "-" {
				o.dest = ""
			}
			if o.dest == "" && console {
				return nil, errors.New("dest file is required for tar exporter. refusing to write to console")
			}
		case "image", "docker", "moby":
			o.kind = "image"
		case "oci", "registry", "cacheonly":
			return nil, fmt.Errorf("output type %s is not supported by runwhp build", o.kind)
		default:
			return nil, fmt.Errorf("exporter %q could not be found", o.kind)
		}
		outs = append(outs, o)
	}
	return outs, nil
}

// isConsole reports whether w is a terminal.
func isConsole(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// recordsImage reports whether a build with outs records its image: with
// no -o, or one of type image.
func recordsImage(outs []buildOutput) bool {
	if len(outs) == 0 {
		return true
	}
	for _, o := range outs {
		if o.kind == "image" {
			return true
		}
	}
	return false
}

// exportOutputs writes the built image's files, as each local or tar
// output asks, with BuildKit's progress.
func exportOutputs(ctx context.Context, w *build.VM, progress *build.Progress, config []byte, outs []buildOutput, stdout io.Writer) error {
	var img dockerspec.DockerOCIImage
	if err := json.Unmarshal(config, &img); err != nil {
		return err
	}
	layers := make([]string, len(img.RootFS.DiffIDs))
	for i, d := range img.RootFS.DiffIDs {
		layers[i] = d.String()
	}
	for _, o := range outs {
		var err error
		switch o.kind {
		case "local":
			err = exportLocal(ctx, w, progress, layers, o.dest)
		case "tar":
			err = exportTar(ctx, w, progress, layers, o.dest, stdout)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// rootTar streams the files of layers, as a tar of BuildKit's exporters'
// form, to fn; no layers, no files.
func rootTar(ctx context.Context, w *build.VM, layers []string, fn func(*tar.Reader) error) error {
	if len(layers) == 0 {
		return fn(tar.NewReader(strings.NewReader(string(make([]byte, 1024)))))
	}
	root, err := w.Open(ctx, layers)
	if err != nil {
		return err
	}
	defer root.Close()
	tarrer, ok := root.(interface {
		Tar(context.Context, string) (io.ReadCloser, error)
	})
	if !ok {
		return errors.New("the guest's root cannot be read whole")
	}
	rc, err := tarrer.Tar(ctx, guestspec.RootImage)
	if err != nil {
		return err
	}
	defer rc.Close()
	return fn(tar.NewReader(rc))
}

// layerOnly reports whether hdr, named as exportName names it, is what
// runwhp's layers have that the image does not: the lost+found of their
// ext4, at the root.
func layerOnly(hdr *tar.Header, name string) bool {
	return name == "lost+found" && hdr.Typeflag == tar.TypeDir && hdr.Mode&0o777 == 0o700
}

// exportTar writes a tar of the root's files to dest, or to stdout, as
// BuildKit's tar exporter: no entry for the root, names without ./,
// directories with a slash, owners by number only, times to the
// nanosecond.
func exportTar(ctx context.Context, w *build.VM, progress *build.Progress, layers []string, dest string, stdout io.Writer) (err error) {
	v := progress.Vertex("exporting to client tarball")
	defer func() { v.End(err) }()
	out := stdout
	if dest != "" {
		f, err := os.Create(dest)
		if err != nil {
			return err
		}
		defer func() {
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}()
		out = f
	}
	tw := tar.NewWriter(out)
	err = rootTar(ctx, w, layers, func(tr *tar.Reader) error {
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			name := exportName(hdr.Name)
			if name == "" || layerOnly(hdr, name) {
				continue
			}
			if hdr.Typeflag == tar.TypeDir {
				name += "/"
			}
			hdr.Name, hdr.Uname, hdr.Gname, hdr.Format = name, "", "", tar.FormatPAX
			if hdr.Typeflag == tar.TypeLink {
				hdr.Linkname = exportName(hdr.Linkname)
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
		}
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	v.Log("sending tarball done")
	return nil
}

// exportLocal writes the root's files into the directory dest, made if it
// is not there, as BuildKit's local exporter: what dest holds already
// stays, unless the root has a file of its name.
func exportLocal(ctx context.Context, w *build.VM, progress *build.Progress, layers []string, dest string) (err error) {
	v := progress.Vertex("exporting to client directory")
	defer func() { v.End(err) }()
	if fi, err := os.Stat(dest); err == nil && !fi.IsDir() {
		return fmt.Errorf("destination directory %s is a file", dest)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	var size int64
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := rootTar(ctx, w, layers, func(tr *tar.Reader) error {
			for {
				hdr, err := tr.Next()
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
				if hdr.Name = exportName(hdr.Name); hdr.Name == "" || layerOnly(hdr, hdr.Name) {
					continue
				}
				if hdr.Typeflag == tar.TypeLink {
					hdr.Linkname = exportName(hdr.Linkname)
				}
				size += hdr.Size
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				if _, err := io.Copy(tw, tr); err != nil {
					return err
				}
			}
		})
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	err = untar.Unpack(pr, dest, untar.Options{})
	pr.CloseWithError(err)
	if err != nil {
		return err
	}
	v.Log("copying files %s done", humanBytes(size))
	return nil
}

// exportName is a root tar entry's name as an exporter writes it: with no
// leading / or ./; the root itself is "".
func exportName(name string) string {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "." {
		return ""
	}
	return name
}

// humanBytes is a size as BuildKit's progress shows one: 160B, 1.21kB,
// 3.40MB.
func humanBytes(n int64) string {
	units := []string{"kB", "MB", "GB", "TB"}
	if n < 1000 {
		return fmt.Sprintf("%dB", n)
	}
	f := float64(n)
	for _, u := range units {
		f /= 1000
		if f < 1000 {
			return fmt.Sprintf("%.2f%s", f, u)
		}
	}
	return fmt.Sprintf("%.2fPB", f/1000)
}
