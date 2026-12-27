package remote

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// Start becomes argv, having first given up the right to gain rights: no
// setuid program will make it root. It returns only when it fails.
func Start(argv []string) error {
	if len(argv) == 0 {
		return errors.New("no command")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	return execWithoutNewRights(path, argv)
}

// KillAll ends every process of the user it runs as, but itself.
func KillAll() error {
	if os.Getuid() == 0 {
		return errors.New("kill-all is for the agent's user, not for root")
	}
	if err := syscall.Kill(-1, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// Init runs argv as the only child of a machine's first process, and returns
// its exit code. Linux gives that process every orphan, and it must take note
// of each one's end or they pile up; the child is then free to wait for its
// own commands only.
func Init(argv []string) (int, error) {
	child, err := os.StartProcess(argv[0], argv, &os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}})
	if err != nil {
		return -1, err
	}
	pid := child.Pid
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for s := range signals {
			_ = syscall.Kill(pid, s.(syscall.Signal))
		}
	}()
	for {
		var ws syscall.WaitStatus
		got, err := syscall.Wait4(-1, &ws, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return -1, err
		case got == pid && ws.Signaled():
			return 128 + int(ws.Signal()), nil
		case got == pid && ws.Exited():
			return ws.ExitStatus(), nil
		}
	}
}
