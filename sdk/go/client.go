package aw

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client calls one Agent Workspace service. It is safe for concurrent use.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the HTTP client. The default has no overall timeout,
// because following a session's events is a long-lived request; use contexts
// to bound calls.
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithRootCertificate trusts the certificate authority in pem, as well as
// the system's: for a service whose certificate was made inside a cluster,
// which no public authority signs (RFC 0025). It answers an error when pem
// holds no certificate.
func WithRootCertificate(pem []byte) (Option, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		// No system pool on this platform: the authority given alone.
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("aw: the root certificate holds no PEM certificate")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return func(c *Client) { c.http = &http.Client{Transport: transport} }, nil
}

// New returns a client for the service at baseURL, such as
// "http://127.0.0.1:7171", authenticating with apiKey.
func New(baseURL, apiKey string, opts ...Option) *Client {
	c := &Client{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, http: &http.Client{}}
	for _, o := range opts {
		o(c)
	}
	return c
}

// APIError is an error answer from the service.
type APIError struct {
	Status  int    // HTTP status
	Code    string // one of the Code constants
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("agent-workspace: %s (%d): %s", e.Code, e.Status, e.Message)
}

// IsNotFound reports whether err is the service saying the thing asked for does not exist.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Code == CodeNotFound
}

// ValidateManifest checks a manifest and lists every problem at once.
func (c *Client) ValidateManifest(ctx context.Context, manifest string) (*ValidateResult, error) {
	var r ValidateResult
	return &r, c.do(ctx, http.MethodPost, "/v1/manifests/validate", ValidateRequest{Manifest: manifest}, &r)
}

// CreateSession starts a headless session and returns at once, before it
// has run. Follow or Wait to see it through.
func (c *Client) CreateSession(ctx context.Context, req CreateSessionRequest) (*Session, error) {
	return c.start(ctx, "/v1/sessions", req, req.IdempotencyKey)
}

// start makes a session or a turn, which the service makes once for a key.
func (c *Client) start(ctx context.Context, path string, req any, key string) (*Session, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var h http.Header
	if key != "" {
		if !validIdempotencyKey(key) {
			return nil, errors.New("aw: an idempotency key must be 1 to 255 printable ASCII characters")
		}
		h = http.Header{IdempotencyKeyHeader: {key}}
	}
	resp, err := c.sendWith(ctx, http.MethodPost, path, bytes.NewReader(b), "application/json", h)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var s Session
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return nil, err
	}
	s.Replayed = resp.Header.Get(IdempotentReplayedHeader) == "true"
	return &s, nil
}

// Session returns a session's current state.
func (c *Client) Session(ctx context.Context, id string) (*Session, error) {
	var s Session
	return &s, c.do(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id), nil, &s)
}

// Sessions lists sessions, newest first.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	var l SessionList
	return l.Sessions, c.do(ctx, http.MethodGet, "/v1/sessions", nil, &l)
}

// Events returns a page of a session's events with seq greater than after.
func (c *Client) Events(ctx context.Context, id string, after int64) (*EventPage, error) {
	var p EventPage
	path := "/v1/sessions/" + url.PathEscape(id) + "/events?after=" + strconv.FormatInt(after, 10)
	return &p, c.do(ctx, http.MethodGet, path, nil, &p)
}

// Output returns what the harness printed to stdout. It is the agent's own
// account, not evidence: only the events are written by trusted components.
func (c *Client) Output(ctx context.Context, id string) ([]byte, error) {
	resp, err := c.send(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/output", nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// FollowOutput streams what the harness prints, as it prints it, until the
// session has finished. Close the reader to stop early. Like Output, it is the
// agent's own account, not evidence.
func (c *Client) FollowOutput(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := c.send(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/output?follow=1", nil, "")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// CreateTurn gives an idle warm session its next turn (RFC 0032) and
// returns the session running it. Follow or Wait to see it through.
func (c *Client) CreateTurn(ctx context.Context, id string, req CreateTurnRequest) (*Session, error) {
	return c.start(ctx, "/v1/sessions/"+url.PathEscape(id)+"/turns", req, req.IdempotencyKey)
}

// TurnOutput returns what the harness printed in one turn of a warm
// session (RFC 0032), the first turn being 1.
func (c *Client) TurnOutput(ctx context.Context, id string, turn int) ([]byte, error) {
	resp, err := c.send(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/output?turn="+strconv.Itoa(turn), nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// EndSession ends an idle warm session (RFC 0032). It ends with outcome
// idle_ended; Wait to see it end. A running session is revoked instead.
func (c *Client) EndSession(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/end", nil, nil)
}

// Revoke stops a session. It ends with outcome revoked; Wait to see it end.
func (c *Client) Revoke(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/revoke", nil, nil)
}

// CreateJoinToken makes a link that lets one participant type in a shared
// session (RFC 0005). It works once, within 15 minutes; the browser that
// opened it can then reconnect until the session ends. A later link, once
// opened, takes over from it.
func (c *Client) CreateJoinToken(ctx context.Context, id string) (*ShareToken, error) {
	var t ShareToken
	return &t, c.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/join-tokens", nil, &t)
}

// CreateObserverToken makes a link to watch a shared session without being
// able to type. It works for anyone who has it, for an hour.
func (c *Client) CreateObserverToken(ctx context.Context, id string) (*ShareToken, error) {
	var t ShareToken
	return &t, c.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(id)+"/observer-tokens", nil, &t)
}

// Recording returns a shared session's terminal as an asciicast v2 file. It
// shows what the agent printed, so like Output it is not evidence.
func (c *Client) Recording(ctx context.Context, id string) ([]byte, error) {
	resp, err := c.send(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/recording", nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// Workspaces lists the named workspaces.
func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	var l WorkspaceList
	return l.Workspaces, c.do(ctx, http.MethodGet, "/v1/workspaces", nil, &l)
}

// DeleteWorkspace deletes a named workspace and its files for good. One that a
// session holds, an idle warm one included, is refused with CodeConflict: end
// the session first. app is for the owner, to delete an application's; leave
// it empty for the caller's own.
func (c *Client) DeleteWorkspace(ctx context.Context, name, app string) error {
	path := "/v1/workspaces/" + url.PathEscape(name)
	if app != "" {
		path += "?app=" + url.QueryEscape(app)
	}
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// Upstreams lists the upstream profiles a session may name, and whether
// each has its key (RFC 0010).
func (c *Client) Upstreams(ctx context.Context) ([]Upstream, error) {
	var l UpstreamList
	return l.Upstreams, c.do(ctx, http.MethodGet, "/v1/upstreams", nil, &l)
}

// Capacity says how much room the service has (RFC 0035).
func (c *Client) Capacity(ctx context.Context) (*Capacity, error) {
	var r Capacity
	return &r, c.do(ctx, http.MethodGet, "/v1/capacity", nil, &r)
}

// SetDraining has the service take no new sessions, or take them again. Those
// it has go on. It is forgotten when the service restarts.
func (c *Client) SetDraining(ctx context.Context, draining bool) (*Capacity, error) {
	var r Capacity
	return &r, c.do(ctx, http.MethodPut, "/v1/capacity", SetCapacityRequest{Draining: draining}, &r)
}

// CreateApp adds an application, and answers with its first key. The calls
// about applications need the owner's key (RFC 0036).
func (c *Client) CreateApp(ctx context.Context, req CreateAppRequest) (*NewApp, error) {
	var r NewApp
	return &r, c.do(ctx, http.MethodPost, "/v1/apps", req, &r)
}

// Apps lists the applications, by name.
func (c *Client) Apps(ctx context.Context) ([]App, error) {
	var r AppList
	err := c.do(ctx, http.MethodGet, "/v1/apps", nil, &r)
	return r.Apps, err
}

// ChangeApp changes what is set in req.
func (c *Client) ChangeApp(ctx context.Context, name string, req ChangeAppRequest) (*App, error) {
	var r App
	return &r, c.do(ctx, http.MethodPatch, "/v1/apps/"+url.PathEscape(name), req, &r)
}

// RemoveApp removes an application: its keys stop working, and its sessions
// end as revoked. Their record stays, for the owner.
func (c *Client) RemoveApp(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/apps/"+url.PathEscape(name), nil, nil)
}

// NewAppKey gives an application a second key, to replace the first with. Both
// work until one is dropped.
func (c *Client) NewAppKey(ctx context.Context, name string) (*NewAppKey, error) {
	var r NewAppKey
	return &r, c.do(ctx, http.MethodPost, "/v1/apps/"+url.PathEscape(name)+"/keys", nil, &r)
}

// DropAppKey has a key stop working.
func (c *Client) DropAppKey(ctx context.Context, name string, number int) error {
	return c.do(ctx, http.MethodDelete, "/v1/apps/"+url.PathEscape(name)+"/keys/"+strconv.Itoa(number), nil, nil)
}

// Usage adds up what sessions used: an application's own, or with the owner's
// key everyone's (RFC 0036).
func (c *Client) Usage(ctx context.Context, q UsageQuery) (*UsageReport, error) {
	v := url.Values{}
	for name, value := range map[string]string{"from": q.From, "to": q.To, "group_by": q.GroupBy} {
		if value != "" {
			v.Set(name, value)
		}
	}
	var r UsageReport
	return &r, c.do(ctx, http.MethodGet, "/v1/usage?"+v.Encode(), nil, &r)
}

// NewJoinCode makes a code with which one machine can join the fleet. The
// calls about workers are answered by a fleet's server only (RFC 0035).
func (c *Client) NewJoinCode(ctx context.Context) (*JoinCode, error) {
	var r JoinCode
	return &r, c.do(ctx, http.MethodPost, "/v1/fleet/join-codes", nil, &r)
}

// Workers lists the fleet's machines.
func (c *Client) Workers(ctx context.Context) ([]Worker, error) {
	var r WorkerList
	err := c.do(ctx, http.MethodGet, "/v1/fleet/workers", nil, &r)
	return r.Workers, err
}

// SetWorkerDraining has the server give a worker no new sessions, or give it
// some again. Those it has go on.
func (c *Client) SetWorkerDraining(ctx context.Context, name string, draining bool) error {
	return c.do(ctx, http.MethodPut, "/v1/fleet/workers/"+url.PathEscape(name), SetWorkerRequest{Draining: draining}, nil)
}

// RemoveWorker takes a worker out of the fleet at once. It has to join again
// to come back.
func (c *Client) RemoveWorker(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/v1/fleet/workers/"+url.PathEscape(name), nil, nil)
}

// Follow yields a session's events with seq greater than after as they are
// written, and stops after the session's last event. Stop early by breaking
// out of the loop or cancelling ctx.
//
//	for ev, err := range c.Follow(ctx, id, 0) {
//		if err != nil { return err }
//		fmt.Println(ev.Type)
//	}
func (c *Client) Follow(ctx context.Context, id string, after int64) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		path := "/v1/sessions/" + url.PathEscape(id) + "/events?follow=1&after=" + strconv.FormatInt(after, 10)
		resp, err := c.send(ctx, http.MethodGet, path, nil, "text/event-stream")
		if err != nil {
			yield(Event{}, err)
			return
		}
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue // event names, ids, comments and blank separators
			}
			var ev Event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				yield(Event{}, fmt.Errorf("agent-workspace: bad event in stream: %w", err))
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil {
			yield(Event{}, err)
		}
	}
}

// Wait follows a session until it has ended and returns its final state.
func (c *Client) Wait(ctx context.Context, id string) (*Session, error) {
	for _, err := range c.Follow(ctx, id, 0) {
		if err != nil {
			return nil, err
		}
	}
	// The stream ends after the last event; the state is final by then. A
	// short retry covers a stream that was cut before the end.
	for {
		s, err := c.Session(ctx, id)
		if err != nil || s.Ended() {
			return s, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	resp, err := c.send(ctx, method, path, body, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// send makes a request and turns any non-2xx answer into an *APIError.
func (c *Client) send(ctx context.Context, method, path string, body io.Reader, accept string) (*http.Response, error) {
	return c.sendWith(ctx, method, path, body, accept, nil)
}

// sendWith is send with extra request headers.
func (c *Client) sendWith(ctx context.Context, method, path string, body io.Reader, accept string, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	apiErr := &APIError{Status: resp.StatusCode, Code: CodeInternal, Message: resp.Status}
	var eb ErrorBody
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&eb) == nil && eb.Error.Code != "" {
		apiErr.Code, apiErr.Message = eb.Error.Code, eb.Error.Message
	}
	return nil, apiErr
}

// validIdempotencyKey reports whether k is 1 to 255 printable ASCII
// characters, as the service requires.
func validIdempotencyKey(k string) bool {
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
