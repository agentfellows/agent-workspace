package relay

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/shim"
)

func TestARecordingIsWrittenOnAfterACrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "terminal.cast")
	const whole = `{"version":2,"width":80,"height":24,"timestamp":4102444800}
[1.5,"o","one "]
[2.5,"r","100x30"]
[9.5,"o","two "]
`
	if err := os.WriteFile(path, []byte(whole+`[9.9,"o","cut in the mid`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := history{limit: 1 << 10}
	rec, size, err := continueRecording(path, &h)
	if err != nil {
		t.Fatal(err)
	}
	if size != (Size{Cols: 100, Rows: 30}) || string(h.bytes()) != "one two " {
		t.Errorf("size %+v, screen %q", size, h.bytes())
	}
	if err := rec.output([]byte("three")); err != nil {
		t.Fatal(err)
	}
	if err := rec.close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	rest, ok := strings.CutPrefix(string(b), whole)
	var line [3]any
	if !ok || json.Unmarshal([]byte(rest), &line) != nil || line[2] != "three" || line[0].(float64) < 9.5 {
		t.Errorf("the recording went on as %q", rest)
	}

	for name, content := range map[string]string{"empty": "", "damaged": "{\n", "another version": `{"version":1}` + "\n",
		"damaged in the middle": whole + "[9.6,\n" + `[9.7,"o","more"]` + "\n"} {
		os.WriteFile(path, []byte(content), 0o600)
		if _, _, err := continueRecording(path, &h); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if b, _ := os.ReadFile(path); string(b) != content {
			t.Errorf("%s: the file was changed to %q", name, b)
		}
	}
}

// Someone back after a restart sees the screen before the terminal is attached
// again, and types.
func TestWhatIsTypedBeforeTheTerminalIsAttachedIsNotLost(t *testing.T) {
	r := New(Config{SessionID: "S"})
	if err := r.Restore(Restored{Joined: true, Running: true}); err != nil {
		t.Fatal(err)
	}
	r.redraw = false
	me, other := &client{}, &client{}
	r.controller = me
	r.input(me, []byte("fir"))
	r.input(other, []byte("not mine"))
	r.input(me, []byte("st"))
	r.input(me, make([]byte, maxEarly)) // more than is held

	relaySide, shimSide := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Attach(shim.NewConn(relaySide, relaySide)) }()
	_ = shimSide.SetReadDeadline(time.Now().Add(10 * time.Second))
	far := shim.NewConn(shimSide, shimSide)
	var typed string
	for sized := false; !sized; {
		kind, p, err := far.Read()
		if err != nil {
			t.Fatalf("%v, after %q", err, typed)
		}
		if kind == shim.Data {
			typed += string(p)
		} else {
			sized = true
		}
	}
	if typed != "first" {
		t.Errorf("the terminal was given %q", typed)
	}
	shimSide.Close()
	<-done
}
