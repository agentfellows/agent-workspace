package relay

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
)

//go:embed web
var web embed.FS

// message is one WebSocket message to a page: the terminal's output as it
// is, or JSON.
type message struct {
	binary bool
	data   []byte
}

func jsonMessage(v any) message {
	b, _ := json.Marshal(v) // every type here marshals
	return message{data: b}
}

type welcome struct {
	Type    string `json:"type"` // "welcome"
	Session string `json:"session"`
	Name    string `json:"name"`
	Role    Role   `json:"role"`
	Paste   bool   `json:"paste"`
	// Lease connects again. Only a page of another site is given it here:
	// the service's own page has it in a cookie scripts cannot read.
	Lease string `json:"lease,omitempty"`
	Size
}

// hello is the first message a page sends.
type hello struct {
	Token string `json:"token"`
	Lease string `json:"lease"`
	// Code is what a person typed over SSH, and nothing from a page.
	Code string `json:"code,omitempty"`
	Size
}

// client is one connected page.
type client struct {
	id        int64
	role      Role
	transport string
	out       chan message
	end       chan string // why the relay closes it; holds one
}

func newClient(role Role) *client {
	return &client{role: role, transport: "websocket", out: make(chan message, queueLimit), end: make(chan string, 1)}
}

func (c *client) queue(m message) bool {
	select {
	case c.out <- m:
		return true
	default:
		return false
	}
}

// letGo is a reason to close that the page is not told (RFC 0034).
const letGo = "let go"

// bye asks the connection to close, after what is queued. Only the first
// reason counts.
func (c *client) bye(reason string) {
	select {
	case c.end <- reason:
	default:
	}
}

// Handler serves the pages of every shared session.
type Handler struct {
	// Find returns the relay of a session this service runs, or nil.
	Find func(id string) *Relay
	// PublicURL is where browsers reach the service when it is not the
	// address they ask for, such as behind a proxy. May be nil.
	PublicURL *url.URL
	// EmbedOrigins are the other sites whose pages may connect.
	EmbedOrigins []string
	// Fronted is for a worker of a fleet (RFC 0035). Every request then comes
	// from the fleet's server, which has checked where the page is from, and
	// says it in OwnPageHeader. PublicURL and EmbedOrigins are not used.
	Fronted bool
}

// OwnPageHeader is "true" when the page asking is the service's own.
const OwnPageHeader = "Agent-Workspace-Own-Page"

// Register adds the pages to mux. None needs the service's API key: a page
// has a token, for one session, and nothing else.
func (h *Handler) Register(mux *http.ServeMux) {
	assets, _ := fs.Sub(web, "web")
	mux.Handle("GET /share/", secure(http.StripPrefix("/share/", http.FileServerFS(assets))))
	for path, role := range map[string]Role{"join": Participant, "watch": Observer} {
		mux.Handle("GET /"+path+"/{id}", secure(http.HandlerFunc(page)))
		mux.Handle("POST /"+path+"/{id}/token", secure(h.redeem(path, role)))
		mux.Handle("GET /"+path+"/{id}/attach", h.attach(path, role))
	}
}

// Link is the page for a session. The token follows #, which a browser
// keeps to itself: it is in no request, so in no log.
func Link(base *url.URL, id string, role Role, secret string) string {
	path := "join"
	if role == Observer {
		path = "watch"
	}
	return strings.TrimSuffix(base.String(), "/") + "/" + path + "/" + id + "#" + secret
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// xterm.js writes its colours as inline styles; no inline script runs.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		// The files are the same for everyone, and an application's page
		// loads the terminal from here.
		if strings.HasPrefix(r.URL.Path, "/share/") {
			h.Set("Access-Control-Allow-Origin", "*")
		}
		next.ServeHTTP(w, r)
	})
}

// page is the same for every session, known or not, so it says nothing
// about which exist.
func page(w http.ResponseWriter, r *http.Request) {
	b, _ := web.ReadFile("web/index.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func cookieName(path, id string) string { return "aw_" + path + "_" + id }

// MayConnect says whether the page that asks is the service's own, or one of
// EmbedOrigins.
func (h *Handler) MayConnect(r *http.Request) (own, may bool) {
	own = h.sameOrigin(r)
	return own, own || h.Fronted || slices.Contains(h.EmbedOrigins, r.Header.Get("Origin"))
}

// sameOrigin refuses a request another site's page makes with the visitor's
// cookie. A request with no Origin does not come from a page.
func (h *Handler) sameOrigin(r *http.Request) bool {
	if h.Fronted {
		return r.Header.Get(OwnPageHeader) == "true"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && (strings.EqualFold(u.Host, r.Host) || h.PublicURL != nil && strings.EqualFold(u.Host, h.PublicURL.Host))
}

// redeem exchanges a link's token for a cookie holding a lease.
func (h *Handler) redeem(path string, role Role) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		if !h.sameOrigin(r) || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil {
			Refuse(w, http.StatusBadRequest, "invalid", "the request is not one this page makes")
			return
		}
		id := r.PathValue("id")
		rl := h.Find(id)
		err := ErrUnknownToken // the same for a session that is not there
		var lease string
		if rl != nil {
			lease, err = rl.Redeem(role, body.Token)
		}
		if err != nil {
			Refuse(w, http.StatusForbidden, code(err), err.Error())
			return
		}
		https := h.Fronted && r.Header.Get("X-Forwarded-Proto") == "https" || r.TLS != nil || h.PublicURL != nil && h.PublicURL.Scheme == "https"
		http.SetCookie(w, &http.Cookie{Name: cookieName(path, id), Value: lease, Path: "/" + path + "/" + id,
			HttpOnly: true, Secure: https, SameSite: http.SameSiteStrictMode, MaxAge: 7 * 24 * 3600})
		w.WriteHeader(http.StatusNoContent)
	}
}

// Refuse answers a page in the form it reads.
func Refuse(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

const (
	writeWait = 10 * time.Second
	pingEvery = 20 * time.Second
	maxInput  = 1 << 20 // a large paste
)

// attach is the WebSocket a page keeps open.
func (h *Handler) attach(path string, role Role) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		own, may := h.MayConnect(r)
		if !may {
			Refuse(w, http.StatusForbidden, "origin", "this site's pages may not connect: see aw serve --embed-origin")
			return
		}
		// The origin is checked above, which also knows PublicURL.
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return // Accept has answered
		}
		defer ws.CloseNow()
		ws.SetReadLimit(maxInput)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		// The first message says who this is and how large its terminal is.
		var first hello
		hctx, hcancel := context.WithTimeout(ctx, writeWait)
		typ, p, err := ws.Read(hctx)
		hcancel()
		if err != nil || typ != websocket.MessageText || json.Unmarshal(p, &first) != nil {
			_ = ws.Close(websocket.StatusPolicyViolation, "expected hello")
			return
		}
		rl := h.Find(r.PathValue("id"))
		lease, give := first.Lease, ""
		if own && lease == "" && first.Token == "" {
			if c, err := r.Cookie(cookieName(path, r.PathValue("id"))); err == nil {
				lease = c.Value
			}
		}
		err = ErrUnknownToken
		key, ssh := h.overSSH(r)
		switch {
		case rl == nil:
		case ssh && first.Code != "":
			err = rl.RedeemCode(first.Code, key)
		case ssh:
			if rl.keyLeased(key) {
				err = nil
			}
		case first.Token != "":
			if lease, err = rl.Redeem(role, first.Token); err == nil {
				give = lease
			}
		case rl.leased(role, lease):
			err = nil
		}
		c := newClient(role)
		if ssh {
			c.transport = "ssh"
		}
		if err == nil {
			err = rl.connect(c, first.Size, give)
		}
		if err != nil && rl != nil && rl.isAway() {
			return // not refused: the page tries again, and finds the next relay
		}
		if err != nil {
			b := jsonMessage(map[string]string{"type": "refused", "code": code(err), "message": err.Error()})
			_ = ws.Write(ctx, websocket.MessageText, b.data)
			_ = ws.Close(websocket.StatusPolicyViolation, code(err))
			return
		}
		defer rl.disconnect(c)
		go func() {
			defer cancel()
			c.write(ctx, ws)
		}()
		for {
			typ, p, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if role == Observer {
				continue // read, so that pings are answered, and ignored
			}
			if typ == websocket.MessageBinary {
				rl.input(c, p)
				continue
			}
			var s Size
			if json.Unmarshal(p, &s) == nil && s.Cols > 0 && s.Rows > 0 {
				rl.resize(c, s)
			}
		}
	}
}

// code is an error's name for a page.
func code(err error) string {
	switch {
	case errors.Is(err, ErrUsedToken):
		return "used"
	case errors.Is(err, ErrExpiredToken):
		return "expired"
	case errors.Is(err, ErrEnded):
		return "ended"
	case errors.Is(err, errFull):
		return "full"
	}
	return "unknown"
}

// write sends what is queued until the connection or the relay ends it.
func (c *client) write(ctx context.Context, ws *websocket.Conn) {
	send := func(m message) bool {
		typ := websocket.MessageText
		if m.binary {
			typ = websocket.MessageBinary
		}
		wctx, cancel := context.WithTimeout(ctx, writeWait)
		defer cancel()
		return ws.Write(wctx, typ, m.data) == nil
	}
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case m := <-c.out:
			if !send(m) {
				return
			}
		case reason := <-c.end:
			if reason == letGo {
				return
			}
			for reason != "slow" { // the rest of the queue first
				select {
				case m := <-c.out:
					if !send(m) {
						return
					}
					continue
				default:
				}
				break
			}
			send(jsonMessage(map[string]string{"type": "bye", "reason": reason}))
			_ = ws.Close(websocket.StatusNormalClosure, reason)
			return
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, writeWait)
			err := ws.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
