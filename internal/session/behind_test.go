package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// farAway is a sandbox elsewhere, from which the last files do not come back.
type farAway struct {
	sandbox.None
	execErr error
}

type farAwayInstance struct {
	sandbox.Instance
	execErr error
}

func (p farAway) Create(ctx context.Context, spec sandbox.Spec) (sandbox.Instance, error) {
	inst, err := p.None.Create(ctx, spec)
	return farAwayInstance{inst, p.execErr}, err
}

func (i farAwayInstance) Exec(ctx context.Context, argv []string, env map[string]string, stdio sandbox.Stdio) (int, error) {
	code, err := i.Instance.Exec(ctx, argv, env, stdio)
	if i.execErr != nil {
		return -1, i.execErr
	}
	return code, err
}

func (i farAwayInstance) Remove(ctx context.Context) error {
	return errors.Join(i.Instance.Remove(ctx), fmt.Errorf("%w: it is as it was at noon", sandbox.ErrWorkspaceBehind))
}

// A session whose files did not all come back never says it completed.
func TestAWorkspaceThatIsBehindIsAnError(t *testing.T) {
	up := fakeSetup(t, fakeHeadlessHarness)
	slow := "#!/bin/sh\nexec sleep 30\n"
	for _, c := range []struct {
		name, harness, duration string
		execErr                 error
		want                    Outcome
		says                    []string
	}{
		{"finished", "", "1m", nil, OutcomeError, []string{"noon"}},
		{"lost", "", "1m", errors.New("the sandbox was lost"), OutcomeError, []string{"the sandbox was lost", "noon"}},
		{"expired", slow, "1s", nil, OutcomeExpired, []string{"noon"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := up
			if c.harness != "" {
				up = fakeSetup(t, c.harness)
			}
			m := mustParse(t, "version: 1\nname: far\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n")
			m.Duration.Duration, _ = time.ParseDuration(c.duration)
			home := t.TempDir()
			res, _ := Run(context.Background(), Options{
				Manifest: m, Home: home, Sandbox: farAway{execErr: c.execErr}, GatewayAddr: "127.0.0.1:0",
				Upstream: up, UpstreamKey: "sk-owner", Prompt: "work",
				Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard},
			})
			var ended Ended
			if err := events(t, home, res.ID)[ledger.SessionEnded].Decode(&ended); err != nil {
				t.Fatal(err)
			}
			if res.Outcome != c.want || ended.Outcome != c.want {
				t.Errorf("outcome %q, recorded %q; want %q", res.Outcome, ended.Outcome, c.want)
			}
			for _, s := range c.says {
				if !strings.Contains(ended.Error, s) {
					t.Errorf("the record says %q, without %q", ended.Error, s)
				}
			}
		})
	}
}
