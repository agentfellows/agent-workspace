package sshjoin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

const (
	codeTries = 3
	codeWait  = 2 * time.Minute
	shellWait = 20 * time.Second
	// maxMessage holds the terminal's history, which the relay sends whole.
	maxMessage = 16 << 20
)

// visitor is one person's terminal.
type visitor struct {
	id   string // the session they named
	ch   ssh.Channel
	dial func(context.Context) (net.Conn, error)

	mu   sync.Mutex
	size size
	ws   *websocket.Conn // once they are in

	out screen
}

type size struct {
	Cols uint32 `json:"cols"`
	Rows uint32 `json:"rows"`
}

// serve is the whole visit. It returns what ssh exits with. gone is called
// when the person has hung up, and hangUp hangs up on them.
func (v *visitor) serve(ctx context.Context, gone, hangUp func(), asked <-chan *ssh.Request) uint32 {
	started := make(chan bool, 1) // whether there is a terminal
	go v.requests(ctx, asked, started)
	select {
	case terminal := <-started:
		if !terminal {
			v.say("This needs a terminal: run ssh from one, without a command.")
			return 1
		}
	case <-time.After(shellWait):
		return 1
	case <-ctx.Done():
		return 1
	}
	ws, err := v.join(ctx, hangUp)
	if err != nil {
		v.say(err.Error())
		return 1
	}
	defer ws.CloseNow()
	v.mu.Lock()
	v.ws = ws
	now := v.size
	v.mu.Unlock()
	v.resize(ctx, now) // it may have changed since the first message
	v.out.w = v.ch
	go v.typing(ctx, ws, gone)
	return v.watch(ctx, ws)
}

// requests answers what ssh asks of a terminal: its size, and to begin.
func (v *visitor) requests(ctx context.Context, asked <-chan *ssh.Request, started chan<- bool) {
	terminal, begun := false, false
	for r := range asked {
		ok := false
		switch r.Type {
		case "pty-req":
			var p struct {
				Term               string
				Cols, Rows, Wd, Ht uint32
				Modes              string
			}
			if ok = !begun && ssh.Unmarshal(r.Payload, &p) == nil; ok {
				terminal = true
				v.resize(ctx, size{p.Cols, p.Rows})
			}
		case "window-change":
			var p windowChange
			if ok = ssh.Unmarshal(r.Payload, &p) == nil; ok {
				v.resize(ctx, size{p.Cols, p.Rows})
			}
		case "shell":
			if ok = !begun; ok {
				begun = true
				started <- terminal
			}
		}
		if r.WantReply {
			_ = r.Reply(ok, nil)
		}
	}
}

type windowChange struct{ Cols, Rows, Wd, Ht uint32 }

func (v *visitor) resize(ctx context.Context, s size) {
	s.Cols, s.Rows = min(s.Cols, 1000), min(s.Rows, 1000)
	if s.Cols == 0 || s.Rows == 0 {
		return
	}
	v.mu.Lock()
	v.size = s
	ws := v.ws
	v.mu.Unlock()
	if ws != nil {
		b, _ := json.Marshal(s)
		_ = ws.Write(ctx, websocket.MessageText, b)
	}
}

// errNotKnown is a visitor the relay does not know, or a code it does not.
var errNotKnown = errors.New("not known")

// join attaches to the session: with their key if it has been here before,
// else with a code.
func (v *visitor) join(ctx context.Context, hangUp func()) (*websocket.Conn, error) {
	ws, err := v.attach(ctx, "")
	if !errors.Is(err, errNotKnown) {
		return ws, err
	}
	late := time.AfterFunc(codeWait, hangUp)
	defer late.Stop()
	for range codeTries {
		_, _ = io.WriteString(v.ch, "Code: ")
		code, err := readLine(v.ch)
		if err != nil {
			return nil, errors.New("No code was given.")
		}
		if strings.TrimSpace(code) == "" {
			continue
		}
		ws, err := v.attach(ctx, code)
		if !errors.Is(err, errNotKnown) {
			return ws, err
		}
		_, _ = io.WriteString(v.ch, "That code is not valid for this session.\r\n")
	}
	return nil, errors.New("Ask whoever invited you for a new code.")
}

// readLine reads what is typed until Enter, and shows it.
func readLine(ch io.ReadWriter) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := io.ReadFull(ch, b); err != nil {
			return "", err
		}
		switch c := b[0]; {
		case c == '\r' || c == '\n':
			_, _ = io.WriteString(ch, "\r\n")
			return string(line), nil
		case c == 0x03 || c == 0x04: // Ctrl-C, Ctrl-D
			_, _ = io.WriteString(ch, "\r\n")
			return "", io.EOF
		case c == 0x7f || c == 0x08:
			if len(line) > 0 {
				line = line[:len(line)-1]
				_, _ = io.WriteString(ch, "\b \b")
			}
		case c > 0x20 && c < 0x7f && len(line) < 64:
			line = append(line, c)
			_, _ = ch.Write(b)
		}
	}
}

// message is what the relay tells a page, of every type.
type message struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Name    string `json:"name"`
	Phase   string `json:"phase"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`

	Remaining   int64   `json:"remaining_s"`
	Tokens      int64   `json:"tokens"`
	TokenBudget int64   `json:"token_budget"`
	CostUSD     float64 `json:"cost_usd"`
	CostBudget  float64 `json:"cost_budget"`
}

// attach opens the session's terminal, as a page does.
func (v *visitor) attach(ctx context.Context, code string) (*websocket.Conn, error) {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return v.dial(ctx) }}}
	wctx, done := context.WithTimeout(ctx, shellWait)
	defer done()
	away := errors.New("The session's machine cannot be reached. Try again in a moment.")
	ws, _, err := websocket.Dial(wctx, "ws://service/join/"+url.PathEscape(v.id)+"/attach", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		return nil, away
	}
	ws.SetReadLimit(maxMessage)
	v.mu.Lock()
	s := v.size
	v.mu.Unlock()
	hello, _ := json.Marshal(struct {
		Code string `json:"code,omitempty"`
		size
	}{code, s})
	if ws.Write(wctx, websocket.MessageText, hello) != nil {
		ws.CloseNow()
		return nil, away
	}
	_, p, err := ws.Read(wctx)
	var first message
	if err != nil || json.Unmarshal(p, &first) != nil {
		ws.CloseNow()
		return nil, away
	}
	if first.Type == "welcome" {
		v.out.name = printable(first.Name)
		return ws, nil
	}
	ws.CloseNow()
	switch first.Code {
	case "unknown":
		return nil, errNotKnown
	case "used":
		return nil, errors.New("This code has already been used. Ask whoever invited you for a new one.")
	case "expired":
		return nil, errors.New("This code has expired. Ask whoever invited you for a new one.")
	case "ended":
		return nil, errors.New("The session has ended.")
	}
	return nil, errors.New("The session cannot be joined: " + printable(first.Message) + ".")
}

// typing sends the relay what is typed. When the relay has closed, watch has
// still to read why.
func (v *visitor) typing(ctx context.Context, ws *websocket.Conn, gone func()) {
	b := make([]byte, 32<<10)
	for {
		n, err := v.ch.Read(b)
		if n > 0 {
			if p := v.out.answers.take(b[:n]); len(p) > 0 && ws.Write(ctx, websocket.MessageBinary, p) != nil {
				return
			}
		}
		if err != nil {
			gone()
			return
		}
	}
}

// watch shows the terminal until it ends.
func (v *visitor) watch(ctx context.Context, ws *websocket.Conn) uint32 {
	replaying, waiting := false, false
	outcome := ""
	for {
		typ, p, err := ws.Read(ctx)
		if err != nil {
			v.out.leave()
			v.say("The connection to the session was lost. The agent works on: run the same command to come back.")
			return 1
		}
		if typ == websocket.MessageBinary {
			v.out.show(p, replaying)
			continue
		}
		var m message
		if json.Unmarshal(p, &m) != nil {
			continue
		}
		switch m.Type {
		case "replay":
			replaying = true
		case "live":
			replaying = false
			v.out.replayed()
		case "state":
			outcome = m.Outcome
			if m.Phase == "preparing" && !waiting {
				waiting = true
				v.say("The session is being prepared. The agent starts in a moment.")
			}
		case "status":
			v.out.title(status(m))
		case "bye":
			v.out.leave()
			switch m.Reason {
			case "moved":
				v.say("The session was opened somewhere else, which has the keyboard now.")
			case "slow":
				v.say("Your connection could not keep up. Run the same command to come back.")
				return 1
			default:
				v.say("The session has ended (" + printable(outcome) + ").")
			}
			return 0
		}
	}
}

// status is the line a page shows beside the terminal.
func status(m message) string {
	left := "less than a minute left"
	if m.Remaining >= 60 {
		left = fmt.Sprintf("%d min left", m.Remaining/60)
	}
	if m.CostBudget > 0 {
		left += fmt.Sprintf(" · $%.2f of $%.2f", m.CostUSD, m.CostBudget)
	}
	if m.TokenBudget > 0 {
		left += fmt.Sprintf(" · %d of %d tokens", m.Tokens, m.TokenBudget)
	}
	return left
}

func (v *visitor) say(line string) { _, _ = io.WriteString(v.ch, line+"\r\n") }

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
}

// screen is what the service adds to the agent's output: the window's title,
// and leaving the terminal as it was found.
type screen struct {
	w       io.Writer
	name    string
	titled  string // the title now
	split   bool   // the output so far ends inside a character
	tail    []byte // its last bytes
	used    bool   // the agent has drawn something
	second  bool   // it is on the terminal's second screen
	asked   int    // questions in what was replayed
	answers answers
}

const (
	saveTitle    = "\x1b[22;2t"
	restoreTitle = "\x1b[23;2t"
	// ask has a terminal answer when it has read all before it.
	ask          = "\x1b[5n"
	secondScreen = "\x1b[?1049"
	// undo turns off what an agent may have turned on: the mouse, pasted text
	// in brackets, reports of focus and keys, a hidden cursor, colours, and a
	// scrolling region, which would move the cursor.
	undo = "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1004l\x1b[?1005l\x1b[?1006l\x1b[?1015l\x1b[?2004l\x1b[?2026l\x1b[?1l\x1b>\x1b[<u\x1b[>4m\x1b[?25h\x1b[0m\x1b(B\x1b7\x1b[r\x1b8"
)

func (s *screen) show(p []byte, replaying bool) {
	if len(p) == 0 {
		return
	}
	if replaying {
		s.asked += bytes.Count(p, []byte(ask))
		s.answers.hold()
	}
	s.used = true
	_, _ = s.w.Write(p)
	// The relay never cuts a sequence in two.
	if on, off := bytes.LastIndex(p, []byte(secondScreen+"h")), bytes.LastIndex(p, []byte(secondScreen+"l")); on != off {
		s.second = on > off
	}
	s.tail = append(s.tail, p[max(0, len(p)-utf8.UTFMax):]...)
	s.tail = s.tail[max(0, len(s.tail)-utf8.UTFMax):]
	for i := len(s.tail) - 1; i >= 0; i-- {
		if utf8.RuneStart(s.tail[i]) {
			s.split = !utf8.FullRune(s.tail[i:])
			break
		}
	}
}

// replayed follows what was replayed with a question of its own. A terminal
// answers the agent's old questions too, as if a person had typed the answers:
// they are held back until ours is answered.
func (s *screen) replayed() {
	if s.used {
		s.answers.until(s.asked + 1)
		_, _ = io.WriteString(s.w, ask)
	}
}

func (s *screen) title(now string) {
	if s.name != "" {
		now = s.name + " · " + now
	}
	if now == s.titled || s.split {
		return
	}
	if s.titled == "" {
		_, _ = io.WriteString(s.w, saveTitle)
	}
	s.titled = now
	_, _ = io.WriteString(s.w, "\x1b]2;"+now+"\x07")
}

// leave gives the terminal back.
func (s *screen) leave() {
	if s.used {
		if s.second {
			_, _ = io.WriteString(s.w, secondScreen+"l")
		}
		_, _ = io.WriteString(s.w, undo+"\r\n")
	}
	if s.titled != "" {
		_, _ = io.WriteString(s.w, restoreTitle)
	}
}

// answers holds back what a terminal answers to a replay.
type answers struct {
	mu      sync.Mutex
	holding bool
	want    int // how many to our kind of question; 0 is not known yet
	end     time.Time
	seen    []byte
}

// answersWait is for a terminal that never answers.
const answersWait = 3 * time.Second

const maxSeen = 64 << 10

func (a *answers) hold() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.holding, a.end = true, time.Now().Add(answersWait)
}

func (a *answers) until(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.want, a.end = n, time.Now().Add(answersWait)
}

// take returns what of p a person typed.
func (a *answers) take(p []byte) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.holding {
		return p
	}
	if time.Now().After(a.end) {
		a.holding, a.seen = false, nil
		return p
	}
	a.seen = append(a.seen, p...)
	a.seen = a.seen[max(0, len(a.seen)-maxSeen):]
	for a.want > 0 {
		i := bytes.Index(a.seen, []byte("\x1b[0n"))
		if i < 0 {
			// Only the start of an answer is still needed.
			a.seen = append([]byte(nil), a.seen[max(0, len(a.seen)-3):]...)
			return nil
		}
		a.seen = a.seen[i+4:]
		if a.want--; a.want == 0 {
			rest := a.seen
			a.holding, a.seen = false, nil
			return rest
		}
	}
	return nil
}
