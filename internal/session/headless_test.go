package session

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A stand-in for a headless Claude Code: it must be started in print mode,
// reads its prompt from stdin, echoes it, and makes model calls until one fails.
const fakeHeadlessHarness = `#!/bin/sh
case " $* " in *" --print "*) ;; *) echo "not started headless: $*" >&2; exit 93 ;; esac
prompt=$(cat)
echo "got: $prompt"
n=0
while [ $n -lt ${FAKE_CALLS:-1} ]; do
  curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
    -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || { echo "model call failed" >&2; exit 1; }
  n=$((n+1))
done
`

// fakeSetup installs the fake harness on PATH and starts a fake upstream that
// charges 1000 input and 500 output tokens of claude-haiku-4-5 per call ($0.0035).
func fakeSetup(t *testing.T, harness string) *url.URL {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not available")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(harness), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	return u
}

func mustParse(t *testing.T, doc string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func events(t *testing.T, home, id string) map[string]ledger.Event {
	t.Helper()
	evs, err := readEvents(home, id)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]ledger.Event{}
	for _, ev := range evs {
		seen[ev.Type] = ev
	}
	return seen
}

func TestHeadlessRunCapturesOutputAndRecordsOutcome(t *testing.T) {
	up := fakeSetup(t, fakeHeadlessHarness)
	home := t.TempDir()
	var passthrough strings.Builder

	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, "version: 1\nname: headless\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n"),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		UpstreamKey: "sk-owner",
		Prompt:      "summarise the repository",
		Stdio:       sandbox.Stdio{Out: &passthrough, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeCompleted || res.ExitCode != 0 || res.Totals.Requests != 1 {
		t.Fatalf("result %+v; want completed, exit 0, 1 request", res)
	}

	const want = "got: summarise the repository\n"
	if passthrough.String() != want {
		t.Errorf("passed-through output %q, want %q", passthrough.String(), want)
	}
	dir := Dir(home, res.ID)
	if b, _ := os.ReadFile(filepath.Join(dir, OutputFile)); string(b) != want {
		t.Errorf("%s holds %q, want %q", OutputFile, b, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, PromptFile)); string(b) != "summarise the repository" {
		t.Errorf("%s holds %q", PromptFile, b)
	}

	seen := events(t, home, res.ID)
	var created Created
	seen[ledger.SessionCreated].Decode(&created)
	if created.Mode != ModeHeadless {
		t.Errorf("session.created mode %q, want %q", created.Mode, ModeHeadless)
	}
	var started HarnessStarted
	seen[ledger.HarnessStarted].Decode(&started)
	if started.Mode != ModeHeadless || started.PromptBytes != len("summarise the repository") || len(started.PromptSHA256) != 64 || started.Output != OutputFile {
		t.Errorf("harness.started %+v", started)
	}
	if raw := string(seen[ledger.HarnessStarted].Data); strings.Contains(raw, "summarise") {
		t.Errorf("the ledger must not hold the prompt text: %s", raw)
	}
	var ended Ended
	seen[ledger.SessionEnded].Decode(&ended)
	if ended.Outcome != OutcomeCompleted || ended.ExitCode == nil || *ended.ExitCode != 0 || ended.Requests != 1 {
		t.Errorf("session.ended %+v", ended)
	}
}

func TestHeadlessRunStoppedByBudget(t *testing.T) {
	up := fakeSetup(t, fakeHeadlessHarness)
	t.Setenv("FAKE_CALLS", "5")
	home := t.TempDir()

	// One call costs $0.0035, so a $0.005 budget lets two through and refuses the third.
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, "version: 1\nname: trip\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 0.005}\n"),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		UpstreamKey: "sk-owner",
		Prompt:      "keep going",
		Stdio:       sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeBudgetExhausted || res.Totals.Requests != 2 || res.ExitCode == 0 {
		t.Fatalf("result %+v; want budget_exhausted after 2 requests with a non-zero exit", res)
	}
	seen := events(t, home, res.ID)
	var ended Ended
	seen[ledger.SessionEnded].Decode(&ended)
	if ended.Outcome != OutcomeBudgetExhausted {
		t.Errorf("session.ended outcome %q", ended.Outcome)
	}
	if _, ok := seen[ledger.GatewayRejected]; !ok {
		t.Error("missing gateway.rejected event")
	}
	if b, _ := os.ReadFile(filepath.Join(Dir(home, res.ID), ErrorFile)); !strings.Contains(string(b), "model call failed") {
		t.Errorf("%s holds %q", ErrorFile, b)
	}
}

func TestHarnessFailureIsAnOutcomeNotAnError(t *testing.T) {
	up := fakeSetup(t, "#!/bin/sh\ncat >/dev/null\nexit 7\n")
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, "version: 1\nname: fail\nduration: 1m\nagent: {harnesses: [claude-code]}\n"),
		Home:        t.TempDir(),
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		UpstreamKey: "sk-owner",
		Prompt:      "x",
		Stdio:       sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeHarnessFailed || res.ExitCode != 7 {
		t.Fatalf("result %+v; want harness_failed, exit 7", res)
	}
}

// Some harnesses exit 0 although no model answered them.
func TestAHarnessThatDidNothingFailed(t *testing.T) {
	up := fakeSetup(t, "#!/bin/sh\ncat >/dev/null\necho\n")
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, "version: 1\nname: nothing\nduration: 1m\nagent: {harnesses: [claude-code]}\n"),
		Home:        t.TempDir(),
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		UpstreamKey: "sk-owner",
		Prompt:      "x",
		Stdio:       sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeHarnessFailed || res.ExitCode != 0 {
		t.Fatalf("result %+v; want harness_failed, exit 0", res)
	}
}

func TestFullPermissionsNeedAnIsolatingSandbox(t *testing.T) {
	up := fakeSetup(t, fakeHeadlessHarness)
	home := t.TempDir()
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, "version: 1\nname: full\nduration: 1m\nagent: {harnesses: [claude-code], permissions: {mode: full}}\n"),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		UpstreamKey: "sk-owner",
		Prompt:      "x",
		Stdio:       sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if err == nil || !strings.Contains(err.Error(), "isolates the filesystem") {
		t.Fatalf("err %v; want a refusal naming filesystem isolation", err)
	}
	seen := events(t, home, res.ID)
	if _, ran := seen[ledger.HarnessStarted]; ran {
		t.Error("the harness must not start")
	}
	var ended Ended
	seen[ledger.SessionEnded].Decode(&ended)
	if ended.Outcome != OutcomeError || ended.Error == "" {
		t.Errorf("session.ended %+v", ended)
	}
}

func TestHarnessCommand(t *testing.T) {
	full := manifest.Permissions{Mode: manifest.PermissionsFull}
	narrow := manifest.Permissions{Mode: manifest.PermissionsDefault, Allow: []string{"Read", "Bash(git *)"}, Deny: []string{"Bash(curl *)"}}
	none := manifest.Permissions{Mode: manifest.PermissionsDefault}

	tests := []struct {
		name     string
		harness  string
		headless bool
		format   string
		perms    manifest.Permissions
		model    string
		want     []string
		applied  bool
		wantErr  string
	}{
		{name: "interactive", harness: "claude-code", perms: none, want: []string{"claude", "--settings", claudeSettings}, applied: true},
		{name: "headless text", harness: "claude-code", headless: true, format: FormatText, perms: none,
			want: []string{"claude", "--settings", claudeSettings, "--print", "--output-format", "text"}, applied: true},
		{name: "stream-json needs verbose", harness: "claude-code", headless: true, format: FormatStreamJSON, perms: none,
			want: []string{"claude", "--settings", claudeSettings, "--print", "--output-format", "stream-json", "--verbose"}, applied: true},
		{name: "full permissions", harness: "claude-code", headless: true, format: FormatJSON, perms: full,
			want: []string{"claude", "--settings", claudeSettings, "--print", "--output-format", "json", "--dangerously-skip-permissions"}, applied: true},
		{name: "full permissions at a terminal, no warning to answer", harness: "claude-code", perms: full,
			want: []string{"claude", "--settings", claudeFullSettings, "--dangerously-skip-permissions"}, applied: true},
		{name: "allow and deny", harness: "claude-code", perms: narrow,
			want: []string{"claude", "--settings", claudeSettings, "--allowedTools", "Read,Bash(git *)", "--disallowedTools", "Bash(curl *)"}, applied: true},
		{name: "other harness, interactive", harness: "gemini-cli", perms: narrow, want: []string{"gemini"}, applied: false},
		{name: "other harness, headless", harness: "gemini-cli", headless: true, format: FormatText, perms: none, wantErr: "not supported"},
		{name: "codex headless", harness: "codex", headless: true, format: FormatJSON, perms: full, model: "m", want: []string{"aw-codex", "--format", "json"}, applied: true},
		{name: "codex at a terminal", harness: "codex", perms: none, model: "m", want: []string{"aw-codex"}, applied: true},
		{name: "codex needs a model", harness: "codex", headless: true, format: FormatText, perms: none, wantErr: "needs agent.model"},
		{name: "unknown harness", harness: "nope", perms: none, wantErr: "unknown harness"},

		{name: "opencode headless", harness: "opencode", headless: true, format: FormatStreamJSON, perms: full, model: "qwen2.5:7b",
			want: []string{"opencode", "run", "--format", "json", "--auto"}, applied: true},
		{name: "opencode text, asks", harness: "opencode", headless: true, format: FormatText, perms: none, model: "m",
			want: []string{"opencode", "run"}, applied: true},
		{name: "opencode tool patterns are not mapped", harness: "opencode", headless: true, format: FormatText, perms: narrow, model: "m",
			want: []string{"opencode", "run"}, applied: false},
		{name: "opencode needs a model", harness: "opencode", headless: true, format: FormatText, perms: none, wantErr: "needs agent.model"},
		{name: "pi headless json", harness: "pi", headless: true, format: FormatJSON, perms: none, model: "qwen2.5:7b",
			want: []string{"aw-pi", "-p", "--mode", "json"}, applied: true},
		{name: "pi has no permission settings", harness: "pi", headless: true, format: FormatText, perms: full, model: "m",
			want: []string{"aw-pi", "-p"}, applied: false},
		{name: "pi needs a model", harness: "pi", headless: true, format: FormatText, perms: none, wantErr: "needs agent.model"},
		{name: "kodelet headless stream-json", harness: "kodelet", headless: true, format: FormatStreamJSON, perms: full, model: "m",
			want: []string{"aw-kodelet", "--json"}, applied: true},
		{name: "kodelet tool patterns are not mapped", harness: "kodelet", headless: true, format: FormatText, perms: narrow, model: "m",
			want: []string{"aw-kodelet"}, applied: false},
		{name: "kodelet text", harness: "kodelet", headless: true, format: FormatText, perms: none, model: "m",
			want: []string{"aw-kodelet"}, applied: true},
		{name: "kodelet needs a model", harness: "kodelet", headless: true, format: FormatText, perms: none, wantErr: "needs agent.model"},
		{name: "goose headless stream-json", harness: "goose", headless: true, format: FormatStreamJSON, perms: full, model: "m",
			want: []string{"aw-goose", "--format", "stream-json"}, applied: true},
		{name: "goose text", harness: "goose", headless: true, format: FormatText, perms: none, model: "m",
			want: []string{"aw-goose", "--format", "text"}, applied: true},
		{name: "goose tool patterns are not mapped", harness: "goose", headless: true, format: FormatText, perms: narrow, model: "m",
			want: []string{"aw-goose", "--format", "text"}, applied: false},
		{name: "goose needs a model", harness: "goose", headless: true, format: FormatText, perms: none, wantErr: "needs agent.model"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, applied, err := harnessCommand(tc.harness, tc.headless, tc.format, manifest.Agent{Model: tc.model, Permissions: tc.perms})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) || applied != tc.applied {
				t.Errorf("got %q applied=%v, want %q applied=%v", got, applied, tc.want, tc.applied)
			}
		})
	}
}

// Every Claude Code session is told to leave its attribution out of the
// commits and pull requests it writes, whatever model it runs.
func TestClaudeCodeLeavesOutAttribution(t *testing.T) {
	var settings struct {
		Attribution map[string]string `json:"attribution"`
	}
	if err := json.Unmarshal([]byte(claudeSettings), &settings); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"commit", "pr"} {
		if v, ok := settings.Attribution[key]; !ok || v != "" {
			t.Errorf("attribution.%s = %q (set %v), want empty", key, v, ok)
		}
	}
}
