// Package bitbucket is the Bitbucket Cloud adapter.
//
// Its transport reaches one origin, https://api.bitbucket.org, and sends
// only the requests that this package defines. Nothing a caller, the
// configuration, the environment or a response says can name another
// destination: no function here takes a URL or a path.
package bitbucket

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	json "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/killabayte/hardline-gateway/internal/credential"
)

// The one origin.
const (
	scheme = "https"
	host   = "api.bitbucket.org"
)

// bodyLimit bounds what is read of a response.
const bodyLimit = 1 << 20

// requestTimeout bounds one request, from the connection to the last byte of
// the answer. A test shortens it.
var requestTimeout = 30 * time.Second

// Network says how the origin is reached. The zero value is the real
// network and the system's certificate authorities, and it is what a release
// uses. A test gives a dialer and authorities of its own, so that the same
// requests to the same origin end at a fixture. It cannot change the origin.
type Network struct {
	Dial  func(ctx context.Context, network, address string) (net.Conn, error)
	Roots *x509.CertPool
}

// Client sends the permitted requests with the owner's token.
//
// It hands each request to its transport directly. There is no HTTP client
// in between that could follow a redirect, keep a cookie or try again, so an
// answer is always the answer to the one request that was sent.
type Client struct {
	transport http.RoundTripper
	token     credential.Secret
	agent     string
}

// New returns a client that authenticates with the token. version names this
// build in the User-Agent header.
func New(token credential.Secret, version string, network Network) *Client {
	dial := network.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	transport := &http.Transport{
		// No proxy, whatever the environment says: every connection goes to
		// the origin itself.
		Proxy:                 nil,
		DialContext:           dial,
		TLSClientConfig:       &tls.Config{RootCAs: network.Roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: requestTimeout,
		DisableKeepAlives:     true,
	}
	return &Client{transport: guard{transport}, token: token, agent: "hardline/" + version}
}

// The paths of the permitted requests.
var (
	viewerPath     = regexp.MustCompile(`\A/2\.0/user\z`)
	repositoryPath = regexp.MustCompile(`\A/2\.0/repositories/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+\z`)
	namePart       = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,128}\z`)
	identity       = regexp.MustCompile(`\A\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}\z`)
)

// guard is the last check before a request leaves. Whatever built the
// request, only a GET to one of the permitted paths of the origin passes.
type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if !permitted(req) {
		return nil, &Error{Kind: Destination}
	}
	return g.next.RoundTrip(req)
}

func permitted(req *http.Request) bool {
	u := req.URL
	if req.Method != http.MethodGet || req.Body != nil && req.Body != http.NoBody {
		return false
	}
	if u.Scheme != scheme || u.Host != host || req.Host != "" && req.Host != host {
		return false
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return viewerPath.MatchString(u.Path) || repositoryPath.MatchString(u.Path)
}

// Viewer returns the identity of the account that the token authenticates:
// its UUID in braces, in lower case.
func (c *Client) Viewer(ctx context.Context) (string, error) {
	var account struct {
		Type string `json:"type"`
		UUID string `json:"uuid"`
	}
	if err := c.get(ctx, "/2.0/user", &account); err != nil {
		return "", err
	}
	if account.Type != "user" || !identity.MatchString(account.UUID) {
		return "", &Error{Kind: Malformed}
	}
	return strings.ToLower(account.UUID), nil
}

// Repository returns the identity of the repository that the forge has at
// name, which is WORKSPACE/NAME: its UUID in braces, in lower case.
func (c *Client) Repository(ctx context.Context, name string) (string, error) {
	workspace, slug, ok := strings.Cut(name, "/")
	if !ok || !validPart(workspace) || !validPart(slug) {
		return "", &Error{Kind: Destination}
	}
	var repository struct {
		Type     string `json:"type"`
		UUID     string `json:"uuid"`
		FullName string `json:"full_name"`
	}
	if err := c.get(ctx, "/2.0/repositories/"+workspace+"/"+slug, &repository); err != nil {
		return "", err
	}
	// The answer has to be about the repository that was asked for.
	if repository.Type != "repository" || !identity.MatchString(repository.UUID) || !sameName(repository.FullName, name) {
		return "", &Error{Kind: Malformed}
	}
	return strings.ToLower(repository.UUID), nil
}

func validPart(s string) bool {
	return namePart.MatchString(s) && s != "." && s != ".."
}

// sameName reports whether the name in an answer is the name that was asked
// for, in whatever case.
//
// The answer has to be a name by the same rule as the request before the two
// are compared. A comparison that ignores case would otherwise take signs
// from other alphabets for letters of this one: U+017F for an s, U+212A for
// a k.
func sameName(answered, asked string) bool {
	workspace, slug, ok := strings.Cut(answered, "/")
	return ok && validPart(workspace) && validPart(slug) && strings.EqualFold(answered, asked)
}

// get sends one GET request to a path of the origin and decodes the answer,
// which has to be status 200 with exactly one JSON object.
func (c *Client) get(ctx context.Context, path string, into any) error {
	// The limit covers the whole exchange, the reading of the answer
	// included.
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+host+path, nil)
	if err != nil {
		return &Error{Kind: Destination}
	}
	req.Header.Set("Authorization", "Bearer "+c.token.Reveal())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.agent)

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return failure(err)
	}
	defer resp.Body.Close()

	switch status := resp.StatusCode; {
	case status == http.StatusOK:
	case status == http.StatusUnauthorized:
		return &Error{Kind: Unauthorized, Status: status}
	case status == http.StatusForbidden:
		return &Error{Kind: Forbidden, Status: status}
	case status == http.StatusNotFound:
		return &Error{Kind: NotFound, Status: status}
	case status == http.StatusTooManyRequests:
		return &Error{Kind: RateLimited, Status: status}
	case status >= 300 && status < 400:
		// Where the redirect points is not even looked at.
		return &Error{Kind: Redirected, Status: status}
	default:
		return &Error{Kind: Status, Status: status}
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || media != "application/json" {
		return &Error{Kind: Malformed}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil {
		return failure(err)
	}
	if len(data) > bodyLimit {
		return &Error{Kind: TooLarge}
	}
	// One JSON object and nothing after it. A name is matched exactly, and
	// an object with a repeated name is refused, so no second spelling of a
	// field can stand in for the one that is read.
	if len(data) == 0 || json.Unmarshal(data, into) != nil || !isObject(data) {
		return &Error{Kind: Malformed}
	}
	return nil
}

func isObject(data []byte) bool {
	return strings.HasPrefix(strings.TrimLeft(string(data), " \t\r\n"), "{")
}

// Kind is the class of a failure.
type Kind int

const (
	_ Kind = iota
	// Destination: the request is not one this package may send. Nothing
	// was sent.
	Destination
	Unauthorized
	Forbidden
	NotFound
	RateLimited
	// Redirected: the forge answered with a redirect, which is not followed.
	Redirected
	// Status: any other status than 200.
	Status
	// Malformed: the answer is not the one JSON object the request expects.
	Malformed
	TooLarge
	Timeout
	Interrupted
	NameResolution
	// Untrusted: the secure connection could not be verified.
	Untrusted
	Connection
)

// Error is the failure of a request. Its text is one of a fixed set: it
// holds nothing the forge sent and nothing of the request.
type Error struct {
	Kind   Kind
	Status int
}

func (e *Error) Error() string {
	status := ""
	if e.Status != 0 {
		status = " (status " + strconv.Itoa(e.Status) + ")"
	}
	switch e.Kind {
	case Destination:
		return "the request is not one that Hardline sends, so nothing was sent"
	case Unauthorized:
		return "Bitbucket did not accept the token" + status + ": it may be mistyped, expired or revoked"
	case Forbidden:
		return "Bitbucket denied the access" + status + ": the token may lack a scope, or the account a permission"
	case NotFound:
		return "Bitbucket found nothing there" + status + ": the name may be wrong, or the account may not see it"
	case RateLimited:
		return "Bitbucket limits the requests of this account for now" + status + "; try again later"
	case Redirected:
		return "Bitbucket answered with a redirect" + status + ", which Hardline does not follow"
	case Status:
		return "Bitbucket answered with an unexpected status" + status
	case Malformed:
		return "the answer of Bitbucket is not what this request expects"
	case TooLarge:
		return "the answer of Bitbucket is larger than 1 MiB"
	case Timeout:
		return "Bitbucket did not answer in time"
	case Interrupted:
		return "the request was interrupted"
	case NameResolution:
		return "the name " + host + " could not be resolved"
	case Untrusted:
		return "the secure connection to " + host + " could not be verified"
	default:
		return "the connection to " + host + " failed"
	}
}

// failure names the class of an error of the network. The text of the
// underlying error is dropped.
func failure(err error) *Error {
	var own *Error
	var dns *net.DNSError
	var verification *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &own):
		return own
	case errors.Is(err, context.Canceled):
		return &Error{Kind: Interrupted}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return &Error{Kind: Timeout}
	case errors.As(err, &dns):
		return &Error{Kind: NameResolution}
	case errors.As(err, &verification), errors.As(err, &record), errors.As(err, &alert):
		return &Error{Kind: Untrusted}
	default:
		return &Error{Kind: Connection}
	}
}
