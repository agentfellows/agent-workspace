package relay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTheFilterKeepsWhatDrawsAndDropsTheRest(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"text", "héllo ✓\r\n", "héllo ✓\r\n"},
		{"colours and cursor", "\x1b[1;31mred\x1b[0m\x1b[2J\x1b[?1049h", "\x1b[1;31mred\x1b[0m\x1b[2J\x1b[?1049h"},
		{"character set", "\x1b(B", "\x1b(B"},
		{"clipboard", "a\x1b]52;c;aGk=\x07b", "ab"},
		{"clipboard, ended by ESC \\", "a\x1b]52;c;aGk=\x1b\\b", "ab"},
		{"clipboard, cut short by a colour", "a\x1b]52;c;aGk=\x1b[1mb", "a\x1b[1mb"},
		{"a lying link", "\x1b]8;;https://evil.example\x07https://good.example\x1b]8;;\x07", "https://good.example"},
		{"title", "\x1b]0;title\x07x", "x"},
		{"asking the background colour", "\x1b]11;?\x1b\\x", "\x1b]11;?\x07x"},
		{"DCS, APC, PM and SOS", "\x1bPq..\x1b\\1\x1b_x\x1b\\2\x1b^x\x1b\\3\x1bXx\x1b\\4", "1234"},
		{"8-bit OSC, in UTF-8", "a\u009d52;c;aGk=\x07b", "a52;c;aGk=\x07b"},
		{"cancelled", "\x1b]52;c;\x18ok", "ok"},
	} {
		var whole filter
		if got := string(whole.write([]byte(c.in))); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		// The same, however the output is cut into pieces.
		var bytewise filter
		var got []byte
		for i := range len(c.in) {
			got = append(got, bytewise.write([]byte{c.in[i]})...)
		}
		if string(got) != c.want {
			t.Errorf("%s, a byte at a time: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHistoryIsBoundedAndKeepsModes(t *testing.T) {
	h := history{limit: 1000}
	h.write([]byte("\x1b[?1049h\x1b[?2004;1h\x1b[?1l"))
	for range 200 {
		h.write([]byte("a line of output\r\n"))
	}
	got := string(h.bytes())
	if len(got) > 1100 {
		t.Errorf("%d bytes kept", len(got))
	}
	for _, want := range []string{"\x1b[?1049h", "\x1b[?2004h", "\x1b[?1l"} {
		if !strings.Contains(got, want) {
			t.Errorf("mode %q lost", want)
		}
	}
	if i := strings.Index(got, "a line"); !strings.HasPrefix(got[i:], "a line of output\r\n") {
		t.Errorf("cut inside a line: %q", got[:60])
	}
}

type event struct {
	typ  string
	data any
}

func newTest(t *testing.T) (*Relay, *time.Time, *[]event) {
	now := time.Now()
	var evs []event
	r := New(Config{SessionID: "S", Emit: func(typ string, d any) { evs = append(evs, event{typ, d}) }, Now: func() time.Time { return now }})
	return r, &now, &evs
}

func TestTokens(t *testing.T) {
	r, now, evs := newTest(t)
	join, _, _ := r.NewToken(Participant)
	if _, err := r.Redeem(Observer, join); err != ErrUnknownToken {
		t.Errorf("a join token as an observer's: %v", err)
	}
	lease, err := r.Redeem(Participant, join)
	if err != nil || !r.leased(Participant, lease) || r.leased(Observer, lease) || r.leased(Participant, join) {
		t.Fatalf("the lease: %v", err)
	}
	for range 3 { // refused each time, recorded once
		if _, err := r.Redeem(Participant, join); err != ErrUsedToken {
			t.Errorf("a second use: %v", err)
		}
	}
	late, _, _ := r.NewToken(Participant)
	*now = now.Add(JoinTokenLife + time.Second)
	if _, err := r.Redeem(Participant, late); err != ErrExpiredToken {
		t.Errorf("an old token: %v", err)
	}
	if len(*evs) != 2 || (*evs)[0].data.(Rejected).Reason != "used" || (*evs)[1].data.(Rejected).Reason != "expired" {
		t.Errorf("events: %+v", *evs)
	}
	next, _, _ := r.NewToken(Participant)
	second, err := r.Redeem(Participant, next)
	if err != nil || r.leased(Participant, lease) || !r.leased(Participant, second) {
		t.Error("a new participant must replace the one before")
	}
	watch, _, _ := r.NewToken(Observer)
	for range 2 {
		if _, err := r.Redeem(Observer, watch); err != nil {
			t.Errorf("an observer's token works more than once: %v", err)
		}
	}
	r.End("completed")
	if r.leased(Participant, second) {
		t.Error("a lease outlived its session")
	}
	if _, _, err := r.NewToken(Participant); err != ErrEnded {
		t.Errorf("a token for an ended session: %v", err)
	}
}

func TestARecordingIsAnAsciicast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.cast")
	rec, err := newRecording(path, Size{80, 24})
	if err != nil {
		t.Fatal(err)
	}
	tick := []byte("ok ✓\n") // its three-byte character split between writes
	rec.output(tick[:4])
	rec.output(tick[4:])
	rec.resize(Size{100, 30})
	rec.close()
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var head struct{ Version, Width, Height int }
	if json.Unmarshal([]byte(lines[0]), &head) != nil || head.Version != 2 || head.Width != 80 {
		t.Errorf("header %s", lines[0])
	}
	var out string
	for _, l := range lines[1:] {
		var e [3]any
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		if e[1] == "o" {
			out += e[2].(string)
		}
	}
	if out != string(tick) || !strings.Contains(lines[len(lines)-1], `"100x30"`) {
		t.Errorf("output %q, last line %s", out, lines[len(lines)-1])
	}
}

func TestASlowConnectionIsDropped(t *testing.T) {
	r, _, evs := newTest(t)
	c := newClient(Observer)
	if err := r.connect(c, Size{}, ""); err != nil {
		t.Fatal(err)
	}
	for range queueLimit + 1 { // nothing reads c.out
		r.output([]byte("x"))
	}
	last := (*evs)[len(*evs)-1]
	if last.typ != ObserverLeft || last.data.(Left).Reason != "slow" || len(r.clients) != 0 {
		t.Errorf("last event %+v, %d clients", last, len(r.clients))
	}
}

func TestKeysLetTheSameBrowsersIn(t *testing.T) {
	changed := 0
	cfg := Config{Emit: func(string, any) {}, KeysChanged: func() { changed++ }}
	r := New(cfg)
	link, _, _ := r.NewToken(Participant)
	first, err := r.Redeem(Participant, link)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := r.NewToken(Participant)
	second, err := r.Redeem(Participant, other)
	if err != nil {
		t.Fatal(err)
	}
	watch, _, _ := r.NewToken(Observer)
	if changed != 5 {
		t.Errorf("told of %d changes, want 5", changed)
	}

	b, err := json.Marshal(r.Keys())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{link, first, other, second, watch} {
		if _, bare, _ := strings.Cut(secret[3:], "-"); strings.Contains(string(b), bare) {
			t.Errorf("the keys hold a secret: %s", b)
		}
	}
	var k Keys
	if err := json.Unmarshal(b, &k); err != nil {
		t.Fatal(err)
	}
	r = New(cfg)
	if err := r.setKeys(k); err != nil {
		t.Fatal(err)
	}
	if !r.leased(Participant, second) || r.leased(Observer, second) {
		t.Error("the participant's browser is not known again as theirs")
	}
	if r.leased(Participant, first) {
		t.Error("a browser whose place was taken is let in again")
	}
	if _, err := r.Redeem(Participant, link); err != ErrUsedToken {
		t.Errorf("a used link: %v", err)
	}
	if _, err := r.Redeem(Observer, watch); err != nil {
		t.Errorf("a link not opened yet: %v", err)
	}
	if err := r.setKeys(Keys{Leases: []LeaseKey{{Role: Participant, Fingerprint: "abc"}}}); err == nil {
		t.Error("half a fingerprint was taken")
	}
}

func TestCodes(t *testing.T) {
	r, now, evs := newTest(t)
	link, _, _ := r.NewToken(Participant)
	code, err := r.CodeFor(link)
	if err != nil {
		t.Fatal(err)
	}
	if watch, _, _ := r.NewToken(Observer); func() error { _, err := r.CodeFor(watch); return err }() == nil {
		t.Error("a code for an observer")
	}
	// The next aw serve knows the code, and what is kept is not the code.
	if b, _ := json.Marshal(r.Keys()); strings.Contains(string(b), strings.ReplaceAll(code, "-", "")) {
		t.Errorf("the code is kept: %s", b)
	}
	next, _, _ := newTest(t)
	if err := next.Restore(Restored{Keys: r.Keys()}); err != nil {
		t.Fatal(err)
	}
	if err := next.RedeemCode(" "+strings.ToLower(strings.ReplaceAll(code, "-", ""))+" ", "SHA256:a"); err != nil {
		t.Errorf("the code after a restart: %v", err)
	}
	last, _, _ := newTest(t)
	_ = last.Restore(Restored{Keys: next.Keys()})
	if !last.keyLeased("SHA256:a") || last.keyLeased("SHA256:b") || last.keyLeased("") {
		t.Error("the key after a restart")
	}
	if last.leased(Participant, "ssh key SHA256:a") {
		t.Error("a public key's fingerprint is a page's lease")
	}

	if err := r.RedeemCode(code, ""); err != nil {
		t.Fatal(err)
	}
	if r.keyLeased("") {
		t.Error("everyone without a key may come back")
	}
	if _, err := r.Redeem(Participant, link); err != ErrUsedToken {
		t.Errorf("the link after its code: %v", err)
	}
	if err := r.RedeemCode("", ""); err != ErrUnknownToken {
		t.Errorf("no code: %v", err)
	}

	link, _, _ = r.NewToken(Participant)
	code, _ = r.CodeFor(link)
	*now = now.Add(JoinTokenLife + time.Second)
	if err := r.RedeemCode(code, ""); err != ErrExpiredToken {
		t.Errorf("a late code: %v", err)
	}
	link, _, _ = r.NewToken(Participant)
	code, _ = r.CodeFor(link)
	for range maxWrongCodes + 3 {
		_ = r.RedeemCode("0000000000", "")
	}
	if err := r.RedeemCode(code, ""); err != ErrUnknownToken {
		t.Errorf("the code after %d wrong ones: %v", maxWrongCodes, err)
	}
	if e := (*evs)[len(*evs)-1]; e.data != (Rejected{Role: Participant, Reason: "wrong_codes"}) {
		t.Errorf("the record: %v", e)
	}
	if _, err := r.Redeem(Participant, link); err != nil {
		t.Errorf("the link after its code was guessed at: %v", err)
	}
}
