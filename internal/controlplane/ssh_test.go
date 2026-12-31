package controlplane_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/relay"
	"github.com/agentfellows/agent-workspace/internal/sshjoin/sshjointest"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
	"github.com/coder/websocket"
)

// joinRejected are the reasons people were refused for.
func joinRejected(t *testing.T, f *fixture, id string) (reasons []string) {
	evs, err := f.store.Events(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type == relay.JoinRejected {
			var r relay.Rejected
			_ = json.Unmarshal(e.Data, &r)
			reasons = append(reasons, r.Reason)
		}
	}
	return reasons
}

// Joining from a terminal, from end to end: a code once, then the key alone.
func TestJoiningOverSSH(t *testing.T) {
	f := setupShared(t)
	ctx := ctxT(t)
	addr := sshjointest.Serve(t, f.srv.Handler())
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: sharedManifest})
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.client.CreateJoinToken(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if link.SSH == nil || link.SSH.Command != "ssh -p 2222 "+s.ID+"@127.0.0.1" || link.SSH.HostKey != sshPublic.HostKey || len(link.SSH.Code) != 12 {
		t.Fatalf("the invitation: %+v", link.SSH)
	}
	if w, err := f.client.CreateObserverToken(ctx, s.ID); err != nil || w.SSH != nil {
		t.Errorf("a link to watch: %+v, %v", w, err)
	}

	mine, theirs := sshjointest.Key(t), sshjointest.Key(t)
	me := sshjointest.Open(t, addr, s.ID, mine)
	me.Sees("Code: ")
	me.Types("0000-0000-0x\x7f0\r")
	me.Sees("not valid")
	me.Types(strings.ToLower(link.SSH.Code) + "\r")
	me.Sees("ready")
	me.Types("hello\r")
	me.Sees("got <hello>")
	me.Sees("\x1b]2;shared · ")
	if strings.Contains(me.Seen(), "\x1b[5n") {
		t.Error("asked the terminal about a replay when there was none")
	}

	// The link beside the code is used up with it.
	tab := openTab(t, link.URL, "", map[string]any{"token": link.Token}, nil)
	tab.told("refused", map[string]any{"code": "used"})
	// A dropped connection comes back with the key, and no other key does.
	me.Client.Close()
	other := sshjointest.Open(t, addr, s.ID, theirs)
	other.Sees("Code: ")
	other.Types(link.SSH.Code + "\r")
	other.Sees("already been used")
	if code := other.Exits(); code != 1 {
		t.Errorf("exit %d", code)
	}
	me = sshjointest.Open(t, addr, s.ID, mine)
	me.Sees("got <hello>")
	me.Sees("\x1b[5n")
	me.Types("\x1b[>0;276;0c") // what a terminal says to an old question
	if err := me.Session.WindowChange(40, 100); err != nil {
		t.Fatal(err)
	}
	me.Types("again\r")
	me.Sees("got <")

	// A newer invitation takes over, in whichever way it is used.
	next, err := f.client.CreateJoinToken(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The code is not one for a page, nor is a claim to have come over SSH.
	page, _, _ := strings.Cut(next.URL, "#")
	ws, _, err := websocket.Dial(ctx, page+"/attach", &websocket.DialOptions{HTTPHeader: http.Header{relay.SSHKeyHeader: {"none"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_ = ws.Write(ctx, websocket.MessageText, []byte(`{"code":"`+next.SSH.Code+`","cols":90,"rows":30}`))
	if _, p, err := ws.Read(ctx); err != nil || !strings.Contains(string(p), `"unknown"`) {
		t.Errorf("%s, %v", p, err)
	}
	tab = openTab(t, next.URL, "", map[string]any{"token": next.Token}, nil)
	tab.sees("got <hello>")
	me.Sees("opened somewhere else")
	me.Exits()
	me = sshjointest.Open(t, addr, s.ID, mine)
	me.Sees("Code: ")
	me.Types("\x03")
	me.Exits()

	// Without a key it works too, for one connection.
	next, err = f.client.CreateJoinToken(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	me = sshjointest.Open(t, addr, s.ID, nil)
	me.Sees("Code: ")
	me.Types(next.SSH.Code + "\r")
	me.Sees("got <hello>")
	tab.told("bye", map[string]any{"reason": "moved"})
	me.Types("\r")
	me.Types("quit\r")
	me.Sees("The session has ended (completed)")
	if code := me.Exits(); code != 0 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(me.Seen(), "\x1b[23;2t") {
		t.Error("the terminal's title was not given back")
	}

	over := 0
	evs, _ := f.store.Events(s.ID, 0)
	for _, e := range evs {
		if strings.HasPrefix(e.Type, "participant.") && strings.Contains(string(e.Data), `"transport":"ssh"`) {
			over++
		}
	}
	if over != 3 {
		t.Errorf("%d joins over SSH in the record", over)
	}
	gone := sshjointest.Open(t, addr, s.ID, mine)
	gone.Sees("Code: ")
}

// A code can be guessed at five times, whoever tries.
func TestCodesCannotBeGuessed(t *testing.T) {
	f := setupShared(t)
	ctx := ctxT(t)
	addr := sshjointest.Serve(t, f.srv.Handler())
	s, err := f.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: sharedManifest})
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.client.CreateJoinToken(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		guess := sshjointest.Open(t, addr, s.ID, nil)
		for i := range 3 {
			guess.Types("AAAA-AAAA-AA\r")
			for strings.Count(guess.Seen(), "not valid") <= i {
				guess.Sees("not valid")
			}
		}
		guess.Sees("Ask whoever invited you")
		if code := guess.Exits(); code != 1 {
			t.Errorf("exit %d", code)
		}
	}
	me := sshjointest.Open(t, addr, s.ID, nil)
	me.Types(link.SSH.Code + "\r")
	me.Sees("not valid")
	if got := joinRejected(t, f, s.ID); !slices.Equal(got, []string{"wrong_codes"}) {
		t.Errorf("the record: %v", got)
	}
	tab := openTab(t, link.URL, "", map[string]any{"token": link.Token}, nil)
	tab.sees("ready") // the link has no such weakness

	unknown := sshjointest.Open(t, addr, "0000000000000000", nil)
	unknown.Types(link.SSH.Code + "\r")
	unknown.Sees("not valid for this session")
}

// There is a terminal and nothing else.
func TestSSHIsOnlyATerminal(t *testing.T) {
	f := setupShared(t)
	addr := sshjointest.Serve(t, f.srv.Handler())
	c := sshjointest.Open(t, addr, "0000000000000000", nil).Client
	if _, err := c.Dial("tcp", strings.TrimPrefix(f.url, "http://")); err == nil {
		t.Error("it forwards connections into the owner's network")
	}
	if _, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		t.Error("it listens for the visitor")
	}
	if _, err := c.NewSession(); err == nil {
		t.Error("a second terminal on one connection")
	}
}
