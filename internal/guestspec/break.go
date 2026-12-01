package guestspec

import "encoding/json"

// BreakPort is the vsock port on which init takes, from the host, what the
// shared volumes' servers recall of what the container's kernel caches of
// them: changes another container made, which the servers wait to see
// recalled before those changes return. Init's breakers recall each, then
// say so on the same connection, a line each way:
//
//	host: BreakRelay
//	init: BreakDone
//
// The batch and its acknowledgement are the server's own, which the host
// passes on unread.
const BreakPort = 1031

// BreakRelay is a batch of recalls from the server of the shared volume
// Vol, an index into the spec's volumes.
type BreakRelay struct {
	Vol   int             `json:"vol"`
	Batch json.RawMessage `json:"batch"`
}

// BreakDone says init has made a batch's recalls: Ack is what the host
// passes back to the volume's server.
type BreakDone struct {
	Vol int             `json:"vol"`
	Ack json.RawMessage `json:"ack"`
}
