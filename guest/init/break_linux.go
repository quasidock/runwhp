//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/fuse"
	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/volfs"
)

// A shared volume's server lets the container cache what it is given of
// the volume, names, attributes and pages, so long as init's breakers
// recall what another container's change makes wrong before that change
// returns: the server sends the recalls, through the host, on
// guestspec.BreakPort. Each recall is a stat, which the server answers so
// that the kernel drops what it cached; see volfs's leases.

// breakerThreads is how many recalls the breakers make at once: one waiting
// in the kernel for a directory's lock, which a recall of a name may, holds
// up none of the others.
const breakerThreads = 4

type breakServer struct {
	vols map[int]int // shared volume index -> its mount's root
	work chan breakJob
}

type breakJob struct {
	vol   int
	batch volfs.BreakBatch
	done  func(guestspec.BreakDone)
}

// startBreakers claims the breakers' role on the shared volumes, and
// listens on BreakPort, or logs why it cannot, in which case the servers
// let the container cache nothing. It runs before the container's process
// starts.
func startBreakers(spec *guestspec.Spec) {
	if !spec.VolumeCache || len(storage.sharedVolumes) == 0 {
		return
	}
	b := &breakServer{vols: map[int]int{}, work: make(chan breakJob)}
	for j, fd := range storage.sharedVolumes {
		b.vols[storage.sharedIndex[j]] = fd
	}
	var claimed sync.WaitGroup
	failed := make(chan error, breakerThreads)
	for range breakerThreads {
		claimed.Add(1)
		go b.breaker(&claimed, failed)
	}
	claimed.Wait()
	select {
	case err := <-failed:
		// The servers that took some claims send recalls nobody makes:
		// each waits out its lease, and then lets the container cache
		// nothing for a while.
		logf("the container will cache nothing of its shared volumes: %v", err)
	default:
	}
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port(guestspec.BreakPort)})
		if err == nil {
			err = unix.Listen(fd, 4)
		}
		if err != nil {
			unix.Close(fd)
		}
	}
	if err != nil {
		logf("the container will cache nothing of its shared volumes: vsock: %v", err)
		return
	}
	go func() {
		for {
			nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
				continue
			}
			if err != nil {
				logf("break server: accept: %v", err)
				return
			}
			go b.serve(os.NewFile(uintptr(nfd), "vsock"))
		}
	}()
}

// breaker claims a breaker's role for its thread, which it keeps, then
// makes the recalls it is given.
func (b *breakServer) breaker(claimed *sync.WaitGroup, failed chan<- error) {
	runtime.LockOSThread() // for good: the thread is a breaker's
	for _, fd := range b.vols {
		if err := unix.Fsetxattr(fd, fuse.ReplayXattr, []byte(fuse.ReplayClaimBreaker), 0); err != nil {
			failed <- err
			break
		}
	}
	claimed.Done()
	for j := range b.work {
		fd, ok := b.vols[j.vol]
		if ok {
			for _, br := range j.batch.Breaks {
				recall(fd, br)
			}
		}
		ack, _ := json.Marshal(volfs.BreakAck{ID: j.batch.ID})
		j.done(guestspec.BreakDone{Vol: j.vol, Ack: ack})
	}
}

// recall makes one recall: a stat of its path that asks the server, which
// answers so that the kernel drops what it cached. Whatever the stat
// returns, a name now missing say, the recall is made.
func recall(root int, br volfs.Break) {
	var st unix.Statx_t
	unix.Statx(root, br.Path, unix.AT_STATX_FORCE_SYNC|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &st)
}

// serve takes the host's batches on conn until it ends, and answers each
// once it is made.
func (b *breakServer) serve(conn io.ReadWriteCloser) {
	defer conn.Close()
	var wmu sync.Mutex
	done := func(d guestspec.BreakDone) {
		line, _ := json.Marshal(d)
		wmu.Lock()
		conn.Write(append(line, '\n'))
		wmu.Unlock()
	}
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var rel guestspec.BreakRelay
		if json.Unmarshal(line, &rel) != nil {
			continue
		}
		var batch volfs.BreakBatch
		if json.Unmarshal(rel.Batch, &batch) != nil {
			continue
		}
		b.work <- breakJob{vol: rel.Vol, batch: batch, done: done}
	}
}
