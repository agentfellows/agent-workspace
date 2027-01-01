package fleet

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/agentfellows/agent-workspace/internal/passbody"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

// Model calls go through the server, which has the model key, so that a
// worker does not need it (RFC 0035). A worker signs each call with the key
// it joined with, and may call only for a session that is running on it.

// modelPath is followed by the upstream's name and the provider's own path.
const modelPath = "/fleet/model/"

const (
	workerHeader    = "Agent-Workspace-Worker"
	sessionHeader   = "Agent-Workspace-Session"
	timeHeader      = "Agent-Workspace-Time"
	signatureHeader = "Agent-Workspace-Signature"
)

// clockOff is how far a worker's clock may be from the server's.
const clockOff = 5 * time.Minute

func signedCall(worker, session, at, method, path string) []byte {
	return []byte(strings.Join([]string{"agent-workspace fleet model 1", worker, session, at, method, path}, "\n"))
}

// Upstream is the server's upstream of that name, as this worker calls it.
func (id *Identity) Upstream(name string) (upstream.Profile, error) {
	if name == "" { // the server names one when it has any
		return upstream.Profile{}, errors.New("neither the fleet's server nor this worker has a model key: set AW_UPSTREAM_API_KEY where one of them runs")
	}
	u, _ := url.Parse(id.Server + modelPath + url.PathEscape(name))
	return upstream.Profile{Name: name, URL: u, // its kind comes with each session
		Transport: func(session string) http.RoundTripper {
			hc, err := id.httpClient()
			if err != nil { // Work says so too, and ends
				return failing{err}
			}
			return signer{id: id, session: session, next: hc.Transport}
		}}, nil
}

type failing struct{ err error }

func (f failing) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// signer signs a session's model calls.
type signer struct {
	id      *Identity
	session string
	next    http.RoundTripper
}

func (s signer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	at := strconv.FormatInt(time.Now().Unix(), 10)
	r.Header.Set(workerHeader, s.id.Worker)
	r.Header.Set(sessionHeader, s.session)
	r.Header.Set(timeHeader, at)
	r.Header.Set(signatureHeader, base64.StdEncoding.EncodeToString(
		ed25519.Sign(s.id.Key, signedCall(s.id.Worker, s.session, at, r.Method, r.URL.EscapedPath()))))
	return s.next.RoundTrip(r)
}

// callModel makes a worker's model call with the server's key.
func (s *Server) callModel(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, kind, why string) { // in the provider's form, which agents read
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error",
			"error": map[string]string{"type": kind, "message": "agent-workspace fleet: " + why}})
	}
	worker, session, at := r.Header.Get(workerHeader), r.Header.Get(sessionHeader), r.Header.Get(timeHeader)
	sig, _ := base64.StdEncoding.DecodeString(r.Header.Get(signatureHeader))
	var key []byte
	err := s.store.pool.QueryRow(r.Context(), `SELECT w.public_key FROM workers w JOIN sessions s ON s.worker = w.id
		WHERE w.id = $1 AND s.id = $2 AND s.state IN ('placed', 'started')`, worker, session).Scan(&key)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || err == nil && !ed25519.Verify(key, signedCall(worker, session, at, r.Method, r.URL.EscapedPath()), sig):
		refuse(http.StatusForbidden, "permission_error", "this worker may not call the model for this session")
		return
	case err != nil:
		refuse(http.StatusServiceUnavailable, "overloaded_error", "its database is away")
		return
	}
	if sec, err := strconv.ParseInt(at, 10, 64); err != nil || time.Since(time.Unix(sec, 0)).Abs() > clockOff {
		refuse(http.StatusForbidden, "permission_error", fmt.Sprintf("the worker's clock is more than %v off", clockOff))
		return
	}
	name := r.PathValue("upstream")
	up, err := s.ups.Get(name)
	if err != nil {
		refuse(http.StatusForbidden, "permission_error", err.Error())
		return
	}
	if r.Method == http.MethodPost && len(up.Models) > 0 {
		// Here and not on the worker, which does not have the profile. It
		// prices the call by the name in the reply.
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			refuse(http.StatusBadRequest, "invalid_request_error", "read body: "+err.Error())
			return
		}
		body = up.Models.Rename(body)
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	proxy := httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			prefix := modelPath + url.PathEscape(name)
			p.Out.URL.Path = strings.TrimPrefix(p.Out.URL.Path, modelPath+name)
			p.Out.URL.RawPath = strings.TrimPrefix(p.Out.URL.RawPath, prefix)
			p.SetURL(up.URL)
			for _, h := range []string{workerHeader, sessionHeader, timeHeader, signatureHeader, "Authorization", "x-api-key"} {
				p.Out.Header.Del(h)
			}
			upstream.SetKey(p.Out.Header, up.Kind, up.Key)
		},
		FlushInterval: -1,
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
			refuse(http.StatusBadGateway, "api_error", "the model provider: "+err.Error())
		},
	}
	passbody.Keep(r)
	proxy.ServeHTTP(w, r)
}
