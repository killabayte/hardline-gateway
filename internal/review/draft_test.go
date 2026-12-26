package review_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

const (
	somebody = "{99999999-8888-7777-6666-555555555555}"
	footer   = "\n\nReviewed with an AI agent on behalf of the account owner."
)

// terms are those of a repository in dry-run that permits both effects of
// this release.
func terms() review.Terms {
	return review.Terms{
		Location: "/private/config.json", Provider: "bitbucket-cloud", Credential: "keychain", Actor: viewer,
		Alias: "trial", Repo: repo, Mode: "dry-run", Grants: []string{"comment", "approve"}, Disclosure: true,
	}
}

// talk is a discussion with something in every member that a comment has.
func talk() forge.ThreadSet {
	line := func(n int64) *int64 { return &n }
	return forge.ThreadSet{Threads: []forge.Thread{
		{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{
			{ID: "41", Author: forge.Account{ID: somebody, Name: "Somebody"}, Body: "why?", Created: "then", Updated: "later", Inline: &forge.Inline{Path: "a", From: line(1), To: line(2), StartFrom: line(1), StartTo: line(1)}},
			{ID: "42", Parent: "41", Author: forge.Account{ID: viewer, Name: "Owner"}, Body: "so", Created: "then"},
		}},
		{Resolution: forge.ThreadResolved, Comments: []forge.Comment{{ID: "43", Body: "fine"}}},
	}}
}

// captured is a change of somebody else, on which the account has said
// nothing, with one file and a discussion.
func captured() review.Captured {
	c := of(file("a", "patch\n"))
	c.Actor, c.Verdict, c.Terms, c.Discussion = viewer, forge.VerdictNone, terms(), talk()
	c.Meta.Author = forge.Account{ID: somebody, Name: "Somebody"}
	return c
}

// roomy are limits that cut nothing.
func roomy() review.Limits {
	l := small()
	l.PatchPage, l.ThreadPage, l.Body, l.Name = 1000, 1000, 1000, 100
	return l
}

func fresh(t *testing.T, change func(*review.Captured)) *review.Review {
	t.Helper()
	c := captured()
	if change != nil {
		change(&c)
	}
	return one(t, roomy(), c)
}

// readAll delivers everything that there is of a review.
func readAll(t *testing.T, r *review.Review) {
	t.Helper()
	for _, f := range r.Files {
		var cursor *string
		for {
			read, delivered, err := r.Patch(f.ID, cursor)
			if err != nil {
				t.Fatal(err)
			}
			delivered()
			if read.Next == "" {
				break
			}
			cursor = &read.Next
		}
	}
	var cursor *string
	for {
		read, delivered, err := r.Threads(cursor)
		if err != nil {
			t.Fatal(err)
		}
		delivered()
		if read.Next == "" {
			return
		}
		cursor = &read.Next
	}
}

// plan is an adapter that does what it is asked to.
func plan(state forge.State, draft forge.Draft) ([]forge.Step, error) {
	on := forge.ChangeRef{Repo: state.Pin.Repo, Change: state.Pin.Change}
	var out []forge.Step
	for _, body := range draft.Comments {
		out = append(out, forge.Step{Kind: forge.StepComment, On: on, Body: body})
	}
	if draft.Summary != "" {
		out = append(out, forge.Step{Kind: forge.StepSummary, On: on, Body: draft.Summary})
	}
	if draft.Decision == forge.Approve {
		out = append(out, forge.Step{Kind: forge.StepApprove, On: on})
	}
	return out, nil
}

func anySize([]forge.Step) bool { return true }

func draftOf(decision forge.Decision, summary string, comments ...string) forge.Draft {
	return forge.Draft{Comments: comments, Summary: summary, Decision: decision}
}

func replace(t *testing.T, r *review.Review, draft forge.Draft) {
	t.Helper()
	install, err := r.Replace(draft, anySize)
	if err != nil {
		t.Fatalf("Replace = %v", err)
	}
	install()
}

func preview(t *testing.T, r *review.Review) review.Preview {
	t.Helper()
	shown, install, err := r.Preview(plan)
	if err != nil {
		t.Fatalf("Preview = %v", err)
	}
	install()
	return shown
}

func kindsOf(steps []forge.Step) (kinds []forge.StepKind, bodies []string) {
	for _, step := range steps {
		kinds, bodies = append(kinds, step.Kind), append(bodies, step.Body)
	}
	return kinds, bodies
}

// The texts of a draft are kept as they are or refused.
func TestTheTextsOfADraft(t *testing.T) {
	many := func(n int) []string { return slices.Repeat([]string{"x"}, n) }
	text := func(s string) *string { return &s }
	longest := strings.Repeat("я", review.MaxText/2)
	for name, tc := range map[string]struct {
		comments []string
		summary  *string
		want     error
	}{
		"nothing":                           {nil, nil, nil},
		"texts with space around them":      {[]string{" \n a \t\n", "Ünïcode \"<b>\" \\ \r\n"}, text("\n s \n"), nil},
		"the longest texts":                 {[]string{longest}, text(longest), nil},
		"ten comments":                      {many(10), nil, nil},
		"nine comments and a summary":       {many(9), text("s"), nil},
		"eleven comments":                   {many(11), nil, review.ErrDraftCount},
		"ten comments and a summary":        {many(10), text("s"), review.ErrDraftCount},
		"a comment that is empty":           {[]string{"a", ""}, nil, review.ErrDraftText},
		"a comment of space alone":          {[]string{" \t\r\n\u00a0\u2003"}, nil, review.ErrDraftText},
		"a letter in the middle of nothing": {[]string{"\u200b\n a \u200b"}, nil, nil},
		"a picture":                         {[]string{"👍"}, text("✓"), nil},
		"a sign":                            {[]string{"."}, text("+"), nil},
		"a summary that nobody sees":        {nil, text("\u200b"), review.ErrDraftText},
		"a comment that nobody sees":        {[]string{"\u200b"}, nil, review.ErrDraftText},
		"controls and formats alone":        {nil, text("\x01\x1b\u00ad\u200e\u202e\u2060\ufeff \n"), review.ErrDraftText},
		"tags alone":                        {nil, text("\U000e0041\U000e007f"), review.ErrDraftText},
		"marks that stand on nothing":       {nil, text("\u034f\ufe0f\u0301"), review.ErrDraftText},
		"letters for an empty place":        {nil, text("\u115f\u1160\u3164\uffa0"), review.ErrDraftText},
		"a pattern without a dot":           {nil, text("\u2800\u2800"), review.ErrDraftText},
		"a comment that is one byte over":   {[]string{longest + "x"}, nil, review.ErrDraftText},
		"a comment with a NUL":              {[]string{"a\x00b"}, nil, review.ErrDraftText},
		"a comment that is no text":         {[]string{"a\xffb"}, nil, review.ErrDraftText},
		"a summary that is empty":           {nil, text(""), review.ErrDraftText},
		"a summary of space alone":          {nil, text("\n"), review.ErrDraftText},
		"a summary that is one byte over":   {nil, text(longest + "x"), review.ErrDraftText},
		"a summary with a NUL at its end":   {nil, text("a\x00"), review.ErrDraftText},
		"a summary cut within a character":  {nil, text("\xd1"), review.ErrDraftText},
	} {
		draft, err := review.NewDraft(tc.comments, tc.summary, forge.Keep)
		if !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
			t.Errorf("%s: NewDraft = %v, want %v", name, err, tc.want)
			continue
		}
		var want forge.Draft
		if err == nil {
			want = forge.Draft{Comments: tc.comments, Decision: forge.Keep}
			if tc.summary != nil {
				want.Summary = *tc.summary
			}
		}
		if !reflect.DeepEqual(draft, want) {
			t.Errorf("%s: the draft is %+v", name, draft)
		}
	}
}

// A preview has the effects in the order in which they are published, with
// the texts as they are published, the footer once under each where it is
// switched on, whatever the text says itself.
func TestAPreviewIsWhatIsPublished(t *testing.T) {
	own := "I read it." + footer
	draft := draftOf(forge.Approve, own, " second\n", own)
	for disclosure, want := range map[bool][]string{
		true:  {" second\n" + footer, own + footer, own + footer, ""},
		false: {" second\n", own, own, ""},
	} {
		r := fresh(t, func(c *review.Captured) { c.Terms.Disclosure = disclosure })
		readAll(t, r)
		replace(t, r, draft)
		shown := preview(t, r)
		kinds, bodies := kindsOf(shown.Steps)
		if !slices.Equal(kinds, []forge.StepKind{forge.StepComment, forge.StepComment, forge.StepSummary, forge.StepApprove}) || !slices.Equal(bodies, want) {
			t.Errorf("disclosure %v: %v with %q", disclosure, kinds, bodies)
		}
		for _, step := range shown.Steps {
			if step.On != change {
				t.Errorf("a step on %+v", step.On)
			}
		}
		if len(shown.PlanID) != review.PlanWidth || !strings.HasPrefix(shown.PlanID, "plan_") || len(shown.Objections) != 0 || shown.Submitted {
			t.Errorf("the preview is %+v", shown)
		}
	}
	// With keep there is no step for the verdict.
	r := fresh(t, nil)
	replace(t, r, draftOf(forge.Keep, "only this"))
	if kinds, _ := kindsOf(preview(t, r).Steps); !slices.Equal(kinds, []forge.StepKind{forge.StepSummary}) {
		t.Errorf("a summary with keep gives %v", kinds)
	}
}

// What the policy says of each draft: every objection that applies, once,
// in their order, and an identifier only where there is none.
func TestPolicy(t *testing.T) {
	type rule = func(*review.Captured)
	grants := func(names ...string) rule {
		return func(c *review.Captured) { c.Terms.Grants = names }
	}
	verdict := func(v forge.Verdict) rule { return func(c *review.Captured) { c.Verdict = v } }
	author := func(id string) rule { return func(c *review.Captured) { c.Meta.Author.ID = id } }
	approve, comment, nothing := draftOf(forge.Approve, "s", "c"), draftOf(forge.Keep, "", "c"), draftOf(forge.Keep, "")
	for name, tc := range map[string]struct {
		rule   rule
		draft  forge.Draft
		unread bool
		want   []review.Objection
	}{
		"an approval":                       {nil, approve, false, nil},
		"a comment":                         {nil, comment, false, nil},
		"a comment before reading":          {nil, comment, true, nil},
		"a summary with keep":               {nil, draftOf(forge.Keep, "s"), true, nil},
		"nothing":                           {nil, nothing, false, []review.Objection{review.NothingToSubmit}},
		"nothing on an own change":          {author(viewer), nothing, true, []review.Objection{review.NothingToSubmit}},
		"an approval before reading":        {nil, approve, true, []review.Objection{review.IncompleteCoverage}},
		"an approval without a summary":     {nil, draftOf(forge.Approve, "", "c"), false, []review.Objection{review.SummaryRequired}},
		"an approval alone":                 {nil, draftOf(forge.Approve, ""), false, []review.Objection{review.SummaryRequired}},
		"a comment on an own change":        {author(viewer), comment, false, []review.Objection{review.OwnChange}},
		"an approval of an own change":      {author(viewer), approve, false, []review.Objection{review.OwnChange}},
		"a comment, author unknown":         {author(""), comment, false, []review.Objection{review.AuthorNotKnown}},
		"an approval, author unknown":       {author(""), approve, false, []review.Objection{review.AuthorNotKnown}},
		"no grant for a comment":            {grants("approve"), comment, false, []review.Objection{review.CommentNotPermitted}},
		"no grant for a summary":            {grants("approve"), draftOf(forge.Keep, "s"), false, []review.Objection{review.CommentNotPermitted}},
		"approve granted, comment not":      {grants("approve"), draftOf(forge.Approve, "s"), false, []review.Objection{review.CommentNotPermitted}},
		"the same without the summary":      {grants("approve"), draftOf(forge.Approve, ""), false, []review.Objection{review.SummaryRequired}},
		"comment granted, approve not":      {grants("comment"), approve, false, []review.Objection{review.ApproveNotPermitted}},
		"other grants alone":                {grants("request_changes", "decline"), approve, false, []review.Objection{review.CommentNotPermitted, review.ApproveNotPermitted}},
		"no grant":                          {grants(), comment, false, []review.Objection{review.CommentNotPermitted}},
		"approved before":                   {verdict(forge.VerdictApproved), approve, false, []review.Objection{review.AlreadyApproved}},
		"a comment, approved before":        {verdict(forge.VerdictApproved), comment, false, nil},
		"changes requested before":          {verdict(forge.VerdictChangesRequested), approve, false, []review.Objection{review.WithdrawalRequired}},
		"a comment, changes requested":      {verdict(forge.VerdictChangesRequested), comment, false, nil},
		"a verdict that Hardline knows not": {verdict("undecided"), approve, false, []review.Objection{review.WithdrawalRequired}},
		"everything at once": {func(c *review.Captured) {
			c.Terms.Grants, c.Verdict, c.Meta.Author.ID = nil, forge.VerdictApproved, viewer
		}, draftOf(forge.Approve, "", "c"), true, []review.Objection{review.OwnChange, review.CommentNotPermitted, review.ApproveNotPermitted, review.AlreadyApproved, review.SummaryRequired, review.IncompleteCoverage}},
	} {
		r := fresh(t, tc.rule)
		if !tc.unread {
			readAll(t, r)
		}
		replace(t, r, tc.draft)
		shown := preview(t, r)
		if !slices.Equal(shown.Objections, tc.want) || (shown.PlanID == "") != (len(tc.want) > 0) {
			t.Errorf("%s: %v with the plan %q, want %v", name, shown.Objections, shown.PlanID, tc.want)
		}
		if want, _ := plan(forge.State{Pin: pin}, tc.draft); len(shown.Steps) != len(want) {
			t.Errorf("%s: the preview has %d steps, want %d", name, len(shown.Steps), len(want))
		}
	}
	// Of two pairs one can stand at most, and one stands alone, whatever
	// comes together. The room for a preview is counted by this.
	for _, by := range []string{"", viewer, somebody} {
		for _, said := range []forge.Verdict{forge.VerdictNone, forge.VerdictApproved, forge.VerdictChangesRequested} {
			for _, names := range [][]string{nil, {"comment"}, {"approve"}, {"approve", "comment"}} {
				for _, draft := range []forge.Draft{nothing, comment, approve, draftOf(forge.Approve, ""), draftOf(forge.Approve, "", "c")} {
					r := fresh(t, func(c *review.Captured) { c.Terms.Grants, c.Verdict, c.Meta.Author.ID = names, said, by })
					replace(t, r, draft)
					has := func(o review.Objection) bool { return slices.Contains(preview(t, r).Objections, o) }
					if has(review.AuthorNotKnown) && has(review.OwnChange) || has(review.AlreadyApproved) && has(review.WithdrawalRequired) || has(review.NothingToSubmit) && len(preview(t, r).Objections) > 1 {
						t.Errorf("by %q, after %q, with %v: %v", by, said, names, preview(t, r).Objections)
					}
				}
			}
		}
	}
	// A new review has the empty draft.
	if shown := preview(t, fresh(t, nil)); !slices.Equal(shown.Objections, []review.Objection{review.NothingToSubmit}) || len(shown.Steps) != 0 || shown.PlanID != "" {
		t.Errorf("a new review shows %+v", shown)
	}
}

// An approval needs a discussion that the provider still gives whole with
// the comments of the draft in it. Every comment counts, also an answer and
// one that was deleted, and so does the summary. A comment is not held to it.
func TestADiscussionThatWouldBeTooLong(t *testing.T) {
	const most = 100
	limits := roomy()
	limits.Talk, limits.Comments = 200, most
	of := func(comments int, gaps ...forge.DiscussionGap) *review.Review {
		c := captured()
		c.Discussion = forge.ThreadSet{Gaps: gaps}
		for i := 0; i < comments; i += 2 {
			thread := forge.Thread{Resolution: forge.ThreadResolved, Comments: []forge.Comment{{ID: fmt.Sprint(i + 1), Body: "x"}}}
			if i+1 < comments {
				thread.Comments = append(thread.Comments, forge.Comment{ID: fmt.Sprint(i + 2), Parent: fmt.Sprint(i + 1), Deleted: true})
			}
			c.Discussion.Threads = append(c.Discussion.Threads, thread)
		}
		r := one(t, limits, c)
		readAll(t, r)
		return r
	}
	for _, tc := range []struct {
		there int
		draft forge.Draft
		want  []review.Objection
	}{
		{99, draftOf(forge.Approve, "s"), nil},
		{100, draftOf(forge.Approve, "s"), []review.Objection{review.DiscussionTooLong}},
		{97, draftOf(forge.Approve, "s", "one", "two"), nil},
		{98, draftOf(forge.Approve, "s", "one", "two"), []review.Objection{review.DiscussionTooLong}},
		{100, draftOf(forge.Approve, ""), []review.Objection{review.SummaryRequired}},
		{100, draftOf(forge.Approve, "", "one"), []review.Objection{review.SummaryRequired, review.DiscussionTooLong}},
		{100, draftOf(forge.Keep, "s", "one"), nil},
		{0, draftOf(forge.Approve, "s"), nil},
	} {
		r := of(tc.there)
		replace(t, r, tc.draft)
		if shown := preview(t, r); !slices.Equal(shown.Objections, tc.want) || (shown.PlanID == "") != (tc.want != nil) {
			t.Errorf("%d comments and %+v: %v", tc.there, tc.draft, shown.Objections)
		}
	}
	r := of(100, forge.MoreComments)
	replace(t, r, draftOf(forge.Approve, "s"))
	if shown := preview(t, r); !slices.Equal(shown.Objections, []review.Objection{review.IncompleteCoverage, review.DiscussionTooLong}) {
		t.Errorf("a discussion that goes on: %v", shown.Objections)
	}
	// Whoever does not say how long it may be has none that is short enough.
	limits.Comments = 0
	r = of(0)
	replace(t, r, draftOf(forge.Approve, "s"))
	if shown := preview(t, r); !slices.Equal(shown.Objections, []review.Objection{review.DiscussionTooLong}) {
		t.Errorf("without a limit: %v", shown.Objections)
	}
}

// Each thing that is missing of the coverage stops an approval, and none
// stops a comment. The rest of what there is was read.
func TestCoverageStopsAnApprovalAlone(t *testing.T) {
	patches := func(r *review.Review) {
		for _, f := range r.Files {
			if _, delivered, err := r.Patch(f.ID, nil); err == nil {
				delivered()
			}
		}
	}
	discussion := func(r *review.Review) {
		_, delivered, _ := r.Threads(nil)
		delivered()
	}
	for name, tc := range map[string]struct {
		change func(*review.Captured)
		read   []func(*review.Review)
	}{
		"an unread patch":            {nil, []func(*review.Review){discussion}},
		"an unread discussion":       {nil, []func(*review.Review){patches}},
		"an unread empty discussion": {func(c *review.Captured) { c.Discussion = forge.ThreadSet{} }, []func(*review.Review){patches}},
		"a patch with a gap": {func(c *review.Captured) {
			c.Comparison.Files = append(c.Comparison.Files, file("b", "part", forge.Truncated))
		}, []func(*review.Review){patches, discussion}},
		"a file without a patch": {func(c *review.Captured) {
			c.Comparison.Files = append(c.Comparison.Files, file("b", "", forge.Binary))
		}, []func(*review.Review){patches, discussion}},
		"a part of the discussion": {func(c *review.Captured) { c.Discussion.Gaps = []forge.DiscussionGap{forge.MoreComments} }, []func(*review.Review){patches, discussion}},
		"a comment that was cut":   {func(c *review.Captured) { c.Discussion.Threads[1].Comments[0].Body = strings.Repeat("x", 1001) }, []func(*review.Review){patches, discussion}},
	} {
		r := fresh(t, tc.change)
		for _, read := range tc.read {
			read(r)
		}
		replace(t, r, draftOf(forge.Approve, "s"))
		if shown := preview(t, r); !slices.Equal(shown.Objections, []review.Objection{review.IncompleteCoverage}) || shown.PlanID != "" || shown.Coverage.Complete {
			t.Errorf("%s: an approval: %+v", name, shown)
		}
		replace(t, r, draftOf(forge.Keep, "s", "c"))
		if shown := preview(t, r); len(shown.Objections) != 0 || shown.PlanID == "" || shown.Coverage.Complete {
			t.Errorf("%s: a comment: %+v", name, shown)
		}
	}
}

// The identifier of a plan is SHA-256 of the documented encoding. The
// expected one was made outside of this program from that description.
func TestTheIdentifierOfAPlan(t *testing.T) {
	const want = "plan_c199d363b9c387b79f6be42bd6a4239b8ab5f5500ea7056da5c4f3f8bfa79723"
	draft := draftOf(forge.Approve, "Reads well.", "Why not a flag?", "Ünïcode <b> & \"quotes\"\n")
	id := func(change func(*review.Captured), draft forge.Draft) string {
		t.Helper()
		r := fresh(t, change)
		readAll(t, r)
		replace(t, r, draft)
		shown := preview(t, r)
		if shown.PlanID == "" {
			t.Fatalf("no plan: %v", shown.Objections)
		}
		return shown.PlanID
	}
	if got := id(nil, draft); got != want {
		t.Errorf("the plan is %s, want %s", got, want)
	}

	// What does not belong to a plan does not change it.
	for name, change := range map[string]func(*review.Captured){
		"the grants in another order": func(c *review.Captured) { c.Terms.Grants = []string{"approve", "comment"} },
		"other words of the change":   func(c *review.Captured) { c.Meta.Title, c.Meta.Description, c.Meta.Author.Name = "t", "d", "n" },
		"another discussion":          func(c *review.Captured) { c.Discussion = forge.ThreadSet{} },
		"another alias":               func(c *review.Captured) { c.Terms.Alias = "other" },
	} {
		if got := id(change, draft); got != want {
			t.Errorf("%s: the plan is another one", name)
		}
	}
	store := review.NewStore(roomy(), &counting{n: 1000})
	other := opened(t, store, captured())
	readAll(t, other)
	replace(t, other, draft)
	if got := preview(t, other).PlanID; got != want {
		t.Error("a review with other handles gives another plan")
	}

	// Everything that does belong to it changes it, and no two alike.
	seen := map[string]string{want: "the plan"}
	differs := func(name, got string) {
		t.Helper()
		if same, twice := seen[got]; twice {
			t.Errorf("%s: the same plan as %s", name, same)
		}
		seen[got] = name
	}
	for name, change := range map[string]func(*review.Captured){
		"the provider":            func(c *review.Captured) { c.Terms.Provider = "other" },
		"the account":             func(c *review.Captured) { c.Terms.Actor = "{1}" },
		"the repository's name":   func(c *review.Captured) { c.Pin.Repo.Name = "workspace/other" },
		"the repository":          func(c *review.Captured) { c.Pin.Repo.ID = "{1}" },
		"the change":              func(c *review.Captured) { c.Pin.Change = "8" },
		"the source":              func(c *review.Captured) { c.Pin.Source = strings.Repeat("3", 40) },
		"the destination":         func(c *review.Captured) { c.Pin.Destination = strings.Repeat("3", 40) },
		"the revisions exchanged": func(c *review.Captured) { c.Pin.Source, c.Pin.Destination = c.Pin.Destination, c.Pin.Source },
		"the source branch":       func(c *review.Captured) { c.Pin.SourceBranch = "other" },
		"the target branch":       func(c *review.Captured) { c.Pin.TargetBranch = "other" },
		"the semantics":           func(c *review.Captured) { c.Pin.Semantics = "merge" },
		"the base":                func(c *review.Captured) { c.Pin.Base = strings.Repeat("3", 40) },
		"the mode":                func(c *review.Captured) { c.Terms.Mode = "live" },
		"one more grant":          func(c *review.Captured) { c.Terms.Grants = append(c.Terms.Grants, "decline") },
		"the disclosure":          func(c *review.Captured) { c.Terms.Disclosure = false },
	} {
		differs(name, id(change, draft))
	}
	for name, changed := range map[string]forge.Draft{
		"the comments exchanged":   draftOf(forge.Approve, draft.Summary, draft.Comments[1], draft.Comments[0]),
		"a comment less":           draftOf(forge.Approve, draft.Summary, draft.Comments[0]),
		"the comments as one":      draftOf(forge.Approve, draft.Summary, draft.Comments[0]+draft.Comments[1]),
		"one letter":               draftOf(forge.Approve, "Reads well!", draft.Comments...),
		"the decision":             draftOf(forge.Keep, draft.Summary, draft.Comments...),
		"the summary as a comment": draftOf(forge.Keep, "", append(slices.Clone(draft.Comments), draft.Summary)...),
	} {
		differs(name, id(nil, changed))
	}
	// The expected verdict, with a draft that it permits.
	keep := draftOf(forge.Keep, "s")
	for _, verdict := range []forge.Verdict{forge.VerdictNone, forge.VerdictApproved, forge.VerdictChangesRequested} {
		differs("the verdict "+string(verdict), id(func(c *review.Captured) { c.Verdict = verdict }, keep))
	}
}

// The steps of an adapter that are not exactly what the draft asks for make
// no preview.
func TestAPlanThatIsNotTheDraft(t *testing.T) {
	r := fresh(t, nil)
	readAll(t, r)
	replace(t, r, draftOf(forge.Approve, "s", "a", "b"))
	for name, alter := range map[string]func([]forge.Step) []forge.Step{
		"nothing":                   func([]forge.Step) []forge.Step { return nil },
		"a comment dropped":         func(s []forge.Step) []forge.Step { return s[1:] },
		"the approval dropped":      func(s []forge.Step) []forge.Step { return s[:3] },
		"a step twice":              func(s []forge.Step) []forge.Step { return append(s[:1], s...) },
		"a step added":              func(s []forge.Step) []forge.Step { return append(s, forge.Step{Kind: "merge", On: s[0].On}) },
		"the comments exchanged":    func(s []forge.Step) []forge.Step { s[0], s[1] = s[1], s[0]; return s },
		"the approval first":        func(s []forge.Step) []forge.Step { return append([]forge.Step{s[3]}, s[:3]...) },
		"another text":              func(s []forge.Step) []forge.Step { s[1].Body += " "; return s },
		"the text without a footer": func(s []forge.Step) []forge.Step { s[1].Body = "b"; return s },
		"a text on the approval":    func(s []forge.Step) []forge.Step { s[3].Body = "x"; return s },
		"the summary as a comment":  func(s []forge.Step) []forge.Step { s[2].Kind = forge.StepComment; return s },
		"another change":            func(s []forge.Step) []forge.Step { s[1].On.Change = "8"; return s },
		"another repository":        func(s []forge.Step) []forge.Step { s[3].On.Repo.ID = "{1}"; return s },
	} {
		shown, install, err := r.Preview(func(state forge.State, draft forge.Draft) ([]forge.Step, error) {
			steps, _ := plan(state, draft)
			return alter(steps), nil
		})
		if !errors.Is(err, review.ErrPlan) || install != nil || shown.Steps != nil || shown.PlanID != "" {
			t.Errorf("%s: Preview = %+v, %v", name, shown, err)
		}
	}
	unsupported := &forge.Refusal{Reason: forge.Unsupported}
	if _, _, err := r.Preview(func(forge.State, forge.Draft) ([]forge.Step, error) { return nil, unsupported }); !errors.Is(err, unsupported) {
		t.Errorf("a refusal of the adapter gives %v", err)
	}
	// The adapter is told the pin, the author and the verdict, and none of
	// the words of the change.
	c := captured()
	c.Meta.Title, c.Meta.Description = "t", "d"
	told := one(t, roomy(), c)
	told.Preview(func(state forge.State, draft forge.Draft) ([]forge.Step, error) {
		if state != (forge.State{Pin: pin, Verdict: forge.VerdictNone, Meta: forge.Meta{Author: c.Meta.Author}}) {
			t.Errorf("the adapter is told %+v", state)
		}
		return nil, nil
	})
}

// Nobody but the review changes what it keeps: neither the adapter, through
// the draft that it is given or the steps that it returned, nor whoever has
// a preview, a submission, the terms or the draft that was set.
func TestWhatAReviewKeepsIsItsOwn(t *testing.T) {
	for _, disclosure := range []bool{true, false} {
		open := func(grants ...string) *review.Review {
			t.Helper()
			return fresh(t, func(c *review.Captured) { c.Terms.Disclosure, c.Terms.Grants = disclosure, grants })
		}
		first := "a"
		if disclosure {
			first += footer
		}
		shows := func(what string, r *review.Review, plan string) {
			t.Helper()
			shown := preview(t, r)
			if len(shown.Steps) != 1 || shown.Steps[0] != (forge.Step{Kind: forge.StepComment, On: change, Body: first}) || shown.PlanID != plan {
				t.Errorf("disclosure %v, %s: the preview is %+v", disclosure, what, shown)
			}
		}

		// The draft that was set, by the slice that it came in.
		r := open("comment")
		given := []string{"a"}
		replace(t, r, draftOf(forge.Keep, "", given...))
		want := preview(t, r).PlanID
		given[0] = "b"
		shows("the texts that were set are changed", r, want)

		// An adapter that writes into the draft, and plans that.
		writes := func(state forge.State, draft forge.Draft) ([]forge.Step, error) {
			draft.Comments[0] = "b"
			return plan(state, draft)
		}
		if shown, _, err := r.Preview(writes); !errors.Is(err, review.ErrPlan) || shown.PlanID != "" {
			t.Errorf("disclosure %v: an adapter that changes the draft: %+v, %v", disclosure, shown, err)
		}
		if _, _, err := r.Preview(func(_ forge.State, draft forge.Draft) ([]forge.Step, error) {
			draft.Comments[0] = "b"
			return nil, errStop
		}); !errors.Is(err, errStop) {
			t.Errorf("disclosure %v: an adapter that fails: %v", disclosure, err)
		}
		shows("an adapter changed the draft", r, want)

		// An adapter that goes on writing into the steps that it returned,
		// and a caller that does so with the preview. An approval in the
		// place of the comment is neither permitted nor covered here.
		returned, _ := plan(forge.State{Pin: pin}, draftOf(forge.Keep, "", first))
		shown, install, err := r.Preview(func(forge.State, forge.Draft) ([]forge.Step, error) { return returned, nil })
		if err != nil {
			t.Fatal(err)
		}
		approval := forge.Step{Kind: forge.StepApprove, On: change}
		returned[0] = approval
		if shown.Steps[0].Kind != forge.StepComment {
			t.Errorf("disclosure %v: the preview has the steps of the adapter", disclosure)
		}
		shown.Steps[0] = approval
		install()
		shown.Steps[0] = approval
		shown.Coverage.Unread[0] = "x"
		terms := r.Terms()
		terms.Grants[0] = "decline"

		n := nowOf(t, r)
		made, record, err := r.Submit(context.Background(), want, n.against())
		whole := func(s review.Submission) bool {
			return slices.Equal(kinds(s), []forge.StepKind{forge.StepComment}) && s.Plan.Steps[0].Body == first && s.Plan.Grants[0] != "decline" &&
				s.Steps[0].Outcome == journal.Simulated && s.Shown.Steps[0].Body == first && s.Shown.Coverage.Unread[0] != "x"
		}
		if err != nil || !whole(made) {
			t.Fatalf("disclosure %v: after a preview was changed: %+v, %v", disclosure, made, err)
		}
		// The same with what a submission returns, before and after it is
		// recorded, and with what its replay and its preview return.
		spoil := func(s review.Submission) {
			s.Steps[0].Outcome, s.Plan.Steps[0], s.Plan.Grants[0] = journal.Confirmed, approval, "decline"
			s.Shown.Steps[0], s.Shown.Coverage.Unread[0] = approval, "x"
		}
		spoil(made)
		record()
		spoil(made)
		for range 2 {
			again, _, err := r.Submit(context.Background(), want, n.against())
			if err != nil || !whole(again) {
				t.Errorf("disclosure %v: submitted again: %+v, %v", disclosure, again, err)
			}
			spoil(again)
			after := preview(t, r)
			if after.Steps[0].Body != first || after.Coverage.Unread[0] == "x" {
				t.Errorf("disclosure %v: the submitted preview is %+v", disclosure, after)
			}
			after.Steps[0], after.Coverage.Unread[0] = approval, "x"
		}
	}
	// The reasons why a discussion is not whole, as a preview has them.
	r := fresh(t, func(c *review.Captured) { c.Discussion.Gaps = []forge.DiscussionGap{forge.MoreComments} })
	replace(t, r, draftOf(forge.Keep, "", "a"))
	shown, install, _ := r.Preview(plan)
	install()
	shown.Coverage.Discussion.Gaps[0] = forge.DetachedReply
	made, _, err := r.Submit(context.Background(), shown.PlanID, nowOf(t, r).against())
	if err != nil || made.Shown.Coverage.Discussion.Gaps[0] != forge.MoreComments {
		t.Errorf("the gaps are %v (%v)", made.Shown.Coverage.Discussion.Gaps, err)
	}
}

// A draft is replaced whole. With it goes the preview, also where the new
// draft is the same, and a replacement that comes to nothing changes
// neither.
func TestReplacingADraft(t *testing.T) {
	r := fresh(t, nil)
	draft := draftOf(forge.Keep, "s", "a")
	submit := func(id string) error {
		t.Helper()
		_, _, err := r.Submit(context.Background(), id, review.Against{
			Terms:   func() (review.Terms, error) { return review.Terms{}, errStop },
			Journal: storeIn(filepath.Join(t.TempDir(), "journal"), quick{}),
		})
		return err
	}
	// errStop is what a submission meets that passed the check of its plan.
	replace(t, r, draft)
	if err := submit(""); !errors.Is(err, review.ErrNotCurrent) {
		t.Errorf("without a preview: %v", err)
	}
	// A preview that was not handed over is none.
	shown, _, err := r.Preview(plan)
	if err != nil || !errors.Is(submit(shown.PlanID), review.ErrNotCurrent) {
		t.Errorf("a preview that was not handed over: %v", submit(shown.PlanID))
	}
	first := preview(t, r).PlanID
	if err := submit(first); !errors.Is(err, errStop) {
		t.Errorf("the current preview: %v", err)
	}
	for _, id := range []string{"", first[:len(first)-1], first + " ", strings.ToUpper(first), "plan_" + strings.Repeat("0", 64)} {
		if err := submit(id); !errors.Is(err, review.ErrNotCurrent) {
			t.Errorf("the plan %q: %v", id, err)
		}
	}

	// What comes to nothing: against the rules for a draft, too wide, or not
	// handed over.
	unsupported := forge.Refusal{Reason: forge.Unsupported}
	for name, tc := range map[string]struct {
		draft forge.Draft
		want  string
	}{
		"a summary that nobody sees": {draftOf(forge.Approve, "\u200b"), review.ErrDraftText.Error()},
		"an empty comment":           {draftOf(forge.Keep, "", ""), review.ErrDraftText.Error()},
		"eleven texts":               {draftOf(forge.Keep, "s", slices.Repeat([]string{"x"}, 10)...), review.ErrDraftCount.Error()},
		"no decision":                {draftOf("", "s"), unsupported.Error()},
		"another decision":           {draftOf("decline", "s"), unsupported.Error()},
	} {
		if install, err := r.Replace(tc.draft, anySize); err == nil || err.Error() != tc.want || install != nil {
			t.Errorf("%s: Replace = %v", name, err)
		}
	}
	var asked []forge.Step
	if install, err := r.Replace(draftOf(forge.Approve, "s"), func(steps []forge.Step) bool { asked = steps; return false }); !errors.Is(err, review.ErrDraftWide) || install != nil {
		t.Errorf("a draft that is too wide: %v", err)
	}
	if kinds, bodies := kindsOf(asked); !slices.Equal(kinds, []forge.StepKind{forge.StepSummary, forge.StepApprove}) || bodies[0] != "s"+footer {
		t.Errorf("the room was asked for %v with %q", kinds, bodies)
	}
	if _, err := r.Replace(draftOf(forge.Approve, "other"), anySize); err != nil {
		t.Fatal(err)
	}
	if err := submit(first); !errors.Is(err, errStop) {
		t.Errorf("after two replacements that came to nothing: %v", err)
	}
	if again := preview(t, r); again.PlanID != first || len(again.Steps) != 2 {
		t.Errorf("after them the preview is %+v", again)
	}

	// The same draft again voids the preview. Its new preview is the same
	// plan.
	replace(t, r, draft)
	if err := submit(first); !errors.Is(err, review.ErrNotCurrent) {
		t.Errorf("after the same draft again: %v", err)
	}
	if again := preview(t, r).PlanID; again != first {
		t.Error("the same draft gives another plan")
	}
	if err := submit(first); !errors.Is(err, errStop) {
		t.Errorf("previewed again: %v", err)
	}

	// Another draft, and the old plan is not the current one, before and
	// after its preview.
	replace(t, r, draftOf(forge.Keep, "", "b"))
	if err := submit(first); !errors.Is(err, review.ErrNotCurrent) {
		t.Errorf("after another draft: %v", err)
	}
	second := preview(t, r)
	if kinds, bodies := kindsOf(second.Steps); second.PlanID == first || !slices.Equal(kinds, []forge.StepKind{forge.StepComment}) || bodies[0] != "b"+footer {
		t.Errorf("the preview of another draft is %+v", second)
	}
	if err := submit(first); !errors.Is(err, review.ErrNotCurrent) {
		t.Errorf("the plan of the draft before: %v", err)
	}

	// The empty draft clears it.
	replace(t, r, draftOf(forge.Keep, ""))
	if shown := preview(t, r); len(shown.Steps) != 0 || shown.PlanID != "" {
		t.Errorf("after clearing: %+v", shown)
	}
	if err := submit(second.PlanID); !errors.Is(err, review.ErrNotCurrent) {
		t.Errorf("after clearing: %v", err)
	}
}

var errStop = errors.New("stop here")

// One operation has the draft at a time. The pages are read meanwhile.
func TestOneOperationHasTheDraft(t *testing.T) {
	r, other := fresh(t, nil), fresh(t, nil)
	end, ok := r.Begin()
	if !ok {
		t.Fatal("nobody has the draft")
	}
	if _, ok := r.Begin(); ok {
		t.Error("two have the draft")
	}
	if release, ok := other.Begin(); !ok {
		t.Error("the draft of another review is taken")
	} else {
		release()
	}
	readAll(t, r)
	end()
	if end, ok = r.Begin(); !ok {
		t.Error("the draft was not given back")
	} else {
		end()
	}
}
