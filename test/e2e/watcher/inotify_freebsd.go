package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	sysSpecialfd         = 577
	sysInotifyAddWatchAt = 593
	specialfdInotify     = 2
)

func inotifyInit() (int, error) {
	flags := int32(unix.O_CLOEXEC)
	fd, _, e := unix.Syscall(sysSpecialfd, specialfdInotify, uintptr(unsafe.Pointer(&flags)), unsafe.Sizeof(flags))
	if e != 0 {
		return -1, e
	}
	return int(fd), nil
}

func inotifyAdd(fd int, path string, mask uint32) (int, error) {
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	at := unix.AT_FDCWD
	wd, _, e := unix.Syscall6(sysInotifyAddWatchAt, uintptr(fd), uintptr(at), uintptr(unsafe.Pointer(p)), uintptr(mask), 0, 0)
	if e != 0 {
		return -1, e
	}
	return int(wd), nil
}

var notes = []struct {
	n    uint32
	name string
}{
	{unix.NOTE_DELETE, "DELETE"}, {unix.NOTE_WRITE, "WRITE"}, {unix.NOTE_EXTEND, "EXTEND"}, {unix.NOTE_ATTRIB, "ATTRIB"},
	{unix.NOTE_LINK, "LINK"}, {unix.NOTE_RENAME, "RENAME"}, {unix.NOTE_REVOKE, "REVOKE"},
}

func watchKqueue(roots []string) {
	kq, err := unix.Kqueue()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kqueue:", err)
		os.Exit(1)
	}
	paths := map[uint64]string{}
	known := map[string]bool{}
	var add func(p string)
	add = func(p string) {
		fi, err := os.Lstat(p)
		if err != nil || known[p] || !fi.IsDir() && !fi.Mode().IsRegular() {
			return
		}
		fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open", p, err)
			return
		}
		var ev unix.Kevent_t
		unix.SetKevent(&ev, fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
		for _, n := range notes {
			ev.Fflags |= n.n
		}
		if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
			fmt.Fprintln(os.Stderr, "watch", p, err)
			unix.Close(fd)
			return
		}
		paths[uint64(fd)], known[p] = p, true
		if fi.IsDir() {
			entries, _ := os.ReadDir(p)
			for _, e := range entries {
				add(filepath.Join(p, e.Name()))
			}
		}
	}
	for _, r := range roots {
		add(r)
	}
	fmt.Println("ready")
	for {
		evs := make([]unix.Kevent_t, 64)
		n, err := unix.Kevent(kq, nil, evs, nil)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "kevent:", err)
			os.Exit(1)
		}
		for _, ev := range evs[:n] {
			var s []string
			for _, n := range notes {
				if ev.Fflags&n.n != 0 {
					s = append(s, n.name)
				}
			}
			p := paths[ev.Ident]
			fmt.Println(strings.Join(s, "|"), p)
			if ev.Fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME) != 0 {
				unix.Close(int(ev.Ident))
				delete(paths, ev.Ident)
				delete(known, p)
				add(p) // what took its place
			} else if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				entries, _ := os.ReadDir(p)
				for _, e := range entries {
					add(filepath.Join(p, e.Name()))
				}
			}
		}
	}
}
