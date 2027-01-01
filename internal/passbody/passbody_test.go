package passbody

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The server closes a request's body when the answer starts. A read after
// that is to find the end again, or a proxy drops the answer.
func TestTheEndStaysAfterTheAnswerStarts(t *testing.T) {
	for _, kept := range []bool{false, true} {
		var again error
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if kept {
				Keep(r)
			}
			if b, err := io.ReadAll(r.Body); err != nil || string(b) != "hello" {
				t.Errorf("read %q, %v", b, err)
			}
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
			_, again = r.Body.Read(make([]byte, 1))
		}))
		resp, err := http.Post(srv.URL, "text/plain", strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		srv.Close()
		if kept && again != io.EOF {
			t.Errorf("a read after the answer started: %v, want the end", again)
		}
		// Should Go change this, the package is no longer needed.
		if !kept && !errors.Is(again, http.ErrBodyReadAfterClose) {
			t.Errorf("without Keep: %v, want %v", again, http.ErrBodyReadAfterClose)
		}
	}
}

func TestABodyThatBreaksIsNotItsEnd(t *testing.T) {
	r := httptest.NewRequest("POST", "/", io.MultiReader(strings.NewReader("he"), broken{}))
	Keep(r)
	if b, err := io.ReadAll(r.Body); string(b) != "he" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("read %q, %v", b, err)
	}
	if _, err := r.Body.Read(make([]byte, 1)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("again: %v", err)
	}
}

func TestNoBodyStaysNone(t *testing.T) {
	r, _ := http.NewRequest("GET", "/", http.NoBody)
	Keep(r)
	if r.Body != http.NoBody {
		t.Error("a request without a body was given one")
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
