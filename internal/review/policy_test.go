package review

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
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
	const actor = "{11111111-2222-3333-4444-555555555555}"
	repo := forge.Repo{Name: "w/r", ID: "{33333333-4444-5555-6666-777777777777}"}
	r := &Review{
		Pin:   forge.Pin{Repo: repo, Change: "7", Source: "a", Destination: "b", Semantics: forge.Topic},
		Actor: actor, Author: forge.Account{ID: "{2}"}, Verdict: forge.VerdictNone,
		Files:     []*File{{ID: "file_1", pages: make([]Page, 1), read: make([]bool, 1)}},
		terms:     Terms{Provider: "bitbucket-cloud", Actor: actor, Alias: "trial", Repo: repo, Mode: ModeDryRun, Grants: []string{"comment", "approve"}},
		draft:     forge.Draft{Summary: "s", Decision: forge.Approve},
		talk:      make([][]Comment, 1),
		talkRead:  make([]bool, 1),
		talkPrint: discussionPrint(forge.ThreadSet{}),
	}
	place := filepath.Join(t.TempDir(), "journal")
	against := Against{
		Terms:   func() (Terms, error) { return r.terms, nil },
		Source:  func() (Source, error) { return steady{r}, nil },
		Journal: journal.New(func() (string, error) { return place, nil }, rand.Reader, time.Now),
	}
	previewed := func() string {
		asked := steps(r.on(), r.draft)
		r.current = &Preview{Steps: asked, PlanID: r.plan(asked).ID()}
		return r.current.PlanID
	}
	if r.Coverage().Complete {
		t.Fatal("the review counts as read")
	}
	if made, record, err := r.Submit(context.Background(), previewed(), against); !errors.Is(err, ErrPolicy) || record != nil || made.PlanID != "" {
		t.Errorf("an approval without coverage: %+v, %v", made, err)
	}
	// The same with a comment in the place of the approval goes through.
	r.draft.Decision = forge.Keep
	if _, _, err := r.Submit(context.Background(), previewed(), against); err != nil {
		t.Errorf("a comment without coverage: %v", err)
	}
}
