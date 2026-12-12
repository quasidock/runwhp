// Package buildssh gives a build's RUN --mount=type=ssh steps their agents,
// as buildx's --ssh does: a named pipe of an agent already running, as
// Windows's OpenSSH agent's, or an agent of runwhp's own holding the key
// files --ssh names, served on a pipe of its own for as long as the build
// runs.
package buildssh

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/quasidock/runwhp/internal/container"
)

// OpenSSHPipe is Windows's OpenSSH agent's pipe, which --ssh default
// reaches when SSH_AUTH_SOCK is not set, as buildx does on Windows.
const OpenSSHPipe = `\\.\pipe\openssh-ssh-agent`

// IsPipe reports whether p names a named pipe.
func IsPipe(p string) bool {
	return strings.HasPrefix(strings.ToLower(strings.ReplaceAll(p, "/", `\`)), `\\.\pipe\`)
}

// Agent is an agent of key files, served on a pipe of its own.
type Agent struct {
	pipe string
	l    net.Listener
	wg   sync.WaitGroup

	mu     sync.Mutex
	conns  map[net.Conn]bool
	closed bool
}

// Pipe is the agent's pipe.
func (a *Agent) Pipe() string { return a.pipe }

// Close stops serving the agent, and ends its connections: a client's end
// may never reach it, as a pipe in byte mode carries no half-close.
func (a *Agent) Close() error {
	err := a.l.Close()
	a.mu.Lock()
	a.closed = true
	for c := range a.conns {
		c.Close()
	}
	a.mu.Unlock()
	a.wg.Wait()
	return err
}

// Serve loads the private keys in files, which must not be encrypted, and
// serves an agent holding them on a pipe only this user can reach.
func Serve(files []string) (*Agent, error) {
	keyring := agent.NewKeyring()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		key, err := ssh.ParseRawPrivateKey(data)
		if err != nil {
			return nil, fmt.Errorf("failed to parse %s: %w", f, err)
		}
		if err := keyring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			return nil, fmt.Errorf("failed to add %s: %w", f, err)
		}
	}
	sddl, err := container.PipeSecurity()
	if err != nil {
		return nil, err
	}
	b := make([]byte, 8)
	rand.Read(b)
	a := &Agent{pipe: `\\.\pipe\runwhp-ssh-` + hex.EncodeToString(b), conns: map[net.Conn]bool{}}
	if a.l, err = winio.ListenPipe(a.pipe, &winio.PipeConfig{SecurityDescriptor: sddl}); err != nil {
		return nil, err
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		for {
			c, err := a.l.Accept()
			if err != nil {
				return
			}
			a.mu.Lock()
			if a.closed {
				a.mu.Unlock()
				c.Close()
				return
			}
			a.conns[c] = true
			a.mu.Unlock()
			a.wg.Add(1)
			go func() {
				defer a.wg.Done()
				agent.ServeAgent(keyring, c)
				c.Close()
				a.mu.Lock()
				delete(a.conns, c)
				a.mu.Unlock()
			}()
		}
	}()
	return a, nil
}

// Check reports whether an agent answers on pipe, as a build that needs
// one would otherwise learn only once a step fails to reach it.
func Check(pipe string) error {
	timeout := 2 * time.Second
	c, err := winio.DialPipe(pipe, &timeout)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no agent listens on %s", pipe)
		}
		return err
	}
	return c.Close()
}
