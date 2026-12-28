package apihttp

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Guard is the API behind its keys. Every address is added with who may call
// it, and that is checked here, before its handler runs. A handler never
// checks a key, or whose a session is.
type Guard struct {
	OwnerKey string
	Apps     apps.Store // nil for a service that only its owner calls
	// AppOf returns the application a session belongs to, "" for the owner.
	AppOf func(ctx context.Context, sessionID string) (app string, found bool, err error)

	mux       http.ServeMux
	addresses []Address
}

type callerKey struct{}

// Caller is the application that made a request. Its name is "" for the owner.
func Caller(ctx context.Context) aw.App {
	app, _ := ctx.Value(callerKey{}).(aw.App)
	return app
}

// MaySee reports whether the caller may see something that belongs to app.
func MaySee(ctx context.Context, app string) bool {
	c := Caller(ctx)
	return c.Name == "" || c.Name == app
}

// Who may call an address.
type Who int

const (
	OwnerOnly Who = iota
	// AnyApp is for what every application may call. The handler answers with
	// what is Caller's only.
	AnyApp
	// SessionsApp is for an address with a session's {id}: the application it
	// belongs to. For any other the session does not exist.
	SessionsApp
)

// Address is one address of the API.
type Address struct {
	Pattern string // as http.ServeMux takes it
	Who     Who
}

// Addresses are all that were added.
func (g *Guard) Addresses() []Address { return g.addresses }

func (g *Guard) Add(who Who, pattern string, h http.HandlerFunc) {
	g.addresses = append(g.addresses, Address{pattern, who})
	g.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if app := Caller(r.Context()).Name; app != "" && !g.may(w, r, who, app) {
			return
		}
		h(w, r)
	})
}

// may answers the request itself when app may not make it.
func (g *Guard) may(w http.ResponseWriter, r *http.Request, who Who, app string) bool {
	switch who {
	case AnyApp:
		return true
	case SessionsApp:
		id := r.PathValue("id")
		of, found, err := g.AppOf(r.Context(), id)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return false
		}
		if !found || of != app {
			NoSession(w, id) // the same for both: nothing says that it exists
			return false
		}
		return true
	default:
		WriteError(w, http.StatusForbidden, aw.CodeForbidden, "only the owner's key may do this")
		return false
	}
}

// ServeHTTP lets in who has a key that works.
func (g *Guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case !ok || key == "":
	case g.OwnerKey != "" && subtle.ConstantTimeCompare([]byte(key), []byte(g.OwnerKey)) == 1:
		g.mux.ServeHTTP(w, r)
		return
	case g.Apps != nil:
		app, found, err := g.Apps.AppWithKey(r.Context(), apps.HashKey(key))
		if err != nil {
			WriteError(w, http.StatusInternalServerError, aw.CodeInternal, err.Error())
			return
		}
		if found {
			g.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, app)))
			return
		}
	}
	WriteError(w, http.StatusUnauthorized, aw.CodeUnauthorized, "a valid API key is required: Authorization: Bearer <key>")
}
