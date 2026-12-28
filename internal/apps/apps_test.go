package apps

import (
	"testing"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

func TestWhichUpstreamAnApplicationGets(t *testing.T) {
	const byDefault = "main"
	for _, c := range []struct {
		name  string
		may   []string
		asked string
		want  string // "" when it is refused
	}{
		{"it named none, and gets the default", nil, "", "main"},
		{"it named the default", nil, "main", "main"},
		{"it may use the default only", nil, "dear", ""},
		{"the default is one of its own", []string{"cheap", "main"}, "", "main"},
		{"the default is not", []string{"cheap", "dear"}, "", "cheap"},
		{"so it cannot name it", []string{"cheap", "dear"}, "main", ""},
		{"one of its own", []string{"cheap", "dear"}, "dear", "dear"},
	} {
		got, err := Upstream(aw.App{Name: "site", Upstreams: c.may}, c.asked, byDefault)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	if got, err := Upstream(aw.App{}, "dear", byDefault); got != "dear" || err != nil {
		t.Errorf("the owner: %q, %v", got, err)
	}
	// A fleet whose workers have the model keys does not know their default.
	if got, err := Upstream(aw.App{Name: "site"}, "", ""); got != "" || err != nil {
		t.Errorf("with no default known: %q, %v", got, err)
	}
	if _, err := Upstream(aw.App{Name: "site"}, "dear", ""); err == nil {
		t.Error("it named another, with no default known")
	}
}

func TestNamesOfApplications(t *testing.T) {
	for _, ok := range []string{"a", "training-site", "a1"} {
		if err := ValidName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "A", "a.b", "../a", "a/b", "a\n", string(make([]byte, 64))} {
		if ValidName(bad) == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}
