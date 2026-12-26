package review_test

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// An answer is one that the forge can give to a request.
type stateAnswer struct {
	state forge.State
	err   error
}

type talkAnswer struct {
	change func(set *forge.ThreadSet, own []forge.Comment)
	err    error
}

// staged is a forge that a submission meets twice after it began: in the
// check that ends it, before the step after so many, and in the last look.
type staged struct {
	usual     stateAnswer
	base      forge.ThreadSet
	compared  forge.Comparison
	after     int // -1: no check ends it
	ends      *stateAnswer
	endsTalk  *talkAnswer
	last      stateAnswer
	lastTalk  talkAnswer
	lastPatch int // the usual comparison, another one, none
	receipt   func(n int) (forge.Receipt, error)

	sent, steps int
	over        bool
	own         []forge.Comment
	stop        func()
}

func (s *staged) discussion(change func(*forge.ThreadSet, []forge.Comment)) forge.ThreadSet {
	set := forge.ThreadSet{Threads: slices.Clone(s.base.Threads)}
	for _, c := range s.own {
		set.Threads = append(set.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{c}})
	}
	if change != nil {
		change(&set, s.own)
	}
	return set
}

func (s *staged) Inspect(context.Context, forge.ChangeRef, string) (forge.State, error) {
	switch {
	case s.over:
		return s.last.state, s.last.err
	case s.sent == s.after && s.ends != nil:
		s.over = true
		return s.ends.state, s.ends.err
	default:
		return s.usual.state, nil
	}
}

func (s *staged) Threads(context.Context, forge.ChangeRef) (forge.ThreadSet, error) {
	switch {
	case s.over:
		return s.discussion(s.lastTalk.change), s.lastTalk.err
	case s.sent == s.after && s.endsTalk != nil:
		s.over = true
		return s.discussion(s.endsTalk.change), s.endsTalk.err
	default:
		return s.discussion(nil), nil
	}
}

func (s *staged) Compare(context.Context, forge.Pin) (forge.Comparison, error) {
	switch s.lastPatch {
	case 0:
		return s.compared, nil
	case 1:
		return forge.Comparison{}, nil
	default:
		return forge.Comparison{}, errStop
	}
}

func (s *staged) Send(_ context.Context, _ forge.Pin, step forge.Step) (forge.Receipt, error) {
	s.sent++
	receipt, err := forge.Receipt{Effect: forge.TookEffect}, error(nil)
	if step.Kind != forge.StepApprove {
		receipt.ID = fmt.Sprint(500 + s.sent)
	}
	if s.receipt != nil {
		if r, e := s.receipt(s.sent); r.Effect != 0 || e != nil {
			receipt, err = r, e
		}
	}
	if err == nil && receipt.ID != "" {
		s.own = append(s.own, forge.Comment{ID: receipt.ID, Author: forge.Account{ID: viewer}, Body: step.Body})
	}
	s.over = err != nil || receipt.Effect != forge.TookEffect || s.sent == s.steps
	if s.stop != nil && s.sent == s.after {
		s.stop()
	}
	return receipt, err
}

// The journal takes exactly the ends that a publication can have: each of
// them, and no other one. Every way in which the forge can look in the
// check that ends a submission, and in the last look, goes through a whole
// publication here, and every verification that can be written is offered to
// the rule by which the journal is read.
func TestTheJournalTakesTheEndsOfAPublicationAndNoOthers(t *testing.T) {
	refusal := func(reason forge.Reason) stateAnswer { return stateAnswer{err: &forge.Refusal{Reason: reason}} }
	usual := newWorld(&trace{})
	var states []stateAnswer
	for _, moved := range []func(*forge.Pin){func(*forge.Pin) {}, func(p *forge.Pin) { p.Source = p.Destination }, func(p *forge.Pin) { p.TargetBranch += "x" }} {
		for _, author := range []string{somebody, viewer} {
			for _, verdict := range []forge.Verdict{forge.VerdictNone, forge.VerdictApproved, forge.VerdictChangesRequested} {
				state := usual.state
				moved(&state.Pin)
				state.Meta.Author.ID, state.Verdict = author, verdict
				states = append(states, stateAnswer{state: state})
			}
		}
	}
	// Of this one nothing can be written, so it is told without its state.
	blank := stateAnswer{state: usual.state}
	blank.state.Pin.Source, blank.state.Pin.Destination, blank.state.Verdict = "a b", "a b", "else"
	blankToo := blank
	blankToo.state.Meta.Author.ID = viewer
	states = append(states, blank, blankToo)
	lasts := append(slices.Clone(states), refusal(forge.NotOpen), refusal(forge.WrongRepository), refusal(forge.Unavailable))
	ends := append(slices.Clone(lasts[1:]), refusal(forge.ForeignSource)) // the first one is as it was
	edit := func(set *forge.ThreadSet, own []forge.Comment) {
		if len(own) > 0 {
			set.Threads[len(set.Threads)-1].Comments = []forge.Comment{{ID: own[len(own)-1].ID, Author: forge.Account{ID: viewer}, Body: "x"}}
		}
	}
	say := func(set *forge.ThreadSet, _ []forge.Comment) {
		set.Threads = append(set.Threads, forge.Thread{Comments: []forge.Comment{{ID: "9", Body: "wait"}}})
	}
	cut := func(set *forge.ThreadSet, _ []forge.Comment) { set.Gaps = []forge.DiscussionGap{forge.MoreComments} }
	also := func(all ...func(*forge.ThreadSet, []forge.Comment)) talkAnswer {
		return talkAnswer{change: func(set *forge.ThreadSet, own []forge.Comment) {
			for _, one := range all {
				one(set, own)
			}
		}}
	}
	lose := func(set *forge.ThreadSet, own []forge.Comment) { set.Threads = set.Threads[:len(set.Threads)-len(own)] }
	// The last three say nothing of what others say. Not being read at all is
	// the same as the last of them.
	talks := []talkAnswer{{}, also(edit), also(say), also(edit, say), also(cut), also(edit, cut), also(lose, cut)}
	endTalks := append(slices.Clone(talks[1:]), talkAnswer{err: errStop}, talkAnswer{err: &forge.Refusal{Reason: forge.NotOpen}}, talkAnswer{err: &forge.Refusal{Reason: forge.WrongRepository}}, talkAnswer{err: &forge.Refusal{Reason: forge.ForeignSource}})

	refused := func(at int) func(int) (forge.Receipt, error) {
		return func(n int) (forge.Receipt, error) {
			if n == at {
				return forge.Receipt{Effect: forge.Refused}, nil
			}
			return forge.Receipt{}, nil
		}
	}
	lost := func(at int) func(int) (forge.Receipt, error) {
		return func(n int) (forge.Receipt, error) {
			if n == at {
				return forge.Receipt{}, errStop
			}
			return forge.Receipt{}, nil
		}
	}
	between := []journal.Stop{journal.StopClosed, journal.StopMoved, journal.StopAuthor, journal.StopVerdict, journal.StopDiscussion, journal.StopUnreadable, journal.StopCancelled}
	whole, comments := draftOf(forge.Approve, "the summary", "one"), draftOf(forge.Keep, "", "one", "two")
	for name, tc := range map[string]struct {
		draft   forge.Draft
		after   int
		receipt func(int) (forge.Receipt, error)
		stops   []journal.Stop
	}{
		"everything took effect":              {whole, -1, nil, []journal.Stop{journal.StopCompleted}},
		"the approval was refused":            {whole, -1, refused(3), []journal.Stop{journal.StopRejected}},
		"the approval has no answer":          {whole, -1, lost(3), []journal.Stop{journal.StopUncertain}},
		"the first comment has no answer":     {whole, -1, lost(1), []journal.Stop{journal.StopUncertain}},
		"a check before the approval":         {whole, 2, nil, between},
		"a check before the summary":          {whole, 1, nil, between},
		"comments that took effect":           {comments, -1, nil, []journal.Stop{journal.StopCompleted}},
		"the first of two comments refused":   {comments, -1, refused(1), []journal.Stop{journal.StopRejected}},
		"a check between two of the comments": {comments, 1, nil, between},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			steps := len(tc.draft.Comments)
			if tc.draft.Summary != "" {
				steps++
			}
			if tc.draft.Decision == forge.Approve {
				steps++
			}
			var forges []staged
			add := func(end *stateAnswer, talk *talkAnswer) {
				for _, last := range lasts {
					// Other revisions are not compared, whatever would come of it.
					patches := 1
					if last.err == nil && last.state.Pin == pin {
						patches = 3
					}
					for n, lastTalk := range talks {
						// Nobody asks what others say where nothing is approved.
						if tc.draft.Decision != forge.Approve && (n == 2 || n == 3 || n == 5) {
							continue
						}
						for patch := range patches {
							forges = append(forges, staged{
								usual: states[0], base: usual.discussion, compared: usual.comparison, after: tc.after, ends: end, endsTalk: talk,
								last: last, lastTalk: lastTalk, lastPatch: patch, receipt: tc.receipt, steps: steps,
							})
						}
					}
				}
			}
			if tc.after < 0 {
				add(nil, nil)
			} else {
				for i := range ends {
					add(&ends[i], nil)
				}
				if tc.after == steps-1 && tc.draft.Decision == forge.Approve {
					for i := range endTalks {
						add(nil, &endTalks[i])
					}
				}
				// Whoever gives up is not asked for, whatever the forge says.
				forges = append(forges, staged{usual: states[0], base: usual.discussion, after: tc.after, steps: steps, stop: func() {}})
			}

			var mu sync.Mutex
			made := map[string]bool{}
			var shape journal.Submission
			dir := t.TempDir()
			work := make(chan int)
			var all sync.WaitGroup
			for range runtime.GOMAXPROCS(0) {
				all.Go(func() {
					for i := range work {
						f := &forges[i]
						ctx, cancel := context.WithCancel(context.Background())
						if f.stop != nil {
							f.stop = cancel
						}
						r, id := prepared(t, "live", tc.draft)
						store := storeIn(filepath.Join(dir, fmt.Sprint(i)), quick{})
						s, _, err := r.Submit(ctx, id, review.Against{
							Terms: func() (review.Terms, error) { return r.Terms(), nil }, Journal: store,
							Source: func() (review.Source, error) { return f, nil }, Publisher: func() (review.Publisher, error) { return f, nil },
						})
						cancel()
						if err != nil || !slices.Contains(tc.stops, s.Stop) {
							t.Errorf("a publication stopped for %q with %+v, %v", s.Stop, s.Verification, err)
							continue
						}
						mu.Lock()
						made[fmt.Sprintf("%s %+v", s.Stop, *s.Verification)], shape = true, s.Submission
						mu.Unlock()
					}
				})
			}
			for i := range forges {
				work <- i
			}
			close(work)
			all.Wait()
			if t.Failed() {
				return
			}

			// Everything that a verification can say, with every state that the
			// forge has shown here.
			var shown []*forge.State
			for _, a := range states {
				if a.state.Meta.Author.ID == somebody && a.state.Pin.TargetBranch == pin.TargetBranch && a.state.Pin.Source != "a b" {
					shown = append(shown, &a.state)
				}
			}
			observed := [][]*forge.State{nil}
			for _, a := range shown {
				observed = append(observed, []*forge.State{a})
				for _, b := range shown {
					if a != b {
						observed = append(observed, []*forge.State{a, b})
					}
				}
			}
			_, unresolved := shape.Unresolved()
			subjects := []journal.Subject{journal.State, journal.Revisions, journal.Author, journal.Verdict, journal.Comparison, journal.Comments, journal.Discussion}
			taken := map[string]bool{}
			for n := range 2187 {
				var differs, missing []journal.Subject
				for _, subject := range subjects {
					switch n % 3 {
					case 1:
						differs = append(differs, subject)
					case 2:
						missing = append(missing, subject)
					}
					n /= 3
				}
				if unresolved {
					missing = append(missing, journal.Outcomes)
				}
				for _, states := range observed {
					v := journal.Seen(differs, missing, states...)
					if len(v.Observed) != len(states) {
						continue
					}
					for _, stop := range tc.stops {
						if shape.Explains(stop, v) {
							taken[fmt.Sprintf("%s %+v", stop, v)] = true
						}
					}
				}
			}
			for end := range made {
				if !taken[end] {
					t.Errorf("the journal does not take the end of a publication: %s", end)
				}
			}
			n := 0
			for end := range taken {
				if !made[end] {
					if n++; n < 6 {
						t.Errorf("the journal takes an end that no publication has: %s", end)
					}
				}
			}
			t.Logf("%d publications have %d ends, and the journal takes %d", len(forges), len(made), len(taken))
		})
	}
}

// A refusal that says that the change is closed, or somewhere else, is kept
// as what was seen, whatever was asked for. So the end can be recorded also
// where nothing is to be seen of it a moment later.
func TestARefusalOfTheDiscussionThatIsGoneAMomentLater(t *testing.T) {
	for reason, want := range map[forge.Reason]struct {
		stop    journal.Stop
		subject journal.Subject
	}{
		forge.NotOpen:         {journal.StopClosed, journal.State},
		forge.WrongRepository: {journal.StopMoved, journal.Revisions},
		forge.ForeignSource:   {journal.StopMoved, journal.Revisions},
	} {
		p := newPlace(t)
		p.tr.after = func(_ int, event string) {
			switch {
			case event == "send summary":
				p.threadsErr = &forge.Refusal{Reason: reason}
			case event == "threads" && len(p.sent) == 3:
				p.threadsErr = nil
			}
		}
		r, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), r, id)
		v := made.Verification
		if err != nil || made.Stop != want.stop || made.Result() != journal.ResultPartial || !slices.Equal(v.Differs, []journal.Subject{want.subject}) || len(v.Missing) != 0 || len(p.sent) != 3 {
			t.Errorf("%d: %s, %s, %+v, %v", reason, made.Stop, made.Result(), v, err)
		}
		if kept := p.history(t); len(kept) != 1 || kept[0].Stop != want.stop || kept[0].Verification == nil || !slices.Equal(kept[0].Verification.Differs, v.Differs) {
			t.Errorf("%d: the journal has %+v", reason, kept)
		}
	}
}
