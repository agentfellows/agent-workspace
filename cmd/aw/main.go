// Command aw is the Agent Workspace terminal entry point for delegated agent sessions.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"syscall"

	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

var version = builtVersion()

// builtVersion is what `go install` or a build in a checkout wrote into the program:
// the tag, or the commit when there is no tag.
func builtVersion() string {
	if b, ok := debug.ReadBuildInfo(); ok && b.Main.Version != "" && b.Main.Version != "(devel)" {
		return b.Main.Version
	}
	return "dev"
}

var releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// release is the version whose images are published, or "" for a build that is
// not exactly a release.
func release(version string) string {
	if !releaseVersion.MatchString(version) {
		return ""
	}
	return version[1:]
}

func sandboxImages() sandbox.Images {
	return sandbox.Images{Release: release(version), Registry: os.Getenv("AW_IMAGE_REGISTRY"), Log: os.Stderr}
}

const usage = `aw: Agent Workspace, delegated agent sessions

Usage:
  aw run -f <manifest.yaml> [flags]   start a session and attach to its harness
  aw run -f <manifest.yaml> --prompt "..."   run a headless session: prompt in, result out
  aw watch <session-id>               live view of a session's timer, budget and events
  aw sessions                         list sessions
  aw events <session-id>              print a session's raw ledger; the first few characters of the ID are enough
  aw workspaces                       list persistent workspaces
  aw manifest validate <file>         check a manifest
  aw prices [model-id]                show the price table, or the price of one model
  aw serve [--addr 127.0.0.1:7171]    run the service API for applications
  aw serve --end-sessions             end the sessions a stopped aw serve left running, and exit
  aw app add <name> [flags]           let an application use the service with a key of its own; aw app lists the rest
  aw fleet start --database <url>     run the server of a fleet of machines
  aw fleet join-code                  make a code with which one machine can join
  aw fleet workers                    list the fleet's machines
  aw fleet drain <name>               give a machine no new sessions; aw fleet resume <name> undoes it
  aw fleet remove <name>              take a machine out of the fleet
  aw worker join <server> <code>      make this machine a worker of a fleet
  aw worker start [--slots 8]         connect to the fleet, and run the sessions it sends
  aw version

Headless sessions also take the prompt from --prompt-file, or from stdin when
it is not a terminal. --output-format is text (default), json or stream-json.

Exit status of aw run:
  0   the harness completed          11  stopped by the budget
  1   the session could not be run   12  the session expired
  10  the harness exited non-zero    130 interrupted

Environment:
  AW_HOME              state directory (default ~/.agent-workspace)
  AW_UPSTREAM_API_KEY  owner's Anthropic API key (falls back to ANTHROPIC_API_KEY)
  AW_PRICES            price overrides file (default $AW_HOME/prices.toml)
  AW_IMAGE_REGISTRY    where a released aw gets its sandbox images (default ghcr.io/agentfellows/agent-workspace)
  AW_API_KEY           the key aw serve and aw fleet require (default: $AW_HOME/api-key, created on first use)
  AW_DATABASE_URL      the fleet's Postgres database, instead of --database
  AW_FLEET             the fleet server's address, for aw app and aw fleet's other commands
                       (default for aw fleet: http://127.0.0.1:7272, for aw app: aw serve's, http://127.0.0.1:7171)
  AW_FLEET_ROOT_CERT   the authority of that server's certificate, PEM, when it is not a public one
  OTEL_EXPORTER_OTLP_ENDPOINT   an OpenTelemetry collector to send telemetry to (default: none, nothing is sent)
`

// exitError carries the exit status for a session that ran but did not complete.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "run":
		err = runCmd(ctx, args)
	case "watch":
		err = watchCmd(args)
	case "sessions", "ls":
		err = sessionsCmd()
	case "events":
		err = eventsCmd(args)
	case "workspaces":
		err = workspacesCmd()
	case "manifest":
		err = manifestCmd(args)
	case "prices":
		err = pricesCmd(args)
	case "serve":
		err = serveCmd(ctx, args)
	case "fleet":
		err = fleetCmd(ctx, args)
	case "app":
		err = appCmd(ctx, args)
	case "worker":
		err = workerCmd(ctx, args)
	case "edge":
		err = edgeCmd(ctx)
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "aw:", err)
		var ee *exitError
		if errors.As(err, &ee) {
			os.Exit(ee.code)
		}
		os.Exit(1)
	}
}

func home() string {
	if h := os.Getenv("AW_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".agent-workspace"
	}
	return filepath.Join(h, ".agent-workspace")
}
