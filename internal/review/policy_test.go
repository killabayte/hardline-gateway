package review

import (
	"context"
	"errors"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// steady is a forge that says what a review was captured with.
type steady struct{ r *Review }

func (s steady) Inspect(context.Context, forge.ChangeRef, string) (forge.State, error) {
	return forge.State{Pin: s.r.Pin, Verdict: s.r.Verdict, Meta: forge.Meta{Author: s.r.Author}}, nil
}
func (s steady) Compare(context.Context, forge.Pin) (forge.Comparison, error) {
	return forge.Comparison{}, nil
}
func (s steady) Threads(context.Context, forge.ChangeRef) (forge.ThreadSet, error) {
	return forge.ThreadSet{}, nil
}

// The policy is evaluated once more at the submission. No call of a tool
// leads to a current plan that it refuses, so the state is made here by
// hand: the review counts as previewed and was not read.
func TestThePolicyStandsAtTheSubmissionToo(t *testing.T) {
	r := &Review{
		Actor: "{1}", Author: forge.Account{ID: "{2}"}, Verdict: forge.VerdictNone,
		Files:     []*File{{ID: "file_1", pages: make([]Page, 1), read: make([]bool, 1)}},
		terms:     Terms{Mode: ModeDryRun, Grants: []string{"comment", "approve"}},
		draft:     forge.Draft{Summary: "s", Decision: forge.Approve},
		current:   &Preview{PlanID: "plan_1"},
		talkPrint: discussionPrint(forge.ThreadSet{}),
	}
	against := Against{Terms: func() (Terms, error) { return r.terms, nil }, Source: func() (Source, error) { return steady{r}, nil }}
	if r.Coverage().Complete {
		t.Fatal("the review counts as read")
	}
	if made, record, err := r.Simulate(context.Background(), "plan_1", against); !errors.Is(err, ErrPolicy) || record != nil || made.PlanID != "" {
		t.Errorf("an approval without coverage: %+v, %v", made, err)
	}
	// The same with a comment in the place of the approval goes through.
	r.draft.Decision = forge.Keep
	if _, _, err := r.Simulate(context.Background(), "plan_1", against); err != nil {
		t.Errorf("a comment without coverage: %v", err)
	}
}
