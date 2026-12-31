// Package apihttp is what the services that speak the public API share: how
// they read a request, answer it and check the key.
package apihttp

import (
	"encoding/json"
	"fmt"
	"net/http"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// maxBody bounds a request's body.
const maxBody = 1 << 20

// Decode reads r's JSON body into v. When it cannot, it answers so and
// returns false.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		WriteError(w, http.StatusBadRequest, aw.CodeInvalid, "request body: "+err.Error())
		return false
	}
	return true
}

// WriteJSON answers with v.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError answers with an error of the public API.
func WriteError(w http.ResponseWriter, status int, code, msg string) {
	var body aw.ErrorBody
	body.Error.Code, body.Error.Message = code, msg
	WriteJSON(w, status, body)
}

// NoWorkspace answers for a workspace that is not the caller's, or not there.
func NoWorkspace(w http.ResponseWriter, name string) {
	WriteError(w, http.StatusNotFound, aw.CodeNotFound, fmt.Sprintf("no workspace %q", name))
}

// WorkspaceApp is whose workspace a request is about: an application's own,
// whatever it asks for, and for the owner the application in ?app=, or none.
func WorkspaceApp(r *http.Request) string {
	if app := Caller(r.Context()).Name; app != "" {
		return app
	}
	return r.URL.Query().Get("app")
}

// NoSession answers for a session that is not there. One that the caller may
// not see is answered the same.
func NoSession(w http.ResponseWriter, id string) {
	WriteError(w, http.StatusNotFound, aw.CodeNotFound, "no session "+id)
}
