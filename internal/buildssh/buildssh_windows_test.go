package buildssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func writeKey(t *testing.T, passphrase string) (string, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "test")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "id")
	if err := os.WriteFile(p, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return p, sp
}

// TestServe serves a key file's key, which lists and signs through the
// agent's pipe, and refuses an encrypted key.
func TestServe(t *testing.T) {
	file, pub := writeKey(t, "")
	a, err := Serve([]string{file})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if !IsPipe(a.Pipe()) {
		t.Errorf("pipe %q", a.Pipe())
	}
	if err := Check(a.Pipe()); err != nil {
		t.Fatal(err)
	}
	c, err := winio.DialPipe(a.Pipe(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	client := agent.NewClient(c)
	keys, err := client.List()
	if err != nil || len(keys) != 1 || string(keys[0].Marshal()) != string(pub.Marshal()) {
		t.Fatalf("keys %v, %v", keys, err)
	}
	sig, err := client.Sign(pub, []byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Verify([]byte("data"), sig); err != nil {
		t.Errorf("signature: %v", err)
	}

	enc, _ := writeKey(t, "secret")
	if _, err := Serve([]string{enc}); err == nil || !strings.Contains(err.Error(), "passphrase protected") || !strings.Contains(err.Error(), enc) {
		t.Errorf("an encrypted key: %v", err)
	}
	if err := Check(`\\.\pipe\runwhp-no-such-agent`); err == nil || !strings.Contains(err.Error(), "no agent listens") {
		t.Errorf("no agent: %v", err)
	}
}
