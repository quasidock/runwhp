package fuse

// FUSE through memory that the guest and the host share, for a guest whose
// kernel hands a program its requests, as FreeBSD's fusefs does. The program
// reads a request into a slot of that memory and rings the host, on the
// processor it runs on: the host answers in the slot before the processor
// goes on, so that no request or answer wakes anybody on its way. What may
// take long, the host answers on the session's stream instead.
//
// A slot is, all little-endian:
//
//	u32 length of the request
//	u32 how it was answered, SlotAnswered or SlotLater, for the host to say
//	u32 length of the answer
//	at slotMessage: the request, then the answer
//
// The program sets how it was answered to 0 before it rings, with the slot's
// number: a host that has no such slot leaves it. Each slot is one session's.
const (
	// SlotSize is what a slot takes, whole pages.
	SlotSize    = slotMessage + MaxFrame
	slotMessage = pageSize

	SlotAnswered = 1
	SlotLater    = 2
)

// SlotMemory is the guest's memory.
type SlotMemory interface {
	Slice(addr, n uint64) ([]byte, bool)
}

// A SlotSession answers a session's requests. ServeSlot answers req into
// reply and returns the answer's length, or false if it goes on the
// session's stream; req is its own to keep.
type SlotSession interface {
	ServeSlot(req, reply []byte) (n uint32, now bool)
}

// Slots are the host's side: Base is where the memory is, and Sessions
// whose each slot is.
type Slots struct {
	Base     uint64
	Sessions []SlotSession
}

// Ring serves the request in slot n.
func (s *Slots) Ring(mem SlotMemory, n uint32) {
	if uint64(n) >= uint64(len(s.Sessions)) {
		return
	}
	b, ok := mem.Slice(s.Base+uint64(n)*SlotSize, SlotSize)
	if !ok {
		return
	}
	size := le.Uint32(b)
	if size < inHeaderLen || size > MaxFrame {
		return
	}
	// A copy, as the guest can write there while it is looked at.
	req := append([]byte(nil), b[slotMessage:slotMessage+size]...)
	written, now := s.Sessions[n].ServeSlot(req, b[slotMessage:])
	if !now {
		le.PutUint32(b[4:], SlotLater)
		return
	}
	le.PutUint32(b[8:], written)
	le.PutUint32(b[4:], SlotAnswered)
}

// A Slot is the guest's side of one, on its memory.
type Slot []byte

// Room is where the request goes, and its answer comes.
func (s Slot) Room() []byte { return s[slotMessage:SlotSize] }

// Framed is the request of n bytes with room before it for a stream's frame.
func (s Slot) Framed(n int) []byte { return s[slotMessage-frameHeaderLen : slotMessage+n] }

// Fill makes the slot ready for a request of n bytes.
func (s Slot) Fill(n int) {
	le.PutUint32(s[4:], 0)
	le.PutUint32(s, uint32(n))
}

// Answer is how the host answered, and the answer.
func (s Slot) Answer() (how uint32, answer []byte) {
	how, n := le.Uint32(s[4:]), le.Uint32(s[8:])
	if how != SlotAnswered || n > MaxFrame {
		return how, nil
	}
	return how, s[slotMessage : slotMessage+n]
}
