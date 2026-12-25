// Command aw-shim holds an agent's terminal inside its sandbox, so that the
// agent keeps running while nobody is connected (RFC 0005). It goes into
// every sandbox image; the session starts it, not a person.
//
//	aw-shim run --socket S -- claude     run the agent, and exit as it does
//	aw-shim attach --socket S            join its terminal to stdin and stdout
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/agentfellows/agent-workspace/internal/shim"
)

func main() {
	if len(os.Args) < 2 {
		fail("usage: aw-shim run --socket <path> -- <command> | aw-shim attach --socket <path>")
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	socket := fs.String("socket", "", "the terminal's Unix socket (required)")
	_ = fs.Parse(os.Args[2:])
	if *socket == "" {
		fail("--socket is required")
	}
	switch os.Args[1] {
	case "run":
		code, err := shim.Run(*socket, fs.Args())
		if err != nil {
			fail(err.Error())
		}
		os.Exit(code)
	case "attach":
		if err := shim.Attach(*socket, os.Stdin, os.Stdout); err != nil {
			fail(err.Error())
		}
	default:
		fail("unknown command " + os.Args[1])
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "aw-shim:", msg)
	os.Exit(125)
}
