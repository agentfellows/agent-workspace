// Package session drives the lifecycle of one session: prepare its workspace
// and inputs, start the gateway, provision the sandbox, run the harness
// (attached to a terminal, or headless with a prompt), and tear everything
// down on exit or expiry. A warm session's later turns run here too.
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/relay"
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
	writer, err := store.Session(id)
	if err != nil {
		return res, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	led := &recorder{Writer: writer, stop: stop}
	// The recorder keeps the error and stops the session, so no caller of
	// emit has to check one.
	emit := func(typ string, data any) { _, _ = led.Append(source, typ, data) }
	var share *relay.Relay // nil unless the session is shared
	endShare := func(o Outcome) {
		if share != nil {
			share.End(string(o))
		}
	}
	defer endShare(OutcomeError) // for a return that did not say
	fail := func(err error) (Result, error) {
		if rerr := led.Err(); rerr != nil {
			err = rerr // why the session stopped, not the cancelled step it stopped in
		}
		if errors.Is(context.Cause(ctx), ErrRevoked) { // revoked while being set up
			res.Outcome = OutcomeRevoked
			endShare(OutcomeRevoked)
			emit(ledger.SessionRevoked, map[string]string{"by": "owner"})
			emit(ledger.SessionEnded, Ended{Outcome: OutcomeRevoked})
			return res, nil
		}
		endShare(OutcomeError)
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
	if err := led.Err(); err != nil {
		return fail(err)
	}
	logf(o.Log, "session %s created  (watch: aw watch %s)", id, id)
	if m.Sharing.Join {
		if o.Share == nil {
			logf(o.Log, "sharing.join is for sessions of aw serve: this one is not shared")
		} else {
			share = relay.New(relay.Config{SessionID: id, Name: m.Name,
				Emit:  func(typ string, data any) { _, _ = led.Append("relay", typ, data) },
				Paste: !off(m.Sharing.Paste), ShowObservers: !off(m.Sharing.ShowObservers)})
			o.Share(share)
		}
	}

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
	// A warm session has both folders from the start, empty if it must be,
	// so the sandbox mounts them and a later turn can be given files
	// (RFC 0032).
	inputsDir := ""
	if len(m.Inputs.Files) > 0 || m.IsWarm() {
		inputsDir = InputsDir(o.Home, id)
		defer func() {
			if !o.Keep {
				_ = removeReadOnlyTree(inputsDir)
			}
		}()
		if len(m.Inputs.Files) == 0 {
			if err := os.MkdirAll(inputsDir, 0o755); err != nil {
				return fail(err)
			}
		} else {
			if err := fetchInputsRecorded(ctx, m.Inputs, inputsDir, emit); err != nil {
				return fail(err)
			}
		}
	}

	// The session's skills (RFC 0023), fetched the same way and at the
	// same moment as its inputs, and removed with them.
	skillsDir := ""
	if len(m.Skills.Files) > 0 || m.IsWarm() {
		skillsDir = SkillsDir(o.Home, id)
		defer func() {
			if !o.Keep {
				_ = removeReadOnlyTree(skillsDir)
			}
		}()
		if len(m.Skills.Files) == 0 {
			if err := os.MkdirAll(skillsDir, 0o755); err != nil {
				return fail(err)
			}
		} else {
			if err := fetchSkillsRecorded(ctx, m.Skills, skillsDir, emit); err != nil {
				return fail(err)
			}
		}
	}

	// Claude Code's managed settings, so its shell's commands are checked
	// by a tool service (RFC 0027), removed with the session.
	commandsDir := ""
	if m.Agent.Commands.Check != "" && harness == "claude-code" {
		commandsDir = CommandsDir(o.Home, id)
		defer func() {
			if !o.Keep {
				_ = removeReadOnlyTree(commandsDir)
			}
		}()
		if err := writeCommandSettings(m.Agent.Commands, commandsDir); err != nil {
			return fail(fmt.Errorf("writing the settings that check commands: %w", err))
		}
	}

	gatewayAddr := o.GatewayAddr
	if harness != TalkHarness {
		gatewayAddr = sandbox.ListenAddr(ctx, o.Sandbox, gatewayAddr)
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
			SessionID:   id,
			Image:       m.Workspace.Image,
			Workspace:   ws,
			InputsDir:   inputsDir,
			SkillsDir:   skillsDir,
			CommandsDir: commandsDir,
			GatewayAddr: ln.Addr().String(),
			Network:     sandbox.Network{Egress: m.Network.Egress, Allow: m.Network.Allow},
			EdgeSecret:  edgeSecret,
			Longest:     longest(m, o.JoinBy),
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
	var behind error // the workspace's last changes did not come back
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
				if errors.Is(rerr, sandbox.ErrWorkspaceBehind) {
					behind = rerr
				}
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
	if share != nil {
		// A participant is given a shell's worth of power over wherever the
		// agent runs. That must never be the owner's own machine.
		if !inst.Enforced().FilesystemIsolation {
			return fail(fmt.Errorf("sharing.join needs a sandbox that isolates the filesystem; %q does not", o.Sandbox.Name()))
		}
		if err := checkShim(ctx, inst); err != nil {
			return fail(err)
		}
	}
	reportUnenforced(m, harness, inst.Enforced(), permsApplied, emit, o.Log)

	// What the harness is given, and the setup commands with it. The sandbox
	// itself knows nothing of models (ADR 0010).
	env := sessionEnv(token, inst.GatewayURL(), harness, m.Agent, m.Tools.Services)
	for _, c := range m.Workspace.Setup {
		logf(o.Log, "setup: %s", c)
		if err := inst.Run(ctx, c, env, o.Log); err != nil {
			return fail(fmt.Errorf("setup %q: %w", c, err))
		}
	}
	if !headless && harness == "claude-code" && inst.Enforced().FilesystemIsolation {
		if err := inst.Run(ctx, claudeFirstRun, env, o.Log); err != nil {
			return fail(fmt.Errorf("answering Claude Code's first-run questions: %w", err))
		}
	}
	emit(ledger.SandboxReady, map[string]string{"gateway_url": inst.GatewayURL()})

	// The gateway listens for the whole session. Each turn has its own, with
	// its budget, deadline and tool tokens (RFC 0032); this handler hands
	// every request to the current one.
	var current atomic.Pointer[gateway.Gateway]
	newGateway := func(tm *manifest.Manifest, expiresAt time.Time) *gateway.Gateway {
		gw := gateway.New(gateway.Config{
			Upstream:      o.Upstream,
			UpstreamKey:   o.UpstreamKey,
			SessionToken:  token,
			TokenBudget:   tm.Budget.Tokens,
			CostBudget:    tm.Budget.CostUSD,
			ExpiresAt:     expiresAt,
			Ledger:        led,
			Prices:        o.Prices,
			EdgeSecret:    edgeSecretFor(inst, edgeSecret),
			AllowedModels: m.Agent.AllowedModels(),
			SessionID:     id,
			ToolServices:  toolServices(tm.Tools.Services),
			Effort:        m.Agent.Effort,
		})
		current.Store(gw)
		return gw
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current.Load().ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}

	warm := m.IsWarm()
	var (
		sessionTotals gateway.Totals
		lifeEndsAt    time.Time
		served        bool
	)
	// finish records the session's end. A warm session still has its
	// sandbox and gateway, which a session that is not warm has removed by
	// the time it ends.
	finish := func(ended Ended, err error) (Result, error) {
		if warm {
			removeSandbox()
			sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = srv.Shutdown(sctx)
			scancel()
		}
		if rerr := led.Err(); rerr != nil {
			ended.Outcome, ended.Error, ended.Reason = OutcomeError, rerr.Error(), ""
		}
		res.Outcome = ended.Outcome
		endShare(ended.Outcome)
		if ended.Outcome == OutcomeRevoked {
			emit(ledger.SessionRevoked, map[string]string{"by": "owner"})
		}
		emit(ledger.SessionEnded, ended)
		// The last events may be the ones that failed: a session whose record
		// is not whole is never reported as completed.
		if rerr := led.Err(); rerr != nil {
			res.Outcome = OutcomeError
			return res, rerr
		}
		logf(o.Log, "session %s %s: %d requests, %d tokens, $%.4f", id, res.Outcome, res.Totals.Requests, res.Totals.Tokens, res.Totals.CostUSD)
		if ended.Outcome == OutcomeError && err != nil {
			return res, err
		}
		return res, nil
	}

	// A shared session is ready now, and its clock starts when its
	// participant is there (RFC 0005).
	if share != nil {
		until := o.JoinBy
		if until.IsZero() {
			until = time.Now().Add(JoinWait)
		}
		emit(ledger.SessionWaiting, Waiting{JoinBy: until})
		if err := share.Wait(ctx, until); err != nil {
			removeSandbox()
			ended := Ended{Outcome: OutcomeInterrupted}
			switch {
			case errors.Is(err, relay.ErrNobodyJoined):
				ended.Outcome = OutcomeNotJoined
			case errors.Is(context.Cause(ctx), ErrRevoked):
				ended.Outcome = OutcomeRevoked
			}
			return finish(ended, nil)
		}
	}

	turn, tm, prompt := 1, m, o.Prompt
	var next Turn // the turn that started this one, after the first
	for {
		// Where the harness reads and writes: the session's own folder for
		// the first turn, turns/<n> for later ones. A headless harness gets
		// the prompt on stdin, and its output is kept beside the ledger as
		// well as passed through.
		tdir := dir
		if turn > 1 {
			tdir = filepath.Join(dir, "turns", strconv.Itoa(turn))
			if err := os.MkdirAll(tdir, 0o700); err != nil {
				return fail(err)
			}
		}
		stdio := o.Stdio
		started := HarnessStarted{Harness: harness, Mode: mode, Argv: argv, Permissions: perms.Mode}
		var files []*os.File
		if headless {
			if err := os.WriteFile(filepath.Join(tdir, PromptFile), []byte(prompt), 0o600); err != nil {
				return fail(err)
			}
			outF, err := os.OpenFile(filepath.Join(tdir, OutputFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return fail(err)
			}
			errF, err := os.OpenFile(filepath.Join(tdir, ErrorFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				outF.Close()
				return fail(err)
			}
			files = []*os.File{outF, errF}
			stdio = sandbox.Stdio{In: strings.NewReader(prompt), Out: tee(o.Stdio.Out, outF), Err: tee(o.Stdio.Err, errF)}
			sum := sha256.Sum256([]byte(prompt))
			started.PromptBytes, started.PromptSHA256, started.Output = len(prompt), hex.EncodeToString(sum[:]), OutputFile
		}

		// The clock starts when the harness does.
		expiresAt := time.Now().Add(tm.Duration.Duration)
		gw := newGateway(tm, expiresAt)
		if !served {
			go srv.Serve(ln)
			defer srv.Close()
			served = true
		}
		if turn == 1 {
			emit(ledger.SessionStarted, Started{ExpiresAt: expiresAt})
			lifeEndsAt = time.Now().Add(m.WarmLife())
		} else {
			emit(ledger.TurnStarted, TurnStarted{Turn: turn, PromptBytes: started.PromptBytes, PromptSHA256: started.PromptSHA256,
				ExpiresAt: expiresAt, Budget: tm.Budget, IdempotencyKey: next.IdempotencyKey, Fingerprint: next.Fingerprint})
			err := giveTurnFiles(ctx, tm, inputsDir, skillsDir, emit)
			if err == nil {
				err = inst.Refresh(ctx)
			}
			if err != nil {
				for _, f := range files {
					f.Close()
				}
				emit(ledger.TurnEnded, TurnEnded{Turn: turn, Outcome: OutcomeError, Error: err.Error()})
				return finish(Ended{Totals: sessionTotals, Outcome: OutcomeError, Error: err.Error()}, err)
			}
		}

		hctx, cancel := context.WithDeadline(ctx, expiresAt)
		go func() {
			<-hctx.Done()
			if errors.Is(hctx.Err(), context.DeadlineExceeded) {
				emit(ledger.SessionExpired, nil)
				_ = inst.Remove(context.Background()) // kills the harness inside the sandbox
			}
		}()

		emit(ledger.HarnessStarted, started)
		var code int
		var execErr error
		if share == nil {
			code, execErr = inst.Exec(hctx, argv, env, stdio)
		} else {
			recordTo := filepath.Join(dir, RecordingFile)
			if off(m.Observers.Record) {
				recordTo = ""
			}
			code, execErr = -1, share.Start(recordTo, func() relay.Status {
				t := gw.Totals()
				return relay.Status{ExpiresAt: expiresAt, Tokens: t.Tokens, TokenBudget: tm.Budget.Tokens,
					CostUSD: t.CostUSD, CostBudget: tm.Budget.CostUSD}
			})
			if execErr == nil {
				code, execErr = runShared(hctx, inst, id, argv, env, share, o.Log)
			}
		}
		emit(ledger.HarnessExited, map[string]any{"code": code})
		for _, f := range files {
			f.Close()
		}

		if warm {
			// Nothing more reaches the model or a tool service, nothing the
			// turn started runs on, and what was in flight is metered.
			gw.Idle()
			if err := inst.Stop(context.Background()); err != nil {
				logf(o.Log, "stopping the turn's processes: %v", err)
				if errors.Is(err, sandbox.ErrWorkspaceBehind) {
					behind = err
				}
			}
			gw.Drain(3 * time.Second)
		} else {
			removeSandbox()
			// Let requests still in flight finish metering, so the totals in
			// session.ended agree with the budget.consumed events before it.
			sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = srv.Shutdown(sctx)
			scancel()
		}

		totals := gw.Totals()
		sessionTotals = addTotals(sessionTotals, totals)
		res.ExitCode, res.Totals = code, sessionTotals
		if rerr := led.Err(); rerr != nil {
			execErr = rerr // the harness was stopped because of it
		}
		if execErr == nil {
			// The agent may have done its work, but its owner does not have it.
			execErr = behind
		} else if behind != nil {
			execErr = fmt.Errorf("%w; %w", execErr, behind)
		}
		var outcome Outcome
		switch {
		case led.Err() != nil:
			outcome = OutcomeError
		case errors.Is(hctx.Err(), context.DeadlineExceeded):
			outcome = OutcomeExpired
		case errors.Is(context.Cause(ctx), ErrRevoked):
			outcome = OutcomeRevoked
		case ctx.Err() != nil:
			outcome = OutcomeInterrupted
		case execErr != nil:
			outcome = OutcomeError
		case gw.BudgetRejections() > 0:
			outcome = OutcomeBudgetExhausted
		case code != 0, headless && totals.Requests == 0 && emptyOutput(tdir):
			// Some harnesses exit 0 when no model answered them.
			outcome = OutcomeHarnessFailed
		default:
			outcome = OutcomeCompleted
		}
		cancel()
		ended := Ended{Totals: sessionTotals, Outcome: outcome, ExitCode: &code}
		if outcome == OutcomeError {
			ended.Error = execErr.Error()
		} else if behind != nil {
			ended.Error = behind.Error() // expired, for example, and this too
		}
		if warm {
			emit(ledger.TurnEnded, TurnEnded{Totals: totals, Turn: turn, Outcome: outcome, ExitCode: &code, Error: ended.Error})
		}

		// A turn that did not complete ends the session, so a sandbox in an
		// unknown state is never used again (RFC 0032).
		if warm && outcome == OutcomeCompleted {
			var reason string
			next, reason = waitForTurn(ctx, o.Turns, turn, m.Warm.Quiet.Duration, lifeEndsAt, emit)
			if reason == "" {
				turn, tm, prompt = turn+1, next.Manifest, next.Prompt
				continue
			}
			// Ended while idle: nothing ran, so the last turn's outcome stands
			// in its turn.ended, and the session's says why it ended.
			outcome = OutcomeIdleEnded
			if errors.Is(context.Cause(ctx), ErrRevoked) {
				outcome = OutcomeRevoked
			}
			ended = Ended{Totals: sessionTotals, Outcome: outcome, ExitCode: &code, Reason: reason}
		}
		return finish(ended, execErr)
	}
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
	p.harness = o.Harness
	if p.harness == "" {
		p.harness = m.Agent.Harnesses[0]
	}
	if !slices.Contains(m.Agent.Harnesses, p.harness) {
		return p, fmt.Errorf("harness %q is not allowed by the manifest (allowed: %v)", p.harness, m.Agent.Harnesses)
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
// model key, and the harness settings from the manifest.
func sessionEnv(token, gatewayURL, harness string, a manifest.Agent, tools []manifest.ToolService) map[string]string {
	env := harnessEnv(harness, a, tools...)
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
