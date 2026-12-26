// Package bitbucket is the Bitbucket Cloud adapter.
//
// Its transport reaches one origin, https://api.bitbucket.org, and sends
// only the requests that this package defines: a [Client] those that read,
// and a [Publisher] the two that write. Nothing a caller, the configuration,
// the environment or a response says can name another destination: no
// function here takes a URL or a path.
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
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/killabayte/hardline-gateway/internal/credential"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// The one origin.
const (
	scheme = "https"
	host   = "api.bitbucket.org"
)

// bodyLimit bounds what is read of an answer in JSON, diffLimit what is read
// of a raw diff.
const (
	bodyLimit = 1 << 20
	diffLimit = 8 << 20
)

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
	// repo is the one repository whose changes this client reads. Nil: it
	// reads none.
	repo *forge.Repo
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
	return &Client{transport: guard{next: transport}, token: token, agent: "hardline/" + version}
}

// Scoped returns a client that also reads the changes of one repository, and
// of no other: the repository that the owner configured, with the identity
// that was bound. Its requests go through the same connection settings.
func (c *Client) Scoped(repo forge.Repo) (*Client, error) {
	if !validRepo(repo) {
		return nil, &Error{Kind: Destination}
	}
	inner := c.transport.(guard).next
	return &Client{transport: guard{next: inner, repo: &repo}, token: c.token, agent: c.agent, repo: &repo}, nil
}

// validRepo reports whether the repository has a name by the rule and an
// identity in the one spelling that is used here.
func validRepo(repo forge.Repo) bool {
	workspace, slug, ok := strings.Cut(repo.Name, "/")
	return ok && validPart(workspace) && validPart(slug) && identity.MatchString(repo.ID) && repo.ID == strings.ToLower(repo.ID)
}

// The paths of the permitted requests.
var (
	viewerPath     = regexp.MustCompile(`\A/2\.0/user\z`)
	repositoryPath = regexp.MustCompile(`\A/2\.0/repositories/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+\z`)
	namePart       = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,128}\z`)
	identity       = regexp.MustCompile(`\A\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}\z`)
)

// The requests for the changes of a repository, after the part of the path
// that names the repository.
var (
	changeRest     = regexp.MustCompile(`\Apullrequests/[1-9][0-9]{0,9}\z`)
	commitRest     = regexp.MustCompile(`\Acommit/[0-9a-f]{7,40}\z`)
	comparisonRest = regexp.MustCompile(`\A(diff|diffstat)/[0-9a-f]{40}\.\.[0-9a-f]{40}\z`)
	commentsRest   = regexp.MustCompile(`\Apullrequests/[1-9][0-9]{0,9}/comments\z`)
	// One parameter in the encoding that this package writes, and what it
	// has to say once it is decoded: two branches by their exact names.
	branchQuery  = regexp.MustCompile(`\Aq=([A-Za-z0-9._~+-]|%[0-9A-F]{2})+\z`)
	branchFilter = regexp.MustCompile(`\Aname = "([^"\\]|\\["\\])+" OR name = "([^"\\]|\\["\\])+"\z`)
)

// guard is the last check before a request leaves. Whatever built the
// request, only a GET to one of the permitted paths of the origin passes,
// and a request for a change only for the repository of the client.
type guard struct {
	next http.RoundTripper
	repo *forge.Repo
}

func (g guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if !permitted(req, g.repo) {
		return nil, &Error{Kind: Destination}
	}
	return g.next.RoundTrip(req)
}

func permitted(req *http.Request, repo *forge.Repo) bool {
	u := req.URL
	if req.Method != http.MethodGet || req.Body != nil && req.Body != http.NoBody || !atOrigin(req) {
		return false
	}
	if u.RawQuery == "" && (viewerPath.MatchString(u.Path) || repositoryPath.MatchString(u.Path)) {
		return true
	}
	return repo != nil && permittedChange(u, *repo)
}

// atOrigin reports whether a request goes to the origin, by a plain path.
func atOrigin(req *http.Request) bool {
	u := req.URL
	if u.Scheme != scheme || u.Host != host || req.Host != "" && req.Host != host {
		return false
	}
	// A path in another encoding than the plain one is refused, so the
	// braces of an identity leave in one spelling only.
	if u.User != nil || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.Opaque != "" || u.RawPath != "" {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// permittedChange knows the requests for the changes of one repository. The
// pull request and a commit are asked for by the name: their answers say
// which repository they are of. What says nothing of its repository is
// asked for by the identity: the branches, a comparison and the comments of
// a pull request.
func permittedChange(u *url.URL, repo forge.Repo) bool {
	if rest, ok := strings.CutPrefix(u.Path, byName(repo)); ok {
		return u.RawQuery == "" && (changeRest.MatchString(rest) || commitRest.MatchString(rest))
	}
	rest, ok := strings.CutPrefix(u.Path, byID(repo))
	switch {
	case !ok:
		return false
	case rest == "refs/branches":
		filter, err := url.QueryUnescape(strings.TrimPrefix(u.RawQuery, "q="))
		return err == nil && branchQuery.MatchString(u.RawQuery) && branchFilter.MatchString(filter)
	case commentsRest.MatchString(rest):
		// The first page of the discussion, of the one size, and no other.
		return u.RawQuery == commentsQuery
	default:
		return comparisonRest.MatchString(rest) && u.RawQuery == "topic=true"
	}
}

// byName is the path of a repository by its configured name, byID by its
// identity, each with the slash that follows.
func byName(repo forge.Repo) string { return "/2.0/repositories/" + repo.Name + "/" }

func byID(repo forge.Repo) string {
	workspace, _, _ := strings.Cut(repo.Name, "/")
	return "/2.0/repositories/" + workspace + "/" + repo.ID + "/"
}

// Viewer returns the identity of the account that the token authenticates:
// its UUID in braces, in lower case.
func (c *Client) Viewer(ctx context.Context) (string, error) {
	var account struct {
		Type string `json:"type"`
		UUID string `json:"uuid"`
	}
	if err := c.get(ctx, "/2.0/user", "", &account); err != nil {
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
	if err := c.get(ctx, "/2.0/repositories/"+workspace+"/"+slug, "", &repository); err != nil {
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
func (c *Client) get(ctx context.Context, path, query string, into any) error {
	data, err := c.fetch(ctx, path, query, "application/json", bodyLimit)
	if err != nil {
		return err
	}
	return decode(data, into)
}

// decode reads an answer in JSON.
func decode(data []byte, into any) error {
	// One JSON object and nothing after it. A name is matched exactly, and
	// an object with a repeated name is refused, so no second spelling of a
	// field can stand in for the one that is read.
	if len(data) == 0 || json.Unmarshal(data, into) != nil || !isObject(data) {
		return &Error{Kind: Malformed}
	}
	return nil
}

// text sends one GET request and returns the answer as it came, which has
// to be status 200 with plain text. An empty answer is one.
func (c *Client) text(ctx context.Context, path, query string) ([]byte, error) {
	return c.fetch(ctx, path, query, "text/plain", diffLimit)
}

// fetch sends one GET request to a path of the origin and returns the body
// of an answer of status 200 and of the one media type, up to the limit.
func (c *Client) fetch(ctx context.Context, path, query, media string, limit int) ([]byte, error) {
	// Nothing is sent for a caller that has given up.
	if err := ctx.Err(); err != nil {
		return nil, failure(err)
	}
	// The limit covers the whole exchange, the reading of the answer
	// included.
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	data, err := c.exchange(ctx, path, query, media, limit)
	// A request whose context has ended failed of that, whatever the
	// exchange gave. A server may end its answer in good order when the
	// client hangs up, and that end may still arrive: what was read then is
	// not an answer in time, and neither is what such an answer lacks.
	if ended(ctx) != nil {
		return nil, failed(ctx, nil)
	}
	return data, err
}

// exchange sends the request and reads the answer.
func (c *Client) exchange(ctx context.Context, path, query, media string, limit int) ([]byte, error) {
	target := url.URL{Scheme: scheme, Host: host, Path: path, RawQuery: query}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, &Error{Kind: Destination}
	}
	req.Header.Set("Authorization", "Bearer "+c.token.Reveal())
	req.Header.Set("Accept", media)
	req.Header.Set("User-Agent", c.agent)

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return nil, failed(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp.StatusCode)
	}
	return content(ctx, resp, media, limit)
}

// statusError is the failure of a request that was answered with another
// status than the expected one.
func statusError(status int) *Error {
	switch {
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
}

// content reads the body of an answer, which has to be of the one media
// type and no longer than the limit.
func content(ctx context.Context, resp *http.Response, media string, limit int) ([]byte, error) {
	if got, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || got != media {
		return nil, &Error{Kind: Malformed}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, failed(ctx, err)
	}
	if len(data) > limit {
		return nil, &Error{Kind: TooLarge}
	}
	return data, nil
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
	// Status: any other status than the expected one.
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
		return "the answer of Bitbucket is larger than Hardline reads"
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

// FixedText marks the error as one whose text is written here: see
// [forge.Fixed].
func (e *Error) FixedText() {}

var _ forge.Fixed = (*Error)(nil)

// Is lets a caller ask an interrupted or late request for the error of its
// context, without the text of anything else.
func (e *Error) Is(target error) bool {
	return e.Kind == Interrupted && target == context.Canceled || e.Kind == Timeout && target == context.DeadlineExceeded
}

// failed names the class of a failure during a request. A request whose
// context has ended failed of that, whatever error the transport gives for
// it: the transport hands on the cause that a caller set, which is neither
// of the two errors of a context, may hold any text, and may be an error of
// this package. Only while the context lives does the error itself say what
// failed.
func failed(ctx context.Context, err error) *Error {
	switch ended(ctx) {
	case context.Canceled:
		return &Error{Kind: Interrupted}
	case context.DeadlineExceeded:
		return &Error{Kind: Timeout}
	default:
		return failure(err)
	}
}

// ended returns why a context has ended, or nil while it lives. Its time is
// over when the clock says so, which the context may hear a moment later.
func ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if by, limited := ctx.Deadline(); limited && !time.Now().Before(by) {
		return context.DeadlineExceeded
	}
	return nil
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
