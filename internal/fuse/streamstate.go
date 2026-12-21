package fuse

import "slices"

// StreamState is what a Server keeps of one stream's guest besides its file
// system's session: who claimed to replay its changes and to recall what
// it caches. A session moved to another server carries it, as the guest's
// kernel mounted once and claims once; see volfs's Export.
type StreamState struct {
	Replayer uint32   `json:"replayer,omitempty"`
	Breaking bool     `json:"breaking,omitempty"`
	Breakers []uint32 `json:"breakers,omitempty"`
}

// StreamState returns what s keeps of its stream's guest.
func (s *Server) StreamState() StreamState {
	st := StreamState{Replayer: s.replayer.Load(), Breaking: s.breaking.Load()}
	s.brMu.Lock()
	for pid := range s.breakers {
		st.Breakers = append(st.Breakers, pid)
	}
	s.brMu.Unlock()
	slices.Sort(st.Breakers)
	return st
}

// SetStreamState has s take up a stream whose guest another server served,
// as StreamState gave it there, in place of the INIT and claims the guest
// made then.
func (s *Server) SetStreamState(st StreamState) {
	s.replayer.Store(st.Replayer)
	s.brMu.Lock()
	s.breakers = nil
	for _, pid := range st.Breakers {
		if s.breakers == nil {
			s.breakers = map[uint32]bool{}
		}
		s.breakers[pid] = true
	}
	s.brMu.Unlock()
	s.breaking.Store(st.Breaking)
}
