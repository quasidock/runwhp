//go:build windows

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/quasidock/runwhp/internal/buildssh"
)

func TestParseSSH(t *testing.T) {
	for _, c := range []struct {
		in    string
		id    string
		paths []string
		err   bool
	}{
		{"default", "default", nil, false},
		{"default=a,b", "default", []string{"a", "b"}, false},
		{`k=\\.\pipe\x`, "k", []string{`\\.\pipe\x`}, false},
		{"=a", "", nil, true},
	} {
		s, err := parseSSH(c.in)
		if (err != nil) != c.err || s.id != c.id || !slices.Equal(s.paths, c.paths) {
			t.Errorf("%q: %+v, %v", c.in, s, err)
		}
	}
}

// TestOpenSSH serves key files on a pipe of runwhp's own, forwards a pipe
// given, and refuses SSH_AUTH_SOCK that names no pipe.
func TestOpenSSH(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "id")
	os.WriteFile(key, pem.EncodeToMemory(block), 0o600)
	agents, closeAgents, err := openSSH([]sshSpec{{id: "k", paths: []string{key}}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAgents()
	served := agents["k"].Pipe
	if !buildssh.IsPipe(served) {
		t.Fatalf("agents %+v", agents)
	}
	// That pipe, given as an agent's, is forwarded as it is.
	if fwd, closeFwd, err := openSSH([]sshSpec{{id: "default", paths: []string{served}}}); err != nil || fwd["default"].Pipe != served {
		t.Errorf("a pipe: %+v, %v", fwd, err)
	} else {
		closeFwd()
	}
	t.Setenv("SSH_AUTH_SOCK", served)
	if fwd, closeFwd, err := openSSH([]sshSpec{{id: "default"}}); err != nil || fwd["default"].Pipe != served {
		t.Errorf("SSH_AUTH_SOCK: %+v, %v", fwd, err)
	} else {
		closeFwd()
	}
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh-x/agent.1")
	if _, _, err := openSSH([]sshSpec{{id: "default"}}); err == nil || !strings.Contains(err.Error(), "not a named pipe") {
		t.Errorf("an MSYS socket: %v", err)
	}
	if _, _, err := openSSH([]sshSpec{{id: "k", paths: []string{filepath.Join(t.TempDir(), "missing")}}}); err == nil {
		t.Error("a missing key file: no error")
	}
}
