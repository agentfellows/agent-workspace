package session

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

var errDiskFull = errors.New("disk full")

// failingStore cannot write events of one type, as with a disk that fills.
type failingStore struct {
	ledger.Store
	typ string
}

func (s failingStore) Session(id string) (ledger.Writer, error) {
	w, err := s.Store.Session(id)
	return failingWriter{w, s.typ}, err
}

type failingWriter struct {
	ledger.Writer
	typ string
}

func (w failingWriter) Append(source, typ string, data any) (ledger.Event, error) {
	if typ == w.typ {
		return ledger.Event{}, errDiskFull
	}
	return w.Writer.Append(source, typ, data)
}

// A session whose record cannot be written is stopped, and says why, however
// far it got.
func TestASessionStopsWhenItsRecordCannotBeWritten(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct{ typ, harness string }{
		{ledger.SessionCreated, "echo ran"},
		{ledger.HarnessStarted, "sleep 60"}, // stopped, not waited for
		{ledger.HarnessExited, "echo ran"},
		{ledger.SessionEnded, "echo ran"},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"+tc.harness+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			m, err := manifest.Parse([]byte("version: 1\nname: x\nduration: 1m\nagent: {harnesses: [claude-code]}\n"))
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			store, err := OpenStore(home)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			began := time.Now()
			res, err := Run(context.Background(), Options{
				Manifest: m, Home: home, Sandbox: sandbox.None{}, GatewayAddr: "127.0.0.1:0", Upstream: &url.URL{},
				Ledger: failingStore{store, tc.typ}, Prompt: "hi", Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard},
			})
			if !errors.Is(err, errDiskFull) || !strings.Contains(err.Error(), "record could not be written") {
				t.Errorf("error = %v, want one saying the record could not be written", err)
			}
			if res.Outcome != OutcomeError {
				t.Errorf("outcome = %q, want error", res.Outcome)
			}
			if d := time.Since(began); d > 20*time.Second {
				t.Errorf("the harness ran on for %s", d)
			}
		})
	}
}
