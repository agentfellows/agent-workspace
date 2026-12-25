package relay

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
	"unicode/utf8"
)

// maxRecording bounds a recording: an agent that prints without end must not
// fill the owner's disk.
const maxRecording = 256 << 20

// recording writes a terminal's output as an asciicast v2 file, which
// asciinema and others can play back. What is typed is not in it: the output
// already shows what was typed at a prompt, and a password typed by mistake
// does not belong in a file.
type recording struct {
	f       *os.File
	start   time.Time
	written int64
	tail    []byte // the start of a character whose end has not come yet
}

func newRecording(path string, s Size) (*recording, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	r := &recording{f: f, start: time.Now()}
	err = r.line(map[string]any{"version": 2, "width": s.Cols, "height": s.Rows, "timestamp": r.start.Unix()})
	if err != nil {
		f.Close()
		return nil, err
	}
	return r, nil
}

func (r *recording) line(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if r.written+int64(len(b)) > maxRecording {
		return fmt.Errorf("the recording reached its limit of %d MB", maxRecording>>20)
	}
	n, err := r.f.Write(append(b, '\n'))
	r.written += int64(n)
	return err
}

func (r *recording) event(kind, data string) error {
	return r.line([]any{time.Since(r.start).Seconds(), kind, data})
}

// output records p. The file is JSON, whose strings are UTF-8, so a
// character split between two pieces waits for its end.
func (r *recording) output(p []byte) error {
	p = append(r.tail, p...)
	whole := len(p)
	for i := 1; i <= min(utf8.UTFMax-1, len(p)); i++ {
		if b := p[len(p)-i]; utf8.RuneStart(b) {
			if !utf8.FullRune(p[len(p)-i:]) {
				whole -= i
			}
			break
		}
	}
	r.tail = append([]byte(nil), p[whole:]...)
	if whole == 0 {
		return nil
	}
	return r.event("o", string(p[:whole]))
}

func (r *recording) resize(s Size) error { return r.event("r", fmt.Sprintf("%dx%d", s.Cols, s.Rows)) }

func (r *recording) close() error { return r.f.Close() }
