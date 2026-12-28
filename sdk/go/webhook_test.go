package aw

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

// The example of the Standard Webhooks specification.
func TestTheSignatureIsTheStandards(t *testing.T) {
	got, err := SignWebhook("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`))
	if want := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; err != nil || got != want {
		t.Errorf("%s, %v, want %s", got, err, want)
	}
}

func TestReadWebhook(t *testing.T) {
	secret, body := NewWebhookSecret(), []byte(`{"type":"session.ended","data":{"id":"S1"}}`)
	signed := func(secret string, at time.Time, prefix string) http.Header {
		h := http.Header{}
		ts := strconv.FormatInt(at.Unix(), 10)
		sig, err := SignWebhook(secret, "msg_1", ts, body)
		if err != nil {
			t.Fatal(err)
		}
		h.Set("webhook-id", "msg_1")
		h.Set("webhook-timestamp", ts)
		h.Set("webhook-signature", prefix+sig)
		return h
	}
	now := time.Now()
	for _, c := range []struct {
		name string
		h    http.Header
		body []byte
		ok   bool
	}{
		{"good", signed(secret, now, ""), body, true},
		{"one of several signatures", signed(secret, now, "v1,bm90IHRoaXM= v1a,x "), body, true},
		{"another secret", signed(NewWebhookSecret(), now, ""), body, false},
		{"another body", signed(secret, now, ""), []byte(`{"type":"session.ended","data":{"id":"S2"}}`), false},
		{"too old", signed(secret, now.Add(-6*time.Minute), ""), body, false},
		{"from the future", signed(secret, now.Add(6*time.Minute), ""), body, false},
		{"with no headers", http.Header{}, body, false},
	} {
		m, err := ReadWebhook(secret, c.h, c.body)
		if (err == nil) != c.ok || c.ok && (m.ID != "msg_1" || m.Type != WebhookEnded || m.Data.ID != "S1") {
			t.Errorf("%s: %+v, %v", c.name, m, err)
		}
	}
}
