//go:build linux || freebsd

// Command locker takes POSIX locks and sets extended attributes for the
// end-to-end tests, which alpine's busybox cannot.
//
//	locker posix PATH HOLD [MARK]     wait for a write lock on the whole file,
//	                                  make MARK once it holds it, hold it
//	                                  HOLD seconds, or until the file HOLD
//	                                  names is there, and print "locked"
//	locker try PATH                   print "locked" if a write lock can be
//	                                  had at once, else "busy"
//	locker count PATH N               add 1 to the number in a file N times,
//	                                  under a write lock each time
//	locker setx PATH NAME VALUE       set an extended attribute
//	locker getx PATH NAME             print an extended attribute
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) < 3 {
		fail("usage: locker posix|try|setx|getx PATH ...")
	}
	path := os.Args[2]
	switch os.Args[1] {
	case "posix", "try":
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			fail("%v", err)
		}
		lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
		cmd := unix.F_SETLKW
		if os.Args[1] == "try" {
			cmd = unix.F_SETLK
		}
		if err := unix.FcntlFlock(f.Fd(), cmd, &lk); err != nil {
			if err == unix.EAGAIN || err == unix.EACCES {
				fmt.Println("busy")
				return
			}
			fail("lock: %v", err)
		}
		if os.Args[1] == "posix" && len(os.Args) > 3 {
			if len(os.Args) > 4 {
				os.WriteFile(os.Args[4], nil, 0o644)
			}
			hold(os.Args[3])
		}
		fmt.Println("locked")
	case "count":
		n, _ := strconv.Atoi(os.Args[3])
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			fail("%v", err)
		}
		for range n {
			lk := unix.Flock_t{Type: unix.F_WRLCK}
			if err := unix.FcntlFlock(f.Fd(), unix.F_SETLKW, &lk); err != nil {
				fail("lock: %v", err)
			}
			// Through the file that is open: closing another would let go of
			// the lock.
			b := make([]byte, 20)
			k, err := f.ReadAt(b, 0)
			if err != nil && err != io.EOF {
				fail("%v", err)
			}
			was, _ := strconv.Atoi(string(b[:k]))
			if _, err := f.WriteAt([]byte(strconv.Itoa(was+1)), 0); err != nil {
				fail("%v", err)
			}
			lk.Type = unix.F_UNLCK
			if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); err != nil {
				fail("unlock: %v", err)
			}
		}
	case "setx":
		if err := unix.Setxattr(path, os.Args[3], []byte(os.Args[4]), 0); err != nil {
			fail("setxattr: %v", err)
		}
	case "getx":
		buf := make([]byte, 256)
		n, err := unix.Getxattr(path, os.Args[3], buf)
		if err != nil {
			fail("getxattr: %v", err)
		}
		fmt.Println(string(buf[:n]))
	default:
		fail("unknown command %s", os.Args[1])
	}
}

// hold waits what arg says: a number of seconds, or until the file it names
// is there, for at most a minute.
func hold(arg string) {
	if secs, err := strconv.Atoi(arg); err == nil {
		time.Sleep(time.Duration(secs) * time.Second)
		return
	}
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(arg); err == nil {
			return
		}
	}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "locker: "+format+"\n", a...)
	os.Exit(1)
}
