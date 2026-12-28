package fleet

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Identity is what a machine keeps of having joined a fleet. Key never leaves
// it, and is made for this one server, so nobody can use a proof elsewhere.
type Identity struct {
	Server string             `json:"server"`
	Worker string             `json:"worker"`
	Name   string             `json:"name"`
	Key    ed25519.PrivateKey `json:"key"`
	// RootCert is the authority of the server's certificate, PEM, when it is
	// not a public one.
	RootCert string `json:"root_cert,omitempty"`
}

// Host is the server's host name.
func (id *Identity) Host() string {
	u, err := url.Parse(id.Server)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func identityPath(home string) string { return filepath.Join(home, "worker.json") }

// LoadIdentity returns the identity under home.
func LoadIdentity(home string) (*Identity, error) {
	b, err := os.ReadFile(identityPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("this machine has not joined a fleet: aw worker join <server> <code>")
	}
	if err != nil {
		return nil, err
	}
	var id Identity
	if err := json.Unmarshal(b, &id); err != nil {
		return nil, fmt.Errorf("%s: %w", identityPath(home), err)
	}
	if len(id.Key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%s: its key is damaged: join again", identityPath(home))
	}
	return &id, nil
}

type joinRequest struct {
	Code      string            `json:"code"`
	Name      string            `json:"name"`
	PublicKey ed25519.PublicKey `json:"public_key"`
}

type joinAnswer struct {
	Worker string `json:"worker"`
}

// Join makes this machine a worker of the fleet at server, with a code from
// its owner, and keeps its identity under home. rootCert may be empty.
func Join(ctx context.Context, home, server, code, name, rootCert string) (*Identity, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		return nil, fmt.Errorf("%q is not a server's address: want one such as https://fleet.example.com", server)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname())) {
		return nil, fmt.Errorf("%s: the server's address must begin with https://, unless it is this machine", server)
	}
	if _, err := os.Stat(identityPath(home)); err == nil {
		return nil, fmt.Errorf("this machine has joined a fleet already. To join another, remove %s first", identityPath(home))
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	id := &Identity{Server: u.Scheme + "://" + u.Host, Name: name, Key: key, RootCert: rootCert}
	hc, err := id.httpClient()
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(joinRequest{Code: code, Name: name, PublicKey: pub})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, id.Server+"/fleet/join", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated {
		var e aw.ErrorBody
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return nil, errors.New(e.Error.Message)
		}
		return nil, fmt.Errorf("%s answered %s: is a fleet's server there?", id.Server, resp.Status)
	}
	var a joinAnswer
	if err := json.Unmarshal(b, &a); err != nil || a.Worker == "" {
		return nil, fmt.Errorf("%s gave an answer that is not a fleet server's", id.Server)
	}
	id.Worker = a.Worker
	if b, err = json.MarshalIndent(id, "", "  "); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	return id, os.WriteFile(identityPath(home), append(b, '\n'), 0o600)
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (id *Identity) httpClient() (*http.Client, error) {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if id.RootCert != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(id.RootCert)) {
			return nil, errors.New("the root certificate holds no PEM certificate")
		}
		conf.RootCAs = pool
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: conf}}, nil
}

// How long a worker waits before it connects again: longer after each try,
// and never two workers the same, so they do not all come at once when the
// server is back.
var (
	firstWait = time.Second
	mostWait  = 30 * time.Second
)

// Work keeps a line open to the fleet's server, and answers on it with h,
// until ctx is done. It returns an error only when trying again is of no use.
func Work(ctx context.Context, id *Identity, h http.Handler, log io.Writer) error {
	hc, err := id.httpClient()
	if err != nil {
		return err
	}
	h = withTerminals(ctx, hc, id, h, log)
	wait := firstWait
	for {
		conn, err := connect(ctx, hc, id, "")
		if err == nil {
			wait = firstWait
			fmt.Fprintln(log, "aw: connected to", id.Server)
			answer(ctx, conn, h)
			err = conn.reason()
		}
		if ctx.Err() != nil {
			return nil
		}
		var closed websocket.CloseError
		if errors.As(err, &closed) && closed.Code >= closeRefused && closed.Code <= closeReplaced {
			return fmt.Errorf("the fleet's server ended the connection: %s", closed.Reason)
		}
		pause := wait/2 + mrand.N(wait/2)
		fmt.Fprintf(log, "aw: no connection to %s, trying again in %v: %v\n", id.Server, pause.Round(100*time.Millisecond), err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		wait = min(2*wait, mostWait)
	}
}

// connect opens a line and proves who this worker is. terminal is empty but
// for a terminal's own line.
func connect(ctx context.Context, hc *http.Client, id *Identity, terminal string) (*lineConn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, id.Server+linePath, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		return nil, err
	}
	hello := func() error {
		var c challenge
		if err := wsjson.Read(ctx, ws, &c); err != nil {
			return err
		}
		if err := wsjson.Write(ctx, ws, proof{Worker: id.Worker, Terminal: terminal, Signature: ed25519.Sign(id.Key, signed(id.Worker, c.Challenge))}); err != nil {
			return err
		}
		return wsjson.Read(ctx, ws, &welcome{})
	}
	if err := hello(); err != nil {
		ws.CloseNow()
		return nil, err
	}
	return newLineConn(ws), nil
}

// Answers is what a worker answers its server with: the service API of api,
// whose key is apiKey, and what the worker says about itself. The line has
// proved both ends, so the server needs no key of the worker's.
func Answers(api http.Handler, apiKey string, status func() aw.WorkerStatus) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /fleet/status", func(w http.ResponseWriter, _ *http.Request) {
		apihttp.WriteJSON(w, http.StatusOK, status())
	})
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+apiKey)
		api.ServeHTTP(w, r)
	})
	mux.Handle("/join/", api) // a page has a token of its own
	mux.Handle("/watch/", api)
	return mux
}
