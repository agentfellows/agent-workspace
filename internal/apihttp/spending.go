package apihttp

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Cap keeps what each application spends in a month under its cap (RFC 0036).
// The gateway stops every session at its budget. So when the budgets fit under
// the cap, what is spent does too.
type Cap struct {
	Apps apps.Store
	// Live returns the sessions of an application that may still spend, each
	// with the budget it was created with. Every one has been recorded, or is
	// still in what SetAside holds.
	Live func(ctx context.Context, app string) (map[string]float64, error)

	mu   sync.Mutex
	held map[string]map[string]float64 // by application and session, until recorded
}

func dollars(usd float64) string {
	if usd > 0 && usd < 0.01 {
		return fmt.Sprintf("$%.4f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

// SetAside keeps budget for a session of the caller that is being created, or
// for its next turn. release is to be called when the session is live and that
// is on record, or when it did not start. When the budget does not fit, the
// request is answered and ok is false.
func (c *Cap) SetAside(w http.ResponseWriter, r *http.Request, session string, budget float64) (release func(), ok bool) {
	app := Caller(r.Context())
	if app.CapUSD == 0 {
		return func() {}, true
	}
	if budget <= 0 {
		WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "this application has a spending cap, so each of its sessions and turns needs budget.cost_usd")
		return nil, false
	}
	// One at a time: two that fit one by one may not fit together.
	c.mu.Lock()
	defer c.mu.Unlock()
	fits := func(spent, reserved float64) bool {
		return spent+reserved+budget <= app.CapUSD+1e-9 // sums of floating point numbers
	}
	spent, reserved, err := c.count(r.Context(), app.Name)
	// A call made during a count is in it twice, and could refuse what fits.
	// So it is counted again, until nothing moved, a few times at most.
	for try := 0; err == nil && !fits(spent, reserved) && try < 5; try++ {
		wasSpent, wasReserved := spent, reserved
		if spent, reserved, err = c.count(r.Context(), app.Name); spent == wasSpent && reserved == wasReserved {
			break
		}
	}
	if err != nil {
		WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return nil, false
	}
	if !fits(spent, reserved) {
		WriteError(w, http.StatusPaymentRequired, aw.CodeSpendCap, fmt.Sprintf(
			"this application may spend %s a month: %s is spent, its running and waiting sessions may still spend %s, and this budget is %s",
			dollars(app.CapUSD), dollars(spent), dollars(reserved), dollars(budget)))
		return nil, false
	}
	if c.held == nil {
		c.held = map[string]map[string]float64{}
	}
	if c.held[app.Name] == nil {
		c.held[app.Name] = map[string]float64{}
	}
	c.held[app.Name][session] = budget
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.held[app.Name], session)
	}, true
}

// count returns what an application spent this month, and what its sessions may
// still spend. The order matters: what moves from one to the other meanwhile is
// counted twice, and never not at all. Cap.mu is held.
func (c *Cap) count(ctx context.Context, app string) (spent, reserved float64, err error) {
	live, err := c.Live(ctx, app)
	if err != nil {
		return 0, 0, err
	}
	for id, budget := range live {
		may, err := c.Apps.MaySpend(ctx, id, budget)
		if err != nil {
			return 0, 0, err
		}
		reserved += max(may, c.held[app][id])
	}
	for id, budget := range c.held[app] {
		if _, counted := live[id]; !counted {
			reserved += budget
		}
	}
	from, to := month(time.Now())
	rows, err := c.Apps.Usage(ctx, apps.UsageQuery{App: app, From: from, To: to})
	if err != nil {
		return 0, 0, err
	}
	for _, u := range rows {
		spent += u.CostUSD
	}
	return spent, reserved, nil
}

// month is the calendar month that at is in, in UTC.
func month(at time.Time) (from, to time.Time) {
	from = time.Date(at.UTC().Year(), at.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	return from, from.AddDate(0, 1, 0)
}

var labelName = regexp.MustCompile(`^[a-z0-9_.-]{1,40}$`)

// GetUsage answers with what the caller's sessions used.
func (c *Cap) GetUsage(w http.ResponseWriter, r *http.Request) {
	query := apps.UsageQuery{App: Caller(r.Context()).Name}
	query.From, query.To = month(time.Now())
	for _, d := range []struct {
		name string
		to   *time.Time
	}{{"from", &query.From}, {"to", &query.To}} {
		if s := r.URL.Query().Get(d.name); s != "" {
			at, err := time.Parse(time.DateOnly, s)
			if err != nil {
				WriteError(w, http.StatusBadRequest, aw.CodeInvalid, d.name+" must be a day such as 2026-12-31")
				return
			}
			*d.to = at
		}
	}
	by := r.URL.Query().Get("group_by")
	label, isLabel := strings.CutPrefix(by, "label:")
	switch {
	case isLabel && labelName.MatchString(label):
		query.By, query.Label = apps.ByLabel, label
	case by == "" || by == string(apps.ByDay) || by == string(apps.ByModel) || by == string(apps.ByApp):
		query.By = apps.UsageBy(by)
	default:
		WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "group_by must be day, model, app or label:NAME")
		return
	}
	rep := aw.UsageReport{From: query.From.Format(time.DateOnly), To: query.To.Format(time.DateOnly), Groups: []aw.Usage{}}
	groups, err := c.Apps.Usage(r.Context(), query)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
		return
	}
	if by != "" {
		rep.Groups = append(rep.Groups, groups...)
		// By itself: a session may be in several groups.
		query.By = ""
		if groups, err = c.Apps.Usage(r.Context(), query); err != nil {
			WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
	}
	if len(groups) > 0 {
		rep.Total = groups[0]
	}
	WriteJSON(w, http.StatusOK, rep)
}
