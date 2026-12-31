package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
)

// atOnce is how many sessions are picked up, or ended, at the same time.
const atOnce = 8

// endWait bounds the end of one session that is not carried on.
const endWait = time.Minute

// PickUp carries on the sessions that an earlier service left, and ends those
// it cannot (RFC 0034). Call it before any request is served: a new session
// must not be given a port that an old one's sandbox calls.
func (s *Server) PickUp() error {
	if s.cfg.Apps != nil {
		gone, err := s.cfg.Apps.RemovedApps(s.base)
		if err != nil {
			return err
		}
		s.mu.Lock()
		for _, app := range gone {
			s.gone[app] = true
		}
		s.mu.Unlock()
	}
	_, err := s.eachLeft(func(l *session.Left) {
		if err := s.pickUp(l); err != nil {
			s.endLeft(l, err)
		}
	})
	return err
}

// EndLeft ends the sessions that an earlier service left. held is how many
// are not ended, because another aw runs them, and failed how many could not
// be.
func (s *Server) EndLeft() (ended, held, failed int, err error) {
	var mu sync.Mutex
	held, err = s.eachLeft(func(l *session.Left) {
		ok := s.endLeft(l, nil)
		mu.Lock()
		defer mu.Unlock()
		if ok {
			ended++
		} else {
			failed++
		}
	})
	return ended, held, failed, err
}

func (s *Server) eachLeft(do func(*session.Left)) (held int, err error) {
	// What was found before an error is dealt with all the same.
	left, held, err := session.FindLeft(s.cfg.Home, s.cfg.Store)
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for _, l := range left {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			do(l)
		}()
	}
	wg.Wait()
	return held, err
}

func (s *Server) leftOptions(log io.Writer) session.Options {
	return session.Options{Home: s.cfg.Home, Sandbox: s.cfg.Sandbox, GatewayAddr: s.cfg.GatewayAddr, Prices: s.cfg.Prices,
		Workspaces: s.cfg.Workspaces, Ledger: s.cfg.Store, Log: log, Stdio: sandbox.Stdio{Out: io.Discard, Err: io.Discard}}
}

func (s *Server) pickUp(l *session.Left) error {
	if l.Unusable != nil {
		return l.Unusable
	}
	s.mu.Lock()
	gone := s.gone[l.App]
	s.mu.Unlock()
	if gone {
		return errors.New("its application was removed")
	}
	up, err := s.cfg.Upstreams.Get(l.Upstream)
	if err != nil {
		return fmt.Errorf("the model service it used: %w", err)
	}
	logFile, err := openLog(session.Dir(s.cfg.Home, l.ID))
	if err != nil {
		return err
	}
	opts := s.leftOptions(logFile)
	opts.Upstream, opts.UpstreamKey, opts.UpstreamTransport = up.URL, up.Key, up.For(l.ID)
	opts.UpstreamModels, opts.UpstreamKind = up.Models, up.Kind // PickUp knows one that is empty
	opts.App = l.App
	share := newShared()
	opts.Share = share.set
	ctx, cancel := context.WithCancelCause(s.base)
	p, err := session.PickUp(ctx, opts, l)
	if err != nil {
		cancel(nil)
		logFile.Close()
		return err
	}
	fmt.Fprintf(s.cfg.Log, "session %s: picked up (%s)\n", l.ID, l.Name)
	s.launch(l.ID, &run{cancel: cancel, done: make(chan struct{}), name: l.Name, app: l.App, created: time.Now().UTC(),
		manifest: l.Manifest, mode: session.ModeInteractive, share: share}, logFile, p.Run)
	return nil
}

func (s *Server) endLeft(l *session.Left, why error) bool {
	ctx, cancel := context.WithTimeout(context.Background(), endWait)
	defer cancel()
	outcome, err := l.End(ctx, s.leftOptions(s.cfg.Log), why)
	switch {
	case err != nil:
		fmt.Fprintf(s.cfg.Log, "session %s: left by an earlier aw, and not ended: %v\n", l.ID, err)
		return false
	case why != nil:
		fmt.Fprintf(s.cfg.Log, "session %s: %s: %v\n", l.ID, outcome, why)
	default:
		fmt.Fprintf(s.cfg.Log, "session %s: %s\n", l.ID, outcome)
	}
	return true
}
