package sandbox

import (
	"context"
	"os"
	"os/exec"
)

// secretEnv are the variables whose values are secrets. Their values never go
// on a command line, which every user of the machine can list.
var secretEnv = map[string]bool{"ANTHROPIC_API_KEY": true, "AW_SESSION_TOKEN": true, "AW_EDGE_SECRET": true}

// envArgs is a container's environment as the command line's arguments, and
// the secrets among it, which are named there and kept in the command's own
// environment. Only they are: a variable such as HTTPS_PROXY would change how
// the command itself works.
func envArgs(env map[string]string) (args, secrets []string) {
	for _, k := range sortedKeys(env) {
		if secretEnv[k] {
			args = append(args, "-e", k)
			secrets = append(secrets, k+"="+env[k])
		} else {
			args = append(args, "-e", k+"="+env[k])
		}
	}
	return args, secrets
}

// command is program with secrets in its environment.
func command(ctx context.Context, secrets []string, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), secrets...)
	return cmd
}
