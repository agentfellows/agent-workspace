package controlplane

import (
	"net/http"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// How much room the service has (RFC 0035). A session takes one slot from
// when it is accepted until it is over, also while it is idle or waits for
// someone to join, since its sandbox is there all the time.

// takeSlot takes a slot for a new session of app, and says why not when it cannot.
// The slot is the session's once launch has it, or given back with freeSlot.
func (s *Server) takeSlot(app aw.App) (code, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.draining:
		return aw.CodeDraining, "this service takes no new sessions: it is being emptied"
	case s.cfg.Slots > 0 && s.used() >= s.cfg.Slots:
		return aw.CodeFull, "every slot is taken: try again when a session has ended"
	case app.Sessions > 0 && s.usedBy(app.Name) >= app.Sessions:
		return aw.CodeFull, apps.Full(app)
	}
	s.starting[app.Name]++
	return "", ""
}

// used is how many slots are taken. Server.mu is held.
func (s *Server) used() int {
	n := len(s.running)
	for _, starting := range s.starting {
		n += starting
	}
	return n
}

// usedBy is how many an application has. Server.mu is held.
func (s *Server) usedBy(app string) int {
	n := s.starting[app]
	for _, rn := range s.running {
		if rn.app == app {
			n++
		}
	}
	return n
}

func (s *Server) freeSlot(app string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting[app]--
}

func (s *Server) Capacity() aw.Capacity {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := aw.Capacity{Slots: s.cfg.Slots, Used: s.used(), Draining: s.draining}
	if c.Slots > 0 && !c.Draining {
		c.Free = max(0, c.Slots-c.Used) // sessions picked up at the start may be more than the slots
	}
	return c
}

func (s *Server) getCapacity(w http.ResponseWriter, r *http.Request) {
	c := s.Capacity()
	if app := apihttp.Caller(r.Context()); app.Name != "" {
		s.mu.Lock()
		c = apihttp.AppCapacity(c, app, s.usedBy(app.Name), 0)
		s.mu.Unlock()
	}
	apihttp.WriteJSON(w, http.StatusOK, c)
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
