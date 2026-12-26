package review_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// now is what a submission finds: the configuration and the change as a
// test sets them, and a record of what was asked, in order.
type now struct {
	terms    review.Terms
	termsErr error
	source   *source
	fromErr  error
	calls    []string
	journal  *journal.Store
}

func nowOf(t *testing.T, r *review.Review) *now {
	n := &now{terms: r.Terms(), journal: storeIn(filepath.Join(t.TempDir(), "journal"), quick{})}
	n.source = &source{states: []forge.State{{Pin: r.Pin, Verdict: r.Verdict, Meta: forge.Meta{Author: forge.Account{ID: r.Author.ID}}}}, discussion: talk()}
	return n
}

func (n *now) against() review.Against {
	return review.Against{
		Terms:   func() (review.Terms, error) { n.calls = append(n.calls, "terms"); return n.terms, n.termsErr },
		Source:  func() (review.Source, error) { n.calls = append(n.calls, "source"); return n.source, n.fromErr },
		Journal: n.journal,
	}
}

func (n *now) asked() []string { return append(slices.Clone(n.calls), n.source.calls...) }

// kinds are the kinds of the steps of a submission. Every step of it has an
// outcome.
func kinds(s review.Submission) []forge.StepKind {
	var out []forge.StepKind
	for _, step := range s.Plan.Steps {
		out = append(out, step.Kind)
	}
	return out[:len(s.Steps)]
}

// ready is a review that was read whole, with a draft and its preview.
func ready(t *testing.T, draft forge.Draft) (*review.Review, string) {
	t.Helper()
	r := fresh(t, nil)
	readAll(t, r)
	replace(t, r, draft)
	return r, preview(t, r).PlanID
}

var (
	approval    = draftOf(forge.Approve, "s", "c")
	commentOnly = draftOf(forge.Keep, "", "c")
)

// A submission in dry-run makes its checks once, asks for the discussion
// only for an approval, and is recorded when it was handed over.
func TestASimulation(t *testing.T) {
	for name, tc := range map[string]struct {
		draft forge.Draft
		asked []string
		steps []forge.StepKind
	}{
		"an approval": {approval, []string{"terms", "source", "inspect", "threads"}, []forge.StepKind{forge.StepComment, forge.StepSummary, forge.StepApprove}},
		"a comment":   {commentOnly, []string{"terms", "source", "inspect"}, []forge.StepKind{forge.StepComment}},
	} {
		r, id := ready(t, tc.draft)
		n := nowOf(t, r)
		made, record, err := r.Submit(context.Background(), id, n.against())
		if err != nil || made.PlanID != id || made.Plan.Mode != "dry-run" || made.Replayed || made.Result() != journal.ResultSimulated || !slices.Equal(kinds(made), tc.steps) {
			t.Fatalf("%s: Submit = %+v, %v", name, made, err)
		}
		if !slices.Equal(n.asked(), tc.asked) || !slices.Equal(n.source.actors, []string{viewer}) {
			t.Errorf("%s: asked %v for %v", name, n.asked(), n.source.actors)
		}
		// It was not handed over: the review is as it was before.
		if shown := preview(t, r); shown.Submitted || shown.PlanID != id {
			t.Errorf("%s: before it is recorded the review shows %+v", name, shown)
		}
		record()

		// From here on nothing is asked and nothing changes.
		n = nowOf(t, r)
		n.terms, n.termsErr, n.fromErr = review.Terms{}, errStop, errStop
		again, record, err := r.Submit(context.Background(), id, n.against())
		if made.Replayed = true; err != nil || !reflect.DeepEqual(again, made) {
			t.Errorf("%s: submitted again: %+v, %v", name, again, err)
		}
		record()
		if _, _, err := r.Submit(context.Background(), "plan_other", n.against()); !errors.Is(err, review.ErrOtherPlan) {
			t.Errorf("%s: another plan: %v", name, err)
		}
		if _, err := r.Replace(commentOnly, anySize); !errors.Is(err, review.ErrSubmitted) {
			t.Errorf("%s: another draft: %v", name, err)
		}
		shown, install, err := r.Preview(func(forge.State, forge.Draft) ([]forge.Step, error) { return nil, errStop })
		if err != nil || !shown.Submitted || shown.PlanID != id || len(shown.Steps) != len(tc.steps) {
			t.Errorf("%s: the preview is %+v, %v", name, shown, err)
		}
		install()
		if len(n.asked()) != 0 {
			t.Errorf("%s: a submitted review asked %v", name, n.asked())
		}
		readAll(t, r)
	}
}

// Whatever is not as it was when the review was captured ends the
// submission at that check, with a reason of its own, and records nothing.
func TestAStalePlan(t *testing.T) {
	unavailable := &forge.Refusal{Reason: forge.Unavailable}
	closed := &forge.Refusal{Reason: forge.NotOpen}
	termsOnly, inspected, all := []string{"terms"}, []string{"terms", "source", "inspect"}, []string{"terms", "source", "inspect", "threads"}
	config := func(change func(*review.Terms)) func(*now) { return func(n *now) { change(&n.terms) } }
	state := func(change func(*forge.State)) func(*now) { return func(n *now) { change(&n.source.states[0]) } }
	discussion := func(change func(*forge.ThreadSet)) func(*now) {
		return func(n *now) { change(&n.source.discussion) }
	}
	comments := func(change func([]forge.Comment)) func(*now) {
		return discussion(func(d *forge.ThreadSet) { change(d.Threads[0].Comments) })
	}
	seven, far := int64(7), int64(1)<<32+2
	for name, tc := range map[string]struct {
		change func(*now)
		want   error
		asked  []string
		// approval: the change matters to an approval alone.
		approval bool
	}{
		"the configuration cannot be read": {func(n *now) { n.termsErr = errStop }, errStop, termsOnly, false},
		"another place":                    {config(func(t *review.Terms) { t.Location = "/elsewhere" }), review.ErrTerms, termsOnly, false},
		"another provider":                 {config(func(t *review.Terms) { t.Provider = "other" }), review.ErrTerms, termsOnly, false},
		"another store of the credential":  {config(func(t *review.Terms) { t.Credential = "environment" }), review.ErrTerms, termsOnly, false},
		"another account":                  {config(func(t *review.Terms) { t.Actor = somebody }), review.ErrTerms, termsOnly, false},
		"another alias":                    {config(func(t *review.Terms) { t.Alias = "other" }), review.ErrTerms, termsOnly, false},
		"another repository name":          {config(func(t *review.Terms) { t.Repo.Name = "workspace/other" }), review.ErrTerms, termsOnly, false},
		"another repository":               {config(func(t *review.Terms) { t.Repo.ID = somebody }), review.ErrTerms, termsOnly, false},
		"another mode":                     {config(func(t *review.Terms) { t.Mode = "live" }), review.ErrTerms, termsOnly, false},
		"a grant less":                     {config(func(t *review.Terms) { t.Grants = []string{"comment"} }), review.ErrTerms, termsOnly, false},
		"a grant more":                     {config(func(t *review.Terms) { t.Grants = append(t.Grants, "decline") }), review.ErrTerms, termsOnly, false},
		"another disclosure":               {config(func(t *review.Terms) { t.Disclosure = false }), review.ErrTerms, termsOnly, false},

		"no way to the forge":     {func(n *now) { n.fromErr = errStop }, errStop, []string{"terms", "source"}, false},
		"the change is not read":  {func(n *now) { n.source.inspectErr = []error{unavailable} }, unavailable, inspected, false},
		"the change is closed":    {func(n *now) { n.source.inspectErr = []error{closed} }, closed, inspected, false},
		"another source":          {state(func(s *forge.State) { s.Pin.Source = pin.Destination }), review.ErrPinMoved, inspected, false},
		"another destination":     {state(func(s *forge.State) { s.Pin.Destination = pin.Source }), review.ErrPinMoved, inspected, false},
		"another source branch":   {state(func(s *forge.State) { s.Pin.SourceBranch = "x" }), review.ErrPinMoved, inspected, false},
		"another target branch":   {state(func(s *forge.State) { s.Pin.TargetBranch = "x" }), review.ErrPinMoved, inspected, false},
		"another base":            {state(func(s *forge.State) { s.Pin.Base = "x" }), review.ErrPinMoved, inspected, false},
		"a repository at the pin": {state(func(s *forge.State) { s.Pin.Repo.ID = somebody }), review.ErrPinMoved, inspected, false},
		"another author":          {state(func(s *forge.State) { s.Meta.Author.ID = viewer }), review.ErrAuthorMoved, inspected, false},
		"no author any more":      {state(func(s *forge.State) { s.Meta.Author.ID = "" }), review.ErrAuthorMoved, inspected, false},
		"approved meanwhile":      {state(func(s *forge.State) { s.Verdict = forge.VerdictApproved }), review.ErrVerdictMoved, inspected, false},
		"changes requested":       {state(func(s *forge.State) { s.Verdict = forge.VerdictChangesRequested }), review.ErrVerdictMoved, inspected, false},

		"the discussion is not read": {func(n *now) { n.source.threadsErr = unavailable }, unavailable, all, true},
		"a part of the discussion":   {discussion(func(d *forge.ThreadSet) { d.Gaps = []forge.DiscussionGap{forge.MoreComments} }), review.ErrDiscussionMoved, all, true},
		"a new comment": {discussion(func(d *forge.ThreadSet) {
			d.Threads = append(d.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "44", Body: "stop"}}})
		}), review.ErrDiscussionMoved, all, true},
		"a new answer": {discussion(func(d *forge.ThreadSet) {
			d.Threads[1].Comments = append(d.Threads[1].Comments, forge.Comment{ID: "44", Parent: "43", Body: "no"})
		}), review.ErrDiscussionMoved, all, true},
		"a comment that is gone":        {discussion(func(d *forge.ThreadSet) { d.Threads = d.Threads[:1] }), review.ErrDiscussionMoved, all, true},
		"no discussion any more":        {discussion(func(d *forge.ThreadSet) { d.Threads = nil }), review.ErrDiscussionMoved, all, true},
		"a comment reopened":            {discussion(func(d *forge.ThreadSet) { d.Threads[1].Resolution = forge.ThreadUnresolved }), review.ErrDiscussionMoved, all, true},
		"a thread that is settled":      {discussion(func(d *forge.ThreadSet) { d.Threads[0].Resolution = forge.ThreadResolved }), review.ErrDiscussionMoved, all, true},
		"a comment with another number": {comments(func(c []forge.Comment) { c[1].ID = "40" }), review.ErrDiscussionMoved, all, true},
		"a text that was edited":        {comments(func(c []forge.Comment) { c[1].Body = "so." }), review.ErrDiscussionMoved, all, true},
		"an answer to another comment":  {comments(func(c []forge.Comment) { c[1].Parent = "43" }), review.ErrDiscussionMoved, all, true},
		"another author of a comment":   {comments(func(c []forge.Comment) { c[1].Author.ID = somebody }), review.ErrDiscussionMoved, all, true},
		"a comment that was deleted":    {comments(func(c []forge.Comment) { c[1].Deleted = true }), review.ErrDiscussionMoved, all, true},
		"a comment that is pending":     {comments(func(c []forge.Comment) { c[1].Pending = true }), review.ErrDiscussionMoved, all, true},
		"a comment that has no place":   {comments(func(c []forge.Comment) { c[0].Inline = nil }), review.ErrDiscussionMoved, all, true},
		"a comment in another file":     {comments(func(c []forge.Comment) { c[0].Inline.Path = "b" }), review.ErrDiscussionMoved, all, true},
		"a comment on another old line": {comments(func(c []forge.Comment) { c[0].Inline.From = &seven }), review.ErrDiscussionMoved, all, true},
		"a comment on another new line": {comments(func(c []forge.Comment) { c[0].Inline.To = &seven }), review.ErrDiscussionMoved, all, true},
		// The same number as before in its lower 32 bits.
		"a comment on a line far off": {comments(func(c []forge.Comment) { c[0].Inline.To = &far }), review.ErrDiscussionMoved, all, true},
		"another first old line":      {comments(func(c []forge.Comment) { c[0].Inline.StartFrom = &seven }), review.ErrDiscussionMoved, all, true},
		"another first new line":      {comments(func(c []forge.Comment) { c[0].Inline.StartTo = nil }), review.ErrDiscussionMoved, all, true},
	} {
		t.Run(name, func(t *testing.T) {
			for _, draft := range []forge.Draft{approval, commentOnly} {
				r, id := ready(t, draft)
				n := nowOf(t, r)
				tc.change(n)
				made, record, err := r.Submit(context.Background(), id, n.against())
				if tc.approval && draft.Decision == forge.Keep {
					// A comment does not wait for the discussion.
					if err != nil || !slices.Equal(n.asked(), inspected) {
						t.Errorf("a comment: %v after %v", err, n.asked())
					}
					continue
				}
				if !errors.Is(err, tc.want) || record != nil || made.PlanID != "" || !slices.Equal(n.asked(), tc.asked) {
					t.Errorf("%s: %+v, %v after %v; want %v after %v", draft.Decision, made, err, n.asked(), tc.want, tc.asked)
				}
				// Nothing is recorded, and the plan can be tried again.
				if _, _, err := r.Submit(context.Background(), id, nowOf(t, r).against()); err != nil {
					t.Errorf("%s: tried again: %v", draft.Decision, err)
				}
			}
		})
	}
}

// What does not matter to a review does not stop its submission.
func TestWhatDoesNotMakeAPlanStale(t *testing.T) {
	for name, change := range map[string]func(*now){
		"the grants in another order": func(n *now) { n.terms.Grants = []string{"approve", "comment"} },
		"other words of the change": func(n *now) {
			n.source.states[0].Meta.Title, n.source.states[0].Meta.Description, n.source.states[0].Meta.Author.Name = "t", "d", "n"
		},
		"other names and times": func(n *now) {
			for _, thread := range n.source.discussion.Threads {
				for i := range thread.Comments {
					c := &thread.Comments[i]
					c.Author.Name, c.Created, c.Updated = "x", "x", "x"
				}
			}
		},
		"the threads in another order": func(n *now) { slices.Reverse(n.source.discussion.Threads) },
	} {
		r, id := ready(t, approval)
		n := nowOf(t, r)
		change(n)
		if _, _, err := r.Submit(context.Background(), id, n.against()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Reading on after the preview neither changes the plan nor stops it.
	r := fresh(t, nil)
	replace(t, r, commentOnly)
	id := preview(t, r).PlanID
	readAll(t, r)
	made, _, err := r.Submit(context.Background(), id, nowOf(t, r).against())
	if err != nil || !made.Shown.Coverage.Complete || preview(t, r).PlanID != id {
		t.Errorf("after reading on: %+v, %v", made, err)
	}
}

// A repository in live mode is previewed and never submitted, and nothing
// is asked for it, whatever the plan.
func TestNothingIsSubmittedInLiveMode(t *testing.T) {
	for _, mode := range []string{"live", "", "DRY-RUN"} {
		r := fresh(t, func(c *review.Captured) { c.Terms.Mode = mode })
		readAll(t, r)
		replace(t, r, approval)
		id := preview(t, r).PlanID
		n := nowOf(t, r)
		for _, plan := range []string{id, "plan_other"} {
			if made, record, err := r.Submit(context.Background(), plan, n.against()); !errors.Is(err, review.ErrLive) || record != nil || made.PlanID != "" {
				t.Errorf("%q: Submit = %+v, %v", mode, made, err)
			}
		}
		if id == "" || len(n.asked()) != 0 {
			t.Errorf("%q: the plan %q, asked %v", mode, id, n.asked())
		}
	}
}

// A caller that gives up during any of the checks submits nothing, and
// nothing more is asked for it.
func TestASubmissionForACallerThatGaveUp(t *testing.T) {
	for _, tc := range []struct {
		during string
		asked  []string
	}{
		{"", nil},
		{"terms", []string{"terms", "source"}},
		{"source", []string{"terms", "source"}},
		{"inspect", []string{"terms", "source", "inspect"}},
		{"threads", []string{"terms", "source", "inspect", "threads"}},
	} {
		r, id := ready(t, approval)
		ctx, cancel := context.WithCancel(context.Background())
		n := nowOf(t, r)
		against := n.against()
		terms, from := against.Terms, against.Source
		at := func(step string) {
			if step == tc.during {
				cancel()
			}
		}
		at("")
		against.Terms = func() (review.Terms, error) { at("terms"); return terms() }
		against.Source = func() (review.Source, error) { at("source"); return from() }
		n.source.during = map[int]func(){1: func() { at("inspect") }, 2: func() { at("threads") }}
		made, record, err := r.Submit(ctx, id, against)
		if !errors.Is(err, context.Canceled) || record != nil || made.PlanID != "" || !slices.Equal(n.asked(), tc.asked) {
			t.Errorf("during %q: %+v, %v after %v, want %v", tc.during, made, err, n.asked(), tc.asked)
		}
		if shown := preview(t, r); shown.Submitted {
			t.Errorf("during %q: the review is submitted", tc.during)
		}
		cancel()
	}
}
