// Command aw-shim is aw's part inside a sandbox. It goes into every sandbox
// image; aw starts it, not a person.
//
// It holds an agent's terminal, so that the agent keeps running while nobody
// is connected (RFC 0005):
//
//	aw-shim run --socket S -- claude     run the agent, and exit as it does
//	aw-shim attach --socket S            join its terminal to stdin and stdout
//	aw-shim wait --socket S              print its exit code, once it has ended
//
// wait prints "gone" when there is no agent and no exit code. Its own exit
// code says only whether it could find out (RFC 0034).
//
// In a sandbox on another machine it is also the first process, as root, and
// takes files and commands from aw (RFC 0033):
//
//	aw-shim serve --addr :8080 --agent node
//
// A cloud may ask over HTTP, on a port of its own, whether the machine is
// ready. --hooks answers yes there, to anyone, and does nothing else.
//
// serve calls two more itself, as the agent's user: start, which becomes a
// command, and kill-all, which ends that user's processes.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/agentfellows/agent-workspace/internal/remote"
	"github.com/agentfellows/agent-workspace/internal/shim"
)

const usage = `usage: aw-shim run --socket <path> -- <command>
       aw-shim attach --socket <path>
       aw-shim wait --socket <path>
       aw-shim serve --addr <host:port> --agent <user>`

func main() {
	if len(os.Args) < 2 {
		fail(usage)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	switch os.Args[1] {
	case "run":
		socket := socketFlag(fs)
		code, err := shim.Run(socket, fs.Args())
		check(err)
		os.Exit(code)
	case "attach":
		check(shim.Attach(socketFlag(fs), os.Stdin, os.Stdout))
	case "wait":
		code, err := shim.Wait(socketFlag(fs))
		if errors.Is(err, shim.ErrGone) {
			fmt.Println(shim.Gone)
			return
		}
		check(err)
		fmt.Println(code)
	case "serve":
		addr := fs.String("addr", ":8080", "where to answer aw")
		agent := fs.String("agent", "node", "the user the agent runs as, by name or number")
		hooks := fs.String("hooks", "", "where to answer the cloud's own calls, when it makes any")
		_ = fs.Parse(os.Args[2:])
		if os.Getpid() == 1 {
			code, err := remote.Init(append([]string{"/proc/self/exe"}, os.Args[1:]...))
			check(err)
			os.Exit(code)
		}
		check(serve(*addr, *hooks, *agent))
	case "start":
		_ = fs.Parse(os.Args[2:])
		fmt.Fprintln(os.Stderr, "aw-shim:", remote.Start(fs.Args()))
		os.Exit(127) // as a shell does for a command it cannot run
	case "kill-all":
		check(remote.KillAll())
	default:
		fail("unknown command " + os.Args[1] + "\n" + usage)
	}
}

func socketFlag(fs *flag.FlagSet) string {
	socket := fs.String("socket", "", "the terminal's Unix socket (required)")
	_ = fs.Parse(os.Args[2:])
	if *socket == "" {
		fail("--socket is required")
	}
	return *socket
}

func serve(addr, hooks, agent string) error {
	if os.Getuid() != 0 {
		return fmt.Errorf("serve must run as root, so that the agent can neither stop it nor speak as it")
	}
	a, err := remote.LookupAgent(agent)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: addr, Handler: &remote.Server{Agent: a}, ReadHeaderTimeout: 10 * time.Second}
	if hooks == "" {
		return srv.ListenAndServe()
	}
	ln, err := net.Listen("tcp", addr) // first, so that ready is true
	if err != nil {
		return err
	}
	ready := &http.Server{Addr: hooks, ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })}
	errc := make(chan error, 2)
	go func() { errc <- srv.Serve(ln) }()
	go func() { errc <- ready.ListenAndServe() }()
	return <-errc
}

func check(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "aw-shim:", msg)
	os.Exit(125)
}
