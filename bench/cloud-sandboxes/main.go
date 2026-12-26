// Command cloud-sandboxes is the trial of RFC 0033: sessions whose sandbox is
// a virtual machine started by AWS Lambda MicroVMs. It is trial code, not a
// provider: what it teaches goes into the RFC, and into internal/ only if the
// trial passes. See README.md.
//
//	trial check <name>...   on the server: run checks, and print what they found
//	trial hold <seconds>    on the server: keep two sandboxes, for `outside`
//	trial sweep             on the server: end every sandbox of the trial
//	trial outside <target>  from the internet: try to reach the server
//	trial helper            in the machine: take files and run commands
//	trial probe <target>    in the machine: try to get out
//	trial standin           on one machine: the half of AWS that floci lacks
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: trial check | hold | sweep | outside | helper | probe | standin")
		os.Exit(2)
	}
	args := os.Args[2:]
	var err error
	switch os.Args[1] {
	case "check":
		err = check(ctx, args)
	case "hold":
		err = hold(ctx, args)
	case "sweep":
		err = sweep(ctx)
	case "outside":
		err = outside(ctx, args)
	case "helper":
		err = helper(ctx)
	case "probe":
		err = probe(ctx, args)
	case "standin":
		err = standin(ctx)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "trial:", err)
		os.Exit(1)
	}
}

// env returns an environment variable, or other when it is not set.
func env(name, other string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return other
}
