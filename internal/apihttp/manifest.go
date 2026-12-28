package apihttp

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// ValidateManifest answers whether a manifest is right, and what is wrong
// with it.
func ValidateManifest(w http.ResponseWriter, r *http.Request) {
	var req aw.ValidateRequest
	if !Decode(w, r, &req) {
		return
	}
	res := aw.ValidateResult{OK: true}
	if _, err := manifest.Parse([]byte(req.Manifest)); err != nil {
		res.OK, res.Errors = false, SplitErrors(err)
	}
	WriteJSON(w, http.StatusOK, res)
}

// SplitErrors turns a joined validation error into one message per problem.
func SplitErrors(err error) []string {
	var out []string
	for _, line := range strings.Split(err.Error(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// maxJoinWait bounds join_by: a session waiting holds a sandbox.
const maxJoinWait = 7 * 24 * time.Hour

// CheckSession checks what a request for a session says beside its manifest,
// which is m, and returns until when somebody may join: zero for no limit.
func CheckSession(req aw.CreateSessionRequest, m *manifest.Manifest) (joinBy time.Time, err error) {
	switch {
	case strings.TrimSpace(req.Prompt) == "" && !m.Sharing.Join:
		return time.Time{}, errors.New("prompt is required, unless the manifest has sharing.join")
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
