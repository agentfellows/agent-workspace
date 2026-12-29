package session

import (
	"testing"
	"time"
)

func TestLongest(t *testing.T) {
	const head = "version: 1\nname: l\nduration: 1h\nagent: {harnesses: [claude-code]}\n"
	for doc, want := range map[string]time.Duration{
		"":                               time.Hour,
		"warm: {quiet: 10m, life: 2h}\n": 3 * time.Hour,
		"sharing: {join: true}\n":        JoinWait + time.Hour,
	} {
		if got := longest(mustParse(t, head+doc), time.Time{}); got != want {
			t.Errorf("%q: %v, want %v", doc, got, want)
		}
	}
	got := longest(mustParse(t, head+"sharing: {join: true}\n"), time.Now().Add(30*time.Minute))
	if got < 89*time.Minute || got > 90*time.Minute {
		t.Errorf("shared, with half an hour to join: %v", got)
	}
}
