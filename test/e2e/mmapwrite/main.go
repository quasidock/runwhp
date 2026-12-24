//go:build unix

// mmapwrite changes the first byte of each file named to an "M", through a
// shared mapping alone, prints "ready", and sleeps if its first argument is
// -wait.
package main

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

func main() {
	args := os.Args[1:]
	wait := args[0] == "-wait"
	if wait {
		args = args[1:]
	}
	for _, p := range args {
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			panic(err)
		}
		b, err := syscall.Mmap(int(f.Fd()), 0, 1, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		if err != nil {
			panic(err)
		}
		b[0] = 'M'
		f.Close()
	}
	fmt.Println("ready")
	if wait {
		time.Sleep(time.Hour)
	}
}
