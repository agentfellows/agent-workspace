// Package relay lets people use and watch the terminal of a shared session
// from a browser (RFC 0005). One participant types; any number of observers
// watch. The terminal itself is held by the shim inside the sandbox; the
// relay attaches to it, shows it to every browser, and checks who may type.
//
// It knows nothing of how a session is run: the session hands it a way to
// record events and what to show in the status line.
package relay

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/shim"
)

// Events the relay records. Their names are the ledger's (RFC 0002).
const (
	ParticipantJoined      = "participant.joined"
	ParticipantReconnected = "participant.reconnected"
	ParticipantLeft        = "participant.left"
	ObserverJoined         = "observer.joined"
	ObserverLeft           = "observer.left"
	JoinRejected           = "join.rejected"
	RecordingStarted       = "recording.started"
	RecordingStopped       = "recording.stopped"
)

// Joined is the payload of participant.joined, participant.reconnected and
// observer.joined. It names a connection, never a person (ADR 0009).
type Joined struct {
	Connection int64  `json:"connection"`
	Transport  string `json:"transport"` // websocket or ssh
}

// Left is the payload of participant.left and observer.left.
type Left struct {
	Connection int64 `json:"connection"`
	// Reason is disconnected, moved (another connection took over), slow
	// (it could not keep up) or ended.
	Reason string `json:"reason"`
}

// Rejected is the payload of join.rejected.
type Rejected struct {
	Role   Role   `json:"role"`
	Reason string `json:"reason"` // used, expired, or wrong_codes
}

// Recording is the payload of recording.started and recording.stopped.
type Recording struct {
	File   string `json:"file"`
	Format string `json:"format,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Size is a terminal's, in characters.
type Size struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func (s Size) clamp() Size {
	return Size{Cols: min(max(s.Cols, 20), 500), Rows: min(max(s.Rows, 5), 200)}
}

// Status is what the page shows beside the terminal: the gateway's numbers.
type Status struct {
	ExpiresAt   time.Time `json:"expires_at"`
	Tokens      int64     `json:"tokens"`
	TokenBudget int64     `json:"token_budget,omitempty"`
	CostUSD     float64   `json:"cost_usd"`
	CostBudget  float64   `json:"cost_budget,omitempty"`
}

// Config is what a session's relay needs.
type Config struct {
	SessionID string
	Name      string
	// Emit records an event in the session's ledger. It must not call the
	// relay back.
	Emit func(typ string, data any)
	// Paste is whether the page lets the participant paste. It only
	// discourages: the relay cannot tell pasted keys from typed ones.
	Paste bool
	// ShowObservers is whether the participant is told of observers.
	ShowObservers bool
	// KeysChanged is called when a link has been made or exchanged, before
	// anyone is given what came of it. Nil calls nothing.
	KeysChanged func()
	// Now is the clock, for tests. Nil is time.Now.
	Now func() time.Time
}

const (
	historyLimit = 4 << 20
	// queueLimit is how many messages may wait for a slow connection
	// before it is dropped. It connects again and is given the screen.
	queueLimit   = 512
	maxObservers = 100
	statusEvery  = 2 * time.Second
)

// Relay is one session's.
type Relay struct {
	cfg Config
	now func() time.Time

	joined     chan struct{} // closed when a participant first connects
	joinedOnce sync.Once

	mu         sync.Mutex
	tokens     map[hash]*token
	leases     map[hash]Role
	clients    map[*client]bool
	controller *client
	lastID     int64
	everJoined bool
	size       Size
	status     func() Status // nil until the agent starts
	phase      string        // preparing, running
	ended      bool
	outcome    string

	over    chan struct{} // closed by End
	term    *shim.Conn    // the terminal; nil while not attached to one
	filter  filter
	history history
	rec     *recording
	recFile string
	// redraw is set when the terminal has a screen this relay never saw.
	redraw bool
	// early is what the participant typed while the agent ran and its
	// terminal was not attached: at the start, and after a restart, when
	// they see the screen before that.
	early []byte
	away  bool // let go: the session goes on, with another relay
}

// New returns the relay of a session that has not started yet. People may
// connect at once, and wait.
func New(cfg Config) *Relay {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Relay{
		cfg: cfg, now: cfg.Now, joined: make(chan struct{}), over: make(chan struct{}), phase: "preparing",
		tokens: map[hash]*token{}, leases: map[hash]Role{}, clients: map[*client]bool{},
		size: Size{Cols: 120, Rows: 32}, history: history{limit: historyLimit},
	}
}

// Joined is closed when a participant has connected for the first time.
func (r *Relay) Joined() <-chan struct{} { return r.joined }

// Start says the agent is about to run. Its terminal is recorded in the
// file recordTo, unless that is empty, and status is shown beside it.
func (r *Relay) Start(recordTo string, status func() Status) error {
	r.mu.Lock()
	r.status, r.phase = status, "running"
	if recordTo != "" {
		rec, err := newRecording(recordTo, r.size)
		if err != nil {
			// The caller stops the session: a recording that cannot be made
			// is a gap in the record.
			r.mu.Unlock()
			return err
		}
		r.rec, r.recFile = rec, filepath.Base(recordTo)
	}
	r.mu.Unlock()
	if recordTo != "" {
		r.cfg.Emit(RecordingStarted, Recording{File: filepath.Base(recordTo), Format: "asciicast-v2"})
	}
	r.broadcastState()
	go r.sendStatus()
	return nil
}

// Restored is what a relay takes over from the one before it (RFC 0034).
type Restored struct {
	Keys Keys
	// Joined is whether a participant had connected, and LastConnection the
	// highest number a connection had.
	Joined         bool
	LastConnection int64
	// Running is whether the agent runs already. Recording is then the file
	// its terminal is recorded in, or empty when it is not.
	Running   bool
	Recording string
}

// Restore makes a new relay the successor of another. The screen comes from
// the end of the recording. With none, the agent is made to draw it again.
func (r *Relay) Restore(from Restored) error {
	if err := r.setKeys(from.Keys); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.everJoined, r.lastID = from.Joined, from.LastConnection
	if !from.Running {
		return nil
	}
	r.phase = "running"
	if from.Recording == "" {
		r.redraw = true
		return nil
	}
	rec, size, err := continueRecording(from.Recording, &r.history)
	if err != nil {
		return err
	}
	r.rec, r.recFile, r.size = rec, filepath.Base(from.Recording), size.clamp()
	return nil
}

// Continue is Start for a restored relay whose agent runs already.
func (r *Relay) Continue(status func() Status) {
	r.mu.Lock()
	r.status = status
	r.mu.Unlock()
	go r.sendStatus()
}

func (r *Relay) isAway() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.away
}

// LetGo closes everyone's connection without a word, so that their pages
// connect again, and ends the recording. Links and leases are the next
// relay's to know.
func (r *Relay) LetGo() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return
	}
	r.ended, r.away = true, true
	for c := range r.clients {
		c.bye(letGo)
	}
	r.clients, r.controller, r.term = map[*client]bool{}, nil, nil
	if r.rec != nil {
		_ = r.rec.close()
		r.rec = nil
	}
	close(r.over)
}

// Attach shows the terminal conn leads to, until conn ends. It may be
// called again with a new conn when one is lost.
func (r *Relay) Attach(conn *shim.Conn) error {
	r.mu.Lock()
	for len(r.early) > 0 { // before anything typed from now on
		p := r.early
		r.early = nil
		r.mu.Unlock()
		if _, err := conn.Write(p); err != nil {
			return err
		}
		r.mu.Lock()
	}
	r.term = conn
	size, redraw := r.size, r.redraw
	r.redraw = false
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.term = nil
		r.mu.Unlock()
	}()
	if redraw {
		// Most agents draw their whole screen when its size changes, and take
		// two changes close together for one.
		if err := conn.Resize(size.Cols, size.Rows-1); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
	}
	if err := conn.Resize(size.Cols, size.Rows); err != nil {
		return err
	}
	for {
		kind, p, err := conn.Read()
		if err != nil {
			return err
		}
		if kind == shim.Data {
			r.output(p)
		}
	}
}

func (r *Relay) output(p []byte) {
	r.mu.Lock()
	shown := r.filter.write(p)
	if len(shown) == 0 {
		r.mu.Unlock()
		return
	}
	r.history.write(shown)
	stopped := r.recordLocked(func(rec *recording) error { return rec.output(shown) })
	slow := r.sendLocked(message{binary: true, data: shown})
	r.mu.Unlock()
	r.dropped(slow, stopped)
}

// recordLocked runs f on the recording, if there is one, and ends it when f
// fails. It returns the event to record, if any.
func (r *Relay) recordLocked(f func(*recording) error) *Recording {
	if r.rec == nil {
		return nil
	}
	err := f(r.rec)
	if err == nil {
		return nil
	}
	_ = r.rec.close()
	r.rec = nil
	return &Recording{File: r.recFile, Reason: err.Error()}
}

// sendLocked queues m for everyone, and returns those too slow to take it,
// already removed.
func (r *Relay) sendLocked(m message) (slow []*client) {
	for c := range r.clients {
		if !c.queue(m) {
			slow = append(slow, c)
			r.removeLocked(c)
		}
	}
	return slow
}

func (r *Relay) removeLocked(c *client) {
	delete(r.clients, c)
	if r.controller == c {
		r.controller = nil
	}
}

func (r *Relay) dropped(slow []*client, stopped *Recording) {
	if stopped != nil {
		r.cfg.Emit(RecordingStopped, *stopped)
	}
	for _, c := range slow {
		c.bye("slow")
		r.left(c, "slow")
	}
}

func (r *Relay) left(c *client, reason string) {
	typ := ParticipantLeft
	if c.role == Observer {
		typ = ObserverLeft
	}
	r.cfg.Emit(typ, Left{Connection: c.id, Reason: reason})
	if c.role == Observer {
		r.broadcastState()
	}
}

// state is what every page is told when anything about the session changes.
type state struct {
	Type    string `json:"type"` // "state"
	Phase   string `json:"phase"`
	Outcome string `json:"outcome,omitempty"`
	// Participant is whether someone is there to type.
	Participant bool `json:"participant"`
	// Observers is how many are watching, or absent when the participant
	// is not to be told.
	Observers *int `json:"observers,omitempty"`
	Size
}

func (r *Relay) stateLocked(role Role) state {
	s := state{Type: "state", Phase: r.phase, Outcome: r.outcome, Participant: r.controller != nil, Size: r.size}
	if role == Observer || r.cfg.ShowObservers {
		n := 0
		for c := range r.clients {
			if c.role == Observer {
				n++
			}
		}
		s.Observers = &n
	}
	return s
}

func (r *Relay) broadcastState() {
	r.mu.Lock()
	var slow []*client
	for c := range r.clients {
		if !c.queue(jsonMessage(r.stateLocked(c.role))) {
			slow = append(slow, c)
			r.removeLocked(c)
		}
	}
	r.mu.Unlock()
	for _, c := range slow {
		c.bye("slow")
		// Not left(): it would come back here. The next change tells the rest.
		typ := ParticipantLeft
		if c.role == Observer {
			typ = ObserverLeft
		}
		r.cfg.Emit(typ, Left{Connection: c.id, Reason: "slow"})
	}
}

type statusMessage struct {
	Type string `json:"type"` // "status"
	Status
	// Remaining is in seconds: the page's own clock may be wrong.
	Remaining int64 `json:"remaining_s"`
}

func (r *Relay) statusNow() (message, bool) {
	r.mu.Lock()
	f := r.status
	r.mu.Unlock()
	if f == nil {
		return message{}, false
	}
	s := f()
	left := max(int64(s.ExpiresAt.Sub(r.now()).Seconds()), 0)
	return jsonMessage(statusMessage{Type: "status", Status: s, Remaining: left}), true
}

func (r *Relay) sendStatus() {
	tick := time.NewTicker(statusEvery)
	defer tick.Stop()
	for {
		if m, ok := r.statusNow(); ok {
			r.mu.Lock()
			slow := r.sendLocked(m)
			r.mu.Unlock()
			r.dropped(slow, nil)
		}
		select {
		case <-r.over:
			return
		case <-tick.C:
		}
	}
}

var errFull = errors.New("too many people are watching this session")

// connect adds a connection and gives it the terminal as it is now.
func (r *Relay) connect(c *client, size Size, lease string) error {
	r.mu.Lock()
	if r.ended {
		r.mu.Unlock()
		return ErrEnded
	}
	var moved *client
	again := r.everJoined
	if c.role == Participant {
		// One keyboard: the newest connection takes over from the last.
		if moved = r.controller; moved != nil {
			r.removeLocked(moved)
		}
	} else if n := len(r.clients); n > maxObservers {
		r.mu.Unlock()
		return errFull
	}
	r.lastID++
	c.id = r.lastID
	if c.role == Participant {
		r.controller, r.everJoined = c, true
	}
	r.clients[c] = true
	// Queued before the lock is released, so no output falls between what
	// is replayed and what comes next.
	c.queue(jsonMessage(welcome{Type: "welcome", Session: r.cfg.SessionID, Name: r.cfg.Name, Role: c.role, Paste: r.cfg.Paste, Lease: lease, Size: r.size}))
	c.queue(jsonMessage(map[string]string{"type": "replay"}))
	c.queue(message{binary: true, data: r.history.bytes()})
	c.queue(jsonMessage(map[string]string{"type": "live"}))
	r.mu.Unlock()

	if moved != nil {
		moved.bye("moved")
		r.left(moved, "moved")
	}
	typ := ObserverJoined
	if c.role == Participant {
		typ = ParticipantJoined
		if again {
			typ = ParticipantReconnected
		}
	}
	r.cfg.Emit(typ, Joined{Connection: c.id, Transport: c.transport})
	if c.role == Participant {
		r.resize(c, size)
		r.joinedOnce.Do(func() { close(r.joined) })
	}
	r.broadcastState()
	if m, ok := r.statusNow(); ok {
		c.queue(m)
	}
	return nil
}

// disconnect removes a connection that has gone, unless it was removed for
// another reason already.
func (r *Relay) disconnect(c *client) {
	r.mu.Lock()
	present := r.clients[c]
	if present {
		r.removeLocked(c)
	}
	r.mu.Unlock()
	if present {
		r.left(c, "disconnected")
		r.broadcastState()
	}
}

// maxEarly bounds what is held for a terminal that is not attached.
const maxEarly = 64 << 10

// input types p in the terminal, if c is the one who may. The check is here
// and not in the page: a page can be changed by whoever holds it.
func (r *Relay) input(c *client, p []byte) {
	r.mu.Lock()
	term := r.term
	if r.controller != c {
		term = nil
	} else if term == nil && r.phase == "running" && len(r.early)+len(p) <= maxEarly {
		r.early = append(r.early, p...)
	}
	r.mu.Unlock()
	if term != nil {
		_, _ = term.Write(p) // not under the lock: the agent may be slow to read
	}
}

// resize sets the terminal to the participant's size.
func (r *Relay) resize(c *client, s Size) {
	s = s.clamp()
	r.mu.Lock()
	if r.controller != c || r.size == s {
		r.mu.Unlock()
		return
	}
	r.size = s
	term := r.term
	stopped := r.recordLocked(func(rec *recording) error { return rec.resize(s) })
	r.mu.Unlock()
	if term != nil {
		_ = term.Resize(s.Cols, s.Rows) // not under the lock, as input
	}
	r.dropped(nil, stopped)
	r.broadcastState()
}

// End tells everyone how the session ended and closes their connections. No
// link or lease works afterwards. It may be called more than once.
func (r *Relay) End(outcome string) {
	r.mu.Lock()
	if r.ended {
		r.mu.Unlock()
		return
	}
	r.ended, r.phase, r.outcome = true, "ended", outcome
	all := r.clients
	for c := range all {
		c.queue(jsonMessage(r.stateLocked(c.role)))
	}
	r.clients, r.controller = map[*client]bool{}, nil
	clear(r.tokens)
	clear(r.leases)
	if r.rec != nil {
		_ = r.rec.close()
		r.rec = nil
	}
	r.term = nil
	close(r.over)
	r.mu.Unlock()
	for c := range all {
		c.bye("ended")
		typ := ParticipantLeft
		if c.role == Observer {
			typ = ObserverLeft
		}
		r.cfg.Emit(typ, Left{Connection: c.id, Reason: "ended"})
	}
}

// Wait waits for a participant until the time given.
func (r *Relay) Wait(ctx context.Context, until time.Time) error {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-r.joined:
		return nil
	case <-timer.C:
		return ErrNobodyJoined
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrNobodyJoined is Wait's answer when its time has run out.
var ErrNobodyJoined = errors.New("nobody joined the session in time")
