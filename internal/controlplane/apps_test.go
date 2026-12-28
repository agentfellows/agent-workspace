package controlplane_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apihttp/apihttptest"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/webhook"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestApplicationsShareAService(t *testing.T) {
	f := setup(t)
	apihttptest.Applications(t, apihttptest.Service{URL: f.url, Owner: f.client, Addresses: f.srv.Addresses()})
}

func TestTheAPIIsAsDescribed(t *testing.T) {
	apihttptest.Described(t, setup(t).srv.Addresses(), "/v1/fleet/")
}

func TestTheOwnerSetsWhichUpstreams(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	if _, err := f.client.CreateApp(ctx, aw.CreateAppRequest{Name: "site", Upstreams: []string{"none"}}); err == nil {
		t.Error("an upstream that the service does not have")
	}
	a, err := f.client.CreateApp(ctx, aw.CreateAppRequest{Name: "site", Upstreams: []string{"local"}})
	if err != nil {
		t.Fatal(err)
	}
	site := aw.New(f.url, a.Key)
	ups, err := site.Upstreams(ctx)
	if err != nil || len(ups) != 1 || ups[0].Name != "local" || !ups[0].Default {
		t.Errorf("its upstreams: %+v, %v", ups, err)
	}
	st, err := site.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := site.Wait(ctx, st.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(otherKeys); n != 1 {
		t.Errorf("%d calls went to its upstream", n)
	}
	for len(otherKeys) > 0 {
		<-otherKeys
	}
	bad := -1
	if _, err := f.client.ChangeApp(ctx, "site", aw.ChangeAppRequest{Sessions: &bad}); err == nil {
		t.Error("fewer than no sessions")
	}
	n := 5
	if got, err := f.client.ChangeApp(ctx, "site", aw.ChangeAppRequest{Sessions: &n}); err != nil || got.Sessions != 5 || len(got.Upstreams) != 1 {
		t.Errorf("changed: %+v, %v", got, err)
	}
}

// A stolen database holds no key that works.
func TestNoKeyIsStored(t *testing.T) {
	f := setup(t)
	a, err := f.client.CreateApp(ctxT(t), aw.CreateAppRequest{Name: "site"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"/aw.db", "/aw.db-wal"} {
		b, err := os.ReadFile(f.home + name)
		if err != nil {
			continue
		}
		if bytes.Contains(b, []byte(a.Key[len("aw-app-"):])) {
			t.Errorf("%s has the key", name)
		}
	}
}

func TestAnApplicationIsTold(t *testing.T) {
	f := setup(t)
	sender := &webhook.Sender{Store: f.store, Log: io.Discard, Poll: 5 * time.Millisecond, Delays: slices.Repeat([]time.Duration{10 * time.Millisecond}, 1000),
		Events: func(_ context.Context, id string) ([]ledger.Event, error) { return f.store.Events(id, 0) }}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go sender.Run(ctx)
	apihttptest.Webhooks(t, apihttptest.Service{URL: f.url, Owner: f.client})
}

func TestAnApplicationSpends(t *testing.T) {
	f := setup(t)
	apihttptest.Spending(t, apihttptest.Service{URL: f.url, Owner: f.client, Addresses: f.srv.Addresses()})
}
