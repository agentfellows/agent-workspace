// Package session drives the lifecycle of one delegated session on a single
// machine (milestone 0): prepare workspace, start gateway, provision sandbox,
// run the harness (attached to a terminal, or headless with a prompt), and
// tear everything down on exit or expiry. In M1 this becomes the control plane.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"strings"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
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
	// UpstreamName is the upstream profile the session uses (RFC 0010),
	// recorded in session.created; empty for one set by --upstream.
	UpstreamName string
	Keep         bool // keep the sandbox after exit, for debugging
	Stdio        sandbox.Stdio
	Log          io.Writer // progress messages for the owner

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
}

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

// Ended is the payload of session.ended.
type Ended struct {
	gateway.Totals
	Outcome  Outcome `json:"outcome"`
	ExitCode *int    `json:"harness_exit_code,omitempty"`
	Error    string  `json:"error,omitempty"`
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

// Run executes one session end to end. The error is non-nil only when the
// session could not be run; a session that ran reports how it ended in
// Result.Outcome.
func Run(ctx context.Context, o Options) (res Result, err error) {
	p, err := check(o)
	if err != nil {
		return res, err
	}
	m, harness, headless, mode, perms := o.Manifest, p.harness, p.headless, p.mode, o.Manifest.Agent.Permissions
	argv, permsApplied := p.argv, p.permsApplied

	id := o.ID
	if id == "" {
		id = NewID()
	}
	res = Result{ID: id, Outcome: OutcomeError, ExitCode: -1}
	dir := Dir(o.Home, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, err
	}
	store := o.Ledger
	if store == nil {
		st, err := OpenStore(o.Home)
		if err != nil {
			return res, err
		}
		defer st.Close()
		store = st
	}
	led, err := store.Session(id)
	if err != nil {
		return res, err
	}
	emit := func(typ string, data any) { _, _ = led.Append(source, typ, data) }
	fail := func(err error) (Result, error) {
		if errors.Is(context.Cause(ctx), ErrRevoked) { // revoked while being set up
			res.Outcome = OutcomeRevoked
			emit(ledger.SessionRevoked, map[string]string{"by": "owner"})
			emit(ledger.SessionEnded, Ended{Outcome: OutcomeRevoked})
			return res, nil
		}
		emit(ledger.SessionEnded, Ended{Outcome: OutcomeError, Error: err.Error()})
		return res, err
	}

	sandboxName, sandboxRuntime := o.Sandbox.Name(), sandbox.RuntimeOf(o.Sandbox)
	if harness == TalkHarness {
		sandboxName, sandboxRuntime = "none: a talk session", ""
	}
	emit(ledger.SessionCreated, Created{
		Name: m.Name, Duration: m.Duration.String(), Budget: m.Budget, Harness: harness, Sandbox: sandboxName, SandboxRuntime: sandboxRuntime, Mode: mode,
		Workspace: m.Workspace.Name, Upstream: o.UpstreamName,
	})
	logf(o.Log, "session %s created  (watch: aw watch %s)", id, id)

	// A named workspace outlives the session and is held exclusively while it
	// runs. An unnamed one is a fresh directory inside the session's own.
	ws := filepath.Join(dir, "workspace")
	if name := m.Workspace.Name; name != "" {
		store := o.Workspaces
		if store == nil {
			store = workspace.Local{Root: WorkspacesDir(o.Home)}
		}
		lease, err := store.Acquire(ctx, workspace.Request{
			Name: name, SessionID: id, Repository: m.Workspace.Repository, Commit: m.Workspace.Commit,
			Init: func(d string) error { return prepareWorkspace(ctx, m.Workspace, d, o.Log) },
		})
		if err != nil {
			return fail(err)
		}
		// Registered before the sandbox exists, so it runs after the sandbox is
		// removed: the workspace is never handed back while something can
		// still write to it.
		defer func() {
			if rerr := lease.Release(); rerr == nil {
				emit(ledger.WorkspaceReleased, map[string]string{"name": name})
			}
		}()
		ws = lease.Dir()
		info := lease.Info()
		emit(ledger.WorkspaceAttached, WorkspaceAttached{Name: name, Created: lease.Created(), PriorSessions: info.Sessions})
		if !lease.Created() && m.Workspace.Repository != "" && m.Workspace.Repository != info.Repository {
			logf(o.Log, "workspace %q already exists; the manifest's repository is not cloned into it again", name)
		}
	} else if err := prepareWorkspace(ctx, m.Workspace, ws, o.Log); err != nil {
		return fail(err)
	}

	// The session's inputs, fetched from the host before the sandbox
	// exists (RFC 0018), so a file that cannot be given stops the session
	// before the agent starts. Removed when the session ends, after the
	// sandbox: the deferred calls run last registered first.
	inputsDir := ""
	if len(m.Inputs.Files) > 0 {
		inputsDir = InputsDir(o.Home, id)
		defer func() {
			if !o.Keep {
				_ = removeInputs(inputsDir)
			}
		}()
		fetched, err := fetchInputs(ctx, m.Inputs, inputsDir)
		if err != nil {
			var ie *inputError
			if errors.As(err, &ie) {
				emit(ledger.InputsFailed, InputFailed{Name: ie.name, Reason: ie.reason})
			}
			return fail(err)
		}
		emit(ledger.InputsFetched, InputsFetched{Files: fetched})
	}

	// The session's skills (RFC 0023), fetched the same way and at the
	// same moment as its inputs, and removed with them.
	skillsDir := ""
	if len(m.Skills.Files) > 0 {
		skillsDir = SkillsDir(o.Home, id)
		defer func() {
			if !o.Keep {
				_ = removeSkills(skillsDir)
			}
		}()
		fetched, err := fetchSkills(ctx, m.Skills, skillsDir)
		if err != nil {
			var ie *inputError
			if errors.As(err, &ie) {
				emit(ledger.SkillsFailed, InputFailed{Name: ie.name, Reason: ie.reason})
			}
			return fail(err)
		}
		emit(ledger.SkillsFetched, fetched)
	}

	// Claude Code's managed settings, so its shell's commands are checked
	// by a tool service (RFC 0027), removed with the session.
	commandsDir := ""
	if m.Agent.Commands.Check != "" && harness == "claude-code" {
		commandsDir = CommandsDir(o.Home, id)
		defer func() {
			if !o.Keep {
				_ = removeSkills(commandsDir)
			}
		}()
		if err := writeCommandSettings(m.Agent.Commands, commandsDir); err != nil {
			return fail(fmt.Errorf("writing the settings that check commands: %w", err))
		}
	}

	gatewayAddr := o.GatewayAddr
	if p, ok := o.Sandbox.(interface {
		GatewayAddr(context.Context, string) string
	}); ok && harness != TalkHarness {
		gatewayAddr = p.GatewayAddr(ctx, gatewayAddr)
	}
	ln, err := net.Listen("tcp", gatewayAddr)
	if err != nil {
		return fail(fmt.Errorf("gateway listen: %w", err))
	}
	defer ln.Close()

	token, edgeSecret := NewToken(), newSecret()
	var inst sandbox.Instance
	if harness == TalkHarness {
		// No sandbox: the conversation runs here, through the gateway
		// (RFC 0019).
		inst = newTalk("http://"+ln.Addr().String(), token, edgeSecret, m.Agent.Model, m.Tools.Services)
	} else {
		inst, err = o.Sandbox.Create(ctx, sandbox.Spec{
			SessionID:       id,
			Image:           m.Workspace.Image,
			HostDir:         ws,
			InputsDir:       inputsDir,
			SkillsDir:       skillsDir,
			CommandsDir:     commandsDir,
			Env:             sessionEnv(token, harness, m.Agent, m.Tools.Services),
			GatewayHostPort: ln.Addr().String(),
			Network:         sandbox.Network{Egress: m.Network.Egress, Allow: m.Network.Allow},
			EdgeSecret:      edgeSecret,
		})
	}
	if err != nil {
		return fail(err)
	}
	// Removing the sandbox also lets its edge report its last network events,
	// so on the normal path it is done while the gateway is still listening,
	// before the session is recorded as ended. The deferred call covers every
	// early return.
	var removed sync.Once
	removeSandbox := func() {
		removed.Do(func() {
			if o.Keep {
				logf(o.Log, "keeping sandbox for session %s", id)
				if name := m.Workspace.Name; name != "" {
					logf(o.Log, "the kept sandbox still has workspace %q mounted; remove it before another session uses that workspace", name)
				}
				return
			}
			if rerr := inst.Remove(context.Background()); rerr == nil {
				emit(ledger.SandboxRemoved, nil)
			} else {
				logf(o.Log, "removing the sandbox: %v", rerr)
			}
		})
	}
	defer removeSandbox()
	checked := m.Agent.Commands.Check != ""
	if checked && !inst.Enforced().FilesystemIsolation {
		return fail(fmt.Errorf("agent.commands.check needs a sandbox that isolates the filesystem, to keep the check's settings out of the agent's reach; %q does not",
			o.Sandbox.Name()))
	}
	if checked {
		emit(ledger.CommandsChecked, CommandsChecked{Service: m.Agent.Commands.Check})
	}
	if perms.Mode == manifest.PermissionsFull && !inst.Enforced().FilesystemIsolation {
		return fail(fmt.Errorf("agent.permissions.mode %q needs a sandbox that isolates the filesystem; %q does not",
			manifest.PermissionsFull, o.Sandbox.Name()))
	}
	if neverAsks[harness] && !inst.Enforced().FilesystemIsolation {
		return fail(fmt.Errorf("harness %q acts without asking, so it needs a sandbox that isolates the filesystem; %q does not",
			harness, o.Sandbox.Name()))
	}
	reportUnenforced(m, inst.Enforced(), permsApplied, emit, o.Log)

	for _, c := range m.Workspace.Setup {
		logf(o.Log, "setup: %s", c)
		if err := inst.Run(ctx, c, o.Log); err != nil {
			return fail(fmt.Errorf("setup %q: %w", c, err))
		}
	}
	emit(ledger.SandboxReady, map[string]string{"gateway_url": inst.GatewayURL()})

	// Where the harness reads and writes. A headless harness gets the prompt on
	// stdin, and its output is kept beside the ledger as well as passed through.
	stdio := o.Stdio
	started := HarnessStarted{Harness: harness, Mode: mode, Argv: argv, Permissions: perms.Mode}
	if headless {
		if err := os.WriteFile(filepath.Join(dir, PromptFile), []byte(o.Prompt), 0o600); err != nil {
			return fail(err)
		}
		outF, err := os.OpenFile(filepath.Join(dir, OutputFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return fail(err)
		}
		defer outF.Close()
		errF, err := os.OpenFile(filepath.Join(dir, ErrorFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return fail(err)
		}
		defer errF.Close()
		stdio = sandbox.Stdio{In: strings.NewReader(o.Prompt), Out: tee(o.Stdio.Out, outF), Err: tee(o.Stdio.Err, errF)}
		sum := sha256.Sum256([]byte(o.Prompt))
		started.PromptBytes, started.PromptSHA256, started.Output = len(o.Prompt), hex.EncodeToString(sum[:]), OutputFile
	}

	// The clock starts when the harness does.
	expiresAt := time.Now().Add(m.Duration.Duration)
	gw := gateway.New(gateway.Config{
		Upstream:      o.Upstream,
		UpstreamKey:   o.UpstreamKey,
		SessionToken:  token,
		TokenBudget:   m.Budget.Tokens,
		CostBudget:    m.Budget.CostUSD,
		ExpiresAt:     expiresAt,
		Ledger:        led,
		Prices:        o.Prices,
		EdgeSecret:    edgeSecretFor(inst, edgeSecret),
		AllowedModels: m.Agent.AllowedModels(),
		SessionID:     id,
		ToolServices:  toolServices(m.Tools.Services),
		Effort:        m.Agent.Effort,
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

	emit(ledger.HarnessStarted, started)
	code, execErr := inst.Exec(hctx, argv, stdio)
	emit(ledger.HarnessExited, map[string]any{"code": code})

	removeSandbox()

	// Let requests still in flight finish metering, so the totals in
	// session.ended agree with the budget.consumed events before it.
	sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = srv.Shutdown(sctx)
	scancel()

	res.ExitCode, res.Totals = code, gw.Totals()
	switch {
	case errors.Is(hctx.Err(), context.DeadlineExceeded):
		res.Outcome = OutcomeExpired
	case errors.Is(context.Cause(ctx), ErrRevoked):
		res.Outcome = OutcomeRevoked
	case ctx.Err() != nil:
		res.Outcome = OutcomeInterrupted
	case execErr != nil:
		res.Outcome = OutcomeError
	case gw.BudgetRejections() > 0:
		res.Outcome = OutcomeBudgetExhausted
	case code != 0, headless && res.Totals.Requests == 0 && emptyOutput(dir):
		// Some harnesses exit 0 when no model answered them.
		res.Outcome = OutcomeHarnessFailed
	default:
		res.Outcome = OutcomeCompleted
	}
	if res.Outcome == OutcomeRevoked {
		emit(ledger.SessionRevoked, map[string]string{"by": "owner"})
	}
	ended := Ended{Totals: res.Totals, Outcome: res.Outcome, ExitCode: &code}
	if res.Outcome == OutcomeError {
		ended.Error = execErr.Error()
	}
	emit(ledger.SessionEnded, ended)
	logf(o.Log, "session %s %s: %d requests, %d tokens, $%.4f", id, res.Outcome, res.Totals.Requests, res.Totals.Tokens, res.Totals.CostUSD)
	if res.Outcome == OutcomeError {
		return res, execErr
	}
	return res, nil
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
	p.harness = o.Harness
	if p.harness == "" {
		p.harness = m.Agent.Harnesses[0]
	}
	if !contains(m.Agent.Harnesses, p.harness) {
		return p, fmt.Errorf("harness %q is not allowed by the manifest (allowed: %v)", p.harness, m.Agent.Harnesses)
	}
	p.headless = o.Prompt != ""
	p.mode = ModeInteractive
	if p.headless {
		p.mode = ModeHeadless
	}
	format := o.OutputFormat
	if format == "" {
		format = FormatText
	}
	if !validFormat(format) {
		return p, fmt.Errorf("output format %q: want %s, %s or %s", format, FormatText, FormatJSON, FormatStreamJSON)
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

// reportUnenforced records every manifest policy the chosen sandbox cannot
// enforce, so the gap is visible in the ledger rather than silent.
func reportUnenforced(m *manifest.Manifest, e sandbox.Enforcement, permsApplied bool, emit func(string, any), log io.Writer) {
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
	if m.Agent.Permissions.IsSet() && !permsApplied {
		gaps = append(gaps, "agent.permissions")
	}
	for _, g := range gaps {
		emit(ledger.PolicyUnenforced, map[string]string{"policy": g})
	}
	if len(gaps) > 0 {
		logf(log, "warning: not enforced by this sandbox in M0: %v", gaps)
	}
}

// SessionTokenEnv holds the session token as ANTHROPIC_API_KEY does.
const SessionTokenEnv = "AW_SESSION_TOKEN"

// sessionEnv is the harness's environment: its session token in place of a
// model key, and the harness settings from the manifest.
func sessionEnv(token, harness string, a manifest.Agent, tools []manifest.ToolService) map[string]string {
	env := harnessEnv(harness, a, tools...)
	if env == nil {
		env = map[string]string{}
	}
	// Last, so nothing can replace them. The second name is for a
	// harness that will not read the first into its own settings.
	env["ANTHROPIC_API_KEY"] = token
	env[SessionTokenEnv] = token
	return env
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

// toolServices turns the manifest's tool services into the gateway's.
// Validation has already checked the URLs.
func toolServices(in []manifest.ToolService) []gateway.ToolService {
	out := make([]gateway.ToolService, 0, len(in))
	for _, t := range in {
		u, _ := url.Parse(t.URL)
		out = append(out, gateway.ToolService{Name: t.Name, URL: u, Token: t.Token})
	}
	return out
}
