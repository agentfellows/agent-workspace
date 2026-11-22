package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/kannandreams/agent-workspace/internal/manifest"
)

// InputsDir is where a session's inputs are kept on the host (RFC 0018).
func InputsDir(home, id string) string { return filepath.Join(Dir(home, id), "inputs") }

// InputFetched is one file in the payload of inputs.fetched: never its
// contents, and never the token it was fetched with.
type InputFetched struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// InputsFetched is the payload of inputs.fetched.
type InputsFetched struct {
	Files []InputFetched `json:"files"`
}

// InputFailed is the payload of inputs.failed.
type InputFailed struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// inputError is a file that could not be given, and why.
type inputError struct {
	name   string
	reason string
}

func (e *inputError) Error() string { return fmt.Sprintf("input %q: %s", e.name, e.reason) }

// inputsClient fetches inputs; a variable so a test can shorten it.
var inputsClient = &http.Client{Timeout: 2 * time.Minute}

// fetchInputs fetches each of the manifest's inputs from the host, with the
// manifest's token, into dir, each checked against its size and digest and
// left read-only. The directory itself is left read-only too, for a
// sandbox that has no read-only mount to give.
func fetchInputs(ctx context.Context, in manifest.Inputs, dir string) ([]InputFetched, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	out := make([]InputFetched, 0, len(in.Files))
	for _, f := range in.Files {
		if err := fetchFile(ctx, in.Token, f.Name, f.URL, f.Bytes, f.SHA256, filepath.Join(dir, f.Name)); err != nil {
			return out, err
		}
		out = append(out, InputFetched{Name: f.Name, Bytes: f.Bytes, SHA256: f.SHA256})
	}
	return out, os.Chmod(dir, 0o555)
}

// fetchFile fetches one file into path, checked against its size and
// digest and left read-only; name is how an error names it. Inputs and
// skills (RFC 0023) are both fetched with it.
func fetchFile(ctx context.Context, token, name, url string, bytes int64, sum, path string) error {
	fail := func(format string, a ...any) error {
		return &inputError{name: name, reason: fmt.Sprintf(format, a...)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fail("%v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := inputsClient.Do(req)
	if err != nil {
		// The URL is the application's, not a secret; the error never holds
		// the token, which is only in a header.
		return fail("fetching it: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail("fetching it: %s", resp.Status)
	}
	w, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fail("%v", err)
	}
	h := sha256.New()
	// One byte more than promised, to tell a longer body from an exact one.
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, bytes+1))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		err = fail("reading it: %v", err)
	case n != bytes:
		err = fail("it is %s bytes, not the %d the manifest names", sizeOf(n, bytes), bytes)
	case hex.EncodeToString(h.Sum(nil)) != sum:
		err = fail("its sha256 is not the one the manifest names")
	}
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	return os.Chmod(path, 0o444)
}

func sizeOf(n, want int64) string {
	if n > want {
		return "more than " + fmt.Sprint(want)
	}
	return fmt.Sprint(n)
}

// removeInputs removes a session's inputs, made writable first so they can
// be removed.
func removeInputs(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_ = os.Chmod(dir, 0o700)
	return os.RemoveAll(dir)
}
