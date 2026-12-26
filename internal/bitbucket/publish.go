package bitbucket

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/killabayte/hardline-gateway/internal/credential"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Publisher writes on the pull requests of one repository as one account.
// It knows two requests, a general comment on a pull request and the
// approval of one, and it sends each of them once.
//
// It is not the client that reads, and has a guard of its own: what reads
// cannot write, and this cannot read.
type Publisher struct {
	transport http.RoundTripper
	token     credential.Secret
	agent     string
	repo      forge.Repo
	// actor is the identity of the account that the token belongs to, as
	// the caller has verified. What an answer names as the author has to be
	// this one.
	actor string
}

// Publisher returns what publishes on the changes of one repository, and of
// no other, with the token of this client. Its requests go through the same
// connection settings.
func (c *Client) Publisher(repo forge.Repo, actor string) (*Publisher, error) {
	if !validRepo(repo) || !identity.MatchString(actor) || actor != strings.ToLower(actor) {
		return nil, &Error{Kind: Destination}
	}
	inner := c.transport.(guard).next
	return &Publisher{transport: writeGuard{next: inner, repo: repo}, token: c.token, agent: c.agent, repo: repo, actor: actor}, nil
}

// approveRest is the approval of a pull request, after the part of the path
// that names the repository. The comments have the path that they are read
// from.
var approveRest = regexp.MustCompile(`\Apullrequests/[1-9][0-9]{0,9}/approve\z`)

// writeGuard is the last check before a request leaves that changes
// something. Whatever built the request, only the two pass that a Publisher
// sends, and only for its repository, which they name by its identity.
type writeGuard struct {
	next http.RoundTripper
	repo forge.Repo
}

func (g writeGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	checked, ok := permittedWrite(req, g.repo)
	if !ok {
		return nil, &Error{Kind: Destination}
	}
	return g.next.RoundTrip(checked)
}

// writeHeader has the names of what a Publisher says in the header of a
// request.
var writeHeader = []string{"Accept", "Authorization", "Content-Type", "User-Agent"}

// permittedWrite returns the request as it may leave. It is made here, of
// what was checked and of nothing else that req has.
func permittedWrite(req *http.Request, repo forge.Repo) (checked *http.Request, ok bool) {
	if req.Method != http.MethodPost || !atOrigin(req) || req.URL.RawQuery != "" {
		return nil, false
	}
	// Nothing by which the transport could send the request a second time:
	// no way to get the body again, and no key, which counts by its name
	// alone. Nor anything else that is not said here, before the body or
	// after it.
	if req.GetBody != nil || req.TransferEncoding != nil || req.Trailer != nil {
		return nil, false
	}
	for name, values := range req.Header {
		if !slices.Contains(writeHeader, name) || len(values) != 1 {
			return nil, false
		}
	}
	checked, err := http.NewRequestWithContext(req.Context(), http.MethodPost, req.URL.String(), nil)
	if err != nil {
		return nil, false
	}
	checked.Header = req.Header.Clone()
	rest, own := strings.CutPrefix(req.URL.Path, byID(repo))
	bare := req.Body == nil || req.Body == http.NoBody
	switch {
	case !own:
		return nil, false
	case approveRest.MatchString(rest):
		return checked, bare && req.ContentLength == 0 && req.Header["Content-Type"] == nil
	case !commentsRest.MatchString(rest) || bare || req.Header.Get("Content-Type") != "application/json":
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, bodyLimit+1))
	if err != nil || len(body) > bodyLimit || req.ContentLength != int64(len(body)) {
		return nil, false
	}
	// A general comment with a text, and not a word more: no comment that it
	// answers, no line and no mark.
	var said newComment
	if json.Unmarshal(body, &said, json.RejectUnknownMembers(true)) != nil || said.Content.Raw == "" {
		return nil, false
	}
	checked.Body, checked.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return checked, true
}

// newComment is the body of the request for a general comment.
type newComment struct {
	Content struct {
		Raw string `json:"raw"`
	} `json:"content"`
}

// Send does one step on the pull request of the pin, with one request. The
// request is never repeated, whatever comes back.
//
// The receipt says that the step took effect where the answer shows exactly
// that, and that it was refused where the answer is one by which Bitbucket
// documents that it did nothing. Every other answer, and none, is an error:
// the step may have taken effect.
func (p *Publisher) Send(ctx context.Context, pin forge.Pin, step forge.Step) (forge.Receipt, error) {
	if pin.Repo != p.repo || step.On != (forge.ChangeRef{Repo: pin.Repo, Change: pin.Change}) || !changeID.MatchString(pin.Change) {
		return forge.Receipt{}, unsendable()
	}
	switch {
	case (step.Kind == forge.StepComment || step.Kind == forge.StepSummary) && step.Body != "":
		return p.comment(ctx, pin.Change, step.Body)
	case step.Kind == forge.StepApprove && step.Body == "":
		return p.approve(ctx, pin.Change)
	default:
		return forge.Receipt{}, unsendable()
	}
}

// comment makes a general comment with that text. A summary is one too.
func (p *Publisher) comment(ctx context.Context, change, text string) (forge.Receipt, error) {
	var asked newComment
	asked.Content.Raw = text
	body, err := json.Marshal(asked)
	if err != nil {
		// A text that is no text has no form in JSON.
		return forge.Receipt{}, unsendable()
	}
	var made comment
	refused, err := p.post(ctx, "pullrequests/"+change+"/comments", body, http.StatusCreated, []int{http.StatusForbidden, http.StatusNotFound}, &made)
	if err != nil || refused {
		return refusal(refused), err
	}
	// It is the comment that was asked for, or nobody knows what it is.
	read, _, ok := made.read(change)
	if !ok || read.Author.ID != p.actor || read.Body != text || read.Parent != "" || read.Inline != nil || read.Deleted || read.Pending {
		return forge.Receipt{}, &Error{Kind: Malformed}
	}
	return forge.Receipt{Effect: forge.TookEffect, ID: read.ID}, nil
}

// approve approves the pull request.
func (p *Publisher) approve(ctx context.Context, change string) (forge.Receipt, error) {
	var given participant
	refused, err := p.post(ctx, "pullrequests/"+change+"/approve", nil, http.StatusOK, []int{http.StatusUnauthorized, http.StatusNotFound}, &given)
	if err != nil || refused {
		return refusal(refused), err
	}
	// Every object says what it is.
	if given.Type == nil || *given.Type != "participant" {
		return forge.Receipt{}, &Error{Kind: Malformed}
	}
	if verdict, ok := verdictOf(&[]participant{given}, p.actor); !ok || verdict != forge.VerdictApproved {
		return forge.Receipt{}, &Error{Kind: Malformed}
	}
	return forge.Receipt{Effect: forge.TookEffect}, nil
}

func refusal(refused bool) forge.Receipt {
	if !refused {
		return forge.Receipt{}
	}
	return forge.Receipt{Effect: forge.Refused}
}

// post sends one POST request to a path of the repository and decodes the
// answer of the status want. It reports one of the refusals by its status
// alone.
func (p *Publisher) post(ctx context.Context, rest string, body []byte, want int, refusals []int, into any) (refused bool, err error) {
	// The transport sends nothing for a caller that has given up before.
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	refused, err = p.exchange(ctx, rest, body, want, refusals, into)
	// As for a request that reads: what came when the time was over is no
	// answer, neither one that confirms nor one that refuses.
	if ended(ctx) != nil {
		return false, failed(ctx, nil)
	}
	return refused, err
}

func (p *Publisher) exchange(ctx context.Context, rest string, body []byte, want int, refusals []int, into any) (refused bool, err error) {
	target := url.URL{Scheme: scheme, Host: host, Path: byID(p.repo) + rest}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return false, &Error{Kind: Destination}
	}
	if body != nil {
		// Set by hand, so that the request has no way to get its body again.
		req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+p.token.Reveal())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", p.agent)

	resp, err := p.transport.RoundTrip(req)
	if err != nil {
		return false, failed(ctx, err)
	}
	defer resp.Body.Close()
	switch {
	case slices.Contains(refusals, resp.StatusCode):
		return true, nil
	case resp.StatusCode != want:
		return false, statusError(resp.StatusCode)
	}
	data, err := content(ctx, resp, "application/json", bodyLimit)
	if err != nil {
		return false, err
	}
	return false, decode(data, into)
}
