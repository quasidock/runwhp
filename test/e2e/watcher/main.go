//go:build linux || freebsd

// Command watcher prints the inotify events under directories, for the
// end-to-end tests, as inotifywait -m -r would, which alpine lacks:
//
//	watcher [-cat] PATH...
//	watcher -kqueue PATH...
//
// With -kqueue, on FreeBSD alone, it watches with kqueue, as most programs
// there do, the files too, as that tells only of what is open.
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

// inotify's, which FreeBSD 15 has as Linux does.
const (
	inACCESS        = 0x1
	inMODIFY        = 0x2
	inATTRIB        = 0x4
	inCLOSE_WRITE   = 0x8
	inCLOSE_NOWRITE = 0x10
	inOPEN          = 0x20
	inMOVED_FROM    = 0x40
	inMOVED_TO      = 0x80
	inCREATE        = 0x100
	inDELETE        = 0x200
	inDELETE_SELF   = 0x400
	inMOVE_SELF     = 0x800
	inALL_EVENTS    = 0xfff
	inQ_OVERFLOW    = 0x4000
	inIGNORED       = 0x8000
	inISDIR         = 0x40000000

	eventSize = 16
)

type inotifyEvent struct {
	Wd                int32
	Mask, Cookie, Len uint32
}

var names = []struct {
	m uint32
	n string
}{
	{inMODIFY, "MODIFY"}, {inATTRIB, "ATTRIB"}, {inCLOSE_WRITE, "CLOSE_WRITE"},
	{inOPEN, "OPEN"}, {inMOVED_FROM, "MOVED_FROM"}, {inMOVED_TO, "MOVED_TO"},
	{inCREATE, "CREATE"}, {inDELETE, "DELETE"}, {inDELETE_SELF, "DELETE_SELF"},
	{inMOVE_SELF, "MOVE_SELF"}, {inISDIR, "ISDIR"}, {inIGNORED, "IGNORED"},
	{inQ_OVERFLOW, "OVERFLOW"},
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
	if len(args) > 0 && args[0] == "-kqueue" {
		watchKqueue(args[1:])
		return
	}
	cat := len(args) > 0 && args[0] == "-cat"
	if cat {
		args = args[1:]
	}
	fd, err := inotifyInit()
	if err != nil {
		fmt.Fprintln(os.Stderr, "inotify:", err)
		os.Exit(1)
	}
	wds := map[int32]string{}
	const events = inALL_EVENTS &^ (inACCESS | inCLOSE_NOWRITE)
	add := func(p string) {
		wd, err := inotifyAdd(fd, p, events)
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
		for off := 0; off+eventSize <= n; {
			ev := (*inotifyEvent)(unsafe.Pointer(&buf[off]))
			name := ""
			if ev.Len > 0 {
				b := buf[off+eventSize : off+eventSize+int(ev.Len)]
				name = strings.TrimRight(string(b), "\x00")
			}
			off += eventSize + int(ev.Len)
			p := wds[ev.Wd]
			if name != "" {
				p = filepath.Join(p, name)
			}
			// A new directory is watched before its line is printed: a
			// test that waits for the line may then change what is in it.
			if ev.Mask&inCREATE != 0 && ev.Mask&inISDIR != 0 {
				add(p)
			}
			fmt.Println(mask(ev.Mask), p)
			if cat && ev.Mask&(inCLOSE_WRITE|inMODIFY) != 0 {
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
