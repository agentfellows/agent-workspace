package apihttp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// SessionIDHeader is how a fleet's server gives a worker the ID of the
// session it is to create (RFC 0035).
const SessionIDHeader = "Agent-Workspace-Session-Id"

// WorkerRequest is how a fleet's server asks a worker for a session. The
// worker knows no applications: App only keeps their named workspaces apart,
// and is for the record (RFC 0036). A worker from before there were any
// refuses the field, and does not mix them.
type WorkerRequest struct {
	aw.CreateSessionRequest
	App string `json:"app,omitempty"`
	// UpstreamKind is the kind of the server's upstream, which the worker does
	// not have.
	UpstreamKind string `json:"upstream_kind,omitempty"`
}

// IdempotencyKey reads the Idempotency-Key header, "" when there is none.
func IdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key, ok := r.Header[http.CanonicalHeaderKey(aw.IdempotencyKeyHeader)]
	if !ok {
		return "", true
	}
	if len(key) != 1 || !validKey(key[0]) {
		WriteError(w, http.StatusBadRequest, aw.CodeInvalid, aw.IdempotencyKeyHeader+" must be one value of 1 to 255 printable ASCII characters")
		return "", false
	}
	return key[0], true
}

// validKey reports whether k is 1 to 255 printable ASCII characters.
func validKey(k string) bool {
	if len(k) < 1 || len(k) > 255 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// Fingerprint identifies a create request by its content: the manifest,
// prompt and output format as received. Each is length-prefixed so that no
// two different requests share a fingerprint.
func Fingerprint(req aw.CreateSessionRequest) string {
	h := sha256.New()
	for _, f := range []string{req.Manifest, req.Prompt, req.OutputFormat} {
		fmt.Fprintf(h, "%d:%s", len(f), f)
	}
	// Only when named, so a request naming none keeps the fingerprint it
	// had before upstreams could be named.
	if req.Upstream != "" {
		fmt.Fprintf(h, "%d:%s", len(req.Upstream), req.Upstream)
	}
	if req.JoinBy != nil {
		t := req.JoinBy.UTC().Format(time.RFC3339Nano)
		fmt.Fprintf(h, "join_by%d:%s", len(t), t)
	}
	for _, k := range slices.Sorted(maps.Keys(req.Labels)) {
		v := req.Labels[k]
		fmt.Fprintf(h, "label%d:%s%d:%s", len(k), k, len(v), v)
	}
	for _, k := range slices.Sorted(maps.Keys(req.Needs)) {
		v := req.Needs[k]
		fmt.Fprintf(h, "need%d:%s%d:%s", len(k), k, len(v), v)
	}
	return hex.EncodeToString(h.Sum(nil))
}
