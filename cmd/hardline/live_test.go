//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/bitbucket/bitbuckettest"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/mcpserver"
)

// The parts of the pull request of the stand-in.
const (
	liveSource = "a826c0c0b4a81d7dce0f1b8a78bb58108e37d113"
	liveMoved  = "b826c0c0b4a81d7dce0f1b8a78bb58108e37d113"
	liveTarget = "8c9322eacdd70fe54c80ab30c119517b6da514ee"
	liveByName = "/2.0/repositories/workspace/disposable-repo/"
	liveByID   = "/2.0/repositories/workspace/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/"
	postText   = "POST " + liveByID + "pullrequests/7/comments"
	postYes    = "POST " + liveByID + "pullrequests/7/approve"
	getTalk    = "GET " + liveByID + "pullrequests/7/comments?pagelen=100"
	getPull    = "GET " + liveByName + "pullrequests/7"
	getDiff    = "GET " + liveByID + "diff/" + liveSource + ".." + liveTarget + "?topic=true"
	footerText = "\n\nReviewed with an AI agent on behalf of the account owner."
)

// pull is a stand-in for Bitbucket Cloud with one pull request that takes
// comments and an approval, and shows them from then on.
type pull struct {
	*bitbuckettest.Fixture
	mu       sync.Mutex
	source   string
	comments []string // the texts of the comments of the owner
	hidden   int      // for so many readings the discussion lacks the last of them
	approved bool
	merged   bool
	// on, when a test sets it, runs before a write is answered, once it has
	// taken effect. What it answers itself is the answer.
	on func(p *pull, w http.ResponseWriter, r *http.Request) (answered bool)
	// refuses is the status of the answer to a comment that is not taken.
	refuses int
}

func startPull(t *testing.T) *pull {
	p := &pull{source: liveSource}
	p.Fixture = bitbuckettest.Start(t, "api.bitbucket.org", http.HandlerFunc(p.serve))
	return p
}

func (p *pull) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer "+marker {
		w.WriteHeader(401)
		return
	}
	mine := func(n int) string {
		text, err := json.Marshal(p.comments[n])
		if err != nil {
			panic(err)
		}
		return fmt.Sprintf(`{"type": "pullrequest_comment", "id": %d, "content": {"raw": %s}, "user": {"uuid": "%s", "display_name": "%s"}}`, 500+n+1, text, actorID, remoteText)
	}
	yes := `{"type": "participant", "user": {"uuid": "` + actorID + `"}, "approved": true, "state": "approved"}`
	path := liveByName + "pullrequests/7"
	inRepo := `"repository": {"uuid": "` + trialID + `"}`
	commit := func(hash string) string { return `{"type": "commit", "hash": "` + hash + `", ` + inRepo + `}` }
	switch what := r.Method + " " + r.URL.EscapedPath(); what {
	case postText:
		var asked struct {
			Content struct {
				Raw string `json:"raw"`
			} `json:"content"`
		}
		if p.refuses != 0 {
			w.WriteHeader(p.refuses)
			io.WriteString(w, `{"type": "error", "error": {"message": "`+remoteText+`"}}`)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			panic(err)
		}
		p.comments = append(p.comments, asked.Content.Raw)
		if p.on == nil || !p.on(p, w, r) {
			w.WriteHeader(201)
			io.WriteString(w, mine(len(p.comments)-1))
		}
	case postYes:
		p.approved = true
		if p.on == nil || !p.on(p, w, r) {
			io.WriteString(w, yes)
		}
	case "GET /2.0/user":
		io.WriteString(w, `{"type": "user", "uuid": "`+actorID+`"}`)
	case "GET " + path:
		state, given := "OPEN", ""
		if p.merged {
			state = "MERGED"
		}
		if p.approved {
			given = yes
		}
		io.WriteString(w, `{"type": "pullrequest", "id": 7, "state": "`+state+`", "title": "A title", "author": {"uuid": "`+strangerID+`"}, "participants": [`+given+`],
			"source": {"branch": {"name": "feature/one"}, "commit": {"hash": "`+p.source[:12]+`"}, `+inRepo+`},
			"destination": {"branch": {"name": "main"}, "commit": {"hash": "`+liveTarget[:12]+`"}, `+inRepo+`}}`)
	case "GET " + liveByName + "commit/" + p.source[:12]:
		io.WriteString(w, commit(p.source))
	case "GET " + liveByName + "commit/" + liveTarget[:12]:
		io.WriteString(w, commit(liveTarget))
	case "GET " + liveByID + "pullrequests/7/comments":
		shown := []string{`{"type": "pullrequest_comment", "id": 1, "content": {"raw": "a comment"}}`}
		for n := range p.comments {
			if n < len(p.comments)-1 || p.hidden == 0 {
				shown = append(shown, mine(n))
			}
		}
		if p.hidden > 0 && len(p.comments) > 0 {
			p.hidden--
		}
		fmt.Fprintf(w, `{"pagelen": 100, "page": 1, "size": %d, "values": [%s]}`, len(shown), strings.Join(shown, ","))
	case "GET " + liveByID + "refs/branches":
		fmt.Fprintf(w, `{"pagelen": 10, "values": [{"type": "branch", "name": "feature/one", "target": %s}, {"type": "branch", "name": "main", "target": %s}]}`, commit(p.source), commit(liveTarget))
	default:
		// The comparison is the one of the other stand-in.
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		answer := httptest.NewRecorder()
		change(answer, r)
		w.Header().Set("Content-Type", answer.Header().Get("Content-Type"))
		w.WriteHeader(answer.Code)
		w.Write(answer.Body.Bytes())
	}
}

// since returns the requests after the first n, as they arrived.
func (p *pull) since(n int) (out []string) {
	for _, r := range p.Requests()[n:] {
		out = append(out, r.Method+" "+r.URI)
	}
	return out
}

// writes returns the requests that were no reading.
func (p *pull) writes() []string {
	return slices.DeleteFunc(p.since(0), func(what string) bool { return strings.HasPrefix(what, "GET ") })
}

// desk is a server as `hardline mcp` starts it, with a client.
type desk struct {
	t        *testing.T
	pull     *pull
	journals string
	path     string
	client   *mcp.ClientSession
}

func newDesk(t *testing.T, mode string) *desk {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hardline")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := &desk{t: t, pull: startPull(t), journals: filepath.Join(t.TempDir(), "journal"), path: filepath.Join(dir, "config.json")}
	if err := os.WriteFile(d.path, []byte(boundTrial(mode)), 0o600); err != nil {
		t.Fatal(err)
	}
	return d.again()
}

// again is another process with the same configuration and journal.
func (d *desk) again() *desk {
	d.t.Helper()
	cfg, err := config.Load(d.path)
	if err != nil {
		d.t.Fatal(err)
	}
	location, err := config.Location(d.path)
	if err != nil {
		d.t.Fatal(err)
	}
	var out bytes.Buffer
	kept := &vaults{tokens: map[string]string{location: marker}}
	p := &program{stdin: strings.NewReader(""), stdout: &out, stderr: &out, network: d.pull.Network, keychain: kept.open, journal: func() (string, error) { return d.journals, nil }}
	server, err := mcpserver.New(context.Background(), p.serving(cfg))
	if err != nil {
		d.t.Fatal(err)
	}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverSide, nil); err != nil {
		d.t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), clientSide, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() {
		cs.Close()
		if out.Len() != 0 {
			d.t.Errorf("the server wrote %q", out.String())
		}
	})
	return &desk{t: d.t, pull: d.pull, journals: d.journals, path: d.path, client: cs}
}

func (d *desk) call(tool string, arguments map[string]any) (string, bool) {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := d.client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		d.t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, secret := range secrets {
		if strings.Contains(text, secret) && !strings.Contains(secret, "REMOTE") {
			d.t.Errorf("%s shows %q", tool, secret)
		}
	}
	return text, res.IsError
}

func (d *desk) must(tool string, arguments map[string]any, into any) {
	d.t.Helper()
	text, failed := d.call(tool, arguments)
	if failed || json.Unmarshal([]byte(text), into) != nil {
		d.t.Fatalf("%s says %s", tool, text)
	}
}

// approving opens a review, reads all of it, and drafts a comment, a summary
// and an approval, up to the plan.
func (d *desk) approving(comment string) (id, plan string) {
	d.t.Helper()
	var opened struct {
		Review string `json:"review_id"`
		Files  []struct {
			ID string `json:"file_id"`
		} `json:"files"`
	}
	d.must("open_review", map[string]any{"repo": "trial", "change": "7"}, &opened)
	d.must("read_patch", map[string]any{"review_id": opened.Review, "file_id": opened.Files[0].ID}, &struct{}{})
	d.must("list_threads", map[string]any{"review_id": opened.Review}, &struct{}{})
	d.must("set_draft", map[string]any{"review_id": opened.Review, "comments": []any{map[string]any{"body": comment}}, "summary": "It holds.", "decision": "approve"}, &struct{}{})
	var shown struct {
		Plan string `json:"plan_id"`
	}
	d.must("show_draft", map[string]any{"review_id": opened.Review}, &shown)
	if shown.Plan == "" {
		d.t.Fatal("the policy refuses the draft")
	}
	return opened.Review, shown.Plan
}

// result is what submit_review says, as far as the tests here go by it.
type result struct {
	ID       string `json:"submission_id"`
	Result   string `json:"result"`
	Stopped  string `json:"stopped"`
	Replayed bool   `json:"replayed"`
	Steps    []struct {
		Outcome  string `json:"outcome"`
		RemoteID string `json:"remote_id"`
	} `json:"steps"`
	Verification struct {
		Result  string   `json:"result"`
		Differs []string `json:"differs"`
	} `json:"verification"`
}

func (r result) outcomes() string {
	var out []string
	for _, step := range r.Steps {
		out = append(out, strings.TrimSpace(step.Outcome+" "+step.RemoteID))
	}
	return strings.Join(out, ", ")
}

// inspected are the requests of one look at the pull request.
func inspected(source string) []string {
	return []string{getPull, "GET " + liveByName + "commit/" + source[:12], "GET " + liveByName + "commit/" + liveTarget[:12],
		"GET " + liveByID + "refs/branches?q=name+%3D+%22feature%2Fone%22+OR+name+%3D+%22main%22"}
}

func compared() []string {
	return []string{"GET " + liveByID + "diffstat/" + liveSource + ".." + liveTarget + "?topic=true", getDiff}
}

// The whole of a live publication through the server of the command, request
// by request: the checks for the plan, then before each write the look at
// the pull request, for the approval also the discussion, and at last the
// look at what became of it. Submitted again, it asks and sends nothing.
func TestALivePublication(t *testing.T) {
	d := newDesk(t, "live")
	id, plan := d.approving("why <that>?")
	n := len(d.pull.Requests())
	var made result
	d.must("submit_review", map[string]any{"review_id": id, "plan_id": plan}, &made)
	if made.Result != "published" || made.Stopped != "completed" || made.outcomes() != "confirmed 501, confirmed 502, confirmed" || made.Verification.Result != "verified" {
		t.Errorf("the submission is %+v", made)
	}
	look := inspected(liveSource)
	want := slices.Concat(look, []string{getTalk}, look, []string{postText}, look, []string{postText, getTalk}, look, []string{postYes}, look, compared(), []string{getTalk})
	if got := d.pull.since(n); !slices.Equal(got, want) {
		t.Errorf("the requests were\n%s\nand not\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(d.pull.comments) != 2 || d.pull.comments[0] != "why <that>?"+footerText || d.pull.comments[1] != "It holds."+footerText || !d.pull.approved {
		t.Errorf("published: %q, approved: %v", d.pull.comments, d.pull.approved)
	}
	for _, r := range d.pull.Requests() {
		if r.Host != "api.bitbucket.org" || r.ServerName != "api.bitbucket.org" || r.Authorization != "Bearer "+marker {
			t.Errorf("%s %s arrived for %s", r.Method, r.URI, r.Host)
		}
	}
	files := 0
	if err := filepath.WalkDir(d.journals, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		for _, secret := range secrets {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("the journal has %q", secret)
			}
		}
		return err
	}); err != nil || files == 0 {
		t.Errorf("the journal has %d files (%v)", files, err)
	}

	n = len(d.pull.Requests())
	var again result
	d.must("submit_review", map[string]any{"review_id": id, "plan_id": plan}, &again)
	if !again.Replayed || again.ID != made.ID || again.Result != "published" || len(d.pull.Requests()) != n {
		t.Errorf("submitted again: %+v, with %v", again, d.pull.since(n))
	}
}

// In dry-run the same goes up to the first write and has none, though the
// server has everything that publishing needs.
func TestADryRunWritesNothing(t *testing.T) {
	d := newDesk(t, "dry-run")
	id, plan := d.approving("why <that>?")
	n := len(d.pull.Requests())
	for range 2 {
		var made result
		d.must("submit_review", map[string]any{"review_id": id, "plan_id": plan}, &made)
		if made.Result != "simulated" || made.outcomes() != "simulated, simulated, simulated" {
			t.Errorf("the submission is %+v", made)
		}
	}
	if got, want := d.pull.since(n), append(inspected(liveSource), getTalk); !slices.Equal(got, want) {
		t.Errorf("the requests were %v, and not %v", got, want)
	}
	if len(d.pull.writes()) != 0 || len(d.pull.comments) != 0 || d.pull.approved {
		t.Errorf("it wrote %v", d.pull.writes())
	}
}

// What goes otherwise during a live publication ends it, and is said as it
// is. Nothing is sent twice, nothing is taken back, and the approval is
// never sent after something that is not confirmed.
func TestALivePublicationThatGoesOtherwise(t *testing.T) {
	const both, one = "confirmed 501, confirmed 502, ", "confirmed 501, "
	const nothing = "not_attempted"
	at := func(comments int, do func(p *pull, w http.ResponseWriter) bool) func(*pull, http.ResponseWriter, *http.Request) bool {
		return func(p *pull, w http.ResponseWriter, r *http.Request) bool {
			return !p.approved && len(p.comments) == comments && do(p, w)
		}
	}
	approval := func(do func(p *pull, w http.ResponseWriter) bool) func(*pull, http.ResponseWriter, *http.Request) bool {
		return func(p *pull, w http.ResponseWriter, r *http.Request) bool { return p.approved && do(p, w) }
	}
	moves := func(p *pull, _ http.ResponseWriter) bool { p.source = liveMoved; return false }
	hangsUp := func(_ *pull, w http.ResponseWriter) bool {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
		return true
	}
	fails := func(status int) func(*pull, http.ResponseWriter) bool {
		return func(_ *pull, w http.ResponseWriter) bool { w.WriteHeader(status); return true }
	}
	for name, tc := range map[string]struct {
		set      func(*pull)
		result   string
		stopped  string
		outcomes string
		writes   []string
		verified string
		differs  []string
	}{
		"the branch moves after the first comment": {func(p *pull) { p.on = at(1, moves) }, "partial", "moved", one + nothing + ", " + nothing, []string{postText}, "changed", []string{"revisions"}},
		"the branch moves after the summary":       {func(p *pull) { p.on = at(2, moves) }, "partial", "moved", both + nothing, []string{postText, postText}, "changed", []string{"revisions"}},
		"the branch moves with the approval":       {func(p *pull) { p.on = approval(moves) }, "published", "completed", both + "confirmed", []string{postText, postText, postYes}, "changed", []string{"revisions"}},
		"it is merged with the approval": {func(p *pull) {
			p.on = approval(func(p *pull, _ http.ResponseWriter) bool { p.merged = true; return false })
		}, "published", "completed", both + "confirmed", []string{postText, postText, postYes}, "changed", []string{"state"}},
		"the first comment is refused":       {func(p *pull) { p.refuses = 403 }, "rejected", "rejected", "rejected, " + nothing + ", " + nothing, []string{postText}, "verified", nil},
		"the answer to the summary is lost":  {func(p *pull) { p.on = at(2, hangsUp) }, "uncertain", "uncertain", one + "unknown, " + nothing, []string{postText, postText}, "unverified", nil},
		"the summary is answered with 503":   {func(p *pull) { p.on = at(2, fails(503)) }, "uncertain", "uncertain", one + "unknown, " + nothing, []string{postText, postText}, "unverified", nil},
		"the summary is answered with 429":   {func(p *pull) { p.on = at(2, fails(429)) }, "uncertain", "uncertain", one + "unknown, " + nothing, []string{postText, postText}, "unverified", nil},
		"the answer to the approval is lost": {func(p *pull) { p.on = approval(hangsUp) }, "uncertain", "uncertain", both + "unknown", []string{postText, postText, postYes}, "unverified", nil},
		"the summary is shown late":          {func(p *pull) { p.on = at(2, func(p *pull, _ http.ResponseWriter) bool { p.hidden = 1; return false }) }, "published", "completed", both + "confirmed", []string{postText, postText, postYes}, "verified", nil},
		"the summary is not shown":           {func(p *pull) { p.on = at(2, func(p *pull, _ http.ResponseWriter) bool { p.hidden = 99; return false }) }, "partial", "discussion_moved", both + nothing, []string{postText, postText}, "changed", []string{"comments"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t, "live")
			tc.set(d.pull)
			id, plan := d.approving("why <that>?")
			var made result
			d.must("submit_review", map[string]any{"review_id": id, "plan_id": plan}, &made)
			if made.Result != tc.result || made.Stopped != tc.stopped || made.outcomes() != tc.outcomes || made.Verification.Result != tc.verified || !slices.Equal(made.Verification.Differs, tc.differs) {
				t.Errorf("the submission is %+v", made)
			}
			if got := d.pull.writes(); !slices.Equal(got, tc.writes) {
				t.Errorf("it wrote %v", got)
			}
			// Again, in this process and in another one with a review of its
			// own: nothing is written that was sent.
			var again result
			d.must("submit_review", map[string]any{"review_id": id, "plan_id": plan}, &again)
			if !again.Replayed || again.ID != made.ID {
				t.Errorf("submitted again: %+v", again)
			}
			if tc.result == "uncertain" {
				other := d.again()
				d.pull.mu.Lock()
				d.pull.on, d.pull.approved = nil, false
				d.pull.mu.Unlock()
				id, plan := other.approving("something else")
				if text, failed := other.call("submit_review", map[string]any{"review_id": id, "plan_id": plan}); !failed || !strings.Contains(text, "nobody has established whether it did") {
					t.Errorf("another review says %s", text)
				}
			}
			if got := d.pull.writes(); !slices.Equal(got, tc.writes) {
				t.Errorf("then it wrote %v", got)
			}
		})
	}
}

// A pull request that moved before anything was written gets nothing.
func TestAStaleLiveSubmission(t *testing.T) {
	for name, change := range map[string]func(p *pull){
		"moved":  func(p *pull) { p.source = liveMoved },
		"merged": func(p *pull) { p.merged = true },
		"judged": func(p *pull) { p.approved = true },
		"talked": func(p *pull) { p.comments = append(p.comments, "one more") },
	} {
		d := newDesk(t, "live")
		id, plan := d.approving("why <that>?")
		d.pull.mu.Lock()
		change(d.pull)
		d.pull.mu.Unlock()
		if text, failed := d.call("submit_review", map[string]any{"review_id": id, "plan_id": plan}); !failed || !strings.Contains(text, "nothing was submitted") && !strings.Contains(text, "not open") {
			t.Errorf("%s: %s", name, text)
		}
		if got := d.pull.writes(); len(got) != 0 {
			t.Errorf("%s: it wrote %v", name, got)
		}
	}
}
