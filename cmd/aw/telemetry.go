package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/telemetry"
	"github.com/agentfellows/agent-workspace/internal/webhook"
)

// flushFor is how long aw waits, before it exits, for telemetry to go out.
// What is left is sent by the next aw.
const flushFor = 2 * time.Second

// publisher returns what sends st's events to the collector that the
// environment names (RFC 0007), or nil when it names none. Settings that
// cannot be used are told and turn it off: they may be meant for other
// programs, and a session does not need them.
func publisher(st *ledger.SQLite) *telemetry.Publisher {
	cfg, err := telemetry.FromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "aw: warning: no telemetry is sent:", err)
		return nil
	}
	if cfg == nil {
		return nil
	}
	p, err := telemetry.New(cfg, home(), st, version, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "aw: warning: no telemetry is sent:", err)
		return nil
	}
	st.UseOutbox(ledger.OutboxMax)
	fmt.Fprintln(os.Stderr, "aw: telemetry goes to", cfg.Where())
	if cfg.InClear() {
		fmt.Fprintln(os.Stderr, "aw: warning: telemetry is not encrypted on its way there: use https")
	}
	return p
}

// publish runs p beside the sessions. The function it returns stops it, once
// what the last sessions recorded has gone out.
func publish(p *telemetry.Publisher) (stop func()) {
	if p == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	return func() {
		cancel()
		<-done
		flush(p)
	}
}

// tellApps sends applications their webhooks beside the sessions (RFC 0036).
// The function it returns stops it, once the last sessions' have been tried.
func tellApps(s *webhook.Sender) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	return func() {
		cancel()
		<-done
		ctx, cancel := context.WithTimeout(context.Background(), flushFor)
		defer cancel()
		s.Flush(ctx)
	}
}

func flush(p *telemetry.Publisher) {
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), flushFor)
	defer cancel()
	p.Flush(ctx)
}
