// Package session drives the lifecycle of one delegated session on a single
// machine (milestone 0): prepare workspace, start gateway, provision sandbox,
// hand the terminal to the harness, and tear everything down on exit or
// expiry. In M1 this becomes the control plane.
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/kannandreams/agent-workspace/internal/gateway"
	"github.com/kannandreams/agent-workspace/internal/ledger"
	"github.com/kannandreams/agent-workspace/internal/manifest"
	"github.com/kannandreams/agent-workspace/internal/sandbox"
)

const source = "control-plane"

// Options configures Run.
type Options struct {
	Manifest    *manifest.Manifest
	Home        string // state root, e.g. ~/.agent-workspace
	Sandbox     sandbox.Provider
	Harness     string // must be listed in the manifest; empty = first
	GatewayAddr string // host listen address, e.g. 127.0.0.1:0
	Upstream    *url.URL
	UpstreamKey string
	Keep        bool // keep the sandbox after exit, for debugging
	Stdio       sandbox.Stdio
	Log         io.Writer // progress messages for the owner
}

// Created is the payload of session.created.
type Created struct {
	Name     string          `json:"name"`
	Duration string          `json:"duration"`
	Budget   manifest.Budget `json:"budget"`
	Harness  string          `json:"harness"`
	Sandbox  string          `json:"sandbox"`
}

// Started is the payload of session.started.
type Started struct {
	ExpiresAt time.Time `json:"expires_at"`
}

// Dir returns the state directory for a session.
func Dir(home, id string) string { return filepath.Join(home, "sessions", id) }

// LedgerPath returns the ledger file for a session.
func LedgerPath(home, id string) string { return filepath.Join(Dir(home, id), "ledger.jsonl") }

// Run executes one session end to end and returns its id.
func Run(ctx context.Context, o Options) (id string, err error) {
	m := o.Manifest
	harness := o.Harness
	if harness == "" {
		harness = m.Agent.Harnesses[0]
	}
	if !contains(m.Agent.Harnesses, harness) {
		return "", fmt.Errorf("harness %q is not allowed by the manifest (allowed: %v)", harness, m.Agent.Harnesses)
	}

	id = NewID()
	dir := Dir(o.Home, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return id, err
	}
	led, err := ledger.OpenJSONL(LedgerPath(o.Home, id), id)
	if err != nil {
		return id, err
	}
	defer led.Close()
	emit := func(typ string, data any) { _, _ = led.Append(source, typ, data) }

	emit(ledger.SessionCreated, Created{
		Name: m.Name, Duration: m.Duration.String(), Budget: m.Budget, Harness: harness, Sandbox: o.Sandbox.Name(),
	})
	logf(o.Log, "session %s created  (watch: aw watch %s)", id, id)

	ws := filepath.Join(dir, "workspace")
	if err := prepareWorkspace(ctx, m.Workspace, ws, o.Log); err != nil {
		emit(ledger.SessionEnded, map[string]string{"error": err.Error()})
		return id, err
	}

	ln, err := net.Listen("tcp", o.GatewayAddr)
	if err != nil {
		return id, fmt.Errorf("gateway listen: %w", err)
	}
	defer ln.Close()

	token := NewToken()
	inst, err := o.Sandbox.Create(ctx, sandbox.Spec{
		SessionID:       id,
		Image:           m.Workspace.Image,
		HostDir:         ws,
		Env:             map[string]string{"ANTHROPIC_API_KEY": token},
		GatewayHostPort: ln.Addr().String(),
	})
	if err != nil {
		emit(ledger.SessionEnded, map[string]string{"error": err.Error()})
		return id, err
	}
	defer func() {
		if o.Keep {
			logf(o.Log, "keeping sandbox for session %s", id)
			return
		}
		if rerr := inst.Remove(context.Background()); rerr == nil {
			emit(ledger.SandboxRemoved, nil)
		}
	}()
	reportUnenforced(m, inst.Enforced(), emit, o.Log)

	for _, c := range m.Workspace.Setup {
		logf(o.Log, "setup: %s", c)
		if err := inst.Run(ctx, c, o.Log); err != nil {
			emit(ledger.SessionEnded, map[string]string{"error": "setup failed: " + err.Error()})
			return id, fmt.Errorf("setup %q: %w", c, err)
		}
	}
	emit(ledger.SandboxReady, map[string]string{"gateway_url": inst.GatewayURL()})

	// The clock starts when the participant gets the terminal.
	expiresAt := time.Now().Add(m.Duration.Duration)
	gw := gateway.New(gateway.Config{
		Upstream:     o.Upstream,
		UpstreamKey:  o.UpstreamKey,
		SessionToken: token,
		TokenBudget:  m.Budget.Tokens,
		CostBudget:   m.Budget.CostUSD,
		ExpiresAt:    expiresAt,
		Ledger:       led,
	})
	srv := &http.Server{Handler: gw, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	defer srv.Close()

	emit(ledger.SessionStarted, Started{ExpiresAt: expiresAt})

	hctx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()
	go func() {
		<-hctx.Done()
		if errors.Is(hctx.Err(), context.DeadlineExceeded) {
			emit(ledger.SessionExpired, nil)
			_ = inst.Remove(context.Background()) // kills the harness inside the sandbox
		}
	}()

	emit(ledger.HarnessStarted, map[string]string{"harness": harness})
	code, err := inst.Exec(hctx, []string{manifest.KnownHarnesses[harness]}, o.Stdio)
	emit(ledger.HarnessExited, map[string]any{"code": code})

	t := gw.Totals()
	emit(ledger.SessionEnded, t)
	logf(o.Log, "session %s ended: %d requests, %d tokens, $%.4f", id, t.Requests, t.Tokens, t.CostUSD)
	if hctx.Err() != nil && ctx.Err() == nil {
		return id, errors.New("session expired")
	}
	return id, err
}

func prepareWorkspace(ctx context.Context, w manifest.Workspace, dst string, log io.Writer) error {
	if w.Repository == "" {
		return os.MkdirAll(dst, 0o755)
	}
	logf(log, "cloning %s", w.Repository)
	if err := git(ctx, log, "clone", "--quiet", w.Repository, dst); err != nil {
		return err
	}
	if w.Commit != "" {
		return git(ctx, log, "-C", dst, "checkout", "--quiet", w.Commit)
	}
	return nil
}

func git(ctx context.Context, log io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %v: %w", args, err)
	}
	return nil
}

// reportUnenforced records every manifest policy the chosen sandbox cannot
// enforce, so the gap is visible in the ledger rather than silent.
func reportUnenforced(m *manifest.Manifest, e sandbox.Enforcement, emit func(string, any), log io.Writer) {
	var gaps []string
	if !e.FilesystemIsolation {
		gaps = append(gaps, "filesystem")
	}
	if m.Network.Egress == "deny" && !e.NetworkEgressDeny {
		gaps = append(gaps, "network.egress")
	}
	if len(m.Tools.MCP.Allow) > 0 {
		gaps = append(gaps, "tools.mcp")
	}
	if m.Agent.Model != "" {
		gaps = append(gaps, "agent.model")
	}
	for _, g := range gaps {
		emit(ledger.PolicyUnenforced, map[string]string{"policy": g})
	}
	if len(gaps) > 0 {
		logf(log, "warning: not enforced by this sandbox in M0: %v", gaps)
	}
}

// NewID returns a short, human-friendly session id.
func NewID() string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford base32
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// NewToken returns a random session token for the harness.
func NewToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "aw-sess-" + hex.EncodeToString(b)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func logf(w io.Writer, format string, a ...any) {
	if w != nil {
		fmt.Fprintf(w, "aw: "+format+"\n", a...)
	}
}
