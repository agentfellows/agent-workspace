package session

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// edged is a sandbox with an edge that calls the gateway while the set-up
// commands run, and once more when it is removed.
type edged struct {
	sandbox.None
	t *testing.T
}

type edgedInstance struct {
	sandbox.Instance
	t    *testing.T
	spec sandbox.Spec
}

func (p edged) Create(ctx context.Context, spec sandbox.Spec) (sandbox.Instance, error) {
	inst, err := p.None.Create(ctx, spec)
	return edgedInstance{inst, p.t, spec}, err
}

func (i edgedInstance) Enforced() sandbox.Enforcement {
	return sandbox.Enforcement{NetworkEgressDeny: true}
}

func (i edgedInstance) call(path, token, body string) int {
	req, _ := http.NewRequest("POST", "http://"+i.spec.GatewayAddr+path, strings.NewReader(body))
	req.Header.Set(gateway.EdgeSecretHeader, i.spec.EdgeSecret)
	req.Header.Set("x-api-key", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		i.t.Error(err)
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (i edgedInstance) Run(_ context.Context, _ string, env map[string]string, _ io.Writer) error {
	if got := i.call(gateway.EdgeEventsPath, "", `{"allowed":[{"host":"setup.test"}]}`); got != http.StatusNoContent {
		i.t.Errorf("the edge's report during set-up: %d", got)
	}
	if got := i.call("/v1/messages", env["ANTHROPIC_API_KEY"], `{"model":"m"}`); got != http.StatusForbidden {
		i.t.Errorf("a model call before the agent runs: %d", got)
	}
	return errors.New("set-up failed")
}

func (i edgedInstance) Remove(ctx context.Context) error {
	i.call(gateway.EdgeEventsPath, "", `{"allowed":[{"host":"last.test"}]}`)
	return i.Instance.Remove(ctx)
}

// An edge that nobody answers closes the sandbox's network (RFC 0034), so the
// session answers it as long as there is a sandbox, not only while the agent
// runs: set-up may take long, and a participant longer.
func TestTheEdgeIsAnsweredWheneverThereIsASandbox(t *testing.T) {
	up, _ := url.Parse("http://127.0.0.1:1")
	home := t.TempDir()
	res, err := Run(context.Background(), Options{Manifest: mustParse(t, "version: 1\nname: e\nduration: 1m\nagent: {harnesses: [claude-code]}\nworkspace: {setup: [npm install]}\n"),
		Home: home, Sandbox: edged{t: t}, GatewayAddr: "127.0.0.1:0", Upstream: up})
	if err == nil {
		t.Fatal("the session ran though its set-up failed")
	}
	evs, err := readEvents(home, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, e := range evs {
		for _, h := range []string{"setup.test", "last.test"} {
			if strings.Contains(string(e.Data), h) {
				hosts = append(hosts, h)
			}
		}
	}
	if !slices.Equal(hosts, []string{"setup.test", "last.test"}) {
		t.Errorf("recorded %v", hosts)
	}
}
