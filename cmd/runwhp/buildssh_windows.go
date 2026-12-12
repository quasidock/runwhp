//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/quasidock/runwhp/internal/build"
	"github.com/quasidock/runwhp/internal/buildssh"
)

// sshSpec is one --ssh: an id, and the agent's pipe or key files.
type sshSpec struct {
	id    string
	paths []string
}

// parseSSH reads --ssh ID[=PATH[,PATH]], as buildx does.
func parseSSH(s string) (sshSpec, error) {
	id, paths, ok := strings.Cut(s, "=")
	if id == "" {
		return sshSpec{}, fmt.Errorf("--ssh %s: invalid ssh spec, an id is required", s)
	}
	spec := sshSpec{id: id}
	if ok {
		for _, p := range strings.Split(paths, ",") {
			if p != "" {
				spec.paths = append(spec.paths, p)
			}
		}
	}
	return spec, nil
}

// openSSH gives each --ssh its agent: a pipe it names, SSH_AUTH_SOCK's or
// Windows's OpenSSH agent's for one with no paths, or an agent of runwhp's
// own of the key files it names. close stops runwhp's agents.
func openSSH(specs []sshSpec) (agents map[string]build.SSH, close func(), err error) {
	var served []*buildssh.Agent
	closeAll := func() {
		for _, a := range served {
			a.Close()
		}
	}
	defer func() {
		if err != nil {
			closeAll()
		}
	}()
	agents = map[string]build.SSH{}
	for _, s := range specs {
		paths := s.paths
		if len(paths) == 0 {
			sock := os.Getenv("SSH_AUTH_SOCK")
			if sock == "" {
				sock = buildssh.OpenSSHPipe
			} else if !buildssh.IsPipe(sock) {
				return nil, nil, fmt.Errorf("--ssh %s: SSH_AUTH_SOCK is %s, which is not a named pipe: runwhp reaches only an agent on one, as Windows's OpenSSH agent is (%s), not the Unix socket of MSYS's or Cygwin's ssh-agent; give key files, as --ssh %s=%s", s.id, sock, buildssh.OpenSSHPipe, s.id, filepath.Join("~", ".ssh", "id_ed25519"))
			}
			paths = []string{sock}
		}
		if len(paths) == 1 && buildssh.IsPipe(paths[0]) {
			if err := buildssh.Check(paths[0]); err != nil {
				hint := ""
				if strings.EqualFold(paths[0], buildssh.OpenSSHPipe) {
					hint = "; is Windows's ssh-agent service running? Or give key files, as --ssh " + s.id + "=" + filepath.Join("~", ".ssh", "id_ed25519")
				}
				return nil, nil, fmt.Errorf("--ssh %s: %w%s", s.id, err, hint)
			}
			agents[s.id] = build.SSH{Pipe: paths[0]}
			continue
		}
		var files []string
		for _, p := range paths {
			if buildssh.IsPipe(p) {
				return nil, nil, fmt.Errorf("--ssh %s: an agent's pipe cannot be given with other paths", s.id)
			}
			if strings.HasPrefix(p, "~") {
				home, err := os.UserHomeDir()
				if err != nil {
					return nil, nil, err
				}
				p = filepath.Join(home, p[1:])
			}
			fi, err := os.Stat(p)
			if err != nil {
				return nil, nil, fmt.Errorf("--ssh %s: %w", s.id, err)
			}
			if fi.IsDir() {
				return nil, nil, fmt.Errorf("--ssh %s: %s is a directory, not a key file", s.id, p)
			}
			files = append(files, p)
		}
		a, err := buildssh.Serve(files)
		if err != nil {
			return nil, nil, fmt.Errorf("--ssh %s: %w", s.id, err)
		}
		served = append(served, a)
		agents[s.id] = build.SSH{Pipe: a.Pipe()}
	}
	return agents, closeAll, nil
}
