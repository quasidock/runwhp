package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/replay"
)

// The host's changes to the container's host folders are made again through
// the guest's file system, for the container's watchers, kqueue's and
// inotify's, as for a Linux container. FreeBSD's fusefs names who asks by
// process, not by thread, so the replayer is a process of its own, which
// asks nothing else of the file system. It is started with the host's
// connection, once there is a change.

const replayHelperArg = "replay-helper"

// serveWatch has the changes the host sends on guestspec.WatchPort replayed.
func serveWatch(pump *sharePump, jid int) {
	accept, err := listen(guestspec.WatchPort)
	if err != nil {
		logf("host changes to the host's folders will raise no events: %v", err)
		return
	}
	go func() {
		conn, err := accept()
		if err == nil {
			err = runReplayer(pump, conn, jid)
		}
		if err != nil {
			logf("host changes to the host's folders raise no more events: %v", err)
		}
	}()
}

// runReplayer runs the replayer on conn, and passes its messages for the
// file system's server on: only init can send them.
func runReplayer(pump *sharePump, conn *os.File, jid int) error {
	defer conn.Close()
	toInitR, toInitW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer toInitR.Close()
	fromInitR, fromInitW, err := os.Pipe()
	if err != nil {
		toInitW.Close()
		return err
	}
	defer fromInitW.Close()
	pid, _, err := children.Start(func() (int, error) {
		return syscall.ForkExec("/init", []string{"init", replayHelperArg, strconv.Itoa(jid)},
			&syscall.ProcAttr{Files: []uintptr{conn.Fd(), 1, 2, fromInitR.Fd(), toInitW.Fd()}})
	})
	fromInitR.Close()
	toInitW.Close()
	if err != nil {
		return fmt.Errorf("starting the replayer: %w", err)
	}
	if err := pump.setxattr(uint32(pid), fuse.ReplayXattr, []byte(fuse.ReplayClaim)); err != nil {
		return fmt.Errorf("the host's server does not know the replayer: %w", err)
	}
	// Each message is its length and itself, and the answer an errno.
	r := bufio.NewReader(toInitR)
	var n [4]byte
	fromInitW.Write(n[:]) // it may begin
	for {
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return errors.New("the replayer has ended")
		}
		value := make([]byte, min(binary.LittleEndian.Uint32(n[:]), 64<<10))
		if _, err := io.ReadFull(r, value); err != nil {
			return err
		}
		var e fuse.Errno
		if err := pump.setxattr(uint32(pid), fuse.ReplayXattr, value); err != nil && !errors.As(err, &e) {
			e = fuse.EIO
		}
		binary.LittleEndian.PutUint32(n[:], uint32(e))
		if _, err := fromInitW.Write(n[:]); err != nil {
			return err
		}
	}
}

// replayHelper is the replayer.
func replayHelper() {
	jid, _ := strconv.Atoi(os.Args[2])
	conn, in, out := os.NewFile(0, "host"), os.NewFile(3, "from init"), os.NewFile(4, "to init")
	var n [4]byte
	if _, err := io.ReadFull(in, n[:]); err != nil {
		return
	}
	root, err := unix.Open(sharesDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	r := &replay.Root{FD: root, Tell: func(value []byte) error {
		if _, err := out.Write(append(binary.LittleEndian.AppendUint32(nil, uint32(len(value))), value...)); err != nil {
			return err
		}
		if _, err := io.ReadFull(in, n[:]); err != nil {
			return err
		}
		if e := binary.LittleEndian.Uint32(n[:]); e != 0 {
			return fuse.Errno(e)
		}
		return nil
	}}
	c := census{jail: jid}
	lines := bufio.NewReaderSize(conn, 64<<10)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var b guestspec.WatchBatch
		if json.Unmarshal(line, &b) != nil {
			return
		}
		ack := guestspec.WatchAck{Seq: b.Seq}
		watched := c.watched()
		for _, ch := range b.Changes {
			share := strconv.Itoa(ch.Share)
			old := path.Join(share, ch.Old)
			if !watched {
				if ch.Op == guestspec.WatchModify && ch.Ino != 0 {
					// A process may have it open, or mapped: FreeBSD keeps
					// its pages whatever its time.
					r.Refresh(path.Join(share, ch.Path))
				}
				ack.Skipped++
				continue
			}
			switch err := r.Change(ch, path.Join(share, ch.Path), old); {
			case err == nil:
				ack.Replayed++
			default:
				if !errors.Is(err, replay.ErrNotReplayed) && len(ack.Errors) < 4 {
					ack.Errors = append(ack.Errors, fmt.Sprintf("%s of %s: %v", ch.Op, ch.Path, err))
				}
				ack.Skipped++
			}
		}
		reply, _ := json.Marshal(ack)
		if _, err := conn.Write(append(reply, '\n')); err != nil {
			return
		}
	}
}

// census tells whether anything in the container may watch files.
type census struct {
	jail int
	at   time.Time
	last bool
}

// censusFor is how long one holds: a watch added since has its watcher read
// what is there.
const censusFor = 100 * time.Millisecond

func (c *census) watched() bool {
	if time.Since(c.at) >= censusFor {
		c.last = false
		for _, p := range jailed(c.jail) {
			if c.last = hasQueue(p.pid()); c.last {
				break
			}
		}
		c.at = time.Now()
	}
	return c.last
}

// Kinds of descriptor in a struct kinfo_file, of kern.proc.filedesc, that
// tell of changes to files.
const (
	kfKqueue  = 5
	kfInotify = 15
)

// hasQueue reports whether process pid has a kqueue or an inotify
// descriptor open. A server's kqueue may be for its connections alone, which
// cannot be told from here: its container's changes are then replayed for
// nobody.
func hasQueue(pid int) bool {
	b, err := unix.SysctlRaw("kern.proc.filedesc", pid)
	if err != nil {
		return false // it has ended
	}
	for len(b) >= 8 {
		size, kind := int(binary.LittleEndian.Uint32(b)), binary.LittleEndian.Uint32(b[4:])
		if size < 8 || size > len(b) {
			break
		}
		if kind == kfKqueue || kind == kfInotify {
			return true
		}
		b = b[size:]
	}
	return false
}
