package review

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// The reasons why a plan is not submitted. Their texts are written here and
// hold nothing that anybody sent.
var (
	// ErrLive: the repository is not in dry-run, and nothing is published
	// by this release.
	ErrLive = errors.New("this release publishes nothing")
	// ErrNotCurrent: the identifier is not that of the current preview.
	ErrNotCurrent = errors.New("the plan is not the current preview of the review")
	// ErrOtherPlan: the review was submitted with another plan.
	ErrOtherPlan = errors.New("the review was submitted with another plan")
	// ErrTerms: the configuration is not what the review was opened under.
	ErrTerms = errors.New("the configuration changed since the review was opened")
	// What is not as it was captured.
	ErrPinMoved        = errors.New("the change moved since it was captured")
	ErrAuthorMoved     = errors.New("the author of the change is another one than was captured")
	ErrVerdictMoved    = errors.New("the verdict of the account is another one than was captured")
	ErrDiscussionMoved = errors.New("the discussion is not the one that was captured, or could not be read whole")
	// ErrPolicy: something stands against the plan by now.
	ErrPolicy = errors.New("the policy stands against the plan")
)

// Simulated is the outcome of a step that was not sent, because the
// repository is in dry-run.
const Simulated = "simulated"

// Submission is what became of a submitted plan.
type Submission struct {
	PlanID string
	Mode   string
	// Steps are the kinds of the steps, in their order. The outcome of
	// every one of them is Simulated.
	Steps []forge.StepKind
	// Shown is the preview that was submitted, with the coverage that the
	// review had then.
	Shown Preview
}

// clone returns a submission that shares nothing with this one.
func (s Submission) clone() Submission {
	s.Steps, s.Shown = slices.Clone(s.Steps), s.Shown.clone()
	return s
}

// Against is what a submission is checked against.
type Against struct {
	// Terms reads the configuration of the owner anew.
	Terms func() (Terms, error)
	// Source returns what reads the change, with the credential that the
	// review was opened with.
	Source func() (Source, error)
}

// Simulate submits the plan with the identifier, which is the current
// preview, for a repository in dry-run: it makes the checks that stand
// before a publication, and sends nothing.
//
// The checks are, in this order: the plan is the current preview; the
// configuration says what it said when the review was opened; the change is
// open, with the same pin, author and verdict of the account; nothing in
// the policy stands against the plan; and, for an approval, the discussion
// is the captured one. Each is made once, and what is asked of the provider
// is asked only when everything before it held.
//
// Nothing is recorded before record is called. From then on the review is
// submitted: the same plan gives the same submission again, without a
// check, and every other one is refused. The caller has the draft of the
// review by Begin.
func (r *Review) Simulate(ctx context.Context, plan string, against Against) (made Submission, record func(), err error) {
	if r.terms.Mode != ModeDryRun {
		return Submission{}, nil, ErrLive
	}
	if r.submission != nil {
		if r.submission.PlanID != plan {
			return Submission{}, nil, ErrOtherPlan
		}
		return r.submission.clone(), func() {}, nil
	}
	if r.current == nil || r.current.PlanID != plan {
		return Submission{}, nil, ErrNotCurrent
	}

	if err := gaveUp(ctx); err != nil {
		return Submission{}, nil, err
	}
	terms, err := against.Terms()
	if err != nil {
		return Submission{}, nil, err
	}
	if !terms.same(r.terms) {
		return Submission{}, nil, ErrTerms
	}

	from, err := against.Source()
	if err != nil {
		return Submission{}, nil, err
	}
	if err := gaveUp(ctx); err != nil {
		return Submission{}, nil, err
	}
	state, err := from.Inspect(ctx, r.on(), r.Actor)
	if err != nil {
		return Submission{}, nil, err
	}
	switch {
	case state.Pin != r.Pin:
		return Submission{}, nil, ErrPinMoved
	case state.Meta.Author.ID != r.Author.ID:
		return Submission{}, nil, ErrAuthorMoved
	case state.Verdict != r.Verdict:
		return Submission{}, nil, ErrVerdictMoved
	}

	shown := r.current.clone()
	shown.Submitted, shown.Coverage = true, r.Coverage()
	if len(objections(terms, r.draft, r.Authorship(), state.Verdict, shown.Coverage)) > 0 {
		return Submission{}, nil, ErrPolicy
	}

	if r.draft.Decision == forge.Approve {
		if err := gaveUp(ctx); err != nil {
			return Submission{}, nil, err
		}
		now, err := from.Threads(ctx, r.on())
		if err != nil {
			return Submission{}, nil, err
		}
		if !now.Complete() || discussionPrint(now) != r.talkPrint {
			return Submission{}, nil, ErrDiscussionMoved
		}
	}
	if err := gaveUp(ctx); err != nil {
		return Submission{}, nil, err
	}

	made = Submission{PlanID: plan, Mode: terms.Mode, Shown: shown}
	for _, step := range shown.Steps {
		made.Steps = append(made.Steps, step.Kind)
	}
	kept := made.clone()
	return made, func() { r.submission = &kept }, nil
}

// discussionPrint is a digest of what a discussion says: of each comment
// its identity, the comment that it answers, who wrote it, the text,
// whether it is deleted or pending, its place, and whether its thread is
// settled.
//
// It has no name that an account shows, no time and no order: a comment
// that says the same as before is the same comment.
func discussionPrint(set forge.ThreadSet) [sha256.Size]byte {
	type settled struct {
		forge.Comment
		resolution forge.Resolution
	}
	var comments []settled
	for _, thread := range set.Threads {
		for _, comment := range thread.Comments {
			comments = append(comments, settled{comment, thread.Resolution})
		}
	}
	slices.SortFunc(comments, func(a, b settled) int { return strings.Compare(a.ID, b.ID) })

	d := digest{sha256.New()}
	flag := func(on bool) { d.number(map[bool]int64{true: 1}[on]) }
	line := func(n *int64) {
		if flag(n != nil); n != nil {
			d.number(*n)
		}
	}
	d.number(int64(len(comments)))
	for _, c := range comments {
		d.text(c.ID, c.Parent, c.Author.ID, c.Body, string(c.resolution))
		flag(c.Deleted)
		flag(c.Pending)
		if flag(c.Inline != nil); c.Inline != nil {
			d.text(c.Inline.Path)
			line(c.Inline.From)
			line(c.Inline.To)
			line(c.Inline.StartFrom)
			line(c.Inline.StartTo)
		}
	}
	return [sha256.Size]byte(d.Sum(nil))
}
