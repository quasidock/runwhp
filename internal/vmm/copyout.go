package vmm

import (
	"io"
	"sync"
)

const (
	// outputRead is how much copyOutput reads at a time.
	outputRead = 256 << 10
	// outputPending bounds what copyOutput holds while a write is under
	// way: past it, it reads no more until the write ends.
	outputPending = 4 << 20
)

// copyOutput copies a stream of the container's output from r to w until
// r ends, and returns how much it wrote and the first error writing. It
// reads while a write is under way, and writes all it has read
// meanwhile at once. A reader of a pipe that pays a timer tick, ~15 ms,
// for each write, as MSYS's and Cygwin's programs do, then takes the
// output at the rate it comes rather than a read's worth a tick: io.Copy
// to an *os.File writes at most 32 KiB at a time, 2 MB/s to such a reader.
//
// Once a write fails, the rest of r is read and dropped, so that whatever
// writes it never waits for a taker.
func copyOutput(w io.Writer, r io.Reader) (int64, error) {
	var (
		mu      sync.Mutex
		cond    = sync.NewCond(&mu)
		pending []byte
		ended   bool // r ended
		failed  bool // a write failed: the reader drops what it reads
	)
	go func() {
		buf := make([]byte, outputRead)
		for {
			n, err := r.Read(buf)
			mu.Lock()
			for !failed && len(pending) >= outputPending {
				cond.Wait()
			}
			if !failed {
				pending = append(pending, buf[:n]...)
			}
			if err != nil {
				ended = true
			}
			cond.Broadcast()
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	var written int64
	var spare []byte
	for {
		mu.Lock()
		for len(pending) == 0 && !ended {
			cond.Wait()
		}
		out, done := pending, ended && len(pending) == 0
		pending = spare[:0]
		cond.Broadcast()
		mu.Unlock()
		if done {
			return written, nil
		}
		n, err := w.Write(out)
		written += int64(n)
		if err == nil && n < len(out) {
			err = io.ErrShortWrite
		}
		if err != nil {
			mu.Lock()
			failed = true
			cond.Broadcast()
			for !ended {
				cond.Wait()
			}
			mu.Unlock()
			return written, err
		}
		spare = out
	}
}
