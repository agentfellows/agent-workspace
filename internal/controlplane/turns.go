package controlplane

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// turnWait is how long a turn's request waits for the session to take the
// turn and record it.
const turnWait = 10 * time.Second

// createTurn gives an idle warm session its next turn (RFC 0032).
func (s *Server) createTurn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req aw.CreateTurnRequest
	if !apihttp.Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "prompt is required")
		return
	}
	tm, err := manifest.Parse([]byte(req.Manifest))
	if err != nil {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "manifest: "+strings.Join(splitErrors(err), "; "))
		return
	}
	key, ok := idempotencyKey(w, r)
	if !ok {
		return
	}
	fp := turnFingerprint(req)
	// A repeat of a request that started a turn is answered with the
	// session, whatever its state, as a repeated create is (RFC 0015).
	if key != "" {
		st, evs, found, err := s.lookup(id)
		if err != nil {
			apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		if found && replayTurn(w, st, evs, key, fp) {
			return
		}
	}
	rn, ok := s.runHere(w, id)
	if !ok {
		return
	}
	if rn.turns == nil {
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s is not warm, so it takes no turns", id))
		return
	}
	rn.turnMu.Lock()
	defer rn.turnMu.Unlock()

	// Read again under the lock: a turn may have started since.
	st, evs, _, err := s.lookup(id)
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	if key != "" && replayTurn(w, st, evs, key, fp) {
		return
	}
	if st.Status != aw.StatusIdle {
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s is %s: a turn needs it idle", id, st.Status))
		return
	}
	if field := manifest.TurnMismatch(rn.manifest, tm); field != "" {
		apihttp.WriteError(w, http.StatusUnprocessableEntity, aw.CodeTurnMismatch,
			fmt.Sprintf("the turn's manifest differs from the session's in %s, which a turn cannot change", field))
		return
	}
	if st.LifeEndsAt != nil && !time.Now().Before(*st.LifeEndsAt) {
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s has reached the end of its life", id))
		return
	}
	select {
	case rn.turns <- session.Turn{Manifest: tm, Prompt: req.Prompt, IdempotencyKey: key, Fingerprint: fp}:
	case <-rn.done:
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s ended before it took the turn", id))
		return
	case <-time.After(turnWait):
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s did not take the turn", id))
		return
	}
	// Answer once the turn is recorded, so the session returned is running it.
	want := st.Turns + 1
	deadline := time.Now().Add(turnWait)
	for {
		now, _, _, err := s.lookup(id)
		if err == nil && (now.Turns >= want || now.Outcome != "") || time.Now().After(deadline) {
			if err != nil {
				apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
				return
			}
			apihttp.WriteJSON(w, http.StatusCreated, now)
			return
		}
		time.Sleep(s.cfg.PollEvery / 5)
	}
}

// endSession ends an idle warm session (RFC 0032). A running session is
// revoked instead.
func (s *Server) endSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rn, ok := s.runHere(w, id)
	if !ok {
		return
	}
	rn.turnMu.Lock()
	defer rn.turnMu.Unlock()
	st, _, _, err := s.lookup(id)
	if err != nil {
		apihttp.WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	if st.Status != aw.StatusIdle {
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict,
			fmt.Sprintf("session %s is %s: only an idle session is ended; revoke a running one", id, st.Status))
		return
	}
	rn.cancel(session.ErrEnd)
	apihttp.WriteJSON(w, http.StatusAccepted, map[string]string{"id": id, "status": "ending"})
}

// replayTurn answers a turn's request whose idempotency key started a turn
// already, and reports whether it did.
func replayTurn(w http.ResponseWriter, st aw.Session, evs []ledger.Event, key, fp string) bool {
	for _, ev := range evs {
		var t session.TurnStarted
		if ev.Type != ledger.TurnStarted || ev.Decode(&t) != nil || t.IdempotencyKey != key {
			continue
		}
		if t.Fingerprint != fp {
			apihttp.WriteError(w, http.StatusUnprocessableEntity, aw.CodeIdempotencyKeyReused, "this idempotency key was used for a different turn")
			return true
		}
		w.Header().Set(aw.IdempotentReplayedHeader, "true")
		apihttp.WriteJSON(w, http.StatusOK, st)
		return true
	}
	return false
}

// runHere returns the session's run when this server runs it, or answers
// why it cannot be acted on.
func (s *Server) runHere(w http.ResponseWriter, id string) (*run, bool) {
	s.mu.Lock()
	rn, here := s.running[id]
	s.mu.Unlock()
	if here {
		return rn, true
	}
	st, ok := s.session(w, id)
	if !ok {
		return nil, false
	}
	switch {
	case st.Outcome != "":
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s has already ended (%s)", id, st.Outcome))
	default:
		apihttp.WriteError(w, http.StatusConflict, aw.CodeConflict, fmt.Sprintf("session %s is not run by this service", id))
	}
	return nil, false
}

// endIdleHolder ends the idle warm session holding the named workspace, so
// another session can have it (RFC 0032), and reports whether it did.
func (s *Server) endIdleHolder(name string) bool {
	s.mu.Lock()
	var holder *run
	var holderID string
	for id, rn := range s.running {
		if rn.turns != nil && rn.manifest.Workspace.Name == name {
			holder, holderID = rn, id
		}
	}
	s.mu.Unlock()
	if holder == nil {
		return false
	}
	holder.turnMu.Lock()
	st, _, _, err := s.lookup(holderID)
	idle := err == nil && st.Status == aw.StatusIdle
	if idle {
		holder.cancel(session.ErrWorkspaceNeeded)
	}
	holder.turnMu.Unlock()
	if !idle {
		return false
	}
	select {
	case <-holder.done:
		return true
	case <-time.After(30 * time.Second):
		return false
	}
}

// idempotencyKey reads the Idempotency-Key header, "" when there is none.
func idempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key, ok := r.Header[http.CanonicalHeaderKey(aw.IdempotencyKeyHeader)]
	if !ok {
		return "", true
	}
	if len(key) != 1 || !validKey(key[0]) {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, aw.IdempotencyKeyHeader+" must be one value of 1 to 255 printable ASCII characters")
		return "", false
	}
	return key[0], true
}

// turnFingerprint identifies a turn's request by its content, as
// fingerprint does a session's.
func turnFingerprint(req aw.CreateTurnRequest) string {
	h := sha256.New()
	for _, f := range []string{req.Manifest, req.Prompt} {
		fmt.Fprintf(h, "%d:%s", len(f), f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// turnParam reads ?turn=N: 0 when absent, meaning every turn.
func turnParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("turn")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		apihttp.WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "turn must be a turn's number, 1 or more")
		return 0, false
	}
	return n, true
}

// turns tells which turn each of a session's events belongs to: the first
// turn's until the first turn.started, then each turn.started's own
// (RFC 0032). Feed it every event in order.
type turns struct{ current int }

func (t *turns) of(ev ledger.Event) int {
	if t.current == 0 {
		t.current = 1
	}
	if ev.Type == ledger.TurnStarted {
		var ts session.TurnStarted
		if ev.Decode(&ts) == nil {
			t.current = ts.Turn
		}
	}
	return t.current
}

// turnEnded reports whether evs hold the end of turn n: its turn.ended,
// or the session's end.
func turnEnded(ev ledger.Event, n int) bool {
	if ev.Type == ledger.SessionEnded {
		return true
	}
	var te session.TurnEnded
	return ev.Type == ledger.TurnEnded && ev.Decode(&te) == nil && te.Turn == n
}
