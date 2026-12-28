package controlplane

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// shared is where a session leaves its relay for the service (RFC 0005).
type shared struct {
	ready chan struct{} // closed once relay is set
	relay *relay.Relay
}

func newShared() *shared { return &shared{ready: make(chan struct{})} }

func (s *shared) set(r *relay.Relay) {
	s.relay = r
	close(s.ready)
}

// maxJoinWait bounds join_by: a session waiting holds a sandbox.
const maxJoinWait = 7 * 24 * time.Hour

func joinBy(req aw.CreateSessionRequest, m *manifest.Manifest) (time.Time, error) {
	switch {
	case req.JoinBy == nil:
		return time.Time{}, nil
	case !m.Sharing.Join:
		return time.Time{}, errors.New("join_by is for a session whose manifest has sharing.join")
	case time.Until(*req.JoinBy) > maxJoinWait:
		return time.Time{}, errors.New("join_by is at most 7 days ahead")
	}
	// One already past is let through: a repeat of an earlier request must
	// find its session. A new session with it ends at once, as not_joined.
	return *req.JoinBy, nil
}

// relay returns the relay of a shared session running here, or nil.
func (s *Server) relay(id string) *relay.Relay {
	s.mu.Lock()
	rn := s.running[id]
	s.mu.Unlock()
	if rn == nil || rn.share == nil {
		return nil
	}
	select {
	case <-rn.share.ready:
		return rn.share.relay
	default:
		return nil
	}
}

// shareToken answers with a link to join or watch a shared session.
func (s *Server) shareToken(role relay.Role) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		s.mu.Lock()
		rn := s.running[id]
		s.mu.Unlock()
		if rn == nil {
			if st, ok := s.record.Session(w, r, id); ok {
				msg := "session " + id + " is not run by this service"
				if st.Outcome != "" {
					msg = "session " + id + " has already ended (" + st.Outcome + ")"
				}
				apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, msg)
			}
			return
		}
		if rn.share == nil {
			apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, "session "+id+" is not shared: its manifest does not have sharing.join")
			return
		}
		if live := rn.manifest.Observers.Live; role == relay.Observer && live != nil && !*live {
			apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, "session "+id+" may not be watched: its manifest has observers.live: false")
			return
		}
		// An application asks for a link as soon as it has created the
		// session, which may be a moment before the session has its relay.
		select {
		case <-rn.share.ready:
		case <-rn.done:
			apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, "session "+id+" has already ended")
			return
		case <-r.Context().Done():
			return
		}
		token, expires, err := rn.share.relay.NewToken(role)
		if err != nil {
			apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, err.Error())
			return
		}
		base := s.cfg.PublicURL
		if base == nil {
			base = &url.URL{Scheme: "http", Host: r.Host}
			if r.TLS != nil {
				base.Scheme = "https"
			}
		}
		apihttp.WriteJSON(w, http.StatusCreated, aw.ShareToken{Token: token, URL: relay.Link(base, id, role, token), ExpiresAt: expires.UTC()})
	}
}

// recording answers with a shared session's terminal, as an asciicast.
func (s *Server) recording(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.record.Session(w, r, id); !ok {
		return
	}
	f, err := os.Open(filepath.Join(session.Dir(s.cfg.Home, id), session.RecordingFile))
	if err != nil {
		apihttp.WriteError(w, http.StatusNotFound, aw.CodeNotFound, "session "+id+" has no recording")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/x-asciicast")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Agent-Workspace-Trust", "agent-output")
	http.ServeContent(w, r, "", time.Time{}, f)
}
