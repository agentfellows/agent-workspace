package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/edge"
	"github.com/agentfellows/agent-workspace/internal/remote"
)

// What every provider needs whose sandboxes run on another machine (RFC
// 0033). Such a provider makes the machine and closes its network; the edge,
// the files and the commands are here. No provider uses it yet but the one in
// this package's tests.

// workspaceDir is where a sandbox has the workspace.
const workspaceDir = "/workspace"

// checkpointEvery is how long after one checkpoint of the workspace the next
// is taken. It is counted from the end of the one before, so a workspace that
// is slow to copy is not copied without a pause.
const checkpointEvery = 30 * time.Second

// outsideEdge is a session's edge in aw's own process, for a sandbox that
// reaches it over a network which other sandboxes are on too.
type outsideEdge struct {
	// Model and Proxy are host:port, as the sandbox reaches them.
	Model, Proxy string
	password     string
	stop         func()
}

// startOutsideEdge starts an edge on two listeners that listen makes.
func startOutsideEdge(spec Spec, listen func() (net.Listener, error)) (*outsideEdge, error) {
	egress := spec.Network.Egress
	if egress == "" {
		egress = "deny"
	}
	policy, err := edge.NewPolicy(egress, spec.Network.Allow)
	if err != nil {
		return nil, err
	}
	model, err := listen()
	if err != nil {
		return nil, err
	}
	proxy, err := listen()
	if err != nil {
		model.Close()
		return nil, err
	}
	e := &outsideEdge{Model: model.Addr().String(), Proxy: proxy.Addr().String(), password: rand.Text()}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = edge.Serve(ctx, edge.Config{
			Gateway:       &url.URL{Scheme: "http", Host: spec.GatewayAddr},
			Secret:        spec.EdgeSecret,
			Policy:        policy,
			ProxyPassword: e.password,
		}, model, proxy)
	}()
	e.stop = func() { cancel(); <-served } // it reports its last events first
	return e, nil
}

// env points a sandbox's tools at the edge's proxy, with its password.
func (e *outsideEdge) env() map[string]string {
	env := map[string]string{}
	proxy := (&url.URL{Scheme: "http", User: url.UserPassword(edge.ProxyUser, e.password), Host: e.Proxy}).String()
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		env[k] = proxy
	}
	host, _, _ := net.SplitHostPort(e.Model)
	env["NO_PROXY"] = host + ",localhost,127.0.0.1"
	env["no_proxy"] = env["NO_PROXY"]
	return env
}

// machine is what a provider has made for one session: a running sandbox
// whose aw-shim obeys client, which has claimed it.
type machine struct {
	client   *remote.Client
	enforced Enforcement
	every    time.Duration // between checkpoints; 0 means checkpointEvery
	// end destroys the machine. It must also work when the machine is gone.
	end func(context.Context) error
}

// remoteInstance is a sandbox on another machine.
type remoteInstance struct {
	machine
	spec Spec
	edge *outsideEdge
	env  map[string]string // what every command is given

	stopCheckpoints context.CancelFunc
	checkpoints     sync.WaitGroup
	removeOnce      sync.Once
	removeErr       error

	copying sync.Mutex
	copied  time.Time // when the workspace last came back; under copying
}

// newRemote copies the session's files in and starts the checkpoints. The
// machine and the edge are its own from here on: it ends both when it fails.
func newRemote(ctx context.Context, spec Spec, e *outsideEdge, m machine) (*remoteInstance, error) {
	if m.every == 0 {
		m.every = checkpointEvery
	}
	i := &remoteInstance{machine: m, spec: spec, edge: e, env: e.env()}
	if spec.InputsDir != "" {
		i.env["AW_INPUTS"] = InputsMount
	}
	if spec.SkillsDir != "" {
		i.env["AW_SKILLS"] = SkillsMount
	}
	err := i.client.Put(ctx, spec.Workspace, workspaceDir, false)
	if err == nil {
		err = i.give(ctx, spec.CommandsDir, CommandsMount)
	}
	if err == nil {
		err = i.Refresh(ctx)
	}
	if err != nil {
		err = fmt.Errorf("copying the session's files in: %w", err)
		err = errors.Join(err, i.end(context.Background()))
		e.stop()
		return nil, err
	}
	cctx, cancel := context.WithCancel(context.Background())
	i.stopCheckpoints = cancel
	i.checkpoints.Go(func() {
		for {
			select {
			case <-cctx.Done():
				return
			case <-time.After(i.every):
				// One that fails is not the end: the next may work, and the
				// last one, in Remove, says so when it does not.
				_ = i.copyBack(cctx)
			}
		}
	})
	return i, nil
}

// give copies a folder in, for the agent to read and not to change.
func (i *remoteInstance) give(ctx context.Context, from, to string) error {
	if from == "" {
		return nil
	}
	return i.client.Put(ctx, from, to, true)
}

func (i *remoteInstance) Refresh(ctx context.Context) error {
	if err := i.give(ctx, i.spec.InputsDir, InputsMount); err != nil {
		return err
	}
	return i.give(ctx, i.spec.SkillsDir, SkillsMount)
}

// copyBack replaces the server's copy of the workspace with the sandbox's.
func (i *remoteInstance) copyBack(ctx context.Context) error {
	i.copying.Lock()
	defer i.copying.Unlock()
	if err := i.client.Get(ctx, workspaceDir, i.spec.Workspace); err != nil {
		as := "as it was before the session"
		if !i.copied.IsZero() {
			as = "as it was at " + i.copied.UTC().Format(time.RFC3339)
		}
		return fmt.Errorf("%w: it is %s: %w", ErrWorkspaceBehind, as, err)
	}
	i.copied = time.Now()
	return nil
}

func (i *remoteInstance) GatewayURL() string { return "http://" + i.edge.Model }

func (i *remoteInstance) Enforced() Enforcement { return i.enforced }

func (i *remoteInstance) Run(ctx context.Context, shellCmd string, env map[string]string, out io.Writer) error {
	code, err := i.Exec(ctx, []string{"sh", "-c", shellCmd}, env, Stdio{Out: out, Err: out})
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d", code)
	}
	return err
}

func (i *remoteInstance) Exec(ctx context.Context, argv []string, env map[string]string, stdio Stdio) (int, error) {
	if stdio.TTY {
		// aw serve never asks for one: a shared session's terminal is held
		// by aw-shim, inside.
		return -1, errors.New("a sandbox on another machine has no terminal for `aw run`; use a headless or a shared session")
	}
	all := map[string]string{}
	for _, m := range []map[string]string{i.env, env} {
		for k, v := range m {
			all[k] = v
		}
	}
	return i.client.Exec(ctx, remote.Command{Argv: argv, Env: all, Dir: workspaceDir, In: stdio.In, Out: stdio.Out, Err: stdio.Err})
}

func (i *remoteInstance) Stop(ctx context.Context) error {
	if err := i.client.Stop(ctx); err != nil {
		return err
	}
	return i.copyBack(ctx)
}

func (i *remoteInstance) Remove(ctx context.Context) error {
	i.removeOnce.Do(func() {
		i.stopCheckpoints()
		i.checkpoints.Wait()
		// The agent stops first, so that the last copy is of files at rest.
		// The copy is tried even so: a lost connection is not always a lost
		// machine.
		_ = i.client.Stop(ctx)
		err := i.copyBack(ctx)
		i.removeErr = errors.Join(err, i.end(ctx))
		i.edge.stop()
	})
	return i.removeErr
}
