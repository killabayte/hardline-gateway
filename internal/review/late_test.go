package review_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
)

// inABubble runs a test in which the clock goes on only while everything
// waits, so that a pause takes no time.
func inABubble(test func(t *testing.T)) func(t *testing.T) {
	return func(t *testing.T) { synctest.Test(t, test) }
}

// without takes the comments with those texts out of what is shown.
func without(set *forge.ThreadSet, bodies ...string) {
	set.Threads = slices.DeleteFunc(set.Threads, func(thread forge.Thread) bool {
		return slices.ContainsFunc(bodies, func(body string) bool { return strings.HasPrefix(thread.Comments[0].Body, body+"\n") })
	})
}

// A forge confirms a comment and shows it a moment later. The discussion is
// asked for again, a few times and not for long, where that is all that is
// wrong with it. Where anything else is, and when the time is over, the
// approval is not sent. What stands immediately before an approval is always
// the look at the change itself.
func TestAForgeThatShowsACommentLate(t *testing.T) {
	say := func(set *forge.ThreadSet) {
		set.Threads = append(set.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Body: "wait"}}})
	}
	takes := func(ctx context.Context, d time.Duration) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	type looking func(ctx context.Context, p *place, n int, set *forge.ThreadSet) error
	const threads, inspect, compare = "threads", "inspect", "compare"
	approved := []string{inspect, "send approve", inspect, compare, threads}
	stopped := []string{inspect, compare, threads}
	for name, tc := range map[string]struct {
		// look is what the n-th look at the discussion gives, once the
		// summary was sent.
		look looking
		// looks is how often it is asked for before the approval, and took how
		// long that takes.
		looks   int
		took    time.Duration
		stop    journal.Stop
		differs []journal.Subject
		missing []journal.Subject
	}{
		"at once": {func(context.Context, *place, int, *forge.ThreadSet) error { return nil }, 1, 0, journal.StopCompleted, nil, nil},
		"at the second look": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if n == 1 {
				without(set, "the summary")
			}
			return nil
		}, 2, time.Second, journal.StopCompleted, nil, nil},
		"at the third, one after the other": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			switch n {
			case 1:
				without(set, "one", "two", "the summary")
			case 2:
				without(set, "the summary")
			}
			return nil
		}, 3, 2 * time.Second, journal.StopCompleted, nil, nil},
		"never": {func(_ context.Context, _ *place, _ int, set *forge.ThreadSet) error {
			without(set, "the summary")
			return nil
		}, 3, 2 * time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		"in time for the last look alone": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if n < 4 {
				without(set, "the summary")
			}
			return nil
		}, 3, 2 * time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		"by a forge that takes its time": {func(ctx context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if n < 3 {
				without(set, "the summary")
			}
			return takes(ctx, 900*time.Millisecond)
		}, 2, 3 * time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		"by a forge that falls silent": {func(ctx context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if n == 1 {
				without(set, "the summary")
			}
			if n == 2 {
				return takes(ctx, time.Hour)
			}
			return nil
		}, 2, 3 * time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		"after a first look that left no time for a second": {func(ctx context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if n == 1 {
				without(set, "the summary")
				return takes(ctx, 2500*time.Millisecond)
			}
			return nil
		}, 1, 3 * time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		// The first look has no more time than all of them together.
		"at once, by a forge that takes its time": {func(ctx context.Context, _ *place, n int, _ *forge.ThreadSet) error {
			if n == 1 {
				return takes(ctx, 2900*time.Millisecond)
			}
			return nil
		}, 1, 2900 * time.Millisecond, journal.StopCompleted, nil, nil},
		"at once, and too late": {func(ctx context.Context, _ *place, n int, _ *forge.ThreadSet) error {
			if n == 1 {
				return takes(ctx, 10*time.Second)
			}
			return nil
		}, 1, 3 * time.Second, journal.StopUnreadable, nil, nil},
		"at once, by an answer that came although the time was over": {func(_ context.Context, _ *place, n int, _ *forge.ThreadSet) error {
			if n == 1 {
				time.Sleep(10 * time.Second)
			}
			return nil
		}, 1, 10 * time.Second, journal.StopUnreadable, nil, nil},

		// Whatever else is wrong is not waited for.
		"and somebody said something": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if without(set, "the summary"); n < 4 {
				say(set)
			}
			return nil
		}, 1, 0, journal.StopDiscussion, []journal.Subject{journal.Comments, journal.Discussion}, nil},
		"and somebody said something meanwhile": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if without(set, "the summary"); n > 1 {
				say(set)
			}
			return nil
		}, 2, time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments, journal.Discussion}, nil},
		"and another one is not what it was": {func(_ context.Context, _ *place, _ int, set *forge.ThreadSet) error {
			without(set, "the summary")
			set.Threads[2].Comments[0].Body = "else"
			return nil
		}, 1, 0, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		"and one that was there is gone": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if n == 1 {
				without(set, "the summary")
			} else {
				without(set, "one")
			}
			return nil
		}, 2, time.Second, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil},
		"in a discussion that goes on": {func(_ context.Context, _ *place, _ int, set *forge.ThreadSet) error {
			without(set, "the summary")
			set.Gaps = []forge.DiscussionGap{forge.MoreComments}
			return nil
		}, 1, 0, journal.StopUnreadable, nil, []journal.Subject{journal.Comments, journal.Discussion}},
		"in a discussion that goes on by then": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if without(set, "the summary"); n > 1 {
				set.Gaps = []forge.DiscussionGap{forge.MoreComments}
			}
			return nil
		}, 2, time.Second, journal.StopUnreadable, nil, []journal.Subject{journal.Comments, journal.Discussion}},
		"by a forge that fails": {func(context.Context, *place, int, *forge.ThreadSet) error { return errStop },
			1, 0, journal.StopUnreadable, nil, []journal.Subject{journal.Comments, journal.Discussion}},
		"by a forge that fails then": {func(_ context.Context, _ *place, n int, set *forge.ThreadSet) error {
			if without(set, "the summary"); n > 1 {
				return errStop
			}
			return nil
		}, 2, time.Second, journal.StopUnreadable, nil, []journal.Subject{journal.Comments, journal.Discussion}},
		"and the change moves meanwhile": {func(_ context.Context, p *place, n int, set *forge.ThreadSet) error {
			if n == 1 {
				without(set, "the summary")
			} else {
				p.state.Pin.Source = pin.Destination
			}
			return nil
		}, 2, time.Second, journal.StopMoved, []journal.Subject{journal.Revisions}, []journal.Subject{journal.Comparison}},
	} {
		t.Run(name, inABubble(func(t *testing.T) {
			p := newPlace(t)
			r, id := prepared(t, "live", everything)
			looks, sent := 0, 0
			var began time.Time
			var took time.Duration
			p.tr.after = func(n int, event string) {
				if event == "send summary" {
					sent = n
				}
			}
			p.tr.before = func(_ int, event string) {
				if sent > 0 && event == threads && looks == 0 {
					began = time.Now()
				}
				if sent > 0 && event == inspect && took == 0 {
					took = time.Since(began)
				}
			}
			p.late = func(ctx context.Context, set *forge.ThreadSet) error {
				if sent == 0 {
					return nil
				}
				looks++
				return tc.look(ctx, p, looks, set)
			}
			made, err := p.submit(context.Background(), r, id)
			if err != nil || made.Stop != tc.stop {
				t.Fatalf("the submission is %+v, %v", made, err)
			}
			want := slices.Repeat([]string{threads}, tc.looks)
			switch {
			case tc.stop == journal.StopCompleted:
				want = append(want, approved...)
			case tc.stop == journal.StopMoved:
				want = append(want, inspect, inspect, threads)
			default:
				want = append(want, stopped...)
			}
			if got := p.tr.from(sent, "threads", "inspect", "compare", "send"); !slices.Equal(got, want) {
				t.Errorf("after the summary: %v, want %v", got, want)
			}
			if took != tc.took {
				t.Errorf("it took %v, want %v", took, tc.took)
			}
			v := made.Verification
			if !slices.Equal(v.Differs, tc.differs) || !slices.Equal(v.Missing, tc.missing) {
				t.Errorf("the verification is %+v", v)
			}
			p.honest(t, name, made.Submission)
			p.another(t, name, everything)
		}))
	}
}

// Where nothing is approved, the last look at the change waits in the same
// way for the comments that were published.
func TestACommentThatIsShownLateInTheLastLook(t *testing.T) {
	for name, tc := range map[string]struct {
		hidden int // for so many looks
		looks  int
		answer error // to the second comment, instead of a receipt
		result journal.Verified
		differ []journal.Subject
	}{
		"at once":             {0, 1, nil, journal.VerifiedSame, nil},
		"at the second look":  {1, 2, nil, journal.VerifiedSame, nil},
		"at the third":        {2, 3, nil, journal.VerifiedSame, nil},
		"never":               {9, 3, nil, journal.VerifiedChanged, []journal.Subject{journal.Comments}},
		"beside an uncertain": {1, 2, errStop, journal.VerifiedNot, nil},
		"too late":            {-1, 1, nil, journal.VerifiedNot, nil},
	} {
		t.Run(name, inABubble(func(t *testing.T) {
			p := newPlace(t)
			r, id := prepared(t, "live", draftOf(forge.Keep, "", "one", "two"))
			p.answer = func(n int, usual forge.Receipt) (bool, forge.Receipt, error) {
				if n == 2 && tc.answer != nil {
					return true, forge.Receipt{}, tc.answer
				}
				return true, usual, nil
			}
			looks := 0
			p.late = func(ctx context.Context, set *forge.ThreadSet) error {
				if tc.hidden < 0 {
					looks++
					<-ctx.Done()
					return ctx.Err()
				}
				if looks++; looks <= tc.hidden {
					set.Threads = slices.DeleteFunc(set.Threads, func(thread forge.Thread) bool { return strings.HasPrefix(thread.Comments[0].Body, "one\n") })
				}
				return nil
			}
			made, err := p.submit(context.Background(), r, id)
			if err != nil || made.Verification == nil || made.Verification.Result != tc.result || !slices.Equal(made.Verification.Differs, tc.differ) || looks != tc.looks {
				t.Errorf("the submission is %+v with %+v, %v, after %d looks", made, made.Verification, err, looks)
			}
		}))
	}
}

// Whoever gives up while the forge is given its time ends the wait at once.
// Nothing more is asked or sent.
func TestACallerThatGivesUpWhileACommentIsLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlace(t)
		r, id := prepared(t, "live", everything)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sent := 0
		p.tr.after = func(n int, event string) {
			if event == "send summary" {
				sent = n
				time.AfterFunc(300*time.Millisecond, cancel)
			}
		}
		p.late = func(_ context.Context, set *forge.ThreadSet) error {
			if sent > 0 {
				set.Threads = set.Threads[:len(set.Threads)-1]
			}
			return nil
		}
		began := time.Now()
		made, err := p.submit(ctx, r, id)
		if err != nil || made.Stop != journal.StopCancelled || made.Result() != journal.ResultPartial || made.Steps[3].Outcome != journal.NotAttempted {
			t.Errorf("the submission is %+v, %v", made, err)
		}
		if v := made.Verification; v == nil || v.Result != journal.VerifiedNot || len(v.Differs) != 0 {
			t.Errorf("the verification is %+v", v)
		}
		if took := time.Since(began); took != 300*time.Millisecond {
			t.Errorf("it took %v", took)
		}
		if got := p.tr.from(sent, "threads", "inspect", "compare", "send"); !slices.Equal(got, []string{"threads"}) {
			t.Errorf("after the summary: %v", got)
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Error("nobody gave up")
		}
	})
}

// tardy is a context whose time passes without anybody hearing of it, as it
// is for the moment between the end of the time and the call that says so.
type tardy struct {
	context.Context
	by time.Time
}

func (c tardy) Deadline() (time.Time, bool) { return c.by, true }

// What decides is the clock, and not whether the context knows it yet.
func TestAnAnswerAfterATimeThatNobodyHasEndedYet(t *testing.T) {
	for name, tc := range map[string]struct {
		hidden int
		stop   journal.Stop
	}{
		"to the first look":  {0, journal.StopUnreadable},
		"to the second look": {1, journal.StopDiscussion},
	} {
		t.Run(name, inABubble(func(t *testing.T) {
			p := newPlace(t)
			r, id := prepared(t, "live", everything)
			looks, sent := 0, false
			p.tr.after = func(_ int, event string) { sent = sent || event == "send summary" }
			p.late = func(_ context.Context, set *forge.ThreadSet) error {
				if !sent {
					return nil
				}
				if looks++; looks <= tc.hidden {
					without(set, "the summary")
				} else {
					time.Sleep(2 * time.Second)
				}
				return nil
			}
			ctx := tardy{context.Background(), time.Now().Add(2 * time.Second)}
			made, err := p.submit(ctx, r, id)
			if err != nil || made.Stop != tc.stop || ctx.Err() != nil {
				t.Fatalf("the submission is %+v, %v", made, err)
			}
			if slices.Contains(p.tr.events, "send approve") {
				t.Errorf("the approval was sent: %q", p.tr.events)
			}
		}))
	}
}
