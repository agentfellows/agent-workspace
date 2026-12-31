// Package session drives the lifecycle of one session: prepare its workspace
// and inputs, start the gateway, provision the sandbox, run the harness
// (attached to a terminal, or headless with a prompt), and tear everything
// down on exit or expiry. A warm session's later turns run here too.
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	"github.com/agentfellows/agent-workspace/internal/workspace"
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
	// UpstreamTransport makes the calls to Upstream; nil is the ordinary one.
	UpstreamTransport http.RoundTripper
	// UpstreamModels are the provider's own names for models an agent asks for.
	UpstreamModels upstream.Models
	// UpstreamName is the upstream profile the session uses (RFC 0010),
	// recorded in session.created; empty for one set by --upstream.
	UpstreamName string
	// UpstreamKind is what it speaks: one of upstream's kinds, empty for
	// upstream.KindCompatible.
	UpstreamKind string
	Keep         bool // keep the sandbox after exit, for debugging
	// RefuseHosts are hosts the sandbox never reaches, even when the manifest
	// allows them.
	RefuseHosts []string
	Stdio       sandbox.Stdio
	Log         io.Writer // progress messages for the owner

	// Prompt makes the session headless: the harness gets the prompt on
	// stdin, prints its result and exits. Empty means interactive.
	Prompt string
	// OutputFormat is what a headless harness prints: text (default), json or
	// stream-json.
	OutputFormat string

	// Prices is the table the gateway charges by. Nil means the built-in one.
	Prices *gateway.Prices

	// Workspaces keeps the workspaces that manifests name. Nil means
	// directories under Home.
	Workspaces workspace.Store

	// Ledger records the session. Nil means the SQLite store under Home.
	Ledger ledger.Store

	// ID names the session. Empty means a new random one. A service sets it
	// so it can answer with the ID before the session has started.
	ID string

	// Labels are the application's own names for the session, such as a run
	// ID (RFC 0007). They are recorded and mean nothing to aw.
	Labels map[string]string

	// App is the application that asked for the session, empty for the owner
	// (RFC 0036). It is recorded, and its named workspaces are its own.
	App string

	// Turns delivers a warm session's later turns (RFC 0032). Run reads it
	// only while the session is idle, so a caller sends a turn only to an
	// idle session, its manifest checked with manifest.TurnMismatch. Nil
	// gives none: the session ends when its quiet time runs out.
	Turns <-chan Turn

	// Share is given the relay of a session whose manifest has sharing.join
	// (RFC 0005), early in Run, so the caller can hand out links and serve
	// its pages. Nil leaves the session unshared, as aw run does.
	Share func(*relay.Relay)
	// JoinBy is when a shared session nobody has joined ends. Zero is
	// JoinWait from when it is ready.
	JoinBy time.Time
}

// Turn is a later turn of a warm session (RFC 0032).
type Turn struct {
	Manifest *manifest.Manifest
	Prompt   string
	// IdempotencyKey and Fingerprint are recorded in turn.started, so a
	// repeated request can be answered with the turn it started.
	IdempotencyKey string
	Fingerprint    string
}

// Causes to cancel an idle warm session's context with, each recorded as
// the reason it ended (RFC 0032). Any other cause while idle is recorded as
// EndStopped.
var (
	ErrEnd             = errors.New("session ended by its owner")
	ErrWorkspaceNeeded = errors.New("another session needs the session's workspace")
)

// Why a warm session ended while idle, in session.ended's reason.
const (
	EndQuiet     = "quiet"     // its quiet time ran out
	EndLife      = "life"      // its life ran out
	EndOwner     = "end"       // its owner ended it
	EndWorkspace = "workspace" // another session needed its named workspace
	EndStopped   = "stopped"   // the service stopped
)

// ErrRevoked is the cause to cancel a session's context with when its owner
// revokes it. The session then ends as revoked rather than interrupted.
var ErrRevoked = errors.New("session revoked")

// Session modes.
const (
	ModeInteractive = "interactive"
	ModeHeadless    = "headless"
)

// Files a headless session leaves in its directory. They hold content the
// harness produced, so unlike the ledger they are not evidence written by a
// trusted component.
const (
	PromptFile = "prompt.txt"
	OutputFile = "harness.out"
	ErrorFile  = "harness.err"
)

// Outcome says how a session ended.
type Outcome string

const (
	OutcomeCompleted       Outcome = "completed"        // the harness exited 0
	OutcomeHarnessFailed   Outcome = "harness_failed"   // the harness exited non-zero, or did nothing
	OutcomeBudgetExhausted Outcome = "budget_exhausted" // the gateway refused a request over budget
	OutcomeExpired         Outcome = "expired"          // the duration ran out
	OutcomeInterrupted     Outcome = "interrupted"      // the owner cancelled
	OutcomeRevoked         Outcome = "revoked"          // the owner revoked it through the API
	OutcomeError           Outcome = "error"            // the session could not be run
	OutcomeIdleEnded       Outcome = "idle_ended"       // a warm session ended while idle (RFC 0032)
	OutcomeNotJoined       Outcome = "not_joined"       // nobody joined a shared session in time (RFC 0005)
)

// Result is what Run reports about a finished session.
type Result struct {
	ID       string
	Outcome  Outcome
	ExitCode int // the harness's exit code; -1 if it never exited normally
	Totals   gateway.Totals
}

// Created is the payload of session.created.
type Created struct {
	Name     string          `json:"name"`
	Duration string          `json:"duration"`
	Budget   manifest.Budget `json:"budget"`
	Harness  string          `json:"harness"`
	Sandbox  string          `json:"sandbox"`
	// SandboxRuntime is the runtime the sandbox's container runs under,
	// such as runc, kata or runsc (RFC 0026); empty for a provider with
	// none, such as Apple's containers.
	SandboxRuntime string `json:"sandbox_runtime,omitempty"`
	Mode           string `json:"mode,omitempty"`
	// Workspace is the persistent workspace the session uses, if it names one.
	Workspace string `json:"workspace,omitempty"`
	// Upstream is the upstream profile its model calls go to (RFC 0010):
	// its name only, never its credential.
	Upstream string `json:"upstream,omitempty"`
	// Labels are the application's own (RFC 0007).
	Labels map[string]string `json:"labels,omitempty"`
	// App is the application that asked for it (RFC 0036); empty is the owner.
	App string `json:"app,omitempty"`
	// ManifestSHA256 is the hash of the session file, as it was given. Two
	// sessions with the same one had the same rules (RFC 0036).
	ManifestSHA256 string `json:"manifest_sha256,omitempty"`
}

// WorkspaceAttached is the payload of workspace.attached.
type WorkspaceAttached struct {
	Name string `json:"name"`
	// Created is true when this session created the workspace.
	Created bool `json:"created"`
	// PriorSessions is how many sessions used it before this one.
	PriorSessions int `json:"prior_sessions"`
}

// Started is the payload of session.started.
type Started struct {
	ExpiresAt time.Time `json:"expires_at"`
}

// HarnessStarted is the payload of harness.started.
type HarnessStarted struct {
	Harness      string   `json:"harness"`
	Mode         string   `json:"mode"`
	Argv         []string `json:"argv"`
	Permissions  string   `json:"permissions"`
	PromptBytes  int      `json:"prompt_bytes,omitempty"`
	PromptSHA256 string   `json:"prompt_sha256,omitempty"`
	Output       string   `json:"output,omitempty"`
}

// Ended is the payload of session.ended. A warm session's totals are
// every turn's together.
type Ended struct {
	gateway.Totals
	Outcome  Outcome `json:"outcome"`
	ExitCode *int    `json:"harness_exit_code,omitempty"`
	Error    string  `json:"error,omitempty"`
	// Reason says why a warm session ended while idle: EndQuiet, EndLife,
	// EndOwner, EndWorkspace or EndStopped.
	Reason string `json:"reason,omitempty"`
}

// TurnStarted is the payload of turn.started, which begins each turn of a
// warm session after its first (RFC 0032).
type TurnStarted struct {
	Turn           int             `json:"turn"`
	PromptBytes    int             `json:"prompt_bytes"`
	PromptSHA256   string          `json:"prompt_sha256"`
	ExpiresAt      time.Time       `json:"expires_at"`
	Budget         manifest.Budget `json:"budget"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	Fingerprint    string          `json:"fingerprint,omitempty"`
}

// TurnEnded is the payload of turn.ended, which ends each turn of a warm
// session, its first included: the turn's own outcome and totals.
type TurnEnded struct {
	gateway.Totals
	Turn     int     `json:"turn"`
	Outcome  Outcome `json:"outcome"`
	ExitCode *int    `json:"harness_exit_code,omitempty"`
	Error    string  `json:"error,omitempty"`
}

// Idle is the payload of session.idle: a warm session waiting for a turn.
type Idle struct {
	Turn       int       `json:"turn"`
	IdleUntil  time.Time `json:"idle_until"`
	LifeEndsAt time.Time `json:"life_ends_at"`
}

// Dir returns the state directory for a session.
func Dir(home, id string) string { return filepath.Join(home, "sessions", id) }

// WorkspacesDir is where the local store keeps persistent workspaces.
func WorkspacesDir(home string) string { return filepath.Join(home, "workspaces") }

// StorePath is the SQLite database holding every session's ledger.
func StorePath(home string) string { return filepath.Join(home, "aw.db") }

// OpenStore opens the ledger store under home. Sessions recorded before the
// store existed, as sessions/<id>/ledger.jsonl, are imported the first time.
func OpenStore(home string) (*ledger.SQLite, error) {
	st, err := ledger.OpenSQLite(StorePath(home))
	if err != nil {
		return nil, err
	}
	if _, err := st.ImportJSONL(filepath.Join(home, "sessions")); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

// waitForTurn waits while a warm session is idle (RFC 0032) and returns its
// next turn, or why it ended: its quiet time or life ran out, or ctx was
// cancelled, its cause saying why.
func waitForTurn(ctx context.Context, turns <-chan Turn, turn int, quiet time.Duration, lifeEndsAt time.Time, emit func(string, any)) (Turn, string) {
	until, reason := time.Now().Add(quiet), EndQuiet
	if !until.Before(lifeEndsAt) {
		until, reason = lifeEndsAt, EndLife
	}
	emit(ledger.SessionIdle, Idle{Turn: turn, IdleUntil: until, LifeEndsAt: lifeEndsAt})
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case t := <-turns: // a nil channel never delivers
		return t, ""
	case <-timer.C:
		return Turn{}, reason
	case <-ctx.Done():
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, ErrEnd), errors.Is(cause, ErrRevoked):
			return Turn{}, EndOwner
		case errors.Is(cause, ErrWorkspaceNeeded):
			return Turn{}, EndWorkspace
		default:
			return Turn{}, EndStopped
		}
	}
}

// giveTurnFiles replaces the session's inputs and skills with a turn's own
// (RFC 0032). The folders stay, since the sandbox mounts them, and only
// what is in them changes.
func giveTurnFiles(ctx context.Context, tm *manifest.Manifest, inputsDir, skillsDir string, emit func(string, any)) error {
	for _, d := range []string{inputsDir, skillsDir} {
		if err := emptyDir(d); err != nil {
			return err
		}
	}
	if len(tm.Inputs.Files) > 0 {
		if err := fetchInputsRecorded(ctx, tm.Inputs, inputsDir, emit); err != nil {
			return err
		}
	}
	if len(tm.Skills.Files) > 0 {
		if err := fetchSkillsRecorded(ctx, tm.Skills, skillsDir, emit); err != nil {
			return err
		}
	}
	return nil
}

// fetchInputsRecorded fetches the inputs and records the result in the
// ledger: inputs.fetched, or inputs.failed when one input is to blame.
func fetchInputsRecorded(ctx context.Context, in manifest.Inputs, dir string, emit func(string, any)) error {
	fetched, err := fetchInputs(ctx, in, dir)
	if err != nil {
		var ie *inputError
		if errors.As(err, &ie) {
			emit(ledger.InputsFailed, InputFailed{Name: ie.name, Reason: ie.reason})
		}
		return err
	}
	emit(ledger.InputsFetched, InputsFetched{Files: fetched})
	return nil
}

// fetchSkillsRecorded is fetchInputsRecorded for the session's skills.
func fetchSkillsRecorded(ctx context.Context, sk manifest.Skills, dir string, emit func(string, any)) error {
	fetched, err := fetchSkills(ctx, sk, dir)
	if err != nil {
		var ie *inputError
		if errors.As(err, &ie) {
			emit(ledger.SkillsFailed, InputFailed{Name: ie.name, Reason: ie.reason})
		}
		return err
	}
	emit(ledger.SkillsFetched, fetched)
	return nil
}

// emptyDir removes everything in dir and leaves dir itself, writable.
func emptyDir(dir string) error {
	if dir == "" {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o755)
		}
		return nil
	})
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func addTotals(a, b gateway.Totals) gateway.Totals {
	return gateway.Totals{Requests: a.Requests + b.Requests, Tokens: a.Tokens + b.Tokens, CostUSD: a.CostUSD + b.CostUSD}
}

// emptyOutput reports whether a headless harness printed nothing.
func emptyOutput(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, OutputFile))
	return err == nil && len(strings.TrimSpace(string(b))) == 0
}

// plan is what check works out before a session is created.
type plan struct {
	harness      string
	headless     bool
	mode         string
	argv         []string
	permsApplied bool
}

// Check reports whether Run would refuse these options before creating a
// session. A service calls it so a bad request fails at once, not later in
// the session's record.
func Check(o Options) error {
	_, err := check(o)
	return err
}

func check(o Options) (p plan, err error) {
	m := o.Manifest
	if m == nil {
		return p, errors.New("no manifest")
	}
	if err := checkLabels(o.Labels); err != nil {
		return p, err
	}
	p.harness = o.Harness
	if p.harness == "" {
		p.harness = m.Agent.Harnesses[0]
	}
	if !slices.Contains(m.Agent.Harnesses, p.harness) {
		return p, fmt.Errorf("harness %q is not allowed by the manifest (allowed: %v)", p.harness, m.Agent.Harnesses)
	}
	if _, none := o.Sandbox.(sandbox.None); m.Workspace.Image == "" && !none && p.harness != TalkHarness {
		return p, fmt.Errorf("harness %q has no image of ours: set workspace.image to one that has it", p.harness)
	}
	p.headless = o.Prompt != ""
	p.mode = ModeInteractive
	if p.headless {
		p.mode = ModeHeadless
	}
	if m.IsWarm() && !p.headless {
		// A turn gives the harness a prompt: a person at a terminal has
		// no turns (RFC 0032).
		return p, errors.New("warm: only a headless session can be warm")
	}
	if m.Sharing.Join && o.Share != nil {
		if p.headless {
			return p, errors.New("sharing.join: a shared session takes no prompt: its participant types")
		}
		if _, none := o.Sandbox.(sandbox.None); none || p.harness == TalkHarness {
			return p, errors.New("sharing.join needs a sandbox: a participant must not be given the owner's own machine")
		}
	}
	format := o.OutputFormat
	if format == "" {
		format = FormatText
	}
	if !validFormat(format) {
		return p, fmt.Errorf("output format %q: want %s, %s or %s", format, FormatText, FormatJSON, FormatStreamJSON)
	}
	h, _ := harnessNamed(p.harness)
	if o.UpstreamKind == upstream.KindOpenAI && !h.openAI {
		return p, fmt.Errorf("harness %q cannot use OpenAI's models here: use an upstream that speaks Anthropic's Messages API", p.harness)
	}
	if o.UpstreamKind != upstream.KindOpenAI && h.onlyOpenAI {
		return p, fmt.Errorf("harness %q speaks only OpenAI's format: use an upstream of kind %q", p.harness, upstream.KindOpenAI)
	}
	p.argv, p.permsApplied, err = harnessCommand(p.harness, p.headless, format, m.Agent, m.Tools.Services...)
	return p, err
}

// tee writes to both, or only to f when w is nil.
func tee(w io.Writer, f io.Writer) io.Writer {
	if w == nil {
		return f
	}
	return io.MultiWriter(w, f)
}

func prepareWorkspace(ctx context.Context, w manifest.Workspace, dst string, log io.Writer) error {
	if w.Repository == "" {
		return os.MkdirAll(dst, 0o755)
	}
	logf(log, "cloning %s", w.Repository)
	if err := git(ctx, log, "clone", "--quiet", "--", w.Repository, dst); err != nil {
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

// SessionTokenEnv holds the session token as ANTHROPIC_API_KEY does.
const SessionTokenEnv = "AW_SESSION_TOKEN"

// sessionEnv is the harness's environment: its session token in place of a
// model key, and the harness settings from the manifest. kind is the
// upstream's.
func sessionEnv(token, gatewayURL, harness, kind string, a manifest.Agent, tools []manifest.ToolService) map[string]string {
	env := harnessEnv(harness, kind, a, tools...)
	if env == nil {
		env = map[string]string{}
	}
	// Last, so nothing can replace them.
	env["ANTHROPIC_BASE_URL"] = gatewayURL
	env["ANTHROPIC_API_KEY"] = token
	// The token again, for a harness that will not read the name above
	// into its own settings.
	env[SessionTokenEnv] = token
	return env
}

// NewID returns a new session's ID. Its 16 characters are 80 random bits, so
// no two are the same, also across the many machines of a fleet (RFC 0035).
// The commands take its first few.
func NewID() string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford base32
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// edgeSecretFor returns the secret the gateway must demand. A sandbox that
// enforces egress sends everything through an edge holding the secret. One
// that does not has no edge, so the gateway cannot require it.
func edgeSecretFor(inst sandbox.Instance, secret string) string {
	if inst.Enforced().NetworkEgressDeny {
		return secret
	}
	return ""
}

func newSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "aw-edge-" + hex.EncodeToString(b)
}

// NewToken returns a random session token for the harness.
func NewToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "aw-sess-" + hex.EncodeToString(b)
}

func logf(w io.Writer, format string, a ...any) {
	if w != nil {
		fmt.Fprintf(w, "aw: "+format+"\n", a...)
	}
}

// toolServices turns the manifest's tool services into the gateway's.
// Validation has already checked the URLs.
func toolServices(in []manifest.ToolService) []gateway.ToolService {
	out := make([]gateway.ToolService, 0, len(in))
	for _, t := range in {
		u, _ := url.Parse(t.URL)
		out = append(out, gateway.ToolService{Name: t.Name, URL: u, Token: t.Token, Tools: t.Tools})
	}
	return out
}

// longest is the most time a session may need its sandbox for: a turn may
// begin at the end of a warm session's life, and a shared session waits for
// its participant first.
func longest(m *manifest.Manifest, joinBy time.Time) time.Duration {
	d := m.Duration.Duration
	if m.IsWarm() {
		d += m.WarmLife()
	}
	if m.Sharing.Join {
		if joinBy.IsZero() {
			d += JoinWait
		} else {
			d += max(0, time.Until(joinBy))
		}
	}
	return d
}
