// Package passbody lets a proxy pass on a request's body without losing the
// answer to it.
package passbody

import (
	"io"
	"net/http"
)

// Keep makes the end of r's body last: once it is reached, each later read
// finds it again. Call it on a request before httputil.ReverseProxy has it.
//
// After the last byte, Go's client reads the body once more, to see that
// nothing is left. When the answer is quicker than that read, Go's server has
// closed the body by then, and the read fails. The client takes this for a
// broken request and closes the connection, with the answer still in it: the
// agent gets the answer's headers, and not the rest.
func Keep(r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	r.Body = &body{ReadCloser: r.Body}
}

type body struct {
	io.ReadCloser
	ended bool
}

func (b *body) Read(p []byte) (int, error) {
	if b.ended {
		return 0, io.EOF
	}
	n, err := b.ReadCloser.Read(p)
	b.ended = err == io.EOF
	return n, err
}
