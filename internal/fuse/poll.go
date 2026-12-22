package fuse

import (
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quasidock/runwhp/internal/shmstream"
)

// Replies read by the vCPU that waits for them.
//
// A stream in shared memory can be read with no system call, so a vCPU that
// has sent a request looks for the reply itself, for a while, rather than
// have a goroutine woken to read it and then wake the vCPU: Poll, which
// virtio.Fs calls. Whoever holds the reader's role reads whole frames alone,
// its own and others', so a vCPU never waits for the rest of one. While no
// vCPU looks, a goroutine sleeps on the stream's bell.

// Polled is a connection whose replies a vCPU can look for: package
// shmstream's Stream.
type Polled interface {
	io.ReadWriteCloser
	// Wait returns once there may be something to read, or the stream has
	// ended, which Ended then says.
	Wait()
	Ended() error
	Arm() bool
	Disarm()
	Buffered() (int, error)
	Peek([]byte) (bool, error)
}

// pollSpin is how long a vCPU looks for its replies before it sleeps, as
// it would have without looking, for the rest of its wait: longer than most
// requests take.
const pollSpin = 200 * time.Microsecond

// poller reads a stream's replies.
type poller struct {
	conn    Polled
	gen     uint64
	looking atomic.Int32 // the vCPUs in Poll

	role  sync.Mutex // held by whoever reads
	buf   []byte
	moved string // the token of the NoteMoved read
	ended bool   // the stream's end has been dealt with
}

// run reads the replies no vCPU looks for, until the stream ends.
func (p *poller) run(f *Forwarder) {
	for {
		p.conn.Wait()
		p.role.Lock()
		ended := p.drain(f)
		p.role.Unlock()
		if ended {
			return
		}
	}
}

// drain reads every whole frame there is, and reports whether the stream
// has ended. p.role is held.
func (p *poller) drain(f *Forwarder) bool {
	for !p.ended {
		// Asked before the frames are looked for: those sent before the
		// end are still read.
		end := p.conn.Ended()
		var h [frameHeaderLen]byte
		n, err := p.conn.Buffered()
		if err == nil && n < frameHeaderLen {
			err = end
			if err == nil {
				return false
			}
		} else if err == nil {
			_, err = p.conn.Peek(h[:])
			if err == nil && le.Uint32(h[0:]) > MaxFrame {
				err = errFrameTooLong
			}
			if err == nil && n < frameHeaderLen+int(le.Uint32(h[0:])) {
				if err = end; err == nil {
					return false // the rest is on its way
				}
			}
		}
		var msg []byte
		if err == nil {
			msg, _, err = readFrame(p.conn, &p.buf)
		}
		if err == nil {
			err = f.reply(msg, p.gen, &p.moved)
		}
		if err != nil {
			p.ended = true
			p.conn.Disarm()
			// Following the session to its new server takes a while.
			go f.streamEnded(p.moved, err)
			// run's goroutine ends too.
			if p.looking.Load() > 0 {
				p.conn.Arm()
			}
		}
	}
	return true
}

// Poll looks for the replies of requests sent, for a while, until done
// reports they have come. It returns at once if the stream is not one that
// can be looked at.
func (f *Forwarder) Poll(done func() bool) {
	p := f.poller.Load()
	if p == nil {
		return
	}
	p.looking.Add(1)
	p.conn.Disarm()
	start := time.Now()
	for i := 1; !done(); i++ {
		if n, _ := p.conn.Buffered(); n > 0 && p.role.TryLock() {
			ended := p.drain(f)
			p.role.Unlock()
			if ended {
				break
			}
			continue
		}
		shmstream.Pause()
		if i%16 == 0 && time.Since(start) > pollSpin {
			break
		}
	}
	if p.looking.Add(-1) == 0 {
		p.conn.Arm()
	}
}
