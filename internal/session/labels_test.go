package session

import (
	"fmt"
	"strings"
	"testing"
)

func TestCheckLabels(t *testing.T) {
	many := map[string]string{}
	for i := range maxLabels + 1 {
		many[fmt.Sprint("k", i)] = "v"
	}
	for _, tc := range []struct {
		name   string
		labels map[string]string
		ok     bool
	}{
		{"none", nil, true},
		{"usual", map[string]string{"run_id": "run-81", "team.name-1": "Größe 9"}, true},
		{"longest", map[string]string{strings.Repeat("k", 40): strings.Repeat("é", 200)}, true},
		{"too many", many, false},
		{"empty key", map[string]string{"": "v"}, false},
		{"capital in key", map[string]string{"Run": "v"}, false},
		{"long key", map[string]string{strings.Repeat("k", 41): "v"}, false},
		{"empty value", map[string]string{"k": ""}, false},
		{"long value", map[string]string{"k": strings.Repeat("v", 201)}, false},
		{"two lines", map[string]string{"k": "a\nb"}, false},
		{"not text", map[string]string{"k": "\xff"}, false},
	} {
		if err := checkLabels(tc.labels); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
