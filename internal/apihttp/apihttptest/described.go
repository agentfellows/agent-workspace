package apihttptest

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
)

// Described checks that docs/openapi.json has every address of a service, with
// who may call it, and no other. Those that start with notHere are another
// service's.
func Described(t *testing.T, addresses []apihttp.Address, notHere string) {
	b, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Paths map[string]map[string]struct {
			CalledBy string `json:"x-called-by"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	callers := map[apihttp.Who]string{apihttp.OwnerOnly: "the owner", apihttp.AnyApp: "the owner and every application",
		apihttp.SessionsApp: "the owner and the session's application"}
	var here []string
	for _, a := range addresses {
		here = append(here, a.Pattern)
		method, path, _ := strings.Cut(a.Pattern, " ")
		if op, ok := file.Paths[path][strings.ToLower(method)]; !ok {
			t.Errorf("%s is not in docs/openapi.json: add it to internal/apigen/api.go, and run make api", a.Pattern)
		} else if op.CalledBy != callers[a.Who] {
			t.Errorf("%s may be called by %s, and docs/openapi.json says %s", a.Pattern, callers[a.Who], op.CalledBy)
		}
	}
	for path, ops := range file.Paths {
		if path == "/v1/health" || notHere != "" && strings.HasPrefix(path, notHere) {
			continue
		}
		for method := range ops {
			if p := strings.ToUpper(method) + " " + path; !slices.Contains(here, p) {
				t.Errorf("docs/openapi.json has %s, which the service does not answer", p)
			}
		}
	}
}
