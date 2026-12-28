package main

// The applications that share a service (RFC 0036).

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

const appUsage = `usage: aw app <command>

  add <name> [flags]          add an application, and print its key
  list                        list the applications
  set <name> [flags]          change what is given with the flags
  new-key <name>              a second key, to replace the first with; both work
  drop-key <name> <number>    a key stops working
  remove <name>               its keys stop working and its sessions end; their record stays

Flags of add and set:
  --webhook https://...       the address to tell when its sessions start, are idle and end; prints a new
                              secret to check the messages with; "" is none
  --cap 200                   the most its sessions may cost in a calendar month, in US dollars; 0 is no cap
  --sessions 10               how many sessions it may have at once, waiting ones included; 0 is no limit
  --upstream main,cheap       the upstream profiles its sessions may name; "" is the default one only

They go to the aw serve on this machine, or to the fleet's server at AW_FLEET, with the owner's key.`

func appCmd(ctx context.Context, args []string) error {
	wrong := errors.New(appUsage)
	if len(args) == 0 {
		return wrong
	}
	cmd, args := args[0], args[1:]
	want, known := map[string]int{"add": 1, "list": 0, "set": 1, "new-key": 1, "drop-key": 2, "remove": 1}[cmd]
	if !known {
		return wrong
	}
	// Its names come first, then its flags.
	var names []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		names, args = append(names, args[0]), args[1:]
	}
	if len(names) != want {
		return wrong
	}
	var change aw.ChangeAppRequest
	fs := flag.NewFlagSet("app "+cmd, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), appUsage) }
	if cmd == "add" || cmd == "set" {
		fs.Func("cap", "", func(s string) error {
			usd, err := strconv.ParseFloat(strings.TrimPrefix(s, "$"), 64)
			change.CapUSD = &usd
			return err
		})
		fs.Func("webhook", "", func(s string) error {
			change.Webhook = &s
			return nil
		})
		fs.Func("sessions", "", func(s string) error {
			n, err := strconv.Atoi(s)
			change.Sessions = &n
			return err
		})
		fs.Func("upstream", "", func(s string) error {
			ups := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
			change.Upstreams = &ups
			return nil
		})
	}
	fs.Parse(args)
	if fs.NArg() > 0 || cmd == "set" && fs.NFlag() == 0 {
		return wrong
	}

	server := cmp.Or(os.Getenv("AW_FLEET"), "http://127.0.0.1:7171")
	c, err := ownersClient(server)
	if err != nil {
		return err
	}
	if err := runApp(ctx, c, cmd, names, change); err != nil {
		if no := (*aw.APIError)(nil); errors.As(err, &no) {
			return err
		}
		return fmt.Errorf("the service at %s: %w (for a fleet, set AW_FLEET to its server's address)", server, err)
	}
	return nil
}

func runApp(ctx context.Context, c *aw.Client, cmd string, names []string, change aw.ChangeAppRequest) error {
	switch cmd {
	case "add":
		req := aw.CreateAppRequest{Name: names[0]}
		if change.Sessions != nil {
			req.Sessions = *change.Sessions
		}
		if change.CapUSD != nil {
			req.CapUSD = *change.CapUSD
		}
		if change.Webhook != nil {
			req.Webhook = *change.Webhook
		}
		if change.Upstreams != nil {
			req.Upstreams = *change.Upstreams
		}
		app, err := c.CreateApp(ctx, req)
		if err != nil {
			return err
		}
		printKey(app.Name, 1, app.Key)
		printSecret(app.App)
	case "list":
		list, err := c.Apps(ctx)
		if err != nil {
			return err
		}
		return printApps(ctx, c, list)
	case "set":
		app, err := c.ChangeApp(ctx, names[0], change)
		if err != nil {
			return err
		}
		printSecret(*app)
		return printApps(ctx, c, []aw.App{*app})
	case "new-key":
		k, err := c.NewAppKey(ctx, names[0])
		if err != nil {
			return err
		}
		printKey(names[0], k.Number, k.Key)
		fmt.Println("The other key still works. When nothing uses it any more, drop it: aw app drop-key", names[0], "<number>")
	case "drop-key":
		number, err := strconv.Atoi(names[1])
		if err != nil {
			return errors.New("a key is named by its number: see aw app list")
		}
		return c.DropAppKey(ctx, names[0], number)
	case "remove":
		return c.RemoveApp(ctx, names[0])
	}
	return nil
}

func printKey(app string, number int, key string) {
	fmt.Printf("Key %d of %s, which is not shown again:\n\n  %s\n\n", number, app, key)
}

func printSecret(app aw.App) {
	if app.WebhookSecret != "" {
		fmt.Printf("The secret to check webhooks with, which is not shown again:\n\n  %s\n\n", app.WebhookSecret)
	}
}

func printApps(ctx context.Context, c *aw.Client, list []aw.App) error {
	used, err := c.Usage(ctx, aw.UsageQuery{GroupBy: "app"})
	if err != nil {
		return err
	}
	spent := map[string]float64{}
	for _, u := range used.Groups {
		spent[u.Group] = u.CostUSD
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSPENT THIS MONTH\tCAP\tSESSIONS AT ONCE\tUPSTREAMS\tWEBHOOK\tKEYS\tADDED")
	for _, a := range list {
		sessions, limit := "no limit", "none"
		if a.CapUSD > 0 {
			limit = fmt.Sprintf("$%.2f", a.CapUSD)
		}
		if a.Sessions > 0 {
			sessions = strconv.Itoa(a.Sessions)
		}
		var keys []string
		for _, k := range a.Keys {
			keys = append(keys, fmt.Sprintf("%d (%s)", k.Number, k.CreatedAt.Local().Format(time.DateOnly)))
		}
		fmt.Fprintf(tw, "%s\t$%.2f\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Name, spent[a.Name], limit, sessions, cmp.Or(strings.Join(a.Upstreams, ", "), "the default"),
			cmp.Or(a.Webhook, "none"),
			cmp.Or(strings.Join(keys, ", "), "none"), a.CreatedAt.Local().Format(time.DateTime))
	}
	return tw.Flush()
}
