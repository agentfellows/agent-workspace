package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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
func checkShim(ctx context.Context, inst sandbox.Instance) error {
	if err := inst.Run(ctx, "command -v aw-shim", nil, io.Discard); err != nil {
		return errors.New("sharing.join needs aw-shim in the sandbox image: build the images again with `make image`")
	}
	return nil
}

// runShared runs the agent on a terminal the shim holds inside the sandbox,
// and keeps the relay attached to it. It returns when the agent exits.
func runShared(ctx context.Context, inst sandbox.Instance, id string, argv []string, env map[string]string, rl *relay.Relay, log io.Writer) (int, error) {
	socket := filepath.Join("/tmp/aw-"+id, "pty.sock")
	actx, stop := context.WithCancel(ctx)
	defer stop()
	exited, detached := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(detached)
		for actx.Err() == nil {
			attach(actx, inst, socket, rl)
			// Either the agent has exited, or the attach was lost and the
			// agent runs on: join it again.
			select {
			case <-exited:
				return
			case <-actx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	code, err := inst.Exec(ctx, append([]string{"aw-shim", "run", "--socket", socket, "--"}, argv...), env, sandbox.Stdio{Out: log, Err: log})
	close(exited)
	select {
	case <-detached: // the last output has been shown and recorded
	case <-time.After(3 * time.Second):
		stop()
		<-detached
	}
	return code, err
}

// attach joins the relay to the shim once, until either goes away.
func attach(ctx context.Context, inst sandbox.Instance, socket string, rl *relay.Relay) {
	// Files, not io.Pipe: the command holds them itself, so Exec returns as
	// soon as it exits.
	inR, inW, err := os.Pipe()
	if err != nil {
		return
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = inst.Exec(ctx, []string{"aw-shim", "attach", "--socket", socket}, nil, sandbox.Stdio{In: inR, Out: outW, Err: io.Discard})
		inR.Close()
		outW.Close()
	}()
	_ = rl.Attach(shim.NewConn(outR, inW))
	inW.Close()
	outR.Close()
	<-ended
}
