package apihttp

import (
	"net/http"
	"strings"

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
