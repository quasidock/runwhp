package guestspec

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
)

// Init's messages are lines of JSON, on the events' port and on vsock
// connections. The host reads them from a guest it does not trust: a line
// that never ends must not take the host's memory.

// MaxMessage bounds a message, a line without its end. The longest there
// are carry the sessions of a volume's clients, some 100 bytes for each
// file they know, when a container hands its volume on.
const MaxMessage = 128 << 20

// ErrMessageTooLong is what reading a message longer than MaxMessage gives.
var ErrMessageTooLong = errors.New("a message from the guest is too long")

// maxMessage is MaxMessage, but in tests.
var maxMessage = MaxMessage

// ReadMessage reads a line from r into v.
func ReadMessage(r *bufio.Reader, v any) error {
	var long []byte
	for {
		part, err := r.ReadSlice('\n')
		if err == nil && long == nil {
			return json.Unmarshal(part, v)
		}
		if len(long)+len(part) > maxMessage {
			return ErrMessageTooLong
		}
		long = append(long, part...)
		if err == nil {
			return json.Unmarshal(long, v)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

// A MessageSplitter finds the messages in a stream given in pieces. A
// message longer than MaxMessage is passed over.
type MessageSplitter struct {
	part []byte // of a message whose end is still to come
	skip bool   // it is too long: its end is all that is looked for
}

// Write takes the next piece, and calls f with each message that it ends,
// which f may not keep.
func (s *MessageSplitter) Write(p []byte, f func(msg []byte)) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		piece := p
		if i >= 0 {
			piece = p[:i]
		}
		if !s.skip && len(s.part)+len(piece) > maxMessage {
			s.part, s.skip = nil, true
		}
		if i < 0 {
			if !s.skip {
				s.part = append(s.part, piece...)
			}
			return
		}
		switch {
		case s.skip:
			s.skip = false
		case len(s.part) == 0:
			f(piece)
		default:
			f(append(s.part, piece...))
		}
		s.part = s.part[:0]
		if cap(s.part) > 1<<20 {
			s.part = nil
		}
		p = p[i+1:]
	}
}
