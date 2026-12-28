package apihttp

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/agentfellows/agent-workspace/internal/apps"
	"github.com/agentfellows/agent-workspace/internal/upstream"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// AppManager is how the owner adds applications and changes them, under /v1/apps.
type AppManager struct {
	Apps apps.Store
	// Upstreams are what the service has. When there are none, the workers
	// have their own, and any name is taken.
	Upstreams *upstream.Set
	// EndSessions ends the sessions of an application that was removed, now
	// and any that is being started.
	EndSessions func(app string)
}

// Register adds the addresses.
func (m AppManager) Register(g *Guard) {
	g.Add(OwnerOnly, "POST /v1/apps", m.create)
	g.Add(OwnerOnly, "GET /v1/apps", m.list)
	g.Add(OwnerOnly, "PATCH /v1/apps/{name}", m.change)
	g.Add(OwnerOnly, "DELETE /v1/apps/{name}", m.remove)
	g.Add(OwnerOnly, "POST /v1/apps/{name}/keys", m.addKey)
	g.Add(OwnerOnly, "DELETE /v1/apps/{name}/keys/{number}", m.dropKey)
}

func failApp(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, apps.ErrNoApp), errors.Is(err, apps.ErrNoKey):
		WriteError(w, http.StatusNotFound, aw.CodeNotFound, err.Error())
	case errors.Is(err, apps.ErrTaken), errors.Is(err, apps.ErrTwoKeys):
		WriteError(w, http.StatusConflict, aw.CodeConflict, err.Error())
	default:
		WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
	}
}

// check reports what is wrong with what the owner set.
func (m AppManager) check(a aw.App) error {
	if a.Sessions < 0 {
		return errors.New("sessions must be 0 or more; 0 is no limit")
	}
	if a.CapUSD < 0 {
		return errors.New("cap_usd must be 0 or more; 0 is no cap")
	}
	if a.Webhook != "" {
		if err := apps.ValidWebhook(a.Webhook); err != nil {
			return err
		}
	}
	if m.Upstreams == nil || m.Upstreams.Len() == 0 {
		return nil
	}
	for _, name := range a.Upstreams {
		if !slices.ContainsFunc(m.Upstreams.List(), func(u upstream.Info) bool { return u.Name == name }) {
			return fmt.Errorf("this service has no upstream named %q", name)
		}
	}
	return nil
}

func (m AppManager) create(w http.ResponseWriter, r *http.Request) {
	var req aw.CreateAppRequest
	if !Decode(w, r, &req) {
		return
	}
	app := aw.App{Name: req.Name, Sessions: req.Sessions, CapUSD: req.CapUSD, Upstreams: req.Upstreams, Webhook: req.Webhook}
	if app.Webhook != "" {
		app.WebhookSecret = aw.NewWebhookSecret()
	}
	if err := errors.Join(apps.ValidName(app.Name), m.check(app)); err != nil {
		WriteError(w, http.StatusBadRequest, aw.CodeInvalid, err.Error())
		return
	}
	key, hash := apps.NewKey()
	app, err := m.Apps.AddApp(r.Context(), app, hash)
	if err != nil {
		failApp(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, aw.NewApp{App: app, Key: key})
}

func (m AppManager) list(w http.ResponseWriter, r *http.Request) {
	list, err := m.Apps.Apps(r.Context())
	if err != nil {
		failApp(w, err)
		return
	}
	if list == nil {
		list = []aw.App{}
	}
	WriteJSON(w, http.StatusOK, aw.AppList{Apps: list})
}

func (m AppManager) change(w http.ResponseWriter, r *http.Request) {
	var req aw.ChangeAppRequest
	if !Decode(w, r, &req) {
		return
	}
	var wrong error
	app, err := m.Apps.ChangeApp(r.Context(), r.PathValue("name"), func(a *aw.App) {
		was := *a
		if req.Sessions != nil {
			a.Sessions = *req.Sessions
		}
		if req.CapUSD != nil {
			a.CapUSD = *req.CapUSD
		}
		if req.Upstreams != nil {
			a.Upstreams = *req.Upstreams
		}
		if req.Webhook != nil {
			a.Webhook = *req.Webhook
			if a.Webhook != "" {
				a.WebhookSecret = aw.NewWebhookSecret()
			}
		}
		if wrong = m.check(*a); wrong != nil {
			*a = was
		}
	})
	switch {
	case err != nil:
		failApp(w, err)
	case wrong != nil:
		WriteError(w, http.StatusBadRequest, aw.CodeInvalid, wrong.Error())
	default:
		WriteJSON(w, http.StatusOK, app)
	}
}

func (m AppManager) remove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := m.Apps.RemoveApp(r.Context(), name); err != nil {
		failApp(w, err)
		return
	}
	m.EndSessions(name)
	w.WriteHeader(http.StatusNoContent)
}

func (m AppManager) addKey(w http.ResponseWriter, r *http.Request) {
	key, hash := apps.NewKey()
	k, err := m.Apps.AddAppKey(r.Context(), r.PathValue("name"), hash)
	if err != nil {
		failApp(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, aw.NewAppKey{AppKey: k, Key: key})
}

func (m AppManager) dropKey(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		failApp(w, apps.ErrNoKey)
		return
	}
	if err := m.Apps.DropAppKey(r.Context(), r.PathValue("name"), number); err != nil {
		failApp(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// AppCapacity is how much room there is for an application: c is the
// service's, and it has used sessions, and waiting ones besides.
func AppCapacity(c aw.Capacity, app aw.App, used, waiting int) aw.Capacity {
	c.Used, c.Waiting = used, waiting
	if app.Sessions == 0 {
		return c
	}
	free := max(0, app.Sessions-used-waiting)
	if c.Draining {
		free = 0
	}
	if c.Slots > 0 {
		free = min(free, c.Free)
	}
	if c.Slots == 0 || app.Sessions < c.Slots {
		c.Slots = app.Sessions
	}
	c.Free = free
	return c
}

// AppUpstreams are those of list that an application may use, with its own
// default marked.
func AppUpstreams(list []aw.Upstream, app aw.App) []aw.Upstream {
	if app.Name == "" {
		return list
	}
	byDefault := ""
	for _, u := range list {
		if u.Default {
			byDefault = u.Name
		}
	}
	own, _ := apps.Upstream(app, "", byDefault)
	out := []aw.Upstream{}
	for _, u := range list {
		if _, err := apps.Upstream(app, u.Name, byDefault); err == nil {
			u.Default = u.Name == own
			out = append(out, u)
		}
	}
	return out
}
