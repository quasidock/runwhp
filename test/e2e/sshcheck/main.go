// Command sshcheck is an SSH agent client for the end-to-end tests, which
// alpine lacks: it lists the keys of the agent at SSH_AUTH_SOCK, or at its
// argument, each as its fingerprint and comment, then has the agent sign
// with the first and checks the signature.
package main

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func main() {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if len(os.Args) > 1 {
		sock = os.Args[1]
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		fail("%v", err)
	}
	defer c.Close()
	a := agent.NewClient(c)
	keys, err := a.List()
	if err != nil {
		fail("listing keys: %v", err)
	}
	for _, k := range keys {
		fmt.Println(ssh.FingerprintSHA256(k), k.Comment)
	}
	if len(keys) == 0 {
		return
	}
	data := []byte("signed by sshcheck")
	sig, err := a.Sign(keys[0], data)
	if err != nil {
		fail("signing: %v", err)
	}
	if err := keys[0].Verify(data, sig); err != nil {
		fail("the signature: %v", err)
	}
	fmt.Println("signed")
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "sshcheck: "+format+"\n", a...)
	os.Exit(1)
}
