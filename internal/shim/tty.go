package shim

import "syscall"

// ownTerminal starts a process in a session of its own, with its standard
// input as the terminal that Ctrl-C and size changes reach it through.
func ownTerminal() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
}
