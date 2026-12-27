package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/agentfellows/agent-workspace/internal/archive"
	"github.com/coder/websocket"
)

// Client calls one sandbox's Server.
type Client struct {
	URL  string       // where the Server answers, such as https://machine.example
	HTTP *http.Client // nil means http.DefaultClient; it must have no Timeout

	// Header, when set, is what the cloud itself asks of a caller, such as
	// AWS's token for one machine. It is called for each request, since such
	// tokens run out.
	Header func(ctx context.Context) (http.Header, error)

	key     string
	silence time.Duration // for tests; 0 means the constant
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) header(ctx context.Context) (http.Header, error) {
	h := http.Header{}
	if c.Header != nil {
		own, err := c.Header(ctx)
		if err != nil {
			return nil, err
		}
		h = own.Clone()
	}
	h.Set("Authorization", "Bearer "+c.key)
	return h, nil
}

// watch ends the returned context when seen is not called for too long. A
// machine that is gone may leave a connection that never says so.
func (c *Client) watch(ctx context.Context) (_ context.Context, seen, stop func()) {
	d := c.silence
	if d == 0 {
		d = silence
	}
	ctx, cancel := context.WithCancelCause(ctx)
	t := time.AfterFunc(d, func() { cancel(fmt.Errorf("%w: it said nothing for %v", ErrLost, d)) })
	return ctx, func() { t.Reset(d) }, func() { t.Stop(); cancel(nil) }
}

// refused is an answer that is not a success.
type refused struct {
	status int
	msg    string
}

func (r *refused) Error() string { return fmt.Sprintf("the sandbox answered %d: %s", r.status, r.msg) }

func (c *Client) call(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	h, err := c.header(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.URL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header = h
	res, err := c.client().Do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		return nil, err
	}
	if res.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		res.Body.Close()
		return nil, &refused{res.StatusCode, string(bytes.TrimSpace(b))}
	}
	return res, nil
}

// Claim waits for the sandbox to answer and gives it a new key, which every
// later call uses. It must come before anything of the session runs there:
// the first caller is the only one obeyed.
func (c *Client) Claim(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c.key = rand.Text()
	for {
		tctx, done := context.WithTimeout(ctx, 10*time.Second)
		res, err := c.call(tctx, "PUT", "/key", strings.NewReader(c.key))
		done()
		if err == nil {
			return res.Body.Close()
		}
		if r := (*refused)(nil); errors.As(err, &r) && r.status == http.StatusForbidden {
			return err // somebody was here first
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the sandbox does not answer: %w", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Put makes the sandbox's folder `to` hold what the folder `from` does, and
// nothing else. The files are the agent's, or read-only to it.
func (c *Client) Put(ctx context.Context, from, to string, readOnly bool) error {
	ctx, seen, stop := c.watch(ctx)
	defer stop()
	q := url.Values{"dir": {to}}
	if readOnly {
		q.Set("readonly", "1")
	}
	r, w := io.Pipe()
	packed := make(chan struct{})
	go func() { defer close(packed); w.CloseWithError(archive.Pack(w, from)) }()
	res, err := c.call(ctx, "PUT", "/files?"+q.Encode(), &seenReader{r, seen})
	r.Close()
	<-packed // so that `from` may change once this returns
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Get makes the folder `to` hold what the sandbox's folder `from` does, whole
// or not at all.
func (c *Client) Get(ctx context.Context, from, to string) error {
	ctx, seen, stop := c.watch(ctx)
	defer stop()
	res, err := c.call(ctx, "GET", "/files?"+url.Values{"dir": {from}}.Encode(), nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := archive.Replace(&seenReader{res.Body, seen}, to); err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	return nil
}

type seenReader struct {
	r    io.Reader
	seen func()
}

func (s *seenReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.seen()
	return n, err
}

// Stop ends every process of the agent's user.
func (c *Client) Stop(ctx context.Context) error {
	ctx, _, stop := c.watch(ctx)
	defer stop()
	res, err := c.call(ctx, "POST", "/stop", nil)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Command is what Exec runs.
type Command struct {
	Argv []string
	Env  map[string]string // added to the image's own
	Dir  string
	// Root runs it as root, for what a provider sets up before the session's
	// own commands. Nothing of the session may.
	Root bool

	In       io.Reader
	Out, Err io.Writer
}

// Exec runs a command and returns its exit code. When ctx ends, so does the
// command. ErrLost means the connection broke: the command may have done
// anything, and has been ended if its machine is still there.
func (c *Client) Exec(ctx context.Context, cmd Command) (int, error) {
	h, err := c.header(ctx)
	if err != nil {
		return -1, err
	}
	dctx, done := context.WithTimeout(ctx, 30*time.Second)
	conn, _, err := websocket.Dial(dctx, strings.TrimSuffix(c.URL, "/")+"/exec", &websocket.DialOptions{HTTPClient: c.client(), HTTPHeader: h})
	done()
	if err != nil {
		return -1, lost(ctx, err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	first, err := json.Marshal(command{Argv: cmd.Argv, Env: cmd.Env, Dir: cmd.Dir, Root: cmd.Root})
	if err != nil {
		return -1, err
	}
	if len(first) > maxMessage {
		return -1, errors.New("the command and its environment are too long")
	}
	if err := conn.Write(ctx, websocket.MessageText, first); err != nil {
		return -1, lost(ctx, err)
	}
	// Input ends when the command does, though In may still be waiting for
	// more: this is not waited for.
	go func() {
		if cmd.In != nil {
			_, _ = io.Copy(&messages{ctx, conn, msgIn, func() {}}, cmd.In)
		}
		_, _ = (&messages{ctx, conn, msgInEnd, func() {}}).Write(nil)
	}()
	for {
		// Only the wait for a message is timed, not a slow Out.
		rctx, _, stop := c.watch(ctx)
		_, b, err := conn.Read(rctx)
		cause := context.Cause(rctx)
		stop()
		if err != nil {
			if errors.Is(cause, ErrLost) {
				err = cause
			}
			return -1, lost(ctx, err)
		}
		if len(b) == 0 {
			continue
		}
		out := cmd.Out
		switch b[0] {
		case msgExit:
			return strconv.Atoi(string(b[1:]))
		case msgErr:
			out = cmd.Err
		case msgOut:
		default:
			continue
		}
		if out == nil {
			continue
		}
		if _, err := out.Write(b[1:]); err != nil {
			return -1, err
		}
	}
}

// lost says that the sandbox is, unless it is the caller who ended things.
func lost(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrLost) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrLost, err)
}
