package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Choosing a worker, and the sessions that wait for one. One server decides,
// so it does it in memory. The database has the same, for the next server.

func noRoom(no *aw.APIError) bool { return no.Code == aw.CodeFull || no.Code == aw.CodeDraining }

// choose picks a worker for a session and takes a slot on it, which is given
// back with release. "" is that none has room.
//
// passed are the workers that had no room for a session ahead of this one, and
// choose adds those that have none for this one. Room that one gets meanwhile
// is not for this session: the one ahead was told there was none.
func (s *Server) choose(ctx context.Context, app, workspace string, needs map[string]string, passed map[string]bool) (worker string, err error) {
	var home string // the worker that has the workspace's files
	if workspace != "" {
		if home, err = s.store.workspaceAt(ctx, app, workspace); err != nil {
			return "", err
		}
	}
	rows, err := s.store.workers(ctx)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	best := -1
	for _, row := range rows {
		l := s.lines[row.id]
		if home != "" && row.id != home || l != nil && !has(l.status.Labels, needs) {
			continue // not one for this session, whatever room it has
		}
		if l == nil || row.draining || l.status.Draining || time.Now().Before(l.fullUntil) {
			passed[row.id] = true
			continue
		}
		free := 1<<30 - s.used[row.id] // no limit
		if l.status.Slots > 0 {
			free = l.status.Slots - s.used[row.id]
		}
		if free <= 0 {
			passed[row.id] = true
		} else if passed[row.id] {
			continue
		}
		// The worker that has the files may have an idle session that gives
		// its place to this one (RFC 0032): it is the one to say.
		if free > best && (free > 0 || home != "") {
			worker, best = row.id, free
		}
	}
	if worker != "" {
		s.used[worker]++
	}
	return worker, nil
}

func has(labels, needs map[string]string) bool {
	for k, v := range needs {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

func (s *Server) release(worker string) {
	s.mu.Lock()
	if s.used[worker]--; s.used[worker] <= 0 {
		delete(s.used, worker)
	}
	s.mu.Unlock()
	s.moveQueue()
}

// markFull leaves a worker alone for a moment that had no room, though the
// server thought so.
func (s *Server) markFull(worker string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.lines[worker]; l != nil {
		l.fullUntil = time.Now().Add(2 * time.Second)
	}
}

// waiting counts the sessions that wait. Server.mu is held.
func (s *Server) waiting() (n int) {
	for _, t := range s.tracked {
		if t.row.state == stateQueued {
			n++
		}
	}
	return n
}

// moveQueue has the queue looked at: something has changed.
func (s *Server) moveQueue() {
	select {
	case s.wake <- struct{}{}:
	default: // it is about to be
	}
}

// placeQueued gives waiting sessions to workers as they have room, the oldest
// first, until the server stops. One that no worker can take now does not
// hold up those behind it.
func (s *Server) placeQueued() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.base.Done():
			return
		case <-s.wake:
		case <-tick.C:
		}
		s.giveUpLost()
		s.mu.Lock()
		var queue []*tracked
		for _, t := range s.tracked {
			if t.row.state == stateQueued {
				queue = append(queue, t)
			}
		}
		s.mu.Unlock()
		slices.SortFunc(queue, func(a, b *tracked) int { return a.row.createdAt.Compare(b.row.createdAt) })
		passed := map[string]bool{}
		for _, t := range queue {
			if err := s.placeOne(t, passed); err != nil {
				if s.base.Err() == nil {
					fmt.Fprintln(s.log, "aw: placing waiting sessions:", err)
				}
				break // the database is away: at the next tick
			}
		}
	}
}

func (s *Server) placeOne(t *tracked, passed map[string]bool) error {
	ctx, cancel := context.WithTimeout(s.base, 10*time.Second)
	defer cancel()
	var req aw.CreateSessionRequest
	if err := json.Unmarshal(t.row.request, &req); err != nil {
		return err
	}
	worker, err := s.choose(ctx, t.row.app, t.row.workspace, req.Needs, passed)
	if err != nil || worker == "" {
		return err
	}
	s.mu.Lock()
	gone := t.row.state != stateQueued // revoked meanwhile
	if !gone {
		t.row.worker, t.row.state = worker, statePlaced
	}
	s.mu.Unlock()
	if gone {
		s.release(worker)
		return nil
	}
	if err := s.store.place(ctx, t.row.id, worker); err != nil {
		s.mu.Lock()
		t.row.worker, t.row.state = "", stateQueued
		s.mu.Unlock()
		s.release(worker)
		return err
	}
	s.follow(t, false)
	return nil
}

// revokeQueued ends a session that waits. It returns false when it does not
// wait any more.
func (s *Server) revokeQueued(id string) bool {
	s.mu.Lock()
	t := s.tracked[id]
	waits := t != nil && t.row.state == stateQueued
	if waits {
		t.row.state = stateEnded
	}
	s.mu.Unlock()
	if !waits {
		return false
	}
	s.wg.Go(func() {
		s.finish(t.row, givenUp{outcome: aw.OutcomeRevoked})
		s.over(t)
	})
	return true
}
