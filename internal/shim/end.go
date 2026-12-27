package shim

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Gone is what `aw-shim wait` prints in place of an exit code when there is
// no shim to wait for.
const Gone = "gone"

// ErrGone is Wait's error when there will never be an exit code: no shim
// started, or it was killed before its agent ended.
var ErrGone = errors.New("the shim is gone, and left no exit code")

// failedCode is the end of an agent that could not be started. It is also
// what aw-shim itself exits with then.
const failedCode = 125

// Beside the socket are two files. Run holds a lock on the first until the
// agent's exit code is in the second. The system frees a lock when its
// holder dies, so whoever waits for it learns of a killed shim too.
func lockFile(socket string) string { return socket + ".lock" }
func codeFile(socket string) string { return socket + ".exit" }

// end is Run's side of the two files.
type end struct {
	socket string
	lock   *os.File
}

// newEnd is called by the one shim that listens on the socket.
func newEnd(socket string) (*end, error) {
	if err := os.Remove(codeFile(socket)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// Locked before it has its name, so nobody can find it unlocked.
	f, err := os.CreateTemp(filepath.Dir(socket), "lock-*")
	if err != nil {
		return nil, err
	}
	if err = flock(f, syscall.LOCK_EX); err == nil {
		err = os.Rename(f.Name(), lockFile(socket))
	}
	if err != nil {
		os.Remove(f.Name())
		f.Close()
		return nil, err
	}
	return &end{socket: socket, lock: f}, nil
}

// tell writes the exit code and lets those waiting for it go on. Only the
// first call counts.
func (e *end) tell(code int) error {
	if e.lock == nil {
		return nil
	}
	defer func() { e.lock.Close(); e.lock = nil }()
	// The agent may have emptied /tmp.
	if err := os.MkdirAll(filepath.Dir(e.socket), 0o700); err != nil {
		return err
	}
	// Under another name first, so that nobody reads half of it.
	tmp := codeFile(e.socket) + ".new"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(code)+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, codeFile(e.socket))
}

// Wait returns the exit code of the agent whose shim serves the socket, once
// it has ended. Any number may wait, and it may be asked again afterwards.
// It waits for a shim that is still starting.
func Wait(socket string) (int, error) {
	var lock *os.File
	for limit := time.Now().Add(attachWait); ; time.Sleep(50 * time.Millisecond) {
		if code, ok := ended(socket); ok {
			return code, nil
		}
		var err error
		if lock, err = os.Open(lockFile(socket)); err == nil {
			break
		}
		if time.Now().After(limit) {
			return -1, fmt.Errorf("%w: %w", ErrGone, err)
		}
	}
	defer lock.Close()
	if err := flock(lock, syscall.LOCK_SH); err != nil {
		return -1, err
	}
	if code, ok := ended(socket); ok {
		return code, nil
	}
	return -1, ErrGone
}

// ended reads the exit code, if there is one yet. The agent can write the
// file as well, which gains it nothing: it may exit with any code it likes.
func ended(socket string) (code int, ok bool) {
	b, err := os.ReadFile(codeFile(socket))
	if err != nil {
		return 0, false
	}
	code, err = strconv.Atoi(strings.TrimSpace(string(b)))
	return code, err == nil && code >= 0 && code <= 255
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
