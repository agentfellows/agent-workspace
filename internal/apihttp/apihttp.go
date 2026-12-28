// Package apihttp is what the services that speak the public API share: how
// they read a request, answer it and check the key.
package apihttp

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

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

// Authenticate passes on to next only the requests that carry key.
func Authenticate(key string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || key == "" || subtle.ConstantTimeCompare([]byte(got), []byte(key)) != 1 {
			WriteError(w, http.StatusUnauthorized, aw.CodeUnauthorized, "a valid API key is required: Authorization: Bearer <key>")
			return
		}
		next.ServeHTTP(w, r)
	})
}
