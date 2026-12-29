package sandbox

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"slices"
	"syscall"
)

// secretEnv are the variables whose values are secrets. Their values never go
// on a command line, which every user of the machine can list.
var secretEnv = map[string]bool{"ANTHROPIC_API_KEY": true, "AW_SESSION_TOKEN": true, "AW_EDGE_SECRET": true}

// envArgs is a container's environment as the command line's arguments, and
// the secrets among it, which are named there and kept in the command's own
// environment. Only they are: a variable such as HTTPS_PROXY would change how
// the command itself works.
func envArgs(env map[string]string) (args, secrets []string) {
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if secretEnv[k] {
			args = append(args, "-e", k)
			secrets = append(secrets, k+"="+env[k])
		} else {
			args = append(args, "-e", k+"="+env[k])
		}
	}
	return args, secrets
}

// connecting makes cmd, which connects aw to a command in a sandbox, a process
// group of its own that is killed at once. Then a signal meant for aw does not
// reach it, and it is never asked to stop: Apple's waits for the agent when it
// is (RFC 0034). A command on aw's own terminal must stay in aw's group, or it
// could not read from it.
func connecting(cmd *exec.Cmd, stdio Stdio) *exec.Cmd {
	if !stdio.TTY {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	return cmd
}

// command is program with secrets in its environment.
func command(ctx context.Context, secrets []string, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), secrets...)
	return cmd
}
