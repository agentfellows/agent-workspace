package session

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// untilStopped is a sandbox whose harness runs until its context ends, and
// returns at that very moment.
type untilStopped struct{ sandbox.None }

type untilStoppedInstance struct{ sandbox.Instance }

func (p untilStopped) Create(ctx context.Context, spec sandbox.Spec) (sandbox.Instance, error) {
	inst, err := p.None.Create(ctx, spec)
	return untilStoppedInstance{inst}, err
}

func (untilStoppedInstance) Exec(ctx context.Context, _ []string, _ map[string]string, _ sandbox.Stdio) (int, error) {
	<-ctx.Done()
	return -1, ctx.Err()
}

// slowExpiry is a store that takes its time to write session.expired.
type slowExpiry struct{ ledger.Store }

type slowExpiryWriter struct{ ledger.Writer }

func (s slowExpiry) Session(id string) (ledger.Writer, error) {
	w, err := s.Store.Session(id)
	return slowExpiryWriter{w}, err
}

func (w slowExpiryWriter) Append(source, typ string, data any) (ledger.Event, error) {
	if typ == ledger.SessionExpired {
		time.Sleep(200 * time.Millisecond)
	}
	return w.Writer.Append(source, typ, data)
}

// The record says that the time ran out, and says it before the harness's
// exit that it caused, however long that takes to write.
func TestExpiryIsRecordedBeforeTheHarnessExits(t *testing.T) {
	up, _ := url.Parse("http://127.0.0.1:1")
	m := mustParse(t, "version: 1\nname: e\nduration: 1m\nagent: {harnesses: [claude-code]}\n")
	m.Duration.Duration = 50 * time.Millisecond // below the manifest's minimum, to keep the test short
	home := t.TempDir()
	store, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	res, err := Run(context.Background(), Options{Manifest: m, Home: home, Sandbox: untilStopped{}, GatewayAddr: "127.0.0.1:0", Upstream: up, Ledger: slowExpiry{store}})
	if err != nil || res.Outcome != OutcomeExpired {
		t.Fatalf("got %+v, %v", res, err)
	}
	evs, err := store.Events(res.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, e := range evs {
		at[e.Type] = i + 1
	}
	if at[ledger.SessionExpired] == 0 || at[ledger.SessionExpired] > at[ledger.HarnessExited] {
		t.Errorf("session.expired is event %d and harness.exited is %d", at[ledger.SessionExpired], at[ledger.HarnessExited])
	}
}
