// Package tui holds the terminal interfaces: a live, read-only view of a
// session built from its ledger.
package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/replay"
)

const (
	pollEvery  = 500 * time.Millisecond
	feedLength = 12
)

var (
	titleStyle = lipgloss.NewStyle().Bold(true)
	dimStyle   = lipgloss.NewStyle().Faint(true)
	warnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	badStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	boxStyle   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
)

// Watch is the Bubble Tea model for `aw watch`.
type Watch struct {
	ledger  ledger.Reader
	id      string
	lastSeq int64
	state   replay.State
	feed    []ledger.Event
	err     error
	width   int
	now     time.Time
}

// NewWatch watches one session's ledger.
func NewWatch(r ledger.Reader, sessionID string) Watch {
	return Watch{ledger: r, id: sessionID, now: time.Now(), width: 72}
}

type tickMsg time.Time

func tick() tea.Cmd { return tea.Tick(pollEvery, func(t time.Time) tea.Msg { return tickMsg(t) }) }

func (w Watch) Init() tea.Cmd { return tea.Batch(w.poll, tick()) }

// poll reads any new ledger events.
func (w Watch) poll() tea.Msg {
	evs, err := w.ledger.Events(w.id, w.lastSeq)
	return pollMsg{evs: evs, err: err}
}

type pollMsg struct {
	evs []ledger.Event
	err error
}

func (w Watch) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return w, tea.Quit
		}
	case tea.WindowSizeMsg:
		w.width = msg.Width
	case tickMsg:
		w.now = time.Time(msg)
		return w, tea.Batch(w.poll, tick())
	case pollMsg:
		w.err = msg.err
		for _, ev := range msg.evs {
			if ev.Seq <= w.lastSeq {
				continue // a poll that overlapped an earlier one
			}
			w.lastSeq = ev.Seq
			w.state.Apply(ev)
			w.feed = append(w.feed, ev)
		}
		if n := len(w.feed); n > feedLength {
			w.feed = w.feed[n-feedLength:]
		}
	}
	return w, nil
}

func (w Watch) View() string {
	s := w.state
	inner := max(w.width-2, 44) // box width excluding border
	cw := inner - 2             // content width excluding padding
	var b strings.Builder

	name := s.Created.Name
	if name == "" {
		name = "(waiting for session)"
	}
	fmt.Fprintf(&b, "%s  %s\n", titleStyle.Render(name), dimStyle.Render(s.ID))
	fmt.Fprintf(&b, "%s   harness %s · sandbox %s\n", w.statusLine(), s.Created.Harness, s.Created.Sandbox)
	b.WriteString("\n")

	bu := s.Created.Budget
	b.WriteString(meter("tokens", float64(s.Totals.Tokens), float64(bu.Tokens), cw,
		fmt.Sprintf("%s / %s", humanInt(s.Totals.Tokens), limit(humanInt(bu.Tokens), bu.Tokens > 0))))
	b.WriteString(meter("cost  ", s.Totals.CostUSD, bu.CostUSD, cw,
		fmt.Sprintf("$%.2f / %s", s.Totals.CostUSD, limit(fmt.Sprintf("$%.2f", bu.CostUSD), bu.CostUSD > 0))))
	fmt.Fprintf(&b, "requests %d\n", s.Totals.Requests)

	if s.Exhausted {
		b.WriteString(badStyle.Render("budget exhausted: further model requests are rejected") + "\n")
	}
	if len(s.Unenforced) > 0 {
		b.WriteString(warnStyle.Render("not enforced: "+strings.Join(s.Unenforced, ", ")) + "\n")
	}

	b.WriteString("\n" + dimStyle.Render("recent events") + "\n")
	for _, ev := range w.feed {
		fmt.Fprintf(&b, "%s  %-18s %s\n", dimStyle.Render(ev.Time.Local().Format("15:04:05")), ev.Type, summarize(ev, cw-29))
	}
	if w.err != nil {
		b.WriteString(badStyle.Render(w.err.Error()) + "\n")
	}
	return boxStyle.Width(inner).Render(strings.TrimRight(b.String(), "\n")) + "\n" + dimStyle.Render("q to quit") + "\n"
}

func (w Watch) statusLine() string {
	s := w.state
	switch s.Status {
	case replay.StatusRunning:
		return okStyle.Render("● running") + "  " + clock(s.Remaining(w.now)) + " remaining"
	case replay.StatusExpired:
		return badStyle.Render("■ expired")
	case replay.StatusWaiting:
		return dimStyle.Render("◌ waiting for its participant") + "  " + clock(max(s.JoinBy.Sub(w.now), 0)) + " until it ends"
	case replay.StatusIdle:
		return dimStyle.Render("◌ idle") + "  " + clock(max(s.IdleUntil.Sub(w.now), 0)) + " until it ends"
	case replay.StatusEnded:
		return dimStyle.Render("■ ended")
	case replay.StatusCreated:
		return warnStyle.Render("○ preparing")
	}
	return dimStyle.Render("…")
}

func meter(label string, used, total float64, width int, text string) string {
	barW := max(width-len(label)-lipgloss.Width(text)-3, 10)
	frac := 0.0
	if total > 0 {
		frac = min(used/total, 1)
	}
	filled := int(frac * float64(barW))
	style := okStyle
	switch {
	case frac >= 1:
		style = badStyle
	case frac >= 0.8:
		style = warnStyle
	}
	bar := style.Render(strings.Repeat("█", filled)) + dimStyle.Render(strings.Repeat("░", barW-filled))
	return fmt.Sprintf("%s %s  %s\n", label, bar, text)
}

func limit(s string, ok bool) string {
	if !ok {
		return "∞"
	}
	return s
}

func clock(d time.Duration) string {
	d = d.Round(time.Second)
	return fmt.Sprintf("%02d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

func humanInt(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func summarize(ev ledger.Event, width int) string {
	if len(ev.Data) == 0 {
		return ""
	}
	var s string
	if ev.Type == ledger.BudgetConsumed {
		var c struct {
			Model   string  `json:"model"`
			Tokens  int64   `json:"tokens"`
			CostUSD float64 `json:"cost_usd"`
		}
		if json.Unmarshal(ev.Data, &c) == nil {
			s = fmt.Sprintf("%s  +%s tok  +$%.4f", c.Model, humanInt(c.Tokens), c.CostUSD)
		}
	}
	if s == "" {
		s = string(ev.Data)
	}
	if r := []rune(s); width > 1 && len(r) > width {
		s = string(r[:width-1]) + "…"
	}
	return dimStyle.Render(s)
}
