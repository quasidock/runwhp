package fuse

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// Request tracing, to see where a forwarded request's time goes on its way
// to a shared volume's server and back. RUNWHP_FUSE_TRACE names a directory;
// while it is set, Mark records each stage a request passes, with the
// host's performance counter, and TraceFlush writes what was recorded
// there, a file per call. Stages the server's process marks carry no
// unique, as it passes bytes without reading frames: a run of requests one
// at a time, as `lat` makes, matches them by order.

// TraceStage is a point a request passes.
type TraceStage uint8

const (
	// In the container's runwhp.
	TraceTaken     TraceStage = iota + 1 // taken from the guest's queue
	TraceSent                            // its frame written to the stream
	TraceReplyRead                       // its reply read from the stream
	TraceCompleted                       // reply in the guest's ring, interrupt raised
	TraceReleased                        // the vCPU that sent it let go
	// In the volume server's runwhp.
	TraceSrvPipeRead     // bytes read from a client's pipe
	TraceSrvVsockWritten // those handed to the guest's vsock
	TraceSrvTx           // the guest sent bytes on vsock
	TraceSrvRxRead       // those read off the connection
	TraceSrvPipeWritten  // and written to the pipe
)

var traceStageNames = [...]string{
	TraceTaken: "taken", TraceSent: "sent", TraceReplyRead: "reply-read",
	TraceCompleted: "completed", TraceReleased: "released",
	TraceSrvPipeRead: "srv-pipe-read", TraceSrvVsockWritten: "srv-vsock-written",
	TraceSrvTx: "srv-tx", TraceSrvRxRead: "srv-rx-read", TraceSrvPipeWritten: "srv-pipe-written",
}

func (s TraceStage) String() string {
	if int(s) < len(traceStageNames) && traceStageNames[s] != "" {
		return traceStageNames[s]
	}
	return fmt.Sprintf("stage%d", s)
}

type traceRec struct {
	tick   int64
	unique uint64
	stage  TraceStage
}

const traceSize = 1 << 18

var (
	traceDir   = os.Getenv("RUNWHP_FUSE_TRACE")
	traceRing  []traceRec
	traceNext  atomic.Uint64
	traceMu    sync.Mutex
	traceFiles atomic.Uint32
)

// Tracing reports whether RUNWHP_FUSE_TRACE is set.
var Tracing = traceDir != ""

func init() {
	if Tracing {
		traceRing = make([]traceRec, traceSize)
	}
}

// Mark records that the request unique passed stage, if tracing.
func Mark(stage TraceStage, unique uint64) {
	if !Tracing {
		return
	}
	i := traceNext.Add(1) - 1
	if i >= traceSize {
		return
	}
	traceRing[i] = traceRec{tick: traceTick(), unique: unique, stage: stage}
}

// TraceFlush writes what was recorded since the last flush to a file of
// its own in RUNWHP_FUSE_TRACE: a line with the counter's frequency, then
// one per mark, "tick stage unique".
func TraceFlush() {
	if !Tracing {
		return
	}
	traceMu.Lock()
	defer traceMu.Unlock()
	n := min(traceNext.Load(), traceSize)
	name := filepath.Join(traceDir, fmt.Sprintf("%d-%d.trace", os.Getpid(), traceFiles.Add(1)))
	f, err := os.Create(name)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	fmt.Fprintf(w, "freq %d\n", traceFreq())
	for _, r := range traceRing[:n] {
		if r.stage != 0 {
			fmt.Fprintf(w, "%d %s %d\n", r.tick, r.stage, r.unique)
		}
	}
	w.Flush()
	f.Close()
	clear(traceRing[:n])
	traceNext.Store(0)
}
