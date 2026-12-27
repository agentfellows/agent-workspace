package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/shim"
)

// RecordingFile is a shared session's terminal, in the session's directory,
// as an asciicast.
const RecordingFile = "terminal.cast"

// JoinWait is how long a shared session waits for its participant when its
// owner gives no time.
const JoinWait = 24 * time.Hour

// Waiting is the payload of session.waiting: a shared session whose sandbox
// is ready, with no participant yet (RFC 0005). Its clock has not started.
type Waiting struct {
	JoinBy time.Time `json:"join_by"`
}

// checkShim says so plainly when a sandbox image was built before aw-shim.
// waits is whether its aw-shim can be asked for the agent's exit code, which
// one built before RFC 0034 cannot.
func checkShim(ctx context.Context, inst sandbox.Instance) (waits bool, err error) {
	if err := inst.Run(ctx, "command -v aw-shim", nil, io.Discard); err != nil {
		return false, errors.New("sharing.join needs aw-shim in the sandbox image: build the images again with `make image`")
	}
	return inst.Run(ctx, "aw-shim wait -h", nil, io.Discard) == nil, nil
}

// shared is an agent on a terminal the shim holds inside the sandbox.
type shared struct {
	inst   sandbox.Instance
	socket string
	relay  *relay.Relay
	log    io.Writer
	// waits is checkShim's.
	waits bool
}

// result is how a command ended.
type result struct {
	code int
	err  error
}

// run starts the agent and keeps the relay attached to it. It returns when
// the agent has ended.
//
// The command that starts the agent also returns its exit code, but only to
// the aw that ran it, and only while the two stay connected. So the shim is
// asked for the code instead, by a command any aw can run (RFC 0034).
func (s *shared) run(ctx context.Context, argv []string, env map[string]string) (int, error) {
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	started := make(chan result, 1)
	go func() {
		code, err := s.inst.Exec(rctx, append([]string{"aw-shim", "run", "--socket", s.socket, "--"}, argv...), env, sandbox.Stdio{Out: s.log, Err: s.log})
		started <- result{code, err}
	}()
	exited, detached := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(detached)
		s.keepAttached(rctx, exited)
	}()

	if !s.waits {
		r := <-started
		close(exited)
		s.lastOutput(detached, stop)
		return r.code, r.err
	}
	code, err := s.wait(rctx)
	close(exited)
	s.lastOutput(detached, stop)
	if err == nil {
		stop()
		<-started // it writes to the log
		return code, nil
	}
	// The shim could not say. The command that started it may know: it saw
	// the shim fail, or was stopped with the session.
	select {
	case r := <-started:
		return r.code, r.err
	case <-time.After(3 * time.Second):
		stop()
		<-started
		return -1, err
	}
}

// rejoin is run for an agent that another aw started.
func (s *shared) rejoin(ctx context.Context) (int, error) {
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	exited, detached := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(detached)
		s.keepAttached(rctx, exited)
	}()
	code, err := s.wait(rctx)
	close(exited)
	s.lastOutput(detached, stop)
	return code, err
}

// lastOutput waits until the agent's last output has been shown and recorded.
func (s *shared) lastOutput(detached <-chan struct{}, stop func()) {
	select {
	case <-detached:
	case <-time.After(3 * time.Second):
		stop()
		<-detached
	}
}

// wait returns the agent's exit code once it has ended. Losing the command
// that waits says nothing of the agent, so another is started.
func (s *shared) wait(ctx context.Context) (int, error) {
	for failed := 0; ; {
		var out, errOut bytes.Buffer
		began := time.Now()
		_, err := s.inst.Exec(ctx, []string{"aw-shim", "wait", "--socket", s.socket}, nil, sandbox.Stdio{Out: &out, Err: &errOut})
		if said, whole := strings.CutSuffix(out.String(), "\n"); whole {
			if said == shim.Gone {
				return -1, errors.New("the agent's terminal is gone from the sandbox, and nothing says how the agent ended")
			}
			if code, perr := strconv.Atoi(said); perr == nil {
				return code, nil
			}
		}
		if ctx.Err() != nil {
			return -1, ctx.Err()
		}
		if time.Since(began) > time.Minute {
			failed = 0
		}
		if failed++; failed == 5 {
			if err == nil {
				err = errors.New(strings.TrimSpace(errOut.String()))
			}
			return -1, fmt.Errorf("asking the sandbox how the agent ended: %w", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// keepAttached joins the relay to the agent's terminal, and again whenever
// the connection is lost, until the agent has ended and its output is here.
func (s *shared) keepAttached(ctx context.Context, exited <-chan struct{}) {
	for {
		whole := attach(ctx, s.inst, s.socket, s.relay)
		select {
		case <-exited:
			if !whole {
				attach(ctx, s.inst, s.socket, s.relay) // the shim holds the rest
			}
			return
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// attach joins the relay to the shim once, until either goes away. whole is
// whether it was the shim that ended it: then no output is missing.
func attach(ctx context.Context, inst sandbox.Instance, socket string, rl *relay.Relay) (whole bool) {
	// Files, not io.Pipe: the command holds them itself, so Exec returns as
	// soon as it exits.
	inR, inW, err := os.Pipe()
	if err != nil {
		return false
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return false
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		code, err := inst.Exec(ctx, []string{"aw-shim", "attach", "--socket", socket}, nil, sandbox.Stdio{In: inR, Out: outW, Err: io.Discard})
		whole = err == nil && code == 0
		inR.Close()
		outW.Close()
	}()
	_ = rl.Attach(shim.NewConn(outR, inW))
	inW.Close()
	outR.Close()
	<-ended
	return whole
}
