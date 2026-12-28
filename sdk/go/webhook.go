package aw

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Webhooks: the service tells an application's own address what became of its
// sessions (RFC 0036), in the form of https://www.standardwebhooks.com.

// The headers of a webhook.
const (
	WebhookIDHeader        = "Webhook-Id"
	WebhookTimestampHeader = "Webhook-Timestamp"
	WebhookSignatureHeader = "Webhook-Signature"
)

// What a webhook is about, in WebhookMessage.Type.
const (
	WebhookStarted = "session.started" // it has a sandbox, and its clock runs
	WebhookIdle    = "session.idle"    // a turn of a warm session is over
	WebhookEnded   = "session.ended"   // it is over, with its outcome
)

// WebhookMessage is a webhook's body.
type WebhookMessage struct {
	// ID is the same each time the message is sent. One may arrive twice, so
	// keep the IDs of those you have dealt with.
	ID        string    `json:"-"`
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"` // when it happened
	// Data is the session as it was then. Messages may arrive out of order.
	Data Session `json:"data"`
}

// webhookAge is how old a message may be, or how far ahead of this machine's
// clock. An old one may be sent again by someone who has seen it.
const webhookAge = 5 * time.Minute

const secretPrefix = "whsec_"

// ErrWebhook is returned by ReadWebhook for a message that is not to be
// trusted.
var ErrWebhook = errors.New("agent-workspace: not a webhook signed with this secret, or too old")

// ReadWebhook checks that a request to your webhook's address comes from the
// service, and returns its message. body is the request's body as it arrived,
// and secret what `aw app set --webhook` printed. Answer with a 2xx status once
// you have dealt with it. Any other has the service send it again later.
func ReadWebhook(secret string, header http.Header, body []byte) (*WebhookMessage, error) {
	id, at := header.Get(WebhookIDHeader), header.Get(WebhookTimestampHeader)
	sec, err := strconv.ParseInt(at, 10, 64)
	if id == "" || err != nil || time.Since(time.Unix(sec, 0)).Abs() > webhookAge {
		return nil, ErrWebhook
	}
	want, err := SignWebhook(secret, id, at, body)
	if err != nil {
		return nil, err
	}
	// There may be several, while a secret is being replaced.
	for _, sig := range strings.Fields(header.Get(WebhookSignatureHeader)) {
		if hmac.Equal([]byte(sig), []byte(want)) {
			m := WebhookMessage{ID: id}
			if err := json.Unmarshal(body, &m); err != nil {
				return nil, err
			}
			return &m, nil
		}
	}
	return nil, ErrWebhook
}

// SignWebhook makes the signature of a message sent at a time in seconds. An
// application needs it only to test its own address.
func SignWebhook(secret, id, timestamp string, body []byte) (string, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, secretPrefix))
	if err != nil || len(key) == 0 {
		return "", errors.New("agent-workspace: a webhook's secret is whsec_ and base64")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// NewWebhookSecret makes a secret as the service does.
func NewWebhookSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return secretPrefix + base64.StdEncoding.EncodeToString(b)
}
