package review

import (
	"context"
	"errors"
	"slices"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
)

// The reasons why a plan is not submitted. Their texts are written here and
// hold nothing that anybody sent.
var (
	// ErrLive: the repository is not in dry-run, and there is nothing that
	// publishes.
	ErrLive = errors.New("nothing here publishes")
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

// UnresolvedError: an earlier submission for the change has a step whose
// outcome nobody has established, and nothing else is submitted before
// that. Both members come from the journal, which holds them to their form.
type UnresolvedError struct {
	Submission string
	Step       int
}

func (*UnresolvedError) Error() string {
	return "an earlier submission for the change has a step whose outcome is not established"
}

// Submission is what became of a submitted plan.
type Submission struct {
	journal.Submission
	// Replayed: this is what became of the plan when it was submitted
	// before, by this review or by another one. Nothing was done now.
	Replayed bool
	// Shown is the preview that the review submitted, with the coverage that
	// it had then.
	Shown Preview
}

// clone returns a submission that shares nothing with this one.
func (s Submission) clone() Submission {
	s.Submission, s.Shown = s.Submission.Clone(), s.Shown.clone()
	return s
}

// Against is what a submission works with.
type Against struct {
	// Terms reads the configuration of the owner anew.
	Terms func() (Terms, error)
	// Source returns what reads the change, with the credential that the
	// review was opened with.
	Source func() (Source, error)
	// Journal has the submissions of the user.
	Journal *journal.Store
	// Publisher returns what publishes, with the same credential. Nil:
	// nothing is published, and no repository in live mode is submitted.
	Publisher func() (Publisher, error)
}

// Submit submits the plan with the identifier, which is the current preview.
// For a repository in dry-run it makes the checks that stand before a
// publication and sends nothing. For one in live mode it publishes.
//
// A review is submitted once. The same plan gives the same submission again,
// without a check, and every other one is refused. The journal of the change
// is taken for the whole submission, and nobody else submits meanwhile. A
// plan that was published by an earlier submission, or may have been, gives
// that one back, in whatever process and for whatever review it was made.
// While a step of an earlier submission has no established outcome, nothing
// else is submitted for the change.
//
// Then the checks are made, in this order: the configuration says what it
// said when the review was opened; the change is open, with the same pin,
// author and verdict of the account; nothing in the policy stands against
// the plan; and, for an approval, the discussion is the captured one. What
// is asked of the provider is asked only when everything before it held.
//
// A simulation closes the review when record is called. Whatever was, or may
// have been, published closes it at once, whether or not anybody hears of
// it, and record does nothing then. The caller has the draft of the review
// by Begin.
func (r *Review) Submit(ctx context.Context, plan string, against Against) (made Submission, record func(), err error) {
	live := r.terms.Mode == ModeLive
	if !live && r.terms.Mode != ModeDryRun || live && against.Publisher == nil {
		return Submission{}, nil, ErrLive
	}
	if r.submission != nil {
		if r.submission.PlanID != plan {
			return Submission{}, nil, ErrOtherPlan
		}
		again := r.submission.clone()
		again.Replayed = true
		return again, func() {}, nil
	}
	if r.current == nil || r.current.PlanID != plan {
		return Submission{}, nil, ErrNotCurrent
	}
	if err := gaveUp(ctx); err != nil {
		return Submission{}, nil, err
	}

	header := journal.Header{Plan: r.plan(slices.Clone(r.current.Steps)), Alias: r.terms.Alias, Author: r.Author.ID}
	change, err := against.Journal.Open(header.Plan.Key())
	if err != nil {
		return Submission{}, nil, err
	}
	defer change.Close()
	// What the review shows from now on is its own preview, with its own
	// handles, also where the submission is that of another one.
	shown := r.current.clone()
	shown.Submitted, shown.Coverage = true, r.Coverage()
	closes := func(s journal.Submission, replayed bool) Submission {
		made := Submission{Submission: s, Replayed: replayed, Shown: shown}
		kept := made.clone()
		r.submission = &kept
		return made
	}
	if earlier, ok := change.History().Protected(plan); ok {
		return closes(earlier, true), func() {}, nil
	}
	if earlier, step, ok := change.History().Unresolved(); ok {
		return Submission{}, nil, &UnresolvedError{Submission: earlier.ID, Step: step}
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
	if _, err := r.look(ctx, from, r.Verdict); err != nil {
		return Submission{}, nil, err
	}
	if len(objections(terms, r.draft, r.Authorship(), r.Verdict, shown.Coverage, r.room)) > 0 {
		return Submission{}, nil, ErrPolicy
	}
	if r.draft.Decision == forge.Approve {
		if _, err := r.undisturbed(ctx, from, &confirmed{}); err != nil {
			return Submission{}, nil, err
		}
	}
	if err := gaveUp(ctx); err != nil {
		return Submission{}, nil, err
	}

	header.Coverage = recorded(shown.Coverage)
	if live {
		to, err := against.Publisher()
		if err != nil {
			return Submission{}, nil, err
		}
		done, err := r.publish(ctx, change, header, from, to)
		if err != nil {
			return Submission{}, nil, err
		}
		return closes(done, false), func() {}, nil
	}
	if err := change.Simulate(header); err != nil {
		return Submission{}, nil, err
	}
	made = Submission{Submission: change.Submission(), Shown: shown}
	kept := made.clone()
	return made, func() { r.submission = &kept }, nil
}

// recorded returns the facts of a coverage that mean something outside of
// this process.
func recorded(c Coverage) journal.Coverage {
	return journal.Coverage{
		Files: c.Files, FilesWithGaps: c.WithGaps, PatchesDelivered: c.PatchesDelivered, UnreadFiles: len(c.Unread),
		DiscussionCaptured: c.Discussion.Complete(), Pages: c.Discussion.Pages, PagesDelivered: c.Discussion.Delivered, Complete: c.Complete,
	}
}
