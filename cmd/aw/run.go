package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

func runCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	file := fs.String("f", "", "session manifest (required)")
	sb := fs.String("sandbox", "docker", "sandbox provider: docker | apple (Apple containers, macOS 26) | none (no isolation, for local experiments)")
	harness := fs.String("harness", "", "harness to launch (default: first in manifest)")
	addr := fs.String("gateway-addr", "127.0.0.1:0", "gateway listen address on the host")
	upstreamFlag := fs.String("upstream", gateway.DefaultUpstream, "model provider base URL")
	keep := fs.Bool("keep", false, "keep the sandbox after the session ends")
	prompt := fs.String("prompt", "", "run headless with this prompt instead of attaching a terminal")
	promptFile := fs.String("prompt-file", "", "run headless with the prompt in this file")
	format := fs.String("output-format", session.FormatText, "headless output: text | json | stream-json")
	labels := map[string]string{}
	fs.Func("label", "your own name for the session, as key=value, such as run_id=run-81; may be given again", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if _, twice := labels[k]; !ok || twice {
			return errors.New("want key=value, each key once")
		}
		labels[k] = v
		return nil
	})
	fs.Parse(args)
	if *file == "" {
		return errors.New("run: -f <manifest.yaml> is required")
	}

	m, err := manifest.Load(*file)
	if err != nil {
		return err
	}
	stdinIsTerminal := term.IsTerminal(int(os.Stdin.Fd()))
	text, err := readPrompt(*prompt, *promptFile, stdinIsTerminal)
	if err != nil {
		return err
	}
	key := os.Getenv("AW_UPSTREAM_API_KEY")
	if key == "" {
		key = os.Getenv("ANTHROPIC_API_KEY")
	}
	if key == "" {
		return errors.New("set AW_UPSTREAM_API_KEY (or ANTHROPIC_API_KEY) to the owner's API key")
	}
	prices, err := gateway.LoadPrices(pricesPath())
	if err != nil {
		return err
	}
	up, err := url.Parse(*upstreamFlag)
	if err != nil {
		return fmt.Errorf("upstream: %w", err)
	}
	if *sb == "lambda" {
		return errors.New("--sandbox lambda is for aw serve")
	}
	provider, err := sandbox.New(*sb, sandboxImages())
	if err != nil {
		return err
	}
	if *sb == "none" {
		fmt.Fprintln(os.Stderr, "aw: warning: --sandbox=none runs the harness on this machine with no isolation")
	}

	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	pub := publisher(st)
	defer flush(pub)

	res, err := session.Run(ctx, session.Options{
		Manifest:     m,
		Home:         home(),
		Ledger:       st,
		Labels:       labels,
		Sandbox:      provider,
		Harness:      *harness,
		GatewayAddr:  *addr,
		Upstream:     up,
		UpstreamKey:  key,
		UpstreamKind: upstream.KindOf(*upstreamFlag),
		Keep:         *keep,
		Prompt:       text,
		OutputFormat: *format,
		Prices:       prices,
		Stdio: sandbox.Stdio{
			In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
			TTY: stdinIsTerminal,
		},
		Log: os.Stderr,
	})
	if err != nil {
		return err
	}
	switch res.Outcome {
	case session.OutcomeCompleted:
		return nil
	case session.OutcomeHarnessFailed:
		return &exitError{10, fmt.Sprintf("session %s: harness exited %d", res.ID, res.ExitCode)}
	case session.OutcomeBudgetExhausted:
		return &exitError{11, fmt.Sprintf("session %s: stopped by its budget", res.ID)}
	case session.OutcomeExpired:
		return &exitError{12, fmt.Sprintf("session %s: expired", res.ID)}
	case session.OutcomeInterrupted:
		return &exitError{130, fmt.Sprintf("session %s: interrupted", res.ID)}
	}
	return &exitError{1, fmt.Sprintf("session %s: %s", res.ID, res.Outcome)}
}

// readPrompt returns the headless prompt, or "" for an interactive session.
// A prompt piped on stdin counts, so `echo "..." | aw run -f m.yaml` is headless.
func readPrompt(flagValue, file string, stdinIsTerminal bool) (string, error) {
	switch {
	case flagValue != "" && file != "":
		return "", errors.New("run: use either --prompt or --prompt-file, not both")
	case flagValue != "":
		return flagValue, nil
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("prompt file: %w", err)
		}
		if strings.TrimSpace(string(b)) == "" {
			return "", fmt.Errorf("prompt file %s is empty", file)
		}
		return string(b), nil
	case !stdinIsTerminal:
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read prompt from stdin: %w", err)
		}
		if strings.TrimSpace(string(b)) == "" {
			return "", errors.New("run: stdin is not a terminal and held no prompt; pass --prompt, --prompt-file, or pipe one in")
		}
		return string(b), nil
	}
	return "", nil
}
