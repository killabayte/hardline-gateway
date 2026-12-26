package bitbucket_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/bitbucket/bitbuckettest"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// words is a text with everything that an encoding could change.
const words = "Two <b>words</b> & \"more\" \\ \u2028 \U0001F642\r\n\n\t- a list\n\n_Written by an agent._ "

const (
	commentsPath = byIdentity + "pullrequests/7/comments"
	approvePath  = byIdentity + "pullrequests/7/approve"
)

// made is the answer to a comment that was made, as the forge writes it,
// with the members that a test adds or changes.
func made(text string, change map[string]any) string {
	members := map[string]any{
		"type": "pullrequest_comment", "id": 501, "content": map[string]any{"type": "rendered", "raw": text, "markup": "markdown", "html": "<p>" + remote + "</p>"},
		"user":       map[string]any{"type": "user", "uuid": strings.ToUpper(actor), "display_name": remote},
		"created_on": "2026-12-26T19:00:00+00:00", "deleted": false, "pending": false,
		"pullrequest": map[string]any{"type": "pullrequest", "id": 7, "title": remote},
		"links":       map[string]any{"self": map[string]any{"href": "https://elsewhere.example/" + remote}},
	}
	for name, value := range change {
		if members[name] = value; value == nil {
			delete(members, name)
		}
	}
	out, err := json.Marshal(members)
	if err != nil {
		panic(err)
	}
	return string(out)
}

func created(body string) reply {
	return reply{status: 201, media: "application/json", body: body, header: map[string]string{"Location": "https://elsewhere.example/" + remote}}
}

func (s *scene) publisher(t *testing.T) *bitbucket.Publisher {
	t.Helper()
	p, err := s.client.Publisher(bound, actor)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (s *scene) step(kind forge.StepKind, body string) forge.Step {
	return forge.Step{Kind: kind, On: s.change(), Body: body}
}

// The two requests, as they arrive: to the repository by its identity,
// without a query, the text word for word, and each of them once.
func TestTheTwoWrites(t *testing.T) {
	s := newScene(t, "complete")
	s.set(commentsPath, created(made(words, nil)))
	s.set(approvePath, ok(participantJSON(strings.ToUpper(actor), "PARTICIPANT", true, `"approved"`)))
	p := s.publisher(t)
	for _, tc := range []struct {
		step forge.Step
		want forge.Receipt
	}{
		{s.step(forge.StepComment, words), forge.Receipt{Effect: forge.TookEffect, ID: "501"}},
		{s.step(forge.StepSummary, words), forge.Receipt{Effect: forge.TookEffect, ID: "501"}},
		{s.step(forge.StepApprove, ""), forge.Receipt{Effect: forge.TookEffect}},
	} {
		if receipt, err := p.Send(context.Background(), s.pin(), tc.step); err != nil || receipt != tc.want {
			t.Errorf("%s: %+v, %v", tc.step.Kind, receipt, err)
		}
	}
	requests := s.fixture.Requests()
	if len(requests) != 3 {
		t.Fatalf("%d requests arrived", len(requests))
	}
	for i, r := range requests {
		path, body := commentsPath, `{"content":{"raw":`
		header := map[string]string{"Accept": "application/json", "Authorization": "Bearer " + marker, "User-Agent": "hardline/test", "Connection": "close", "Accept-Encoding": "gzip", "Content-Type": "application/json"}
		if i == 2 {
			path, body = approvePath, ""
			delete(header, "Content-Type")
		}
		if r.Method != "POST" || r.URI != path || r.Host != "api.bitbucket.org" || r.ServerName != "api.bitbucket.org" || !strings.HasPrefix(r.Body, body) || body == "" && r.Body != "" {
			t.Errorf("request %d arrived as %s %s for %s with %s", i+1, r.Method, r.URI, r.Host, r.Body)
		}
		delete(r.Header, "Content-Length")
		got := map[string]string{}
		for name, values := range r.Header {
			got[name] = strings.Join(values, "|")
		}
		if !maps.Equal(got, header) {
			t.Errorf("request %d has the header %v", i+1, got)
		}
		if body == "" {
			continue
		}
		var sent map[string]map[string]string
		if err := json.Unmarshal([]byte(r.Body), &sent); err != nil || len(sent) != 1 || len(sent["content"]) != 1 || sent["content"]["raw"] != words {
			t.Errorf("request %d has the body %s (%v)", i+1, r.Body, err)
		}
	}
	for _, address := range s.fixture.Dials() {
		if address != origin {
			t.Errorf("a connection was opened to %s", address)
		}
	}
}

// What an answer establishes. Only the one that shows exactly what was
// asked for is a success, and only an answer that is documented for a
// request that did nothing is a refusal. Whatever came back, or did not, one
// request was sent.
func TestWhatAnAnswerToAWriteEstablishes(t *testing.T) {
	const text = "the text"
	took, refused, unknown := forge.TookEffect, forge.Refused, forge.Effect(0)
	hangUp := reply{serve: func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}}
	cutOff := func(status int) reply {
		return reply{serve: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(status)
			io.WriteString(w, `{"type": `)
		}}
	}
	type row struct {
		answer reply
		want   forge.Effect
		kind   bitbucket.Kind
	}
	comment := func(change map[string]any) reply { return created(made(text, change)) }
	approval := func(uuid string, approved bool, state string) reply {
		return ok(participantJSON(uuid, "REVIEWER", approved, state))
	}
	comments := map[string]row{
		"the comment":                          {comment(nil), took, 0},
		"the comment, and little said of it":   {comment(map[string]any{"pullrequest": nil, "deleted": nil, "pending": nil, "created_on": nil, "links": nil}), took, 0},
		"the comment, and null for what":       {created(strings.TrimSuffix(made(text, nil), "}") + `, "parent": null, "inline": null}`), took, 0},
		"another status of success":            {reply{status: 200, media: "application/json", body: made(text, nil)}, unknown, bitbucket.Status},
		"accepted":                             {reply{status: 202, media: "application/json", body: made(text, nil)}, unknown, bitbucket.Status},
		"no content":                           {reply{status: 204}, unknown, bitbucket.Status},
		"another text":                         {created(made(text+" ", nil)), unknown, bitbucket.Malformed},
		"no text":                              {comment(map[string]any{"content": nil}), unknown, bitbucket.Malformed},
		"of another account":                   {comment(map[string]any{"user": map[string]any{"uuid": other}}), unknown, bitbucket.Malformed},
		"of nobody":                            {comment(map[string]any{"user": nil}), unknown, bitbucket.Malformed},
		"of an account without an identity":    {comment(map[string]any{"user": map[string]any{"display_name": "Owner"}}), unknown, bitbucket.Malformed},
		"on another pull request":              {comment(map[string]any{"pullrequest": map[string]any{"id": 8}}), unknown, bitbucket.Malformed},
		"an answer to another comment":         {comment(map[string]any{"parent": map[string]any{"id": 1}}), unknown, bitbucket.Malformed},
		"on a line":                            {comment(map[string]any{"inline": map[string]any{"path": "a", "to": 1}}), unknown, bitbucket.Malformed},
		"deleted":                              {comment(map[string]any{"deleted": true}), unknown, bitbucket.Malformed},
		"pending":                              {comment(map[string]any{"pending": true}), unknown, bitbucket.Malformed},
		"without an identity":                  {comment(map[string]any{"id": nil}), unknown, bitbucket.Malformed},
		"an identity that is a text":           {comment(map[string]any{"id": "501"}), unknown, bitbucket.Malformed},
		"another type":                         {comment(map[string]any{"type": "issue_comment"}), unknown, bitbucket.Malformed},
		"no answer in JSON":                    {reply{status: 201, media: "text/html", body: made(text, nil)}, unknown, bitbucket.Malformed},
		"an empty answer":                      {created(""), unknown, bitbucket.Malformed},
		"two answers":                          {created(made(text, nil) + made(text, nil)), unknown, bitbucket.Malformed},
		"an identity that is said twice":       {created(strings.TrimSuffix(made(text, nil), "}") + `, "id": 502}`), unknown, bitbucket.Malformed},
		"an answer that is too long":           {comment(map[string]any{"more": strings.Repeat("x", bitbucket.BodyLimit)}), unknown, bitbucket.TooLarge},
		"an answer that is cut off":            {cutOff(201), unknown, bitbucket.Connection},
		"a connection that ends":               {hangUp, unknown, bitbucket.Connection},
		"the token is not accepted":            {status(401), unknown, bitbucket.Unauthorized},
		"no access":                            {status(403), refused, 0},
		"no access, and nothing said of it":    {reply{status: 403}, refused, 0},
		"no access, and the rest is cut off":   {cutOff(403), refused, 0},
		"no such pull request":                 {status(404), refused, 0},
		"a redirect to where the comments are": {reply{status: 307, header: map[string]string{"Location": "https://api.bitbucket.org" + commentsPath}}, unknown, bitbucket.Redirected},
	}
	approvals := map[string]row{
		"the approval":                    {approval(actor, true, `"approved"`), took, 0},
		"another status of success":       {reply{status: 201, media: "application/json", body: participantJSON(actor, "REVIEWER", true, `"approved"`)}, unknown, bitbucket.Status},
		"no content":                      {reply{status: 204}, unknown, bitbucket.Status},
		"of another account":              {approval(other, true, `"approved"`), unknown, bitbucket.Malformed},
		"of nobody":                       {ok(`{"type": "participant", "approved": true, "state": "approved"}`), unknown, bitbucket.Malformed},
		"something else than an approval": {ok(strings.Replace(participantJSON(actor, "REVIEWER", true, `"approved"`), `"participant"`, `"error"`, 1)), unknown, bitbucket.Malformed},
		"an approval without its type":    {ok(`{"user": {"uuid": "` + actor + `"}, "approved": true, "state": "approved"}`), unknown, bitbucket.Malformed},
		"an approval whose type is null":  {ok(`{"type": null, "user": {"uuid": "` + actor + `"}, "approved": true, "state": "approved"}`), unknown, bitbucket.Malformed},
		"not approved":                    {approval(actor, false, "null"), unknown, bitbucket.Malformed},
		"changes requested":               {approval(actor, false, `"changes_requested"`), unknown, bitbucket.Malformed},
		"approved, by one word of two":    {approval(actor, true, "null"), unknown, bitbucket.Malformed},
		"approved, by the other":          {approval(actor, false, `"approved"`), unknown, bitbucket.Malformed},
		"approved, and no state":          {ok(`{"type": "participant", "user": {"uuid": "` + actor + `"}, "approved": true}`), unknown, bitbucket.Malformed},
		"a state, and not approved":       {ok(`{"type": "participant", "user": {"uuid": "` + actor + `"}, "state": "approved"}`), unknown, bitbucket.Malformed},
		"no answer in JSON":               {plain(participantJSON(actor, "REVIEWER", true, `"approved"`)), unknown, bitbucket.Malformed},
		"an empty answer":                 {ok(""), unknown, bitbucket.Malformed},
		"an answer that is cut off":       {cutOff(200), unknown, bitbucket.Connection},
		"a connection that ends":          {hangUp, unknown, bitbucket.Connection},
		"the token is not accepted":       {status(401), refused, 0},
		"no access":                       {status(403), unknown, bitbucket.Forbidden},
		"no such pull request":            {status(404), refused, 0},
	}
	for code, kind := range map[int]bitbucket.Kind{
		301: bitbucket.Redirected, 302: bitbucket.Redirected, 304: bitbucket.Redirected, 308: bitbucket.Redirected,
		400: bitbucket.Status, 405: bitbucket.Status, 408: bitbucket.Status, 409: bitbucket.Status, 410: bitbucket.Status, 415: bitbucket.Status, 422: bitbucket.Status, 429: bitbucket.RateLimited,
		500: bitbucket.Status, 502: bitbucket.Status, 503: bitbucket.Status, 504: bitbucket.Status, 555: bitbucket.Status,
	} {
		again := status(code)
		again.header = map[string]string{"Retry-After": "0", "Location": "https://api.bitbucket.org/2.0/user"}
		comments[fmt.Sprintf("status %d", code)] = row{again, unknown, kind}
		approvals[fmt.Sprintf("status %d", code)] = row{again, unknown, kind}
	}
	for what, rows := range map[string]map[string]row{commentsPath: comments, approvePath: approvals} {
		for name, tc := range rows {
			t.Run(what[strings.LastIndex(what, "/")+1:]+"/"+name, func(t *testing.T) {
				s := newScene(t, "complete")
				s.set(what, tc.answer)
				step, want := s.step(forge.StepApprove, ""), forge.Receipt{Effect: tc.want}
				if what == commentsPath {
					if step = s.step(forge.StepComment, text); tc.want == took {
						want.ID = "501"
					}
				}
				receipt, err := s.publisher(t).Send(context.Background(), s.pin(), step)
				if receipt != want || (err != nil) != (tc.want == unknown) {
					t.Errorf("Send = %+v, %v", receipt, err)
				}
				if err != nil && kind(t, err) != tc.kind {
					t.Errorf("the failure is %v", err)
				}
				if got := s.targets(); !slices.Equal(got, []string{what}) || len(s.fixture.Dials()) != 1 {
					t.Errorf("the requests were %v, over %d connections", got, len(s.fixture.Dials()))
				}
			})
		}
	}
}

// A write that is not answered in time, and one whose caller has gone, may
// have taken effect. One whose caller had gone before is not sent.
func TestAWriteThatIsNotWaitedFor(t *testing.T) {
	s := newScene(t, "complete")
	arrived := make(chan struct{}, 1)
	silent := reply{serve: func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}}
	s.set(commentsPath, silent)
	s.set(approvePath, silent)
	p := s.publisher(t)
	steps := []forge.Step{s.step(forge.StepComment, "x"), s.step(forge.StepApprove, "")}
	for _, step := range steps {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-arrived
			cancel()
		}()
		if receipt, err := p.Send(ctx, s.pin(), step); receipt != (forge.Receipt{}) || kind(t, err) != bitbucket.Interrupted {
			t.Errorf("%s, given up: %+v, %v", step.Kind, receipt, err)
		}
	}
	bitbucket.SetRequestTimeout(t, 100*time.Millisecond)
	for _, step := range steps {
		if receipt, err := p.Send(context.Background(), s.pin(), step); receipt != (forge.Receipt{}) || kind(t, err) != bitbucket.Timeout {
			t.Errorf("%s, not answered: %+v, %v", step.Kind, receipt, err)
		}
		<-arrived
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for _, step := range steps {
		if receipt, err := p.Send(gone, s.pin(), step); receipt != (forge.Receipt{}) || kind(t, err) != bitbucket.Interrupted {
			t.Errorf("%s, given up before: %+v, %v", step.Kind, receipt, err)
		}
	}
	if n := len(s.fixture.Requests()); n != 4 {
		t.Errorf("%d requests arrived", n)
	}
}

// An answer that is complete only after the time was over, or after the
// caller has gone, establishes nothing, whatever it says.
func TestAnAnswerToAWriteThatComesTooLate(t *testing.T) {
	for name, gaveUp := range map[string]bool{"after the limit": false, "for a caller that gave up": true} {
		for path, body := range map[string]string{commentsPath: made("x", nil), approvePath: participantJSON(actor, "REVIEWER", true, `"approved"`)} {
			t.Run(name+"/"+path[strings.LastIndex(path, "/")+1:], func(t *testing.T) {
				fixture := bitbuckettest.Start(t, "api.bitbucket.org", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if path == commentsPath {
						w.WriteHeader(201)
					}
					io.WriteString(w, body[:len(body)-1])
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					io.WriteString(w, body[len(body)-1:])
				}))
				network := fixture.Network
				dial := network.Dial
				network.Dial = func(ctx context.Context, kind, address string) (net.Conn, error) {
					conn, err := dial(ctx, kind, address)
					if err != nil {
						return nil, err
					}
					return lateClose{conn}, nil
				}
				p, err := bitbucket.New(token(t), "test", network).Publisher(bound, actor)
				if err != nil {
					t.Fatal(err)
				}
				ctx, want := context.Background(), bitbucket.Timeout
				if gaveUp {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					time.AfterFunc(300*time.Millisecond, cancel)
					want = bitbucket.Interrupted
				} else {
					bitbucket.SetRequestTimeout(t, 300*time.Millisecond)
				}
				on := forge.ChangeRef{Repo: bound, Change: "7"}
				step := forge.Step{Kind: forge.StepApprove, On: on}
				if path == commentsPath {
					step.Kind, step.Body = forge.StepComment, "x"
				}
				if receipt, err := p.Send(ctx, forge.Pin{Repo: bound, Change: "7"}, step); receipt != (forge.Receipt{}) || err == nil || kind(t, err) != want {
					t.Errorf("Send = %+v, %v", receipt, err)
				}
			})
		}
	}
}

// tardy is a context whose time passes without anybody hearing of it, as it
// is for the moment between the end of the time and the call that says so.
type tardy struct {
	context.Context
	by time.Time
}

func (c tardy) Deadline() (time.Time, bool) { return c.by, true }

// What decides whether an answer came in time is the clock, and not whether
// the context knows it yet: for one that confirms a write, for one that
// refuses it, and for one that was read.
func TestAnAnswerAfterATimeThatNobodyHasEndedYet(t *testing.T) {
	send := func(kind forge.StepKind, text string) func(context.Context, *bitbucket.Client) (bool, error) {
		return func(ctx context.Context, client *bitbucket.Client) (bool, error) {
			p, err := client.Publisher(bound, actor)
			if err != nil {
				return false, err
			}
			receipt, err := p.Send(ctx, forge.Pin{Repo: bound, Change: "7"}, forge.Step{Kind: kind, Body: text, On: forge.ChangeRef{Repo: bound, Change: "7"}})
			return receipt != (forge.Receipt{}), err
		}
	}
	for name, tc := range map[string]struct {
		status int
		body   string
		ask    func(context.Context, *bitbucket.Client) (known bool, err error)
	}{
		"a comment":            {201, made("x", nil), send(forge.StepComment, "x")},
		"an approval":          {200, participantJSON(actor, "REVIEWER", true, `"approved"`), send(forge.StepApprove, "")},
		"a comment, refused":   {403, "", send(forge.StepComment, "x")},
		"an approval, refused": {404, "", send(forge.StepApprove, "")},
		"whose the credential is": {200, user(actor), func(ctx context.Context, client *bitbucket.Client) (bool, error) {
			_, err := client.Viewer(ctx)
			return err == nil, err
		}},
	} {
		for late, want := range map[bool]bitbucket.Kind{false: 0, true: bitbucket.Timeout} {
			t.Run(name+map[bool]string{false: ", in time", true: ", late"}[late], func(t *testing.T) {
				t.Parallel()
				ctx := tardy{context.Background(), time.Now().Add(time.Minute)}
				if late {
					ctx.by = time.Now().Add(time.Second)
				}
				fixture := bitbuckettest.Start(t, "api.bitbucket.org", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					// All but the end of a success is there before.
					if tc.body != "" {
						w.WriteHeader(tc.status)
						io.WriteString(w, tc.body[:len(tc.body)-1])
						w.(http.Flusher).Flush()
					}
					if late {
						time.Sleep(time.Until(ctx.by) + 50*time.Millisecond)
					}
					if tc.body == "" {
						w.WriteHeader(tc.status)
						return
					}
					io.WriteString(w, tc.body[len(tc.body)-1:])
				}))
				known, err := tc.ask(ctx, bitbucket.New(token(t), "test", fixture.Network))
				if ctx.Err() != nil || len(fixture.Requests()) != 1 {
					t.Fatalf("the context says %v, and %d requests arrived", ctx.Err(), len(fixture.Requests()))
				}
				switch {
				case !late && (!known || err != nil):
					t.Errorf("an answer in time gives %t, %v", known, err)
				case late && (known || err == nil || kind(t, err) != want):
					t.Errorf("an answer after the time gives %t, %v", known, err)
				}
			})
		}
	}
}

// A step that is not one of the change of the pin, on the repository of the
// publisher and of a kind that it knows, is not sent.
func TestAStepThatIsNotSent(t *testing.T) {
	s := newScene(t, "complete")
	p := s.publisher(t)
	elsewhere := forge.Repo{Name: "workspace/other", ID: "{bbbbbbbb-cccc-dddd-eeee-ffffffffffff}"}
	renamed := forge.Repo{Name: "workspace/other", ID: repoID}
	for name, change := range map[string]func(pin *forge.Pin, step *forge.Step){
		"another pull request":           func(_ *forge.Pin, step *forge.Step) { step.On.Change = "8" },
		"another repository":             func(_ *forge.Pin, step *forge.Step) { step.On.Repo = elsewhere },
		"a pin of another pull request":  func(pin *forge.Pin, _ *forge.Step) { pin.Change = "8" },
		"a pin of another repository":    func(pin *forge.Pin, _ *forge.Step) { pin.Repo = elsewhere },
		"both of another repository":     func(pin *forge.Pin, step *forge.Step) { pin.Repo, step.On.Repo = elsewhere, elsewhere },
		"the identity by another name":   func(pin *forge.Pin, step *forge.Step) { pin.Repo, step.On.Repo = renamed, renamed },
		"a pull request that is none":    func(pin *forge.Pin, step *forge.Step) { pin.Change, step.On.Change = "7/merge?x=", "7/merge?x=" },
		"a pull request that is nothing": func(pin *forge.Pin, step *forge.Step) { pin.Change, step.On.Change = "", "" },
		"no kind":                        func(_ *forge.Pin, step *forge.Step) { step.Kind = "" },
		"a kind that is not known":       func(_ *forge.Pin, step *forge.Step) { step.Kind = "merge" },
		"a comment without a text":       func(_ *forge.Pin, step *forge.Step) { step.Body = "" },
		"a summary without a text":       func(_ *forge.Pin, step *forge.Step) { step.Kind, step.Body = forge.StepSummary, "" },
		"a text that is none":            func(_ *forge.Pin, step *forge.Step) { step.Body = "\xff" },
		"an approval with a text":        func(_ *forge.Pin, step *forge.Step) { step.Kind = forge.StepApprove },
	} {
		pin, step := s.pin(), s.step(forge.StepComment, "x")
		change(&pin, &step)
		var refusal *forge.Refusal
		if receipt, err := p.Send(context.Background(), pin, step); receipt != (forge.Receipt{}) || !errors.As(err, &refusal) || kind(t, err) != bitbucket.Destination {
			t.Errorf("%s: %+v, %v", name, receipt, err)
		}
	}
	if len(s.fixture.Requests()) != 0 || len(s.fixture.Dials()) != 0 {
		t.Errorf("%d requests were sent", len(s.fixture.Requests()))
	}
	for name, repo := range map[string]forge.Repo{"no repository": {}, "no identity": {Name: bound.Name}, "an identity in capitals": {Name: bound.Name, ID: strings.ToUpper(repoID)}, "a name that climbs": {Name: "workspace/..", ID: repoID}} {
		if made, err := s.client.Publisher(repo, actor); err == nil || made != nil {
			t.Errorf("%s: there is a publisher", name)
		}
	}
	for _, account := range []string{"", strings.ToUpper(actor), "x"} {
		if made, err := s.client.Publisher(bound, account); err == nil || made != nil {
			t.Errorf("there is a publisher for the account %q", account)
		}
	}
}

// Whatever builds a request, the guard of a publisher passes the two that
// it sends and no other, and that of the reading client passes neither.
func TestGuardOfAWrite(t *testing.T) {
	s := newScene(t, "complete")
	p := s.publisher(t)
	byUUID := bitbucket.Origin + byIdentity + "pullrequests/7"
	request := func(method, url, body string, change func(*http.Request)) *http.Request {
		req, err := http.NewRequest(method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Body, req.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			req.Header.Set("Content-Type", "application/json")
		}
		if change != nil {
			change(req)
		}
		return req
	}
	const body = `{"content":{"raw":"x"}}`
	comment := func(change func(*http.Request)) *http.Request {
		return request("POST", byUUID+"/comments", body, change)
	}
	approve := func(change func(*http.Request)) *http.Request { return request("POST", byUUID+"/approve", "", change) }
	for _, req := range []*http.Request{comment(nil), approve(nil)} {
		if checked := req.Clone(context.Background()); !bitbucket.PermittedWrite(checked, bound) {
			t.Errorf("POST %s is refused", req.URL)
		}
		if bitbucket.PermittedFor(req, bound) || bitbucket.Permitted(req) {
			t.Errorf("the reading client may POST %s", req.URL)
		}
		if resp, err := bitbucket.Transport(s.client).RoundTrip(req); err == nil {
			resp.Body.Close()
			t.Errorf("the reading client sent POST %s", req.URL)
		}
	}
	name := bitbucket.Origin + "/2.0/repositories/" + bound.Name + "/pullrequests/7"
	refused := map[string]*http.Request{
		"a merge":                       request("POST", byUUID+"/merge", "", nil),
		"a merge with a body":           request("POST", byUUID+"/merge", body, nil),
		"a refusal of the change":       request("POST", byUUID+"/decline", "", nil),
		"a request for changes":         request("POST", byUUID+"/request-changes", "", nil),
		"an approval taken back":        request("DELETE", byUUID+"/approve", "", nil),
		"a request taken back":          request("DELETE", byUUID+"/request-changes", "", nil),
		"a comment deleted":             request("DELETE", byUUID+"/comments/1", "", nil),
		"a comment edited":              request("PUT", byUUID+"/comments/1", body, nil),
		"a comment settled":             request("POST", byUUID+"/comments/1/resolve", "", nil),
		"the pull request edited":       request("PUT", byUUID, body, nil),
		"a new pull request":            request("POST", strings.TrimSuffix(byUUID, "/7"), body, nil),
		"a task":                        request("POST", byUUID+"/tasks", body, nil),
		"another method on comments":    request("PUT", byUUID+"/comments", body, nil),
		"another method on approve":     request("PUT", byUUID+"/approve", "", nil),
		"the method in lower case":      request("post", byUUID+"/approve", "", nil),
		"a reading":                     request("GET", byUUID+"/comments", "", nil),
		"the comments as they are read": request("GET", byUUID+"/comments?pagelen=100", "", nil),
		"the account":                   request("GET", bitbucket.Origin+"/2.0/user", "", nil),
		"a slash at the end":            request("POST", byUUID+"/approve/", "", nil),
		"a pull request that is none":   request("POST", strings.TrimSuffix(byUUID, "7")+"0/approve", "", nil),
		"the repository by its name":    request("POST", name+"/approve", "", nil),
		"a comment by the name":         request("POST", name+"/comments", body, nil),
		"another repository":            request("POST", strings.Replace(byUUID, "aaaaaaaa-", "99999999-", 1)+"/approve", "", nil),
		"another workspace":             request("POST", strings.Replace(byUUID, "/workspace/", "/elsewhere/", 1)+"/approve", "", nil),
		"the commits":                   request("POST", bitbucket.Origin+byIdentity+"commit/"+s.source+"/approve", "", nil),
		"a query":                       approve(func(r *http.Request) { r.URL.RawQuery = "x=1" }),
		"a query for the comments":      comment(func(r *http.Request) { r.URL.RawQuery = "pagelen=100" }),
		"an empty query":                approve(func(r *http.Request) { r.URL.ForceQuery = true }),
		"a fragment":                    approve(func(r *http.Request) { r.URL.Fragment = "x" }),
		"another host":                  approve(func(r *http.Request) { r.URL.Host = "evil.example" }),
		"another Host header":           approve(func(r *http.Request) { r.Host = "evil.example" }),
		"plain http":                    approve(func(r *http.Request) { r.URL.Scheme = "http" }),
		"a climb":                       approve(func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "/7/", "/7/../7/", 1) }),
		"another encoding of the path":  approve(func(r *http.Request) { r.URL.RawPath = "/2.0/x" }),
		"a line feed at the end":        approve(func(r *http.Request) { r.URL.Path += "\n" }),
		"an approval with a body":       request("POST", byUUID+"/approve", body, nil),
		"an approval with a length":     approve(func(r *http.Request) { r.ContentLength = 1 }),
		"a comment without a body":      request("POST", byUUID+"/comments", "", func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }),
		"a comment whose body is not there": request("POST", byUUID+"/comments", "", func(r *http.Request) {
			r.Header.Set("Content-Type", "application/json")
			r.ContentLength = 5
		}),
		"a comment without a length":    comment(func(r *http.Request) { r.ContentLength = -1 }),
		"a comment of another type":     comment(func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }),
		"a body that can be had again":  comment(func(r *http.Request) { r.GetBody = func() (io.ReadCloser, error) { return nil, nil } }),
		"a key for a second time":       approve(func(r *http.Request) { r.Header.Set("Idempotency-Key", "x") }),
		"a key that is not there":       approve(func(r *http.Request) { r.Header["Idempotency-Key"] = nil }),
		"the other key, and empty":      approve(func(r *http.Request) { r.Header["X-Idempotency-Key"] = []string{} }),
		"the other key, not there":      comment(func(r *http.Request) { r.Header["X-Idempotency-Key"] = nil }),
		"two values for one name":       approve(func(r *http.Request) { r.Header["Accept"] = []string{"a", "b"} }),
		"an approval with a media type": approve(func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }),
		"names after the body": approve(func(r *http.Request) {
			r.Body, r.TransferEncoding, r.Trailer = http.NoBody, []string{"chunked"}, http.Header{"X-Extra": {"x"}}
		}),
		"names after a comment":        comment(func(r *http.Request) { r.Trailer = http.Header{"X-Extra": {"x"}} }),
		"a body in parts":              comment(func(r *http.Request) { r.TransferEncoding = []string{"chunked"} }),
		"another method in the header": approve(func(r *http.Request) { r.Header.Set("X-HTTP-Method-Override", "DELETE") }),
	}
	// The body of a comment has a text and nothing else.
	for name, body := range map[string]string{
		"an answer to a comment":       `{"content":{"raw":"x"},"parent":{"id":1}}`,
		"a comment on a line":          `{"content":{"raw":"x"},"inline":{"path":"a","to":1}}`,
		"a pending comment":            `{"content":{"raw":"x"},"pending":true}`,
		"a comment with another form":  `{"content":{"raw":"x","html":"<p>y</p>"}}`,
		"a comment with an empty text": `{"content":{"raw":""}}`,
		"a comment with no text":       `{"content":{}}`,
		"a comment with null for one":  `{"content":{"raw":null}}`,
		"a comment with two texts":     `{"content":{"raw":"x","raw":"y"}}`,
		"a comment and more":           `{"content":{"raw":"x"}} {}`,
		"a list of comments":           `[{"content":{"raw":"x"}}]`,
		"a comment in another case":    `{"Content":{"raw":"x"}}`,
		"no JSON":                      `x`,
		"a comment that is too long":   `{"content":{"raw":"` + strings.Repeat("x", bitbucket.BodyLimit+1-len(`{"content":{"raw":""}}`)) + `"}}`,
	} {
		refused[name] = request("POST", byUUID+"/comments", body, nil)
	}
	refused["a body that is longer than it says"] = comment(func(r *http.Request) { r.ContentLength-- })
	for name, req := range refused {
		req.Header.Set("Authorization", "Bearer "+marker)
		if resp, err := bitbucket.WriteTransport(p).RoundTrip(req); err == nil {
			resp.Body.Close()
			t.Errorf("%s: the transport sent it", name)
		} else if kind(t, err) != bitbucket.Destination {
			t.Errorf("%s: the transport failed with %v", name, err)
		}
	}
	if n := len(s.fixture.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}
