package mcpserver

import (
	"context"
	"crypto/rand"
	stdjson "encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// recording is a forge with one change that takes what is published there
// and keeps it. Only a test has one: a release publishes nothing.
type recording struct {
	still
	mu       sync.Mutex
	sent     []forge.Step
	refused  map[int]bool
	approved bool
	source   string // in the place of the usual revision
	// answer decides on a step in the place of the usual receipt.
	answer func(n int, usual forge.Receipt) (forge.Receipt, error)
	// on runs while a step is under way.
	on func(n int)
}

func (r *recording) Reader(forge.Repo) (review.Source, error) { return r, nil }

func (r *recording) Inspect(ctx context.Context, change forge.ChangeRef, actor string) (forge.State, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, err := r.still.Inspect(ctx, change, actor)
	state.Verdict = forge.VerdictNone
	if r.approved {
		state.Verdict = forge.VerdictApproved
	}
	if r.source != "" {
		state.Pin.Source = r.source
	}
	state.Meta.Author.ID = "{99999999-8888-7777-6666-555555555555}"
	return state, err
}

func (r *recording) Threads(context.Context, forge.ChangeRef) (forge.ThreadSet, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var set forge.ThreadSet
	for i, step := range r.sent {
		if step.Kind != forge.StepApprove && !r.refused[i+1] {
			set.Threads = append(set.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: strconv.Itoa(i + 1), Author: forge.Account{ID: testActor}, Body: step.Body}}})
		}
	}
	return set, nil
}

func (r *recording) Send(_ context.Context, _ forge.Pin, step forge.Step) (forge.Receipt, error) {
	r.mu.Lock()
	r.sent = append(r.sent, step)
	n := len(r.sent)
	usual := forge.Receipt{Effect: forge.TookEffect, ID: strconv.Itoa(n)}
	if step.Kind == forge.StepApprove {
		r.approved, usual.ID = true, ""
	}
	r.mu.Unlock()
	if r.on != nil {
		r.on(n)
	}
	if r.answer == nil {
		return usual, nil
	}
	receipt, err := r.answer(n, usual)
	if receipt.Effect == forge.Refused {
		r.mu.Lock()
		r.refused = map[int]bool{n: true}
		r.mu.Unlock()
	}
	return receipt, err
}

func (r *recording) steps() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

// publishing are the options of a server for a repository in live mode that
// publishes to a recording, with the directory of its journals.
func publishing(t *testing.T, r *recording) (Options, string) {
	t.Helper()
	r.files = []forge.FileChange{{Status: forge.Added, NewPath: "one.txt", Added: 1, Patch: []byte("@@ -0,0 +1 @@\n+x\n")}}
	path := filepath.Join(t.TempDir(), "config.json")
	content := `{"account": {"provider": "bitbucket-cloud", "actor_id": "` + testActor + `", "credential": "keychain"},
		"repositories": {"trial": {"repository": "workspace/disposable-repo", "repository_id": "` + testRepo + `", "mode": "live", "allow": ["comment", "approve"], "disclosure": true}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	return Options{
		Version: "test", Config: cfg, ValidChange: func(string) bool { return true }, MaxDiscussion: bitbucket.MaxDiscussion, Plan: bitbucket.Plan, Journal: journalIn(dir),
		Connect: func(context.Context) (Forge, error) { return r, nil },
		Publish: func(account Forge, repo forge.Repo, actor string) (review.Publisher, error) {
			if account != Forge(r) || repo.ID != testRepo || actor != testActor {
				t.Errorf("it publishes with %v on %v as %s", account, repo, actor)
			}
			return r, nil
		},
	}, dir
}

func publisherOf(t *testing.T, r *recording) (g *gateway, dir string) {
	t.Helper()
	o, dir := publishing(t, r)
	g, err := newGateway(context.Background(), o, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return g, dir
}

// recordedIn returns the submissions that the journals below a directory
// have.
func recordedIn(t *testing.T, dir string) (all []journal.Submission) {
	t.Helper()
	s := journalIn(dir)
	names, _, err := s.Names()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		h, err := s.Read(name)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, h.Submissions()...)
	}
	return all
}

func submitted(t *testing.T, text string) (out submissionOut) {
	t.Helper()
	if err := stdjson.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return out
}

// What submit_review says of a publication, and of the same plan again:
// from the same review, and from another one of another process.
func TestWhatASubmissionSaysOfAPublication(t *testing.T) {
	r := &recording{}
	g, dir := publisherOf(t, r)
	id, plan := drafted(t, g)
	first := succeeds(t, g, "submit_review", map[string]any{"review_id": id, "plan_id": plan})
	h := recordedIn(t, dir)
	if len(h) != 1 {
		t.Fatalf("the journal has %+v", h)
	}
	const end = `","mode":"live","replayed":false,"result":"published","stopped":"completed",` +
		`"steps":[{"step":1,"kind":"summary","outcome":"confirmed","remote_id":"1"},{"step":2,"kind":"approve","outcome":"confirmed"}],` +
		`"verification":{"result":"verified","differs":[],"missing":[]}}`
	if want := `{"review_id":"` + id + `","submission_id":"` + h[0].ID + `","plan_id":"` + plan + end; first != want {
		t.Errorf("submit_review says %s\nwant %s", first, want)
	}
	if again := succeeds(t, g, "submit_review", map[string]any{"review_id": id, "plan_id": plan}); again != strings.Replace(first, `"replayed":false`, `"replayed":true`, 1) {
		t.Errorf("submitted again: %s", again)
	}
	for tool, arguments := range map[string]map[string]any{"set_draft": draftFor(id, "second"), "submit_review": {"review_id": id, "plan_id": "plan_x"}} {
		if text, failed := through(t, g, context.Background(), tool, arguments, nil, nil); !failed || text != textSubmitted {
			t.Errorf("%s after it: %s", tool, text)
		}
	}

	// Another process that never saw the approval.
	r.approved = false
	hidden := r.sent
	r.sent = nil
	o, _ := publishing(t, r)
	o.Journal = journalIn(dir)
	other, err := newGateway(context.Background(), o, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id2, plan2 := drafted(t, other)
	if plan2 != plan {
		t.Fatal("it is another plan")
	}
	text := succeeds(t, other, "submit_review", map[string]any{"review_id": id2, "plan_id": plan})
	if want := strings.Replace(strings.Replace(first, id, id2, 1), `"replayed":false`, `"replayed":true`, 1); text != want || r.steps() != 0 {
		t.Errorf("in another process: %s\nwant %s", text, want)
	}
	r.sent = hidden
}

// What can be done after a submission is said in fixed words, for every way
// that it can end.
func TestWhatASubmissionSaysOfItsRecovery(t *testing.T) {
	lost := errors.New("REMOTE-TEXT")
	for name, tc := range map[string]struct {
		answer          func(r *recording, n int, usual forge.Receipt) (forge.Receipt, error)
		result, stopped string
		verification    string
		recovery        []string
	}{
		"nothing took effect": {func(*recording, int, forge.Receipt) (forge.Receipt, error) {
			return forge.Receipt{Effect: forge.Refused}, nil
		},
			"rejected", "rejected", "verified", []string{recoveryNothing}},
		"no answer to the first": {func(*recording, int, forge.Receipt) (forge.Receipt, error) { return forge.Receipt{}, lost },
			"uncertain", "uncertain", "unverified", []string{recoveryUncertain, recoveryUnverified}},
		"no answer to the last": {func(_ *recording, n int, usual forge.Receipt) (forge.Receipt, error) {
			if n == 2 {
				return forge.Receipt{}, lost
			}
			return usual, nil
		}, "uncertain", "uncertain", "unverified", []string{recoveryUncertain, recoveryUnverified}},
		"it moved after the first": {func(r *recording, _ int, usual forge.Receipt) (forge.Receipt, error) {
			r.source = strings.Repeat("c", 40)
			return usual, nil
		}, "partial", "moved", "changed", []string{recoveryPartial, recoveryChanged}},
		"it moved after the last": {func(r *recording, n int, usual forge.Receipt) (forge.Receipt, error) {
			if n == 2 {
				r.source = strings.Repeat("c", 40)
			}
			return usual, nil
		}, "published", "completed", "changed", []string{recoveryChanged}},
	} {
		r := &recording{}
		r.answer = func(n int, usual forge.Receipt) (forge.Receipt, error) { return tc.answer(r, n, usual) }
		g, dir := publisherOf(t, r)
		id, plan := drafted(t, g)
		text := succeeds(t, g, "submit_review", map[string]any{"review_id": id, "plan_id": plan})
		out := submitted(t, text)
		if out.Result != tc.result || out.Stopped != tc.stopped || out.Verification.Result != tc.verification || out.Recovery != strings.Join(tc.recovery, " ") || strings.Contains(text, "REMOTE") {
			t.Errorf("%s: %s", name, text)
		}
		if tc.result != "uncertain" {
			continue
		}
		// Another plan waits until the owner has found out, and is told of
		// which submission and which step.
		r.approved = false
		id, _ = reviewOf(t, g)
		succeeds(t, g, "set_draft", map[string]any{"review_id": id, "comments": []any{map[string]any{"body": "x"}}, "decision": "keep"})
		_, step := recordedIn(t, dir)[0], len(r.sent)
		want := textUnresolved + out.SubmissionID + ", step " + strconv.Itoa(step)
		if got, failed := through(t, g, context.Background(), "submit_review", map[string]any{"review_id": id, "plan_id": planOf(t, g, id)}, nil, nil); !failed || got != want {
			t.Errorf("%s, and another plan: %s", name, got)
		}
	}
}

// Where nobody looked at the pull request afterwards, the answer says of
// everything that it was not seen.
func TestASubmissionThatNobodyLookedAtAfterwards(t *testing.T) {
	r := &recording{}
	g, dir := publisherOf(t, r)
	id, plan := drafted(t, g)
	rv, _ := g.store.Review(id)
	// Another process recorded its intent, and is gone.
	shown, _, err := rv.Preview(bitbucket.Plan)
	if err != nil {
		t.Fatal(err)
	}
	terms := rv.Terms()
	h := journal.Header{Alias: terms.Alias, Author: rv.Author.ID, Coverage: journal.Coverage{Files: 1, PatchesDelivered: 1, DiscussionCaptured: true, Pages: 1, PagesDelivered: 1, Complete: true}, Plan: journal.Plan{
		Provider: terms.Provider, Actor: terms.Actor, Pin: rv.Pin, Verdict: rv.Verdict, Mode: terms.Mode, Grants: terms.Grants, Disclosure: terms.Disclosure, Steps: shown.Steps,
	}}
	c, err := journalIn(dir).Open(h.Plan.Key())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Begin(h); err != nil {
		t.Fatal(err)
	}
	c.Close()
	out := submitted(t, succeeds(t, g, "submit_review", map[string]any{"review_id": id, "plan_id": plan}))
	v := out.Verification
	if !out.Replayed || out.Stopped != "interrupted" || out.Steps[0].Reason != "unrecorded" || v.Result != "unverified" || len(v.Differs) != 0 ||
		!slices.Equal(v.Missing, []journal.Subject{journal.State, journal.Revisions, journal.Author, journal.Verdict, journal.Comparison, journal.Discussion, journal.Outcomes}) ||
		out.Recovery != recoveryUncertain+" "+recoveryUnverified || r.steps() != 0 {
		t.Errorf("submit_review says %+v with %+v", out, v)
	}
	// Where the journal failed the owner looks there first.
	s := journal.Submission{Stop: journal.StopJournal, Steps: []journal.Step{{Outcome: journal.Unknown, Reason: journal.Unrecorded}}}
	s.Plan.Mode = journal.Live
	if got := recoveryOf(s); got != recoveryJournal+" "+recoveryUnverified {
		t.Errorf("after a failure of the journal: %s", got)
	}
}

// A caller that gives up during a publication is still answered with what
// became of it, since that is recorded whether or not anybody hears it.
func TestAPublicationStandsForACallerThatGaveUp(t *testing.T) {
	for name, tc := range map[string]struct {
		during  int // the step that is under way, and none
		after   bool
		sent    int
		result  string
		stopped string
	}{
		"during the first step": {during: 1, sent: 1, result: "partial", stopped: "cancelled"},
		"during the last step":  {during: 2, sent: 2, result: "published", stopped: "completed"},
		"when all is done":      {after: true, sent: 2, result: "published", stopped: "completed"},
	} {
		r := &recording{}
		g, dir := publisherOf(t, r)
		id, plan := drafted(t, g)
		req := asked()
		r.on = func(n int) {
			if n == tc.during {
				req.giveUp()
			}
		}
		var after func()
		if tc.after {
			after = req.giveUp
		}
		text, failed := through(t, g, req, "submit_review", map[string]any{"review_id": id, "plan_id": plan}, nil, after)
		if failed {
			t.Fatalf("%s: %s", name, text)
		}
		out := submitted(t, text)
		if h := recordedIn(t, dir); out.Result != tc.result || out.Stopped != tc.stopped || r.steps() != tc.sent || len(h) != 1 || string(h[0].Result()) != tc.result || h[0].Ended.IsZero() {
			t.Errorf("%s: %s, and the journal has %+v", name, text, h)
		}
		// The review is closed with it.
		again := submitted(t, succeeds(t, g, "submit_review", map[string]any{"review_id": id, "plan_id": plan}))
		if !again.Replayed || again.SubmissionID != out.SubmissionID || r.steps() != tc.sent {
			t.Errorf("%s, and again: %+v", name, again)
		}
	}
	// Before anything was sent the call is cancelled as any other.
	r := &recording{}
	g, dir := publisherOf(t, r)
	id, plan := drafted(t, g)
	req := asked()
	if text, failed := through(t, g, req, "submit_review", map[string]any{"review_id": id, "plan_id": plan}, req.giveUp, nil); !failed || text != saidCancelled || r.steps() != 0 || len(recordedIn(t, dir)) != 0 {
		t.Errorf("given up before it: %s", text)
	}
}

// leaving is the way of a client to a server, which a test can cut.
type leaving struct {
	mcp.Transport
	conn mcp.Connection
}

func (l *leaving) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := l.Transport.Connect(ctx)
	l.conn = conn
	return conn, err
}

// The server ends while a step is under way: it is told to stop, or its
// client goes. It waits for the answer to that step and records it, sends
// nothing more, and only then returns.
func TestTheServerWaitsForAStepThatWasSent(t *testing.T) {
	for _, how := range []string{"it is told to stop", "the client goes"} {
		t.Run(how, func(t *testing.T) {
			r := &recording{}
			o, dir := publishing(t, r)
			entered, release := make(chan struct{}), make(chan struct{})
			r.on = func(int) {
				close(entered)
				<-release
			}
			life, stop := context.WithCancel(context.Background())
			defer stop()
			serverSide, clientSide := mcp.NewInMemoryTransports()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				run(life, o, serverSide)
			}()
			gone, leave := context.WithCancel(context.Background())
			defer leave()
			conn := &leaving{Transport: clientSide}
			client := clientTo(t, conn)
			call := func(tool string, arguments map[string]any) map[string]any {
				t.Helper()
				res, err := client.CallTool(gone, &mcp.CallToolParams{Name: tool, Arguments: arguments})
				if err != nil || res.IsError {
					t.Fatalf("%s: %+v, %v", tool, res, err)
				}
				return res.StructuredContent.(map[string]any)
			}
			opened := call("open_review", openTrial)
			id := opened["review_id"].(string)
			call("read_patch", map[string]any{"review_id": id, "file_id": opened["files"].([]any)[0].(map[string]any)["file_id"]})
			call("list_threads", map[string]any{"review_id": id})
			call("set_draft", draftFor(id, "first"))
			plan := call("show_draft", map[string]any{"review_id": id})["plan_id"]
			go client.CallTool(gone, &mcp.CallToolParams{Name: "submit_review", Arguments: map[string]any{"review_id": id, "plan_id": plan}})
			soon(t, "the first step is under way", entered)

			if how == "it is told to stop" {
				stop()
			} else {
				conn.conn.Close()
			}
			select {
			case <-ended:
				t.Error("the server ended while a step was under way")
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
			soon(t, "the server ends", ended)
			h := recordedIn(t, dir)
			if len(h) != 1 || h[0].Stop != journal.StopCancelled || h[0].Steps[0] != (journal.Step{Outcome: journal.Confirmed, RemoteID: "1"}) || h[0].Steps[1].Outcome != journal.NotAttempted || r.steps() != 1 {
				t.Errorf("the journal has %+v, and %d steps were sent", h, r.steps())
			}
		})
	}
}

// The width that a plan has for the journal is the room that its preview
// takes in an answer, but for a number that is the same for every plan. So
// an answer has room for the preview of every plan that the journal takes,
// whatever stands against it, and set_draft goes by the very same rule.
func TestTheWidthOfAPlanIsThatOfItsPreview(t *testing.T) {
	g, _ := publisherOf(t, &recording{})
	id, _ := reviewOf(t, g)
	r, _ := g.store.Review(id)
	// What takes the most room of all that can stand against a draft at once:
	// nothing_to_submit stands alone, and of two more pairs one can.
	widest := slices.DeleteFunc(review.Objections(), func(o review.Objection) bool {
		return o == review.NothingToSubmit || o == review.OwnChange || o == review.AlreadyApproved
	})
	if len(widest) != len(review.Objections())-3 || len(review.OwnChange) > len(review.AuthorNotKnown) || len(review.AlreadyApproved) > len(review.WithdrawalRequired) {
		t.Errorf("the widest objections are not %v", widest)
	}
	// The journals that there are were written by this number.
	if journal.MaxWidth < 43474 {
		t.Errorf("a plan may be %d wide, and could be wider before", journal.MaxWidth)
	}
	around := 0
	texts := []string{"x", `"\\"`, "\x01\n\t\x7f", "\u2028<&>", "яß漢🙂"}
	for _, base := range []string{"", strings.Repeat("e", 40)} {
		for _, branch := range append(texts, strings.Repeat(`a"`, 500)) {
			for _, steps := range [][]forge.Step{nil, {{Kind: forge.StepApprove}}, {{Kind: forge.StepComment, Body: texts[1]}, {Kind: forge.StepComment, Body: texts[2] + texts[3]}, {Kind: forge.StepSummary, Body: strings.Repeat(texts[4], 900)}, {Kind: forge.StepApprove}}, slices.Repeat([]forge.Step{{Kind: forge.StepComment, Body: strings.Repeat("x", 4096)}}, 10)} {
				r.Pin.SourceBranch, r.Pin.TargetBranch, r.Pin.Base = branch, "m"+branch, base
				terms := r.Terms()
				h := journal.Header{Alias: terms.Alias, Plan: journal.Plan{Actor: r.Actor, Pin: r.Pin, Verdict: r.Verdict, Mode: terms.Mode, Steps: steps}}
				out := previewOf(r, review.Preview{Steps: steps, Objections: widest, PlanID: strings.Repeat("f", review.PlanWidth)})
				out.Coverage = widestCoverage
				_, size, err := result(out)
				if around == 0 {
					around = size - h.Width()
				}
				if err != nil || size-h.Width() != around || r.Fits(steps) != h.Fits() || h.Fits() && size > ownLimit {
					t.Errorf("%d steps on %.20q: %d bytes for a width of %d, which is %d more and not %d (%v)", len(steps), branch, size, h.Width(), size-h.Width(), around, err)
				}
			}
		}
	}
	if spare := ownLimit - around - journal.MaxWidth; spare < 0 {
		t.Errorf("the widest preview is %d bytes longer than an answer", -spare)
	} else {
		t.Logf("%d bytes to spare", spare)
	}
	h := journal.Header{Plan: journal.Plan{Pin: forge.Pin{SourceBranch: "\xff"}}}
	if h.Fits() {
		t.Error("a name that is no text fits")
	}
}

// What the journal counts for the answer that opened a review is that
// answer with everything at its least that a record does not show.
func TestTheLeastAnswerThatOpensAReview(t *testing.T) {
	if ownLimit != resultLimit-protocolRoom {
		t.Errorf("a tool may fill %d bytes of %d, of which %d are kept", ownLimit, resultLimit, protocolRoom)
	}
	g, _ := publisherOf(t, &recording{})
	id, _ := reviewOf(t, g)
	r, _ := g.store.Review(id)
	for _, c := range []review.Coverage{
		{Files: 0, Discussion: review.Discussion{Pages: 1}},
		{Files: 200, WithGaps: 200, Discussion: review.Discussion{Pages: 1000, Cut: true}},
		{Files: 12, WithGaps: 5, PatchesDelivered: 4, Unread: make([]string, 5), Discussion: review.Discussion{Pages: 20}},
		{Files: 160, PatchesDelivered: 160, Discussion: review.Discussion{Pages: 1}},
		{Files: 157, WithGaps: 157, PatchesDelivered: 157, Discussion: review.Discussion{Pages: 1}},
	} {
		for _, branch := range []string{"b", `<"\\é\n`, strings.Repeat("b", 5000)} {
			for _, base := range []string{"", "abc"} {
				r.Pin.SourceBranch, r.Pin.Base = branch, base
				terms := r.Terms()
				h := journal.Header{Alias: terms.Alias, Coverage: journal.Coverage{
					Files: c.Files, FilesWithGaps: c.WithGaps, PatchesDelivered: c.PatchesDelivered, UnreadFiles: len(c.Unread),
					DiscussionCaptured: !c.Discussion.Cut, Pages: c.Discussion.Pages, PagesDelivered: 1,
				}, Plan: journal.Plan{Actor: r.Actor, Pin: r.Pin, Verdict: r.Verdict, Mode: terms.Mode, Grants: terms.Grants}}

				out := opened(r)
				out.Title, out.Description, out.Author, out.Files = "", "", nil, []fileOut{}
				at := c
				at.PatchesDelivered, at.Unread, at.Complete = 0, []string{}, false
				for i := range c.Files {
					one := fileOut{FileID: r.Files[0].ID, Status: string(forge.Added), NewPath: "x", Gaps: []string{}}
					// Those without a page come first, and they have a gap each.
					without := c.Files - c.PatchesDelivered - len(c.Unread)
					switch {
					case i < without:
						one.Gaps = gapsOf([]forge.Gap{forge.NoPatch})
					case i < c.WithGaps:
						one.Gaps = gapsOf([]forge.Gap{forge.Binary})
					}
					if i >= without {
						one.Pages, at.Unread = 1, append(at.Unread, one.FileID)
					}
					out.Files = append(out.Files, one)
				}
				out.Coverage = coverageOf(at)
				_, size, err := result(out)
				if err != nil || size != h.Opening() {
					t.Errorf("%+v on %.10q: the least answer has %d bytes, and the journal counts %d (%v)", c, branch, size, h.Opening(), err)
				}
			}
		}
	}
	// No status has a shorter name, and no gap of a file with or without a
	// patch.
	for gap, name := range fileGaps {
		if gap != forge.NoPatch && len(name) < len("binary_content") || len(name) < len("no_patch") {
			t.Errorf("the gap %d has the name %q", gap, name)
		}
	}
	for _, status := range []forge.Status{forge.Added, forge.Removed, forge.Modified, forge.Renamed} {
		if len(status) < len(forge.Added) {
			t.Errorf("the status %q", status)
		}
	}
}

// The widest result that a submission can have fits an answer: as many steps
// as a plan has, with the longest identities, and everything to say of them.
func TestTheWidestSubmissionFits(t *testing.T) {
	longest := strings.Repeat("<", 256)
	all := []journal.Subject{journal.State, journal.Revisions, journal.Author, journal.Verdict, journal.Comparison, journal.Comments, journal.Discussion, journal.Outcomes}
	made := review.Submission{Replayed: true, Submission: journal.Submission{
		ID: "submission_" + strings.Repeat("f", 32), PlanID: strings.Repeat("f", review.PlanWidth), Stop: journal.StopUnreadable,
		Verification: &journal.Verification{Result: journal.VerifiedChanged, Differs: all, Missing: all, Observed: slices.Repeat([]journal.Observed{{Source: longest, Destination: longest, Base: longest, Verdict: forge.VerdictChangesRequested}}, 2)},
	}}
	made.Plan.Mode = journal.Live
	for range journal.MaxSteps {
		made.Plan.Steps = append(made.Plan.Steps, forge.Step{Kind: forge.StepSummary})
		made.Steps = append(made.Steps, journal.Step{Outcome: journal.NotAttempted, Reason: journal.InvalidReceipt, RemoteID: longest, Finding: journal.FoundNotPublished})
	}
	out := submissionOf(&review.Review{ID: "review_" + strings.Repeat("f", 32)}, made)
	out.Recovery = strings.Join([]string{recoveryUncertain, recoveryPartial, recoveryNothing, recoveryChanged, recoveryUnverified, recoveryJournal}, " ")
	_, size, err := result(out)
	if err != nil || size > ownLimit {
		t.Errorf("the widest submission takes %d bytes of %d (%v)", size, ownLimit, err)
	}
	t.Logf("the widest submission takes %d bytes of %d", size, ownLimit)
	if !slices.Equal(all, out.Verification.Differs) {
		t.Error("the result has not all of it")
	}
}
