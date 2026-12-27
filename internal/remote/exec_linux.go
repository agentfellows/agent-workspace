package remote

import (
	"os"
	"runtime"
	"syscall"
)

const prSetNoNewPrivs = 38 // from linux/prctl.h

func execWithoutNewRights(path string, argv []string) error {
	// The setting is the thread's, and the program replaces the process from
	// the thread that asks for it.
	runtime.LockOSThread()
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return syscall.Exec(path, argv, os.Environ())
}
