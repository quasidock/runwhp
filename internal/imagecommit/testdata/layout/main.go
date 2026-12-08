// layout is linked as runwhp is, with crypto/rand, for TestLayout to read
// its symbols. Run, it releases Go's entropy buffer as runwhp's commands
// do, first thing in main, and prints how many bytes it released and its
// commit before and after, in bytes.
package main

import (
	"crypto/rand"
	"fmt"
	"syscall"

	"github.com/quasidock/runwhp/internal/imagecommit"
	"github.com/quasidock/runwhp/internal/whp"
)

func main() {
	self := syscall.Handle(^uintptr(0))
	before, err := whp.ProcessMemory(self)
	if err != nil {
		panic(err)
	}
	n := imagecommit.Release()
	after, err := whp.ProcessMemory(self)
	if err != nil {
		panic(err)
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	fmt.Println(n, before.Commit, after.Commit)
}
