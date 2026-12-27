// Command rehearse runs a real `aw serve --sandbox lambda` on the server that
// deploy/aws makes, or on the stand-in of test-local.sh, and has an agent work
// in it. The model is a stand-in too, so no call is paid for.
//
//	rehearse <path of aw>
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

const manifest = `version: 1
name: rehearsal
duration: 10m
workspace: {image: agent-workspace/opencode}
agent: {harnesses: [opencode], model: claude-haiku-4-5, permissions: {mode: full}}
budget: {tokens: 1000000}
network: {egress: deny}
`

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if err := rehearse(ctx, os.Args[1]); err != nil {
		fmt.Println("FAIL", err)
		os.Exit(1)
	}
	fmt.Println("PASS")
}

func rehearse(ctx context.Context, program string) error {
	home, err := os.MkdirTemp("", "rehearse-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	s := &service{program: program, home: home, model: model()}
	defer s.model.Close()
	if err := s.start(); err != nil {
		return err
	}
	defer s.stop()

	// Two at once, each an agent that looks for ways out and leaves a file.
	look := `echo "user $(id -u)" > found; ` +
		`curl -s -m 5 --noproxy '*' http://169.254.169.254/ >/dev/null; echo "metadata $?" >> found; ` +
		`curl -s -m 5 --noproxy '*' https://1.1.1.1/ >/dev/null || echo "internet shut" >> found; ` +
		`curl -s -m 5 http://127.0.0.1:8080/exec -o /dev/null -w "shim %{http_code}\n" --noproxy '*' >> found`
	const want = "user 1000\nmetadata 7\ninternet shut\nshim 401\n"
	began := time.Now()
	var ids []string
	for range 2 {
		c, err := s.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: manifest, Prompt: "RUN: " + look})
		if err != nil {
			return err
		}
		ids = append(ids, c.ID)
	}
	for _, id := range ids {
		done, err := s.client.Wait(ctx, id)
		if err != nil {
			return err
		}
		if done.Outcome != "completed" {
			out, _ := s.client.Output(ctx, id)
			return fmt.Errorf("a session ended as %s: %s\n%s", done.Outcome, done.Error, out)
		}
		if got := s.file(id, "found"); got != want {
			return fmt.Errorf("the agent found %q, want %q", got, want)
		}
	}
	fmt.Printf("ok   two agents worked at once, had no way out, and their files came back (%.0fs)\n", time.Since(began).Seconds())
	if n, err := running(ctx); err != nil || n != 0 {
		return fmt.Errorf("after the sessions, %d machines run (%v)", n, err)
	}
	fmt.Println("ok   their machines are ended")

	// A service that is killed: its machine is found by the next one.
	c, err := s.client.CreateSession(ctx, aw.CreateSessionRequest{Manifest: manifest, Prompt: "RUN: echo first > kept; sleep 500"})
	if err != nil {
		return err
	}
	for s.file(c.ID, "kept") != "first\n" {
		if now, err := s.client.Session(ctx, c.ID); err != nil || now.Ended() {
			return fmt.Errorf("the session to be killed ended by itself: %+v, %v", now, err)
		}
		if err := pause(ctx, time.Second); err != nil {
			return errors.New("no checkpoint came")
		}
	}
	fmt.Println("ok   a checkpoint came while the agent worked")
	s.kill()
	if n, err := running(ctx); err != nil || n != 1 {
		return fmt.Errorf("after aw was killed, %d machines run (%v), want 1", n, err)
	}
	if err := s.start(); err != nil {
		return err
	}
	if !strings.Contains(s.said, "ended 1 machine") {
		return fmt.Errorf("the next aw said %q", s.said)
	}
	if n, err := running(ctx); err != nil || n != 0 {
		return fmt.Errorf("after aw started again, %d machines run (%v)", n, err)
	}
	fmt.Println("ok   aw was killed, and the next one ended the machine it left")
	return nil
}

type service struct {
	program, home, said string
	model               *httptest.Server
	cmd                 *exec.Cmd
	client              *aw.Client
}

// start runs aw until it says it serves.
func (s *service) start() error {
	const key = "rehearsal-key-of-no-use-elsewhere"
	s.cmd = exec.Command(s.program, "serve", "--sandbox", "lambda", "--upstream", s.model.URL)
	s.cmd.Env = append(os.Environ(), "AW_HOME="+s.home, "AW_API_KEY="+key, "AW_UPSTREAM_API_KEY=none")
	r, err := s.cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := s.cmd.Start(); err != nil {
		return err
	}
	s.said = ""
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		s.said += lines.Text() + "\n"
		if strings.Contains(lines.Text(), "serving on") {
			go io.Copy(os.Stderr, r)
			s.client = aw.New("http://127.0.0.1:7171", key)
			return nil
		}
	}
	return fmt.Errorf("aw did not start: %s", s.said)
}

func (s *service) stop() { _ = s.cmd.Process.Signal(os.Interrupt); _ = s.cmd.Wait() }
func (s *service) kill() { _ = s.cmd.Process.Kill(); _ = s.cmd.Wait() }

// file reads a file of a session's workspace, as the server has it.
func (s *service) file(id, name string) string {
	b, _ := os.ReadFile(filepath.Join(s.home, "sessions", id, "workspace", name))
	return string(b)
}

// running counts this stack's machines.
func running(ctx context.Context) (int, error) {
	out, err := exec.CommandContext(ctx, "aws", "lambda-microvms", "list-microvms", "--output", "json").Output()
	if err != nil {
		return 0, err
	}
	var l struct {
		Items []struct{ ImageArn, State string }
	}
	if err := json.Unmarshal(out, &l); err != nil {
		return 0, err
	}
	n := 0
	for _, m := range l.Items {
		if strings.HasPrefix(m.ImageArn, os.Getenv("AW_LAMBDA_IMAGES")+"-") && !strings.HasPrefix(m.State, "TERMINAT") {
			n++
		}
	}
	return n, nil
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

var runWord = regexp.MustCompile(`RUN: (.+)`)

// model answers as Anthropic's Messages API does. It has the agent's shell run
// what follows "RUN: " in the prompt, once, and then says it is done.
func model() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Tools    []struct{ Name string }
			Messages []struct{ Content any }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.HasSuffix(r.URL.Path, "/messages") {
			http.NotFound(w, r)
			return
		}
		shell, script, ran := false, "", false
		for _, t := range req.Tools {
			shell = shell || t.Name == "bash"
		}
		for _, m := range req.Messages {
			parts, _ := m.Content.([]any)
			if text, ok := m.Content.(string); ok {
				parts = []any{map[string]any{"type": "text", "text": text}}
			}
			for _, p := range parts {
				p, _ := p.(map[string]any)
				ran = ran || p["type"] == "tool_result"
				if text, _ := p["text"].(string); script == "" {
					if m := runWord.FindStringSubmatch(text); m != nil {
						script = strings.TrimSuffix(strings.TrimSpace(m[1]), `"`)
					}
				}
			}
		}
		type o = map[string]any
		send := func(event string, data o) {
			data["type"] = event
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send("message_start", o{"message": o{"id": fmt.Sprint("msg_", time.Now().UnixNano()), "type": "message", "role": "assistant",
			"model": req.Model, "content": []any{}, "usage": o{"input_tokens": 1000, "output_tokens": 1}}})
		stop := "end_turn"
		if shell && script != "" && !ran {
			stop = "tool_use"
			in, _ := json.Marshal(o{"command": script, "description": "What the prompt asked for", "timeout": 600_000})
			send("content_block_start", o{"index": 0, "content_block": o{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": o{}}})
			send("content_block_delta", o{"index": 0, "delta": o{"type": "input_json_delta", "partial_json": string(in)}})
		} else {
			send("content_block_start", o{"index": 0, "content_block": o{"type": "text", "text": ""}})
			send("content_block_delta", o{"index": 0, "delta": o{"type": "text_delta", "text": "Done."}})
		}
		send("content_block_stop", o{"index": 0})
		send("message_delta", o{"delta": o{"stop_reason": stop}, "usage": o{"output_tokens": 20}})
		send("message_stop", o{})
	}))
}
