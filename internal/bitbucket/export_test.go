package bitbucket

import (
	"net/http"
	"testing"
	"time"
)

// SetRequestTimeout shortens the limit of one request for a test.
func SetRequestTimeout(t *testing.T, d time.Duration) {
	previous := requestTimeout
	requestTimeout = d
	t.Cleanup(func() { requestTimeout = previous })
}

// Permitted exposes the last check before a request leaves.
func Permitted(req *http.Request) bool { return permitted(req) }

// Transport returns what the client sends its requests through.
func Transport(c *Client) http.RoundTripper { return c.transport }

// Inner returns the transport behind the guard.
func Inner(c *Client) *http.Transport { return c.transport.(guard).next.(*http.Transport) }

const (
	Origin    = scheme + "://" + host
	BodyLimit = bodyLimit
)
