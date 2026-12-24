//go:build windows

package hostfs

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/quasidock/runwhp/internal/fuse"
)

// FuzzOps has a guest do as the input says in a share with a junction out
// of it, while the host moves the junction into the places of directories
// the guest knows and back. What is outside must not be read or changed,
// whatever comes between the making of a path and its use.
func FuzzOps(f *testing.F) {
	// The guest looks up d, d/f and d/sub, the junction takes d's place,
	// and then something is done by one of those nodes, or by all.
	known := []byte{0, 0, 0, 0, 1, 1, 0, 1, 2, 14, 0, 0}
	all := bytes.Clone(known)
	for _, op := range [][]byte{{3, 2, 0}, {4, 1, 4}, {2, 1, 4}, {5, 1, 1}, {6, 1, 2}, {7, 1, 1}, {7, 16, 0x41}, {8, 18, 4}, {8, 2, 4}, {9, 1, 4}, {10, 2, 0}, {11, 3, 0}, {12, 1, 4}} {
		f.Add(append(bytes.Clone(known), op...), false)
		all = append(append(all, op...), 14, 0, 0)
	}
	f.Add(all, true)
	f.Add(append(bytes.Clone(known), 3, 2, 3, 0), false)
	f.Fuzz(func(t *testing.T, in []byte, racing bool) {
		if len(in) > 600 {
			return
		}
		dir, outside := testDir(t), testDir(t)
		for _, base := range []string{filepath.Join(dir, "d"), outside} {
			write(t, filepath.Join(base, "f"), "secret"[:len("secret")*boolInt(base == outside)]+"data")
			write(t, filepath.Join(base, "sub", "f"), "secret"[:len("secret")*boolInt(base == outside)]+"data")
		}
		junction(t, filepath.Join(dir, "j"), outside)
		before := tree(t, outside)
		fs := newFS(t, Share{Path: dir})
		fs.FreeBSD = len(in)%2 == 1 // whose files are closed, and opened again by their names

		// The host's renames, or another container's: at once, and as the
		// input says.
		move := func(from, to string) { os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)) }
		stop := make(chan struct{})
		var mover sync.WaitGroup
		swaps := 0
		if racing {
			mover.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					move("d", "t")
					move("j", "d")
					move("d", "j")
					move("t", "d")
				}
			})
		}

		names := []string{"d", "f", "sub", "j", "x", "y", "t"}
		nodes := []uint64{walk(t, fs, "0").Node}
		read := func(node, fh uint64) {
			b := make([]byte, 100)
			if n, _ := fs.Read(ctx, node, fh, 0, b); bytes.Contains(b[:n], []byte("secret")) {
				t.Error("read what is outside")
			}
		}
		keep := func(e fuse.Entry, err error) {
			if err == nil && e.Node != 0 && len(nodes) < 64 {
				nodes = append(nodes, e.Node)
			}
		}
		for ; len(in) >= 3; in = in[3:] {
			node, other := nodes[int(in[1])%len(nodes)], nodes[int(in[1]/16)%len(nodes)]
			name, name2 := names[int(in[2])%len(names)], names[int(in[2]/16)%len(names)]
			switch in[0] % 15 {
			case 0, 1:
				keep(fs.Lookup(ctx, node, name))
			case 2:
				keep(fs.Mkdir(ctx, node, name, 0o755))
			case 3:
				if fh, err := fs.Open(ctx, node, fuse.ORdwr); err == nil {
					read(node, fh)
					fs.Flush(ctx, node, fh)
					if in[2]%4 == 3 { // the junction takes a directory's place meanwhile
						move("d", "t")
						move("j", "d")
					}
					read(node, fh)
					fs.Write(ctx, node, fh, 0, []byte("w"))
					fs.Release(node, fh)
				}
			case 4:
				if e, fh, err := fs.Create(ctx, node, name, fuse.ORdwr|fuse.OCreat, 0o644); err == nil {
					read(e.Node, fh)
					fs.Write(ctx, e.Node, fh, 0, []byte("c"))
					fs.Release(e.Node, fh)
					keep(e, nil)
				}
			case 5:
				fs.Unlink(ctx, node, name)
			case 6:
				fs.Rmdir(ctx, node, name)
			case 7:
				fs.Rename(ctx, node, name, other, name2, 0)
			case 8:
				keep(fs.Link(ctx, node, other, name))
			case 9:
				keep(fs.Symlink(ctx, node, name, "f"))
			case 10:
				fs.Setattr(ctx, node, fuse.SetattrIn{Valid: fuse.SetSize | fuse.SetMode, Size: 1, Mode: 0o600})
			case 11:
				fs.Getattr(ctx, node)
				if fh, err := fs.Opendir(ctx, node); err == nil {
					fs.Readdir(ctx, node, fh, 0, true, func(e fuse.DirEntry) bool { keep(e.Entry, nil); return true })
					fs.Releasedir(node, fh)
				}
			case 12:
				keep(fs.Mknod(ctx, node, name, fuse.ModeFile|0o644, 0))
			case 13:
				fs.Forget(node, uint64(in[2]))
			case 14:
				if swaps++; swaps%2 == 1 {
					move("d", "t")
					move("j", "d")
				} else {
					move("d", "j")
					move("t", "d")
				}
			}
		}
		close(stop)
		mover.Wait()
		fs.Close()
		after := tree(t, outside)
		for p, was := range before {
			if after[p] != was {
				t.Errorf("outside, %s was %q and is %q", p, was, after[p])
			}
		}
		if len(after) != len(before) {
			t.Errorf("outside there is %v", after)
		}
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
