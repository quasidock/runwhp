//go:build linux

// Command watcher prints the inotify events under directories, for the
// end-to-end tests, as inotifywait -m -r would, which alpine lacks:
//
//	watcher [-cat] PATH...
//
// It watches each PATH, and every directory below it, adding watches as
// directories are made, prints "ready" once it has set them up, then a
// line "MASK PATH" for each event, with the mask's names joined by "|".
// With -cat, it then prints "content PATH: CONTENT" for each
// IN_CLOSE_WRITE and IN_MODIFY, as a watcher that rebuilds on a change
// reads the file at once.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

var names = []struct {
	m uint32
	n string
}{
	{syscall.IN_MODIFY, "MODIFY"}, {syscall.IN_ATTRIB, "ATTRIB"}, {syscall.IN_CLOSE_WRITE, "CLOSE_WRITE"},
	{syscall.IN_OPEN, "OPEN"}, {syscall.IN_MOVED_FROM, "MOVED_FROM"}, {syscall.IN_MOVED_TO, "MOVED_TO"},
	{syscall.IN_CREATE, "CREATE"}, {syscall.IN_DELETE, "DELETE"}, {syscall.IN_DELETE_SELF, "DELETE_SELF"},
	{syscall.IN_MOVE_SELF, "MOVE_SELF"}, {syscall.IN_ISDIR, "ISDIR"}, {syscall.IN_IGNORED, "IGNORED"},
	{syscall.IN_Q_OVERFLOW, "OVERFLOW"},
}

func mask(m uint32) string {
	var s []string
	for _, n := range names {
		if m&n.m != 0 {
			s = append(s, n.n)
		}
	}
	return strings.Join(s, "|")
}

func main() {
	args := os.Args[1:]
	cat := len(args) > 0 && args[0] == "-cat"
	if cat {
		args = args[1:]
	}
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
	if err != nil {
		fmt.Fprintln(os.Stderr, "inotify:", err)
		os.Exit(1)
	}
	wds := map[int32]string{}
	const events = syscall.IN_ALL_EVENTS &^ (syscall.IN_ACCESS | syscall.IN_CLOSE_NOWRITE)
	add := func(p string) {
		wd, err := syscall.InotifyAddWatch(fd, p, events)
		if err != nil {
			fmt.Fprintln(os.Stderr, "watch", p, err)
			return
		}
		wds[int32(wd)] = p
	}
	for _, root := range args {
		filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err == nil && (info.IsDir() || p == root) {
				add(p)
			}
			return nil
		})
	}
	fmt.Println("ready")
	buf := make([]byte, 256<<10)
	for {
		n, err := syscall.Read(fd, buf)
		if err != nil {
			fmt.Fprintln(os.Stderr, "read:", err)
			os.Exit(1)
		}
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
			name := ""
			if ev.Len > 0 {
				b := buf[off+syscall.SizeofInotifyEvent : off+syscall.SizeofInotifyEvent+int(ev.Len)]
				name = strings.TrimRight(string(b), "\x00")
			}
			off += syscall.SizeofInotifyEvent + int(ev.Len)
			p := wds[ev.Wd]
			if name != "" {
				p = filepath.Join(p, name)
			}
			// A new directory is watched before its line is printed: a
			// test that waits for the line may then change what is in it.
			if ev.Mask&syscall.IN_CREATE != 0 && ev.Mask&syscall.IN_ISDIR != 0 {
				add(p)
			}
			fmt.Println(mask(ev.Mask), p)
			if cat && ev.Mask&(syscall.IN_CLOSE_WRITE|syscall.IN_MODIFY) != 0 {
				b, err := os.ReadFile(p)
				if err != nil {
					fmt.Println("content", p+":", "error", err)
				} else {
					fmt.Println("content", p+":", strconv.Quote(string(b)))
				}
			}
		}
	}
}
