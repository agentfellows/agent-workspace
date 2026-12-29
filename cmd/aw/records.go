package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/replay"
	"github.com/agentfellows/agent-workspace/internal/session"
	"github.com/agentfellows/agent-workspace/internal/tui"
	"github.com/agentfellows/agent-workspace/internal/workspace"
)

// pricesPath is the file whose rows are merged over the built-in price table.
func pricesPath() string {
	if p := os.Getenv("AW_PRICES"); p != "" {
		return p
	}
	return filepath.Join(home(), "prices.toml")
}

func pricesCmd(args []string) error {
	prices, err := gateway.LoadPrices(pricesPath())
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	const row = "%s\t%.4g\t%.4g\t%.4g\t%.4g\t%.4g\t%s\n"
	fmt.Fprintln(tw, "MODEL PREFIX\tINPUT\tOUTPUT\tCACHE READ\tWRITE 5M\tWRITE 1H\tFROM")
	switch len(args) {
	case 0:
		entries := append([]gateway.PriceEntry(nil), prices.Entries...)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Prefix < entries[j].Prefix })
		for _, e := range entries {
			r := e.Rates
			fmt.Fprintf(tw, row, e.Prefix, r.Input, r.Output, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h, e.Origin)
		}
	case 1:
		r, known := prices.RatesFor(args[0])
		from := "table"
		if !known {
			from = "unknown model: charged the highest rate in the table"
		}
		fmt.Fprintf(tw, row, args[0], r.Input, r.Output, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h, from)
	default:
		return errors.New("usage: aw prices [model-id]")
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\nUS dollars per million tokens. Built-in rows checked %s.", prices.Updated)
	if prices.UserPath != "" {
		fmt.Printf(" Overrides from %s.", prices.UserPath)
	} else {
		fmt.Printf(" No overrides (%s not found).", pricesPath())
	}
	fmt.Println()
	return nil
}

func watchCmd(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: aw watch <session-id>")
	}
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	id, err := findSession(st, args[0])
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(tui.NewWatch(st, id), tea.WithAltScreen()).Run()
	return err
}

// findSession returns the ID of the session a person means: the whole ID or
// its first few characters, in either case, when only one session has them.
func findSession(st ledger.Store, given string) (string, error) {
	ids, err := st.Sessions()
	if err != nil {
		return "", err
	}
	if slices.Contains(ids, given) {
		return given, nil
	}
	var found []string
	for _, id := range ids {
		if given != "" && strings.HasPrefix(id, strings.ToUpper(given)) {
			found = append(found, id)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("session %s: not found", given)
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("%d sessions begin with %s: give more of the ID, such as %s", len(found), given, found[0])
}

func sessionsCmd() error {
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	ids, err := st.Sessions()
	if err != nil {
		return err
	}
	var states []replay.State
	for _, id := range ids {
		evs, err := st.Events(id, 0)
		if err != nil {
			return err
		}
		states = append(states, replay.Fold(evs))
	}
	sort.Slice(states, func(i, j int) bool { return states[i].CreatedAt.After(states[j].CreatedAt) })

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tOUTCOME\tCREATED\tREQUESTS\tTOKENS\tCOST")
	for _, s := range states {
		outcome := string(s.Outcome)
		if outcome == "" {
			outcome = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t$%.4f\n", s.ID, s.Created.Name, s.Status, outcome,
			s.CreatedAt.Local().Format(time.DateTime), s.Totals.Requests, s.Totals.Tokens, s.Totals.CostUSD)
	}
	return tw.Flush()
}

func workspacesCmd() error {
	root := session.WorkspacesDir(home())
	list, err := workspace.Local{Root: root}.List()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tSESSIONS\tCREATED\tLAST USED\tLAST SESSION\tFILLED FROM")
	ofApps := false
	for _, w := range list {
		if w.App != "" {
			ofApps, w.Name = true, w.App+"/"+w.Name
		}
		state, last, from := "free", "-", "-"
		if w.InUse {
			state = "in use"
		}
		if !w.LastUsedAt.IsZero() {
			last = w.LastUsedAt.Local().Format(time.DateTime)
		}
		if w.Repository != "" {
			from = w.Repository
		}
		lastSession := w.LastSession
		if lastSession == "" {
			lastSession = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", w.Name, state, w.Sessions,
			w.CreatedAt.Local().Format(time.DateTime), last, lastSession, from)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Printf("\nFiles are in %s/<name>/files\n", root)
	if ofApps {
		fmt.Printf("Those of an application are in %s/.apps/<application>/<name>/files\n", root)
	}
	return nil
}

func eventsCmd(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: aw events <session-id>")
	}
	st, err := session.OpenStore(home())
	if err != nil {
		return err
	}
	defer st.Close()
	id, err := findSession(st, args[0])
	if err != nil {
		return err
	}
	evs, err := st.Events(id, 0)
	if err != nil {
		return err
	}
	// One JSON event per line, as the ledger files were before the store.
	w := bufio.NewWriter(os.Stdout)
	for _, ev := range evs {
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		w.Write(append(line, '\n'))
	}
	return w.Flush()
}

func manifestCmd(args []string) error {
	if len(args) != 2 || args[0] != "validate" {
		return errors.New("usage: aw manifest validate <file>")
	}
	m, err := manifest.Load(args[1])
	if err != nil {
		return err
	}
	fmt.Printf("ok: %s (%s, harnesses %v)\n", m.Name, m.Duration, m.Agent.Harnesses)
	return nil
}
