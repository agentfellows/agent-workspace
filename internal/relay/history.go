package relay

import (
	"bytes"
	"maps"
	"slices"
)

// history is the recent output of a terminal, given to whoever connects
// after it was written, so they see the screen as it is and can scroll back.
//
// It is bounded. When it is full its older half is dropped, and with it any
// mode set there, such as the alternate screen or bracketed paste. Those are
// kept apart, and written first.
type history struct {
	limit int
	buf   []byte
	// modes are the private modes set or reset in what was dropped.
	modes map[string]bool
}

func (h *history) write(p []byte) {
	h.buf = append(h.buf, p...)
	if len(h.buf) <= h.limit {
		return
	}
	// Cut after a line's end, where no sequence or character is split.
	cut := len(h.buf) - h.limit/2
	if i := bytes.IndexByte(h.buf[cut:], '\n'); i >= 0 {
		cut += i + 1
	} else if i := bytes.IndexByte(h.buf[cut:], 0x1b); i >= 0 {
		cut += i
	}
	if h.modes == nil {
		h.modes = map[string]bool{}
	}
	readModes(h.buf[:cut], h.modes)
	h.buf = append([]byte(nil), h.buf[cut:]...)
}

// bytes is what a new viewer's terminal is given.
func (h *history) bytes() []byte {
	var out []byte
	for _, m := range slices.Sorted(maps.Keys(h.modes)) {
		out = append(out, "\x1b[?"+m...)
		if h.modes[m] {
			out = append(out, 'h')
		} else {
			out = append(out, 'l')
		}
	}
	return append(out, h.buf...)
}

// maxModes bounds what an agent can make history keep.
const maxModes = 64

// readModes notes each ESC [ ? n ; n h and l in p.
func readModes(p []byte, modes map[string]bool) {
	for {
		i := bytes.Index(p, []byte("\x1b[?"))
		if i < 0 {
			return
		}
		p = p[i+3:]
		end := bytes.IndexFunc(p, func(r rune) bool { return r != ';' && (r < '0' || r > '9') })
		if end < 0 {
			return
		}
		if p[end] != 'h' && p[end] != 'l' {
			continue
		}
		for _, m := range bytes.Split(p[:end], []byte(";")) {
			_, known := modes[string(m)]
			if len(m) > 0 && len(m) <= 5 && (known || len(modes) < maxModes) {
				modes[string(m)] = p[end] == 'h'
			}
		}
	}
}
