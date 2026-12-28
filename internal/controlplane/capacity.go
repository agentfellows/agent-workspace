package controlplane

import (
	"net/http"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// How much room the service has (RFC 0035). A session takes one slot from
// when it is accepted until it is over, also while it is idle or waits for
// someone to join, since its sandbox is there all the time.

// takeSlot takes a slot for a new session, and says why not when it cannot.
// The slot is the session's once launch has it, or given back with freeSlot.
func (s *Server) takeSlot() (code, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.draining:
		return aw.CodeDraining, "this service takes no new sessions: it is being emptied"
	case s.cfg.Slots > 0 && len(s.running)+s.starting >= s.cfg.Slots:
		return aw.CodeFull, "every slot is taken: try again when a session has ended"
	}
	s.starting++
	return "", ""
}

func (s *Server) freeSlot() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting--
}

func (s *Server) Capacity() aw.Capacity {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := aw.Capacity{Slots: s.cfg.Slots, Used: len(s.running) + s.starting, Draining: s.draining}
	if c.Slots > 0 && !c.Draining {
		c.Free = max(0, c.Slots-c.Used) // sessions picked up at the start may be more than the slots
	}
	return c
}

func (s *Server) getCapacity(w http.ResponseWriter, _ *http.Request) {
	apihttp.WriteJSON(w, http.StatusOK, s.Capacity())
}

func (s *Server) setCapacity(w http.ResponseWriter, r *http.Request) {
	var req aw.SetCapacityRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	s.mu.Lock()
	s.draining = req.Draining
	s.mu.Unlock()
	apihttp.WriteJSON(w, http.StatusOK, s.Capacity())
}
