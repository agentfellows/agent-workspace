package controlplane_test

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/controlplane"
	"github.com/agentfellows/agent-workspace/internal/session"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestARepeatedKeyReturnsTheSameSession(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	req := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: "job-4711/attempt-1"}

	first, err := f.client.CreateSession(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed {
		t.Fatal("the first request was reported as a replay")
	}
	again, err := f.client.CreateSession(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || !again.Replayed {
		t.Fatalf("a repeat while running: %+v", again)
	}

	if _, err := f.client.Wait(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	ended, err := f.client.CreateSession(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if ended.ID != first.ID || !ended.Replayed || ended.Outcome != aw.OutcomeCompleted {
		t.Fatalf("a repeat after the session ended should return it, ended: %+v", ended)
	}
	list, err := f.client.Sessions(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("three requests with one key made %d sessions (err %v)", len(list), err)
	}
}

func TestAKeyReusedForADifferentRequestIsRefused(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: "k"}); err != nil {
		t.Fatal(err)
	}
	_, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "something else", IdempotencyKey: "k"})
	var apiErr *aw.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity || apiErr.Code != aw.CodeIdempotencyKeyReused {
		t.Fatalf("want 422 %s, got %v", aw.CodeIdempotencyKeyReused, err)
	}
}

func TestConcurrentRequestsWithOneKeyStartOneSession(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	req := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: "burst"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids := map[string]int{}
	fresh := 0
	for range 8 {
		wg.Go(func() {
			s, err := f.client.CreateSession(ctx, req)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids[s.ID]++
			if !s.Replayed {
				fresh++
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	if len(ids) != 1 || fresh != 1 {
		t.Fatalf("8 concurrent requests: sessions %v, %d not replayed; want one session, one fresh", ids, fresh)
	}
}

func TestBadKeysAreRefused(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	bad := map[string]string{
		"too long":            strings.Repeat("k", 256),
		"a control character": "job\x01",
		"not ASCII":           "jöb",
	}
	// The SDK refuses them before sending.
	for name, key := range bad {
		if _, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: key}); err == nil {
			t.Errorf("SDK, %s: accepted", name)
		}
	}
	// The service refuses what reaches it, including an empty header.
	body := `{"manifest":"version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n","prompt":"hello"}`
	for name, key := range map[string]string{"too long": bad["too long"], "not ASCII": bad["not ASCII"], "empty": ""} {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.url+"/v1/sessions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer test-key")
		r.Header.Set("Content-Type", "application/json")
		r.Header[aw.IdempotencyKeyHeader] = []string{key}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("service, %s: status %d, want 400", name, resp.StatusCode)
		}
	}
	if list, _ := f.client.Sessions(ctx); len(list) != 0 {
		t.Fatalf("bad keys started %d sessions", len(list))
	}
}

// A key reserved by a process that stopped before starting the session: a
// repeat soon after is told to retry; one after the grace period starts the
// session under the reserved ID.
func TestAKeyWhoseSessionNeverStartedIsRecovered(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	req := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: "orphan"}
	const reserved = "reserved-session-id"
	if _, _, err := f.store.ReserveSessionKey("orphan", reserved, controlplane.Fingerprint(req)); err != nil {
		t.Fatal(err)
	}

	_, err := f.client.CreateSession(ctx, req)
	var apiErr *aw.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("right after the reservation: want 409, got %v", err)
	}

	db, err := sql.Open("sqlite", "file:"+session.StorePath(f.home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`UPDATE session_keys SET created = ? WHERE key = 'orphan'`, old); err != nil {
		t.Fatal(err)
	}

	s, err := f.client.CreateSession(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != reserved || s.Replayed {
		t.Fatalf("after the grace period: %+v; want the reserved ID, started fresh", s)
	}
	final, err := f.client.Wait(ctx, reserved)
	if err != nil || final.Outcome != aw.OutcomeCompleted {
		t.Fatalf("the recovered session: %+v, %v", final, err)
	}
}

func TestNoKeyStillCreatesASessionEachTime(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	a, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID || a.Replayed || b.Replayed {
		t.Fatalf("without a key: %s and %s", a.ID, b.ID)
	}
}

func TestLabelsComeBackAndArePartOfTheRequest(t *testing.T) {
	f := setup(t)
	ctx := ctxT(t)
	req := aw.CreateSessionRequest{Manifest: okManifest, Prompt: "hello", IdempotencyKey: "labelled", Labels: map[string]string{"run_id": "run-81"}}
	s, err := f.client.CreateSession(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if s.Labels["run_id"] != "run-81" {
		t.Errorf("the answer has %v", s.Labels)
	}
	if s, err = f.client.Wait(ctx, s.ID); err != nil || s.Labels["run_id"] != "run-81" {
		t.Errorf("the ended session has %+v, %v", s, err)
	}
	var apiErr *aw.APIError
	req.Labels = map[string]string{"run_id": "run-82"}
	if _, err := f.client.CreateSession(ctx, req); !errors.As(err, &apiErr) || apiErr.Code != aw.CodeIdempotencyKeyReused {
		t.Errorf("other labels under the same key: %v", err)
	}
	req.IdempotencyKey, req.Labels = "", map[string]string{"Run ID": "x"}
	if _, err := f.client.CreateSession(ctx, req); !errors.As(err, &apiErr) || apiErr.Code != aw.CodeInvalid {
		t.Errorf("a bad key: %v", err)
	}
}
