package bitbucket

import (
	"net/http"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// SetRequestTimeout shortens the limit of one request for a test.
func SetRequestTimeout(t *testing.T, d time.Duration) {
	previous := requestTimeout
	requestTimeout = d
	t.Cleanup(func() { requestTimeout = previous })
}

// Permitted exposes the last check before a request leaves, for a client
// that reads no changes and for one of a repository.
func Permitted(req *http.Request) bool { return permitted(req, nil) }

func PermittedFor(req *http.Request, repo forge.Repo) bool { return permitted(req, &repo) }

// PermittedWrite exposes the last check before a request leaves that
// changes something, and WriteTransport what such a request goes through.
func PermittedWrite(req *http.Request, repo forge.Repo) bool {
	_, ok := permittedWrite(req, repo)
	return ok
}

func WriteTransport(p *Publisher) http.RoundTripper { return p.transport }

// Transport returns what the client sends its requests through.
func Transport(c *Client) http.RoundTripper { return c.transport }

// Inner returns the transport behind the guard.
func Inner(c *Client) *http.Transport { return c.transport.(guard).next.(*http.Transport) }

const (
	Origin    = scheme + "://" + host
	BodyLimit = bodyLimit
	DiffLimit = diffLimit
)
