// Package remote is the link between aw and a sandbox on another machine
// (RFC 0033): files in and out, and commands with their output and exit code.
//
// Server runs inside the sandbox, as root, in aw-shim. Client is aw's side,
// and the only one that calls. The agent runs beside the Server as another
// user and can reach its port, so the Server answers only to a key, which the
// first caller gives it before anything of the session runs.
package remote

import (
	"errors"
	"time"
)

// ErrLost is a sandbox that stopped answering, or whose connection broke.
var ErrLost = errors.New("the sandbox was lost")

const (
	// alive is how often a running command's connection says so. It keeps a
	// quiet one from being closed by something on the way.
	alive = 15 * time.Second
	// silence is how long nothing may arrive before the sandbox is lost.
	silence = time.Minute
	// lastOutput bounds the wait, once a command has exited, for output that
	// a process it left behind may still be holding open.
	lastOutput = 2 * time.Second
	// chunk is the most a message carries of a command's input or output.
	chunk = 32 << 10
	// maxMessage bounds a message. The first of a command holds its
	// arguments and environment, which Linux limits to about 2 MB.
	maxMessage = 4 << 20
)

// command is the first message on a command's connection, as JSON.
type command struct {
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env,omitempty"`
	Dir  string            `json:"dir,omitempty"`
	Root bool              `json:"root,omitempty"`
}

// Every later message starts with a byte that says what the rest is.
const (
	msgIn    byte = 'i' // to the command
	msgInEnd byte = 'e' // no more input
	msgOut   byte = 'o'
	msgErr   byte = 'r'
	msgExit  byte = 'x' // the exit code, in decimal; the last message
	msgAlive byte = 'a' // nothing to say
)
