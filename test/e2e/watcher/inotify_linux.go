package main

import (
	"fmt"
	"os"
	"syscall"
)

func inotifyInit() (int, error) { return syscall.InotifyInit1(syscall.IN_CLOEXEC) }

func inotifyAdd(fd int, path string, mask uint32) (int, error) {
	return syscall.InotifyAddWatch(fd, path, mask)
}

func watchKqueue([]string) {
	fmt.Fprintln(os.Stderr, "Linux has no kqueue")
	os.Exit(2)
}
