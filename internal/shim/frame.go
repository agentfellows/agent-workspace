// Package shim keeps an agent's terminal inside its sandbox (RFC 0005,
// section 2), so the agent runs on when nobody is connected to it.
//
// Run holds the terminal and serves it on a Unix socket. Attach joins that
// socket to its own standard input and output, which the sandbox's exec
// carries to the relay. The two sides speak in frames.
package shim

import (
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

// Kinds of frame.
const (
	Data   byte = 'd' // terminal bytes, either way
	Resize byte = 'r' // columns and rows, to the shim
)

// maxFrame bounds a frame. The relay reads frames from inside a sandbox,
// which it does not trust.
const maxFrame = 1 << 20

// Conn reads and writes frames.
type Conn struct {
	r  io.Reader
	mu sync.Mutex // one frame at a time
	w  io.Writer
}

// NewConn speaks frames over r and w.
func NewConn(r io.Reader, w io.Writer) *Conn { return &Conn{r: r, w: w} }

func (c *Conn) write(kind byte, p []byte) error {
	b := make([]byte, 5, 5+len(p))
	b[0] = kind
	binary.BigEndian.PutUint32(b[1:], uint32(len(p)))
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.w.Write(append(b, p...))
	return err
}

// Write sends terminal bytes.
func (c *Conn) Write(p []byte) (int, error) {
	for sent := 0; sent < len(p); {
		n := min(len(p)-sent, maxFrame)
		if err := c.write(Data, p[sent:sent+n]); err != nil {
			return sent, err
		}
		sent += n
	}
	return len(p), nil
}

// Resize sets the terminal's size.
func (c *Conn) Resize(cols, rows uint16) error {
	return c.write(Resize, binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, cols), rows))
}

// Read returns the next frame.
func (c *Conn) Read() (kind byte, p []byte, err error) {
	var h [5]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("a frame of %d bytes is over the limit", n)
	}
	p = make([]byte, n)
	_, err = io.ReadFull(c.r, p)
	return h[0], p, err
}

func parseSize(p []byte) (cols, rows uint16, ok bool) {
	if len(p) != 4 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(p), binary.BigEndian.Uint16(p[2:]), true
}
