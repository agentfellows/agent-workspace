package relay

import "bytes"

// filter removes from an agent's terminal output what could reach past the
// terminal of whoever is looking at it (RFC 0005, section 10). The output is
// written by an untrusted agent and shown to other people.
//
// It passes text, control characters, and escape sequences that move the
// cursor, colour text and set modes. Of the sequences that carry a string it
// passes only those that read or set colours. So an agent cannot write to a
// viewer's clipboard (OSC 52), show a link that lies about where it goes
// (OSC 8), or use a sequence nobody here has thought about.
//
// Output arrives in pieces that can end anywhere, so the filter keeps a
// sequence it has not seen the end of until the next piece.
type filter struct {
	state   filterState
	pending []byte // the sequence being read, from its ESC
	drop    bool   // the string being read is too long to pass
}

type filterState int

const (
	ground    filterState = iota
	utf8C2                // after 0xC2, which begins the 8-bit controls U+0080 to U+009F
	escape                // after ESC
	escInter              // after ESC and an intermediate byte, such as ESC ( in ESC ( B
	csi                   // after ESC [
	oscString             // after ESC ]
	badString             // after ESC P, X, ^ or _: never passed
)

const (
	maxCSI = 256  // longer than any real one
	maxOSC = 1024 // a colour is a few bytes
)

// write returns what of p may be shown.
func (f *filter) write(p []byte) []byte {
	out := make([]byte, 0, len(p)+len(f.pending))
	for _, b := range p {
		out = f.step(out, b)
	}
	return out
}

func (f *filter) step(out []byte, b byte) []byte {
	const (
		bel = 0x07
		can = 0x18
		sub = 0x1a
		esc = 0x1b
	)
	switch f.state {
	case utf8C2:
		f.state = ground
		if b >= 0x80 && b <= 0x9f {
			return out // an 8-bit control: ESC's forms do the same, and are checked
		}
		return f.step(append(out, 0xc2), b)

	case ground:
		switch b {
		case esc:
			f.begin()
		case 0xc2:
			f.state = utf8C2
		default:
			out = append(out, b)
		}
		return out
	}

	// Inside a sequence. These end any of them, as they do in a terminal.
	switch b {
	case can, sub:
		f.reset()
		return out
	case esc:
		if f.state == oscString {
			// ESC \ ends the string, and so does any other sequence.
			out = f.endOSC(out)
		}
		f.begin()
		return out
	}

	switch f.state {
	case escape:
		f.pending = append(f.pending, b)
		switch {
		case b == '[':
			f.state = csi
		case b == ']':
			f.state = oscString
		case b == 'P' || b == 'X' || b == '^' || b == '_':
			f.state = badString
		case b >= 0x20 && b <= 0x2f:
			f.state = escInter
		case b == '\\':
			f.reset() // the end of a string already dealt with
		default:
			out = f.pass(out)
		}
	case escInter:
		f.pending = append(f.pending, b)
		if b < 0x20 || b > 0x2f {
			out = f.pass(out)
		}
	case csi:
		if len(f.pending) >= maxCSI {
			f.drop = true
		} else {
			f.pending = append(f.pending, b)
		}
		if b >= 0x40 && b <= 0x7e {
			if f.drop {
				f.reset()
			} else {
				out = f.pass(out)
			}
		}
	case oscString:
		if b == bel {
			out = f.endOSC(out)
			f.reset()
			break
		}
		if len(f.pending) >= maxOSC {
			f.drop = true
		} else {
			f.pending = append(f.pending, b)
		}
	case badString:
		// Dropped, up to the ESC that ends it.
	}
	return out
}

func (f *filter) begin() {
	f.state, f.pending, f.drop = escape, append(f.pending[:0], 0x1b), false
}

func (f *filter) reset() { f.state, f.pending, f.drop = ground, f.pending[:0], false }

func (f *filter) pass(out []byte) []byte {
	out = append(out, f.pending...)
	f.reset()
	return out
}

// endOSC passes the string just read if it only reads or sets colours.
func (f *filter) endOSC(out []byte) []byte {
	if f.drop {
		return out
	}
	number, _, _ := bytes.Cut(f.pending[2:], []byte(";"))
	switch string(number) {
	case "4", "10", "11", "12", "104", "110", "111", "112":
		out = append(append(out, f.pending...), 0x07)
	}
	return out
}
