package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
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

// Run executes one session end to end. The error is non-nil only when the
// session could not be run; a session that ran reports how it ended in
// Result.Outcome.
//
// It has three parts: start makes everything the agent needs, watch runs the
// agent under its limits, and finish records the end.
func Run(ctx context.Context, o Options) (Result, error) {
	p, err := check(o)
	if err != nil {
		return Result{}, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	s := &running{o: o, m: o.Manifest, p: p, id: o.ID}
	if s.id == "" {
		s.id = NewID()
	}
	s.dir = Dir(o.Home, s.id)
	s.res = Result{ID: s.id, Outcome: OutcomeError, ExitCode: -1}
	defer s.cleanUp()
	if err := s.openRecord(stop); err != nil {
		return s.res, err
	}
	if err := s.start(ctx); err != nil {
		return s.fail(ctx, err)
	}
	return s.watch(ctx)
}

// running is a session while Run runs it. start fills it in, in the order of
// its fields.
type running struct {
	o   Options
	m   *manifest.Manifest
	p   plan
	id  string
	dir string // the session's own folder
	res Result
	led *recorder
	// tell sends telemetry that is not for the record; nil sends none.
	tell func(typ string, data any)

	share     *relay.Relay // nil unless the session is shared
	shimWaits bool         // checkShim's
	notes     *notebook    // nil unless the session may outlast this aw

	// The folders the sandbox is given. All but ws are empty when it is
	// given none.
	ws, inputsDir, skillsDir, commandsDir string

	ln                net.Listener // the gateway's
	token, edgeSecret string
	inst              sandbox.Instance
	removed           sync.Once
	behind            error             // the workspace's last changes did not come back
	env               map[string]string // the harness's

	// The gateway listens for the whole session. Each turn has its own, with
	// its budget, deadline and tool tokens (RFC 0032); srv hands every
	// request to the current one.
	srv     *http.Server
	current atomic.Pointer[gateway.Gateway]
	calls   atomic.Int64 // the model calls of every turn so far

	totals     gateway.Totals // of every turn so far
	lifeEndsAt time.Time      // of a warm session

	// Another aw's part in a session (RFC 0034): pickedUp is set when this
	// one took it over, rejoined when its agent ran already, until when its
	// time is up, and counted what it had used. letGo is set when this one
	// leaves it to the next.
	pickedUp, rejoined, letGo bool
	expiresAt                 time.Time
	counted                   gateway.Recounted

	cleanups []func()
}

// after registers what to do when Run returns, however it returns. As with
// defer, the last registered runs first.
func (s *running) after(f func()) { s.cleanups = append(s.cleanups, f) }

// atEnd is after for what is done only when the session has ended, and not
// when it was let go for another aw to carry on (RFC 0034).
func (s *running) atEnd(f func()) {
	s.after(func() {
		if !s.letGo {
			f()
		}
	})
}

func (s *running) cleanUp() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
}

// emit records an event. The recorder keeps the error and stops the session,
// so no caller has to check one.
func (s *running) emit(typ string, data any) { _, _ = s.led.Append(source, typ, data) }

func (s *running) endShare(o Outcome) {
	if s.share != nil {
		s.share.End(string(o))
	}
}

// openRecord opens the session's ledger. stop is called if it can no longer
// be written.
func (s *running) openRecord(stop context.CancelCauseFunc) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	lock, err := lockSession(s.dir)
	if err != nil {
		return err
	}
	s.after(func() { lock.Close() })
	store := s.o.Ledger
	if store == nil {
		st, err := OpenStore(s.o.Home)
		if err != nil {
			return err
		}
		s.after(func() { st.Close() })
		store = st
	}
	writer, err := store.Session(s.id)
	if err != nil {
		return err
	}
	s.led = &recorder{Writer: writer, stop: stop}
	s.tell = store.Telemetry(s.id)
	s.atEnd(func() { s.endShare(OutcomeError) }) // for a return that did not say
	return nil
}

// fail records the end of a session that could not be run.
func (s *running) fail(ctx context.Context, err error) (Result, error) {
	if rerr := s.led.Err(); rerr != nil {
		err = rerr // why the session stopped, not the cancelled step it stopped in
	}
	if errors.Is(context.Cause(ctx), ErrRevoked) { // revoked while being set up
		s.res.Outcome = OutcomeRevoked
		s.endShare(OutcomeRevoked)
		s.emit(ledger.SessionRevoked, map[string]string{"by": "owner"})
		s.emit(ledger.SessionEnded, Ended{Outcome: OutcomeRevoked})
		return s.res, nil
	}
	s.endShare(OutcomeError)
	s.emit(ledger.SessionEnded, Ended{Outcome: OutcomeError, Error: err.Error()})
	return s.res, err
}

// start makes everything the agent needs: its workspace and files, the
// sandbox, and the gateway's address. The agent does not run yet.
func (s *running) start(ctx context.Context) error {
	if err := s.create(); err != nil {
		return err
	}
	for _, step := range []func(context.Context) error{s.prepareWorkspace, s.prepareFiles, s.createSandbox, s.checkSandbox, s.setUp} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// create records that the session exists, and makes its relay when it is to
// be shared.
func (s *running) create() error {
	o, m := s.o, s.m
	sandboxName, sandboxRuntime := o.Sandbox.Name(), sandbox.RuntimeOf(o.Sandbox)
	if s.p.harness == TalkHarness {
		sandboxName, sandboxRuntime = "none: a talk session", ""
	}
	s.emit(ledger.SessionCreated, Created{
		Name: m.Name, Duration: m.Duration.String(), Budget: m.Budget, Harness: s.p.harness, Sandbox: sandboxName, SandboxRuntime: sandboxRuntime, Mode: s.p.mode,
		Workspace: m.Workspace.Name, Upstream: o.UpstreamName, Labels: o.Labels, App: o.App, ManifestSHA256: m.SHA256,
	})
	if err := s.led.Err(); err != nil {
		return err
	}
	logf(o.Log, "session %s created  (watch: aw watch %s)", s.id, s.id)
	if m.Sharing.Join {
		if o.Share == nil {
			logf(o.Log, "sharing.join is for sessions of aw serve: this one is not shared")
		} else {
			s.newShare()
			o.Share(s.share)
		}
	}
	return nil
}

// newShare makes the session's relay, and the note that keeps its keys.
func (s *running) newShare() {
	notes := &notebook{path: filepath.Join(s.dir, noteFile), log: s.o.Log}
	s.share = relay.New(relay.Config{SessionID: s.id, Name: s.m.Name,
		Emit:        func(typ string, data any) { _, _ = s.led.Append("relay", typ, data) },
		KeysChanged: func() { notes.update(nil) },
		Paste:       !off(s.m.Sharing.Paste), ShowObservers: !off(s.m.Sharing.ShowObservers)})
	notes.keys, s.notes = s.share.Keys, notes
}

// prepareWorkspace makes the folder the agent works in.
func (s *running) prepareWorkspace(ctx context.Context) error {
	o, m := s.o, s.m
	// A named workspace outlives the session and is held exclusively while it
	// runs. An unnamed one is a fresh directory inside the session's own.
	s.ws = filepath.Join(s.dir, "workspace")
	if name := m.Workspace.Name; name != "" {
		store := o.Workspaces
		if store == nil {
			store = workspace.Local{Root: WorkspacesDir(o.Home)}
		}
		lease, err := store.Acquire(ctx, workspace.Request{
			Name: name, App: o.App, SessionID: s.id, Repository: m.Workspace.Repository, Commit: m.Workspace.Commit,
			Init: func(d string) error { return prepareWorkspace(ctx, m.Workspace, d, o.Log) },
			Away: func(id string) bool { return hasNote(o.Home, id) },
		})
		if err != nil {
			return err
		}
		s.holdWorkspace(lease)
		info := lease.Info()
		s.emit(ledger.WorkspaceAttached, WorkspaceAttached{Name: name, Created: lease.Created(), PriorSessions: info.Sessions})
		if !lease.Created() && m.Workspace.Repository != "" && m.Workspace.Repository != info.Repository {
			logf(o.Log, "workspace %q already exists; the manifest's repository is not cloned into it again", name)
		}
	} else if err := prepareWorkspace(ctx, m.Workspace, s.ws, o.Log); err != nil {
		return err
	}
	return nil
}

// holdWorkspace has the workspace given back when the session has ended.
// Called before the sandbox exists, so that this is done after the sandbox is
// removed: a workspace is never handed back while something can still write
// to it.
func (s *running) holdWorkspace(lease workspace.Lease) {
	s.after(func() {
		if s.letGo {
			lease.LetGo()
		} else if err := lease.Release(); err == nil {
			s.emit(ledger.WorkspaceReleased, map[string]string{"name": lease.Info().Name})
		}
	})
	s.ws = lease.Dir()
}

// prepareFiles fetches what else the sandbox is given: the session's inputs,
// its skills, and the settings that have its commands checked.
func (s *running) prepareFiles(ctx context.Context) error {
	o, m := s.o, s.m
	// The session's inputs, fetched from the host before the sandbox
	// exists (RFC 0018), so a file that cannot be given stops the session
	// before the agent starts. Removed when the session ends, after the
	// sandbox: the calls given to after run last registered first.
	// A warm session has both folders from the start, empty if it must be,
	// so the sandbox mounts them and a later turn can be given files
	// (RFC 0032).
	if len(m.Inputs.Files) > 0 || m.IsWarm() {
		s.inputsDir = InputsDir(o.Home, s.id)
		s.removeAtEnd(s.inputsDir)
		if len(m.Inputs.Files) == 0 {
			if err := os.MkdirAll(s.inputsDir, 0o755); err != nil {
				return err
			}
		} else {
			if err := fetchInputsRecorded(ctx, m.Inputs, s.inputsDir, s.emit); err != nil {
				return err
			}
		}
	}

	// The session's skills (RFC 0023), fetched the same way and at the
	// same moment as its inputs, and removed with them.
	if len(m.Skills.Files) > 0 || m.IsWarm() {
		s.skillsDir = SkillsDir(o.Home, s.id)
		s.removeAtEnd(s.skillsDir)
		if len(m.Skills.Files) == 0 {
			if err := os.MkdirAll(s.skillsDir, 0o755); err != nil {
				return err
			}
		} else {
			if err := fetchSkillsRecorded(ctx, m.Skills, s.skillsDir, s.emit); err != nil {
				return err
			}
		}
	}

	// Claude Code's managed settings, so its shell's commands are checked
	// by a tool service (RFC 0027), removed with the session.
	if m.Agent.Commands.Check != "" && s.p.harness == "claude-code" {
		s.commandsDir = CommandsDir(o.Home, s.id)
		s.removeAtEnd(s.commandsDir)
		if err := writeCommandSettings(m.Agent.Commands, s.commandsDir); err != nil {
			return fmt.Errorf("writing the settings that check commands: %w", err)
		}
	}
	return nil
}

// removeAtEnd has a folder made for this session removed with it.
func (s *running) removeAtEnd(dir string) {
	s.atEnd(func() {
		if !s.o.Keep {
			_ = workspace.RemoveTree(dir)
		}
	})
}

// createSandbox opens the gateway's port and creates the sandbox, whose edge
// calls it.
func (s *running) createSandbox(ctx context.Context) error {
	o, m := s.o, s.m
	gatewayAddr := o.GatewayAddr
	if s.p.harness != TalkHarness {
		gatewayAddr = sandbox.ListenAddr(ctx, o.Sandbox, gatewayAddr)
	}
	var err error
	if s.ln, err = net.Listen("tcp", gatewayAddr); err != nil {
		return fmt.Errorf("gateway listen: %w", err)
	}
	s.after(func() { s.ln.Close() })

	s.token, s.edgeSecret = NewToken(), newSecret()
	if s.p.harness == TalkHarness {
		// No sandbox: the conversation runs here, through the gateway
		// (RFC 0019).
		s.inst = newTalk("http://"+s.ln.Addr().String(), s.token, s.edgeSecret, m.Agent.Model, m.Tools.Services)
	} else {
		s.inst, err = o.Sandbox.Create(ctx, sandbox.Spec{
			SessionID:   s.id,
			Image:       m.Workspace.Image,
			Workspace:   s.ws,
			InputsDir:   s.inputsDir,
			SkillsDir:   s.skillsDir,
			CommandsDir: s.commandsDir,
			GatewayAddr: s.ln.Addr().String(),
			Network:     sandbox.Network{Egress: m.Network.Egress, Allow: m.Network.Allow, Refuse: o.RefuseHosts},
			EdgeSecret:  s.edgeSecret,
			Longest:     longest(m, o.JoinBy),
		})
	}
	if err != nil {
		return err
	}
	s.holdSandbox()
	// The edge calls from now on: it reports what set-up commands reach, and
	// closes when nobody answers it (RFC 0034). The model is out of reach
	// until the agent runs.
	s.newGateway(m, time.Time{}).Idle()
	s.serve()
	return nil
}

func (s *running) holdSandbox() {
	s.after(func() {
		if s.letGo {
			sandbox.LetGo(s.inst)
		}
	})
}

// serve answers the edge, with whichever gateway is the current one, and has
// the sandbox removed at the end.
func (s *running) serve() {
	s.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.current.Load().ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	go s.srv.Serve(s.ln)
	s.after(func() { s.srv.Close() })
	s.atEnd(s.removeSandbox) // before the gateway closes, for the edge's last report
}

// removeSandbox removes the sandbox, once. That also lets its edge report its
// last network events, so on the normal path it is done while the gateway is
// still listening, before the session is recorded as ended. The call
// registered with after covers every early return.
func (s *running) removeSandbox() {
	s.removed.Do(func() {
		if s.o.Keep {
			logf(s.o.Log, "keeping sandbox for session %s", s.id)
			if name := s.m.Workspace.Name; name != "" {
				logf(s.o.Log, "the kept sandbox still has workspace %q mounted; remove it before another session uses that workspace", name)
			}
			return
		}
		if rerr := s.inst.Remove(context.Background()); rerr == nil {
			s.emit(ledger.SandboxRemoved, nil)
		} else {
			logf(s.o.Log, "removing the sandbox: %v", rerr)
			if errors.Is(rerr, sandbox.ErrWorkspaceBehind) {
				s.behind = rerr
			}
		}
	})
}

// checkSandbox refuses a session whose sandbox cannot hold it to what it
// needs, and records the limits nothing holds it to.
func (s *running) checkSandbox(ctx context.Context) error {
	o, m := s.o, s.m
	checked := m.Agent.Commands.Check != ""
	if checked && !s.inst.Enforced().FilesystemIsolation {
		return fmt.Errorf("agent.commands.check needs a sandbox that isolates the filesystem, to keep the check's settings out of the agent's reach; %q does not",
			o.Sandbox.Name())
	}
	if checked {
		s.emit(ledger.CommandsChecked, CommandsChecked{Service: m.Agent.Commands.Check})
	}
	if m.Agent.Permissions.Mode == manifest.PermissionsFull && !s.inst.Enforced().FilesystemIsolation {
		return fmt.Errorf("agent.permissions.mode %q needs a sandbox that isolates the filesystem; %q does not",
			manifest.PermissionsFull, o.Sandbox.Name())
	}
	if h, _ := harnessNamed(s.p.harness); h.neverAsks && !s.inst.Enforced().FilesystemIsolation {
		return fmt.Errorf("harness %q acts without asking, so it needs a sandbox that isolates the filesystem; %q does not",
			s.p.harness, o.Sandbox.Name())
	}
	if s.share != nil {
		// A participant is given a shell's worth of power over wherever the
		// agent runs. That must never be the owner's own machine.
		if !s.inst.Enforced().FilesystemIsolation {
			return fmt.Errorf("sharing.join needs a sandbox that isolates the filesystem; %q does not", o.Sandbox.Name())
		}
		var err error
		if s.shimWaits, err = checkShim(ctx, s.inst); err != nil {
			return err
		}
		if _, ok := o.Sandbox.(sandbox.Keeper); !ok || !s.shimWaits {
			s.notes = nil // no other aw could find the sandbox, or learn how the agent ended
		}
		if !s.shimWaits {
			logf(o.Log, "the sandbox image has an older aw-shim. Sharing works, but the session ends when aw serve stops. Build the images again with `make image` for sessions that last through a restart (RFC 0034)")
		}
	}
	reportUnenforced(m, s.p.harness, s.inst.Enforced(), s.p.permsApplied, s.emit, o.Log)
	return nil
}

// setUp runs the manifest's own commands in the sandbox.
func (s *running) setUp(ctx context.Context) error {
	o, m := s.o, s.m
	// What the harness is given, and the setup commands with it. The sandbox
	// itself knows nothing of models (ADR 0010).
	s.env = sessionEnv(s.token, s.inst.GatewayURL(), s.p.harness, o.UpstreamKind, m.Agent, m.Tools.Services)
	for _, c := range m.Workspace.Setup {
		logf(o.Log, "setup: %s", c)
		if err := s.inst.Run(ctx, c, s.env, o.Log); err != nil {
			return fmt.Errorf("setup %q: %w", c, err)
		}
	}
	if !s.p.headless && s.p.harness == "claude-code" && s.inst.Enforced().FilesystemIsolation {
		if err := s.inst.Run(ctx, claudeFirstRun, s.env, o.Log); err != nil {
			return fmt.Errorf("answering Claude Code's first-run questions: %w", err)
		}
	}
	s.emit(ledger.SandboxReady, map[string]string{"gateway_url": s.inst.GatewayURL()})
	return nil
}

// newGateway makes a turn's gateway, and has it take every request from now on.
func (s *running) newGateway(tm *manifest.Manifest, expiresAt time.Time) *gateway.Gateway {
	o, m := s.o, s.m
	gw := gateway.New(gateway.Config{
		Upstream:      o.Upstream,
		Kind:          o.UpstreamKind,
		UpstreamKey:   o.UpstreamKey,
		Transport:     o.UpstreamTransport,
		SessionToken:  s.token,
		TokenBudget:   tm.Budget.Tokens,
		CostBudget:    tm.Budget.CostUSD,
		ExpiresAt:     expiresAt,
		Ledger:        s.led,
		Prices:        o.Prices,
		EdgeSecret:    edgeSecretFor(s.inst, s.edgeSecret),
		AllowedModels: m.Agent.AllowedModels(),
		Models:        o.UpstreamModels,
		SessionID:     s.id,
		ToolServices:  toolServices(tm.Tools.Services),
		Effort:        m.Agent.Effort,
		Calls:         &s.calls,
		Used:          s.counted.Used,
		Refused:       s.counted.Refused,
		Telemetry:     s.tell,
	})
	s.current.Store(gw)
	return gw
}

// watch runs the agent until the session is over: once, or once for each turn
// of a warm session.
func (s *running) watch(ctx context.Context) (Result, error) {
	if s.share != nil && !s.rejoined {
		ended, joined := s.waitForParticipant(ctx)
		if s.lettingGo(ctx) {
			return s.detach()
		}
		if !joined {
			return s.finish(ended, nil)
		}
	}
	next := Turn{Manifest: s.m, Prompt: s.o.Prompt}
	for n := 1; ; n++ {
		t, err := s.prepareTurn(n, next)
		if err != nil {
			return s.fail(ctx, err)
		}
		ended, err := s.runTurn(ctx, t)
		if s.letGo {
			return s.detach()
		}
		// A turn that did not complete ends the session, so a sandbox in an
		// unknown state is never used again (RFC 0032).
		if !s.m.IsWarm() || ended.Outcome != OutcomeCompleted {
			return s.finish(ended, err)
		}
		var reason string
		next, reason = waitForTurn(ctx, s.o.Turns, n, s.m.Warm.Quiet.Duration, s.lifeEndsAt, s.emit)
		if reason != "" {
			// Ended while idle: nothing ran, so the last turn's outcome stands
			// in its turn.ended, and the session's says why it ended.
			ended = Ended{Totals: s.totals, Outcome: OutcomeIdleEnded, ExitCode: ended.ExitCode, Reason: reason}
			if errors.Is(context.Cause(ctx), ErrRevoked) {
				ended.Outcome = OutcomeRevoked
			}
			return s.finish(ended, nil)
		}
	}
}

// waitForParticipant waits for the person a shared session is for. The
// session is ready, and its clock starts when they are there (RFC 0005). When
// joined is false nobody came, and the session is to end as it says.
func (s *running) waitForParticipant(ctx context.Context) (ended Ended, joined bool) {
	until := s.o.JoinBy
	if until.IsZero() {
		until = time.Now().Add(JoinWait)
	}
	if !s.pickedUp {
		s.beginNote(until)
		s.emit(ledger.SessionWaiting, Waiting{JoinBy: until})
	}
	err := s.share.Wait(ctx, until)
	if err == nil {
		return Ended{}, true
	}
	if s.lettingGo(ctx) {
		return Ended{}, false
	}
	s.removeSandbox()
	ended.Outcome = OutcomeInterrupted
	switch {
	case errors.Is(err, relay.ErrNobodyJoined):
		ended.Outcome = OutcomeNotJoined
	case errors.Is(context.Cause(ctx), ErrRevoked):
		ended.Outcome = OutcomeRevoked
	}
	return ended, false
}

// turn is one run of the harness.
type turn struct {
	Turn
	n       int    // from 1
	dir     string // where the harness reads and writes
	stdio   sandbox.Stdio
	files   []*os.File // its output's, to close when it has exited
	started HarnessStarted
}

func (t *turn) close() {
	for _, f := range t.files {
		f.Close()
	}
}

// prepareTurn makes the files a turn's harness reads and writes: in the
// session's own folder for the first turn, in turns/<n> for later ones. A
// headless harness gets the prompt on stdin, and its output is kept beside
// the ledger as well as passed through.
func (s *running) prepareTurn(n int, next Turn) (*turn, error) {
	t := &turn{Turn: next, n: n, dir: s.dir, stdio: s.o.Stdio, started: HarnessStarted{
		Harness: s.p.harness, Mode: s.p.mode, Argv: s.p.argv, Permissions: s.m.Agent.Permissions.Mode}}
	if n > 1 {
		t.dir = filepath.Join(s.dir, "turns", strconv.Itoa(n))
		if err := os.MkdirAll(t.dir, 0o700); err != nil {
			return nil, err
		}
	}
	if !s.p.headless {
		return t, nil
	}
	if err := os.WriteFile(filepath.Join(t.dir, PromptFile), []byte(t.Prompt), 0o600); err != nil {
		return nil, err
	}
	outF, err := os.OpenFile(filepath.Join(t.dir, OutputFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	errF, err := os.OpenFile(filepath.Join(t.dir, ErrorFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		outF.Close()
		return nil, err
	}
	t.files = []*os.File{outF, errF}
	t.stdio = sandbox.Stdio{In: strings.NewReader(t.Prompt), Out: tee(s.o.Stdio.Out, outF), Err: tee(s.o.Stdio.Err, errF)}
	sum := sha256.Sum256([]byte(t.Prompt))
	t.started.PromptBytes, t.started.PromptSHA256, t.started.Output = len(t.Prompt), hex.EncodeToString(sum[:]), OutputFile
	return t, nil
}

// runTurn runs the harness once, under the turn's own time and budget, and
// says how the session would end with it. The error is why, when the outcome
// is OutcomeError.
func (s *running) runTurn(ctx context.Context, t *turn) (Ended, error) {
	// The clock starts when the harness does.
	expiresAt := time.Now().Add(t.Manifest.Duration.Duration)
	gw := s.current.Load()
	if s.rejoined {
		expiresAt = s.expiresAt // and it did not stop while aw was away
	} else {
		s.notes.update(func(n *note) { n.ExpiresAt = &expiresAt })
		gw = s.newGateway(t.Manifest, expiresAt)
	}
	if s.rejoined {
		// Its start is in the record.
	} else if t.n == 1 {
		s.emit(ledger.SessionStarted, Started{ExpiresAt: expiresAt})
		s.lifeEndsAt = time.Now().Add(s.m.WarmLife())
	} else {
		s.emit(ledger.TurnStarted, TurnStarted{Turn: t.n, PromptBytes: t.started.PromptBytes, PromptSHA256: t.started.PromptSHA256,
			ExpiresAt: expiresAt, Budget: t.Manifest.Budget, IdempotencyKey: t.IdempotencyKey, Fingerprint: t.Fingerprint})
		err := giveTurnFiles(ctx, t.Manifest, s.inputsDir, s.skillsDir, s.emit)
		if err == nil {
			err = s.inst.Refresh(ctx)
		}
		if err != nil {
			t.close()
			s.emit(ledger.TurnEnded, TurnEnded{Turn: t.n, Outcome: OutcomeError, Error: err.Error()})
			return Ended{Totals: s.totals, Outcome: OutcomeError, Error: err.Error()}, err
		}
	}

	hctx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()
	recorded := make(chan struct{}) // that the time ran out
	go func() {
		<-hctx.Done()
		if errors.Is(hctx.Err(), context.DeadlineExceeded) {
			s.emit(ledger.SessionExpired, nil)
			close(recorded)
			_ = s.inst.Remove(context.Background()) // kills the harness inside the sandbox
		}
	}()

	var before files
	if !s.rejoined {
		before = s.filesNow()
		s.emit(ledger.HarnessStarted, t.started)
	}
	code, execErr := s.runHarness(hctx, t, gw, expiresAt)
	// Decided here: time that runs out while the sandbox is being removed
	// does not make a harness that was done in time late.
	cancel()
	expired := errors.Is(hctx.Err(), context.DeadlineExceeded)
	if expired {
		<-recorded
	} else if s.lettingGo(ctx) {
		s.letGo = true // the agent runs on, or its end is there to be read
		return Ended{}, nil
	}
	s.emit(ledger.HarnessExited, map[string]any{"code": code})
	t.close()
	s.settle(gw)
	if s.behind == nil {
		s.tellFilesChanged(before)
	}

	totals := gw.Totals()
	s.totals = addTotals(s.totals, totals)
	s.res.ExitCode, s.res.Totals = code, s.totals
	if rerr := s.led.Err(); rerr != nil {
		execErr = rerr // the harness was stopped because of it
	}
	if execErr == nil {
		// The agent may have done its work, but its owner does not have it.
		execErr = s.behind
	} else if s.behind != nil {
		execErr = fmt.Errorf("%w; %w", execErr, s.behind)
	}
	var outcome Outcome
	switch {
	case s.led.Err() != nil:
		outcome = OutcomeError
	case expired:
		outcome = OutcomeExpired
	case errors.Is(context.Cause(ctx), ErrRevoked):
		outcome = OutcomeRevoked
	case ctx.Err() != nil:
		outcome = OutcomeInterrupted
	case execErr != nil:
		outcome = OutcomeError
	case gw.BudgetRejections() > 0:
		outcome = OutcomeBudgetExhausted
	case code != 0, s.p.headless && totals.Requests == 0 && emptyOutput(t.dir):
		// Some harnesses exit 0 when no model answered them.
		outcome = OutcomeHarnessFailed
	default:
		outcome = OutcomeCompleted
	}
	ended := Ended{Totals: s.totals, Outcome: outcome, ExitCode: &code}
	if outcome == OutcomeError {
		ended.Error = execErr.Error()
	} else if s.behind != nil {
		ended.Error = s.behind.Error() // expired, for example, and this too
	}
	if s.m.IsWarm() {
		s.emit(ledger.TurnEnded, TurnEnded{Totals: totals, Turn: t.n, Outcome: outcome, ExitCode: &code, Error: ended.Error})
	}
	return ended, execErr
}

// runHarness runs the harness until it exits, on the relay's terminal when
// the session is shared.
func (s *running) runHarness(ctx context.Context, t *turn, gw *gateway.Gateway, expiresAt time.Time) (int, error) {
	if s.share == nil {
		return s.inst.Exec(ctx, s.p.argv, s.env, t.stdio)
	}
	recordTo := filepath.Join(s.dir, RecordingFile)
	if off(s.m.Observers.Record) {
		recordTo = ""
	}
	budget := t.Manifest.Budget
	status := func() relay.Status {
		used := gw.Totals()
		return relay.Status{ExpiresAt: expiresAt, Tokens: used.Tokens, TokenBudget: budget.Tokens,
			CostUSD: used.CostUSD, CostBudget: budget.CostUSD}
	}
	if s.rejoined {
		s.share.Continue(status)
	} else if err := s.share.Start(recordTo, status); err != nil {
		return -1, err
	}
	sh := shared{inst: s.inst, socket: filepath.Join("/tmp/aw-"+s.id, "pty.sock"), relay: s.share, log: s.o.Log, waits: s.shimWaits}
	if s.rejoined {
		return sh.rejoin(ctx)
	}
	return sh.run(ctx, s.p.argv, s.env)
}

// settle stops what a turn left running, and waits for its last requests to
// be metered, so the totals read after it agree with the budget.consumed
// events before it. A warm session keeps its sandbox for the next turn.
func (s *running) settle(gw *gateway.Gateway) {
	if !s.m.IsWarm() {
		s.removeSandbox()
		gw.Idle()
		gw.Drain(3 * time.Second)
		s.shutGateway()
		return
	}
	// Nothing more reaches the model or a tool service.
	gw.Idle()
	if err := s.inst.Stop(context.Background()); err != nil {
		logf(s.o.Log, "stopping the turn's processes: %v", err)
		if errors.Is(err, sandbox.ErrWorkspaceBehind) {
			s.behind = err
		}
	}
	gw.Drain(3 * time.Second)
}

func (s *running) shutGateway() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
}

// finish records the session's end. A warm session still has its sandbox and
// gateway, which a session that is not warm has removed by the time it ends.
func (s *running) finish(ended Ended, err error) (Result, error) {
	if s.m.IsWarm() {
		s.removeSandbox()
		s.shutGateway()
	}
	if rerr := s.led.Err(); rerr != nil {
		ended.Outcome, ended.Error, ended.Reason = OutcomeError, rerr.Error(), ""
	}
	s.res.Outcome = ended.Outcome
	s.endShare(ended.Outcome)
	if ended.Outcome == OutcomeRevoked {
		s.emit(ledger.SessionRevoked, map[string]string{"by": "owner"})
	}
	s.emit(ledger.SessionEnded, ended)
	// The last events may be the ones that failed: a session whose record is
	// not whole is never reported as completed.
	if rerr := s.led.Err(); rerr != nil {
		s.res.Outcome = OutcomeError
		return s.res, rerr
	}
	logf(s.o.Log, "session %s %s: %d requests, %d tokens, $%.4f", s.id, s.res.Outcome, s.res.Totals.Requests, s.res.Totals.Tokens, s.res.Totals.CostUSD)
	if ended.Outcome == OutcomeError && err != nil {
		return s.res, err
	}
	return s.res, nil
}
