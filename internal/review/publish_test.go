package review_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// A publication, whole: the checks for the plan, then for each step the
// checks, the intent, the step and its outcome, and at last what became of
// the change. Nothing is sent whose intent does not last.
func TestAPublication(t *testing.T) {
	p := newPlace(t)
	r, id := prepared(t, "live", everything)
	made, err := p.submit(context.Background(), r, id)
	if err != nil {
		t.Fatal(err)
	}
	events := strings.Join(p.tr.events, ", ")
	// Before the first record what is there is made to last, up to the
	// directories above.
	begin := strings.Index(events, "sync")
	first := strings.Index(events, "write")
	settled := events[begin:first]
	if strings.Trim(settled, "sync, ") != "" || strings.Count(settled, "sync") < 3 {
		t.Errorf("before the first record: %s", settled)
	}
	if got, want := events[:begin]+events[first:], "inspect, threads, "+
		"inspect, write submission intent, sync, send comment, write outcome, sync, "+
		"inspect, write intent, sync, send comment, write outcome, sync, "+
		"inspect, write intent, sync, send summary, write outcome, sync, "+
		"threads, inspect, write intent, sync, send approve, write outcome, sync, "+
		"inspect, compare, threads, write end, sync"; got != want {
		t.Errorf("the submission did\n%s, and not\n%s", got, want)
	}

	if made.Replayed || made.Result() != journal.ResultPublished || made.Stop != journal.StopCompleted || made.PlanID != id {
		t.Errorf("the submission is %+v", made)
	}
	if v := made.Verification; v == nil || v.Result != journal.VerifiedSame {
		t.Errorf("the verification is %+v", v)
	}
	for i, want := range []string{"101", "102", "103", ""} {
		if made.Steps[i] != (journal.Step{Outcome: journal.Confirmed, RemoteID: want}) {
			t.Errorf("step %d is %+v", i+1, made.Steps[i])
		}
	}
	p.honest(t, "published", made.Submission)
	if !slices.Equal(p.sent, preview(t, r).Steps) || !strings.HasSuffix(p.sent[0].Body, footer) {
		t.Errorf("sent %+v", p.sent)
	}
	if h := p.history(t); len(h) != 1 || h[0].ID != made.ID || h[0].Coverage != (journal.Coverage{Files: 1, PatchesDelivered: 1, DiscussionCaptured: true, Pages: 1, PagesDelivered: 1, Complete: true}) || h[0].Alias != "trial" || h[0].Author != somebody {
		t.Errorf("the journal has %+v", h)
	}

	// The review is closed. The same plan gives the same again.
	n := len(p.tr.events)
	again, err := p.submit(context.Background(), r, id)
	if err != nil || !again.Replayed || again.ID != made.ID || again.Result() != journal.ResultPublished {
		t.Errorf("submitted again: %+v, %v", again, err)
	}
	if _, err := r.Replace(everything, anySize); !errors.Is(err, review.ErrSubmitted) {
		t.Errorf("another draft: %v", err)
	}
	if len(p.tr.events) != n {
		t.Errorf("the second submission did %v", p.tr.events[n:])
	}
	p.another(t, "after a publication", everything)
}

// length is how many things a publication of everything does outside of
// itself, in places like those of the test.
func length(t *testing.T) int {
	t.Helper()
	p := newPlace(t)
	r, id := prepared(t, "live", everything)
	if _, err := p.submit(context.Background(), r, id); err != nil {
		t.Fatal(err)
	}
	return len(p.tr.events)
}

type death struct{}

// The process ends at any moment: before anything that it does outside of
// itself, and after it. Another process then finds a journal that it can go
// by, no step is said to be what it is not, and none is ever sent twice.
func TestAProcessThatEndsAtAnyMoment(t *testing.T) {
	uncertain, untouched := 0, 0
	for n := range length(t) {
		for _, after := range []bool{false, true} {
			p := newPlace(t)
			at := func(k int, event string) {
				if k == n+1 {
					panic(death{})
				}
			}
			if after {
				p.tr.after = at
			} else {
				p.tr.before = at
			}
			r, id := prepared(t, "live", everything)
			func() {
				defer func() {
					if gone := recover(); gone != (death{}) {
						t.Fatalf("ended with %v", gone)
					}
				}()
				p.submit(context.Background(), r, id)
			}()
			what := fmt.Sprintf("ended at %d, %s (after it: %v)", n+1, p.tr.events[n], after)
			for _, s := range p.history(t) {
				p.honest(t, what, s)
				if s.Stop == journal.StopInterrupted && s.Verification != nil {
					t.Errorf("%s: an interrupted submission was verified", what)
				}
				if s.Result() == journal.ResultUncertain {
					uncertain++
				}
			}
			if len(p.sent) == 0 {
				untouched++
			}
			p.another(t, what, everything)
		}
	}
	if uncertain < 8 || untouched < 8 {
		t.Errorf("%d ends left a step open, and %d nothing sent", uncertain, untouched)
	}
}

// The disk fails at any moment, in any way: nothing was done, a part of it
// was, or everything was and it says that it failed. Nothing is sent after
// that. What comes back says of every step what this process knows, and
// another process goes by what the file has.
func TestADiskThatFailsAtAnyMoment(t *testing.T) {
	refused, stopped := 0, 0
	for n := range length(t) {
		for _, bad := range []fault{undone, partly, wholly} {
			p := newPlace(t)
			hit := false
			p.disk.fail = func(k int, event string) fault {
				if k == n+1 {
					hit = true
					return bad
				}
				return works
			}
			r, id := prepared(t, "live", everything)
			made, err := p.submit(context.Background(), r, id)
			if !hit {
				continue // not an operation of the disk
			}
			what := fmt.Sprintf("the disk failed at %d, %s (%d)", n+1, p.tr.events[n], bad)
			if later := p.tr.from(n+1, "send", "write", "sync"); len(later) > 0 {
				t.Errorf("%s: and then %v", what, later)
			}
			if err != nil {
				refused++
				if !errors.Is(err, journal.ErrUnusable) || len(p.sent) != 0 {
					t.Errorf("%s: %v after %d steps", what, err, len(p.sent))
				}
				if shown := preview(t, r); shown.Submitted {
					t.Errorf("%s: the review is closed", what)
				}
			} else {
				stopped++
				p.honest(t, what, made.Submission)
				if made.Stop != journal.StopJournal || len(p.sent) == 0 {
					t.Errorf("%s: it stopped with %s after %d steps", what, made.Stop, len(p.sent))
				}
				// A step whose outcome is not recorded is not known. All
				// steps before it are.
				if len(p.sent) < 4 != (made.Result() != journal.ResultPublished) && made.Result() != journal.ResultUncertain {
					t.Errorf("%s: %d steps, and the result is %s", what, len(p.sent), made.Result())
				}
				for i := range len(p.sent) - 1 {
					if made.Steps[i].Outcome != journal.Confirmed {
						t.Errorf("%s: step %d is %+v", what, i+1, made.Steps[i])
					}
				}
				if strings.HasPrefix(p.tr.events[n], "write outcome") && made.Steps[len(p.sent)-1] != (journal.Step{Outcome: journal.Unknown, Reason: journal.Unrecorded}) {
					t.Errorf("%s: the last step is %+v", what, made.Steps[len(p.sent)-1])
				}
				if end := strings.HasPrefix(p.tr.events[n], "write end"); end != (made.Verification != nil) && end {
					t.Errorf("%s: the verification is lost", what)
				}
				if again, err := p.submit(context.Background(), r, id); err != nil || !again.Replayed || again.Stop != journal.StopJournal {
					t.Errorf("%s: submitted again: %+v, %v", what, again, err)
				}
			}
			for _, s := range p.history(t) {
				p.honest(t, what+", read", s)
			}
			p.another(t, what, everything)
		}
	}
	if refused < 9 || stopped < 30 {
		t.Errorf("%d submissions were refused, and %d stopped", refused, stopped)
	}
}

// The caller gives up at any moment. Nothing is sent after that and the
// forge is not asked again. A step that was sent already is waited for, and
// what became of it is recorded.
func TestACallerThatGivesUpAtAnyMoment(t *testing.T) {
	outcomes := map[journal.Stop]int{}
	for n := range length(t) {
		for _, after := range []bool{false, true} {
			p := newPlace(t)
			ctx, cancel := context.WithCancel(context.Background())
			at := func(k int, event string) {
				if k == n+1 {
					cancel()
				}
			}
			if after {
				p.tr.after = at
			} else {
				p.tr.before = at
			}
			r, id := prepared(t, "live", everything)
			made, err := p.submit(ctx, r, id)
			cancel()
			what := fmt.Sprintf("given up at %d, %s (after it: %v)", n+1, p.tr.events[n], after)
			if later := p.tr.from(n+1, "send", "inspect", "compare", "threads"); len(later) > 0 {
				t.Errorf("%s: and then %v", what, later)
			}
			h := p.history(t)
			if err != nil {
				outcomes["refused"]++
				if !errors.Is(err, context.Canceled) || len(p.sent) != 0 || len(h) != 0 || preview(t, r).Submitted {
					t.Errorf("%s: %v after %d steps, with %d submissions", what, err, len(p.sent), len(h))
				}
			} else {
				outcomes[made.Stop]++
				p.honest(t, what, made.Submission)
				// The journal has all of it, its end included, and nothing
				// is left open.
				if len(h) != 1 || h[0].Stop != made.Stop || h[0].Ended.IsZero() || h[0].Result() != made.Result() || made.Result() == journal.ResultUncertain {
					t.Errorf("%s: the journal has %+v", what, h)
				}
				if made.Stop == journal.StopCompleted != (len(p.sent) == 4) || !preview(t, r).Submitted {
					t.Errorf("%s: it stopped with %s after %d steps", what, made.Stop, len(p.sent))
				}
				if v := made.Verification.Result; v == journal.VerifiedChanged || v == journal.VerifiedSame && p.tr.events[n] != "threads" && !strings.HasPrefix(p.tr.events[n], "write end") && p.tr.events[n] != "sync" {
					t.Errorf("%s: the verification says %s", what, v)
				}
				for i := range len(p.sent) {
					if made.Steps[i].Outcome != journal.Confirmed {
						t.Errorf("%s: step %d was sent and is %+v", what, i+1, made.Steps[i])
					}
				}
			}
			p.another(t, what, everything)
		}
	}
	if outcomes["refused"] < 4 || outcomes[journal.StopCancelled] < 10 || outcomes[journal.StopCompleted] < 4 || len(outcomes) != 3 {
		t.Errorf("the ends are %v", outcomes)
	}
}

// What comes back for a step settles it only where it says what it has to.
// Everything else leaves it open, whether or not it took effect.
func TestTheAnswerToAStep(t *testing.T) {
	took := func(id string) forge.Receipt { return forge.Receipt{Effect: forge.TookEffect, ID: id} }
	refused := forge.Receipt{Effect: forge.Refused}
	lost := errors.New("no answer")
	comment, approve := 2, 4
	for name, tc := range map[string]struct {
		step    int
		receipt forge.Receipt
		err     error
		want    journal.Step
	}{
		"confirmed":                         {comment, took("9"), nil, journal.Step{Outcome: journal.Confirmed, RemoteID: "9"}},
		"refused":                           {comment, refused, nil, journal.Step{Outcome: journal.Rejected}},
		"an approval confirmed":             {approve, took(""), nil, journal.Step{Outcome: journal.Confirmed}},
		"an approval refused":               {approve, refused, nil, journal.Step{Outcome: journal.Rejected}},
		"an error":                          {comment, forge.Receipt{}, lost, journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}},
		"an error with a receipt":           {comment, took("9"), lost, journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}},
		"an error with a refusal":           {comment, refused, lost, journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}},
		"an error that is a refusal":        {comment, forge.Receipt{}, &forge.Refusal{Reason: forge.NotOpen}, journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}},
		"the end of the time":               {approve, forge.Receipt{}, context.DeadlineExceeded, journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}},
		"nothing":                           {comment, forge.Receipt{}, nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"nothing for an approval":           {approve, forge.Receipt{}, nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"an identity alone":                 {comment, forge.Receipt{ID: "9"}, nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"a comment without an identity":     {comment, took(""), nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"a comment with a bad identity":     {comment, took("9 \n"), nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"a comment with a long identity":    {comment, took(strings.Repeat("9", 257)), nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"the identity of an earlier one":    {comment, took("101"), nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"an approval with an identity":      {approve, took("9"), nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"a refusal with an identity":        {comment, forge.Receipt{Effect: forge.Refused, ID: "9"}, nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
		"an effect that is none of the two": {comment, forge.Receipt{Effect: 3, ID: "9"}, nil, journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, took := range []bool{false, true} {
				if tc.want.Outcome == journal.Rejected && took || tc.want.Outcome == journal.Confirmed && !took {
					continue // an adapter that lies
				}
				p := newPlace(t)
				p.answer = func(n int, usual forge.Receipt) (bool, forge.Receipt, error) {
					if n == tc.step {
						return took, tc.receipt, tc.err
					}
					return true, usual, nil
				}
				r, id := prepared(t, "live", everything)
				made, err := p.submit(context.Background(), r, id)
				if err != nil || made.Steps[tc.step-1] != tc.want {
					t.Fatalf("the step is %+v, %v", made.Steps, err)
				}
				if tc.want.Outcome == journal.Confirmed {
					continue
				}
				if len(p.sent) != tc.step || made.Stop != map[journal.Outcome]journal.Stop{journal.Rejected: journal.StopRejected, journal.Unknown: journal.StopUncertain}[tc.want.Outcome] {
					t.Errorf("%d steps were sent, and it stopped with %s", len(p.sent), made.Stop)
				}
				p.honest(t, name, made.Submission)
				v := made.Verification
				if want := map[journal.Outcome]journal.Verified{journal.Rejected: journal.VerifiedSame, journal.Unknown: journal.VerifiedNot}[tc.want.Outcome]; v.Result != want || slices.Contains(v.Missing, journal.Outcomes) != (want == journal.VerifiedNot) {
					t.Errorf("the verification is %+v", v)
				}
				p.another(t, name, everything)
			}
		})
	}
}

// Something is not as it was captured when the second or the last step is
// to be sent. The submission stops there and says what it saw, with
// everything that was sent before.
func TestAChangeThatMovesDuringAPublication(t *testing.T) {
	unavailable := &forge.Refusal{Reason: forge.Unavailable}
	elsewhere := pin.Destination
	reply := func(w *world) {
		threads := w.discussion.Threads
		last := &threads[len(threads)-1]
		last.Comments = append(last.Comments, forge.Comment{ID: "9", Parent: last.Comments[0].ID, Author: forge.Account{ID: somebody}, Body: "wait"})
	}
	// mine changes the summary that this submission has published.
	mine := func(change func(*forge.Comment)) func(*world) {
		return func(w *world) { change(&w.discussion.Threads[len(w.discussion.Threads)-1].Comments[0]) }
	}
	all := []journal.Subject{journal.State, journal.Revisions, journal.Author, journal.Verdict, journal.Comparison}
	for name, tc := range map[string]struct {
		change   func(*world)
		stop     journal.Stop
		differs  []journal.Subject
		missing  []journal.Subject
		observed journal.Observed
		// approval: only an approval depends on it.
		approval bool
	}{
		"another source":       {func(w *world) { w.state.Pin.Source = elsewhere }, journal.StopMoved, []journal.Subject{journal.Revisions}, []journal.Subject{journal.Comparison}, journal.Observed{Source: elsewhere, Destination: pin.Destination, Verdict: forge.VerdictNone}, false},
		"another target":       {func(w *world) { w.state.Pin.TargetBranch = "release" }, journal.StopMoved, []journal.Subject{journal.Revisions}, []journal.Subject{journal.Comparison}, journal.Observed{Source: pin.Source, Destination: pin.Destination, Verdict: forge.VerdictNone}, false},
		"another base":         {func(w *world) { w.state.Pin.Base = elsewhere }, journal.StopMoved, []journal.Subject{journal.Revisions}, []journal.Subject{journal.Comparison}, journal.Observed{Source: pin.Source, Destination: pin.Destination, Base: elsewhere, Verdict: forge.VerdictNone}, false},
		"another author":       {func(w *world) { w.state.Meta.Author.ID = viewer }, journal.StopAuthor, []journal.Subject{journal.Author}, nil, journal.Observed{}, false},
		"a verdict meanwhile":  {func(w *world) { w.state.Verdict = forge.VerdictChangesRequested }, journal.StopVerdict, []journal.Subject{journal.Verdict}, nil, journal.Observed{Source: pin.Source, Destination: pin.Destination, Verdict: forge.VerdictChangesRequested}, false},
		"closed":               {func(w *world) { w.inspectErr = &forge.Refusal{Reason: forge.NotOpen} }, journal.StopClosed, []journal.Subject{journal.State}, all[1:], journal.Observed{}, false},
		"another repository":   {func(w *world) { w.inspectErr = &forge.Refusal{Reason: forge.WrongRepository} }, journal.StopMoved, []journal.Subject{journal.Revisions}, []journal.Subject{journal.State, journal.Author, journal.Verdict, journal.Comparison}, journal.Observed{}, false},
		"a foreign source":     {func(w *world) { w.inspectErr = &forge.Refusal{Reason: forge.ForeignSource} }, journal.StopMoved, []journal.Subject{journal.Revisions}, []journal.Subject{journal.State, journal.Author, journal.Verdict, journal.Comparison}, journal.Observed{}, false},
		"no answer":            {func(w *world) { w.inspectErr = unavailable }, journal.StopUnreadable, nil, all, journal.Observed{}, false},
		"an answer without it": {func(w *world) { w.inspectErr = errStop }, journal.StopUnreadable, nil, all, journal.Observed{}, false},

		"a new comment": {func(w *world) {
			w.discussion.Threads = append(w.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Body: "stop"}}})
		}, journal.StopDiscussion, []journal.Subject{journal.Discussion}, nil, journal.Observed{}, true},
		"a new comment of the account itself": {func(w *world) {
			w.discussion.Threads = append(w.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Author: forge.Account{ID: viewer}, Body: w.sent[0].Body}}})
		}, journal.StopDiscussion, []journal.Subject{journal.Discussion}, nil, journal.Observed{}, true},
		"an answer to the summary":      {reply, journal.StopDiscussion, []journal.Subject{journal.Discussion}, nil, journal.Observed{}, true},
		"an earlier comment edited":     {func(w *world) { w.discussion.Threads[0].Comments[1].Body = "no" }, journal.StopDiscussion, []journal.Subject{journal.Discussion}, nil, journal.Observed{}, true},
		"more comments than are read":   {func(w *world) { w.discussion.Gaps = []forge.DiscussionGap{forge.MoreComments} }, journal.StopUnreadable, nil, []journal.Subject{journal.Discussion}, journal.Observed{}, true},
		"no discussion":                 {func(w *world) { w.threadsErr = unavailable }, journal.StopUnreadable, nil, []journal.Subject{journal.Comments, journal.Discussion}, journal.Observed{}, true},
		"the summary edited":            {mine(func(c *forge.Comment) { c.Body = "something else" }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary deleted":           {mine(func(c *forge.Comment) { c.Deleted = true }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary pending":           {mine(func(c *forge.Comment) { c.Pending = true }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary of somebody else":  {mine(func(c *forge.Comment) { c.Author.ID = somebody }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary of nobody":         {mine(func(c *forge.Comment) { c.Author.ID = "" }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary on a line":         {mine(func(c *forge.Comment) { c.Inline = &forge.Inline{Path: "a"} }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary as an answer":      {mine(func(c *forge.Comment) { c.Parent = "41" }), journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary with another name": {mine(func(c *forge.Comment) { c.ID = "9" }), journal.StopDiscussion, []journal.Subject{journal.Comments, journal.Discussion}, nil, journal.Observed{}, true},
		"the summary is gone":           {func(w *world) { w.discussion.Threads = w.discussion.Threads[:4] }, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary twice": {func(w *world) {
			w.discussion.Threads = append(w.discussion.Threads, w.discussion.Threads[4])
		}, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary in the middle of a thread": {func(w *world) {
			own := w.discussion.Threads[4].Comments[0]
			w.discussion.Threads = w.discussion.Threads[:4]
			w.discussion.Threads[0].Comments = append(w.discussion.Threads[0].Comments, own)
		}, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary detached": {func(w *world) { w.discussion.Threads[4].Detached = true }, journal.StopDiscussion, []journal.Subject{journal.Comments}, nil, journal.Observed{}, true},
		"the summary not in what was read": {func(w *world) {
			w.discussion.Threads, w.discussion.Gaps = w.discussion.Threads[:4], []forge.DiscussionGap{forge.MoreComments}
		}, journal.StopUnreadable, nil, []journal.Subject{journal.Comments, journal.Discussion}, journal.Observed{}, true},
	} {
		t.Run(name, inABubble(func(t *testing.T) {
			for _, sent := range []int{1, 3} {
				if tc.approval && sent == 1 {
					continue
				}
				p := newPlace(t)
				p.tr.after = func(_ int, event string) {
					if strings.HasPrefix(event, "send") && len(p.sent) == sent {
						tc.change(p.world)
					}
				}
				r, id := prepared(t, "live", everything)
				made, err := p.submit(context.Background(), r, id)
				if err != nil || made.Stop != tc.stop || len(p.sent) != sent || made.Result() != journal.ResultPartial {
					t.Fatalf("after %d steps: %s, %s, %v; sent %d", sent, made.Stop, made.Result(), err, len(p.sent))
				}
				v := made.Verification
				observed := journal.Observed{}
				if v.Observed != nil {
					observed = v.Observed[0]
				}
				if len(v.Observed) > 1 || !slices.Equal(v.Differs, tc.differs) || !slices.Equal(v.Missing, tc.missing) || observed != tc.observed {
					t.Errorf("after %d steps the verification is %+v, observed %+v", sent, v, observed)
				}
				for i, step := range made.Steps {
					if (step.Outcome == journal.Confirmed) != (i < sent) {
						t.Errorf("after %d steps: step %d is %+v", sent, i+1, step)
					}
				}
				p.another(t, name, everything)
			}
		}))
	}
}

// What was seen once stays seen, also where it is gone a moment later or
// cannot be read any more.
func TestAChangeThatMovesAndComesBack(t *testing.T) {
	for name, back := range map[string]func(*world){
		"it comes back":          func(w *world) { w.state.Pin.Source = pin.Source },
		"it cannot be read then": func(w *world) { w.inspectErr = errStop },
	} {
		p := newPlace(t)
		inspected := 0
		p.tr.after = func(_ int, event string) {
			switch {
			case event == "send comment" && len(p.sent) == 1:
				p.state.Pin.Source = pin.Destination
				inspected = 0
			case event == "inspect":
				if inspected++; inspected == 1 && len(p.sent) == 1 {
					back(p.world)
				}
			}
		}
		r, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), r, id)
		if v := made.Verification; err != nil || made.Stop != journal.StopMoved || v.Result != journal.VerifiedChanged || !slices.Contains(v.Differs, journal.Revisions) || len(v.Observed) != 1 || v.Observed[0].Source != pin.Destination {
			t.Errorf("%s: %s, %+v, %v", name, made.Stop, v, err)
		}
	}
	// The same with a comment of this submission.
	p := newPlace(t)
	read := 0
	p.tr.after = func(_ int, event string) {
		switch {
		case event == "send summary":
			p.discussion.Threads[4].Comments[0].Body = "x"
		case event == "threads" && len(p.sent) == 3:
			if read++; read == 1 {
				p.threadsErr = errStop
			}
		}
	}
	r, id := prepared(t, "live", everything)
	made, err := p.submit(context.Background(), r, id)
	if v := made.Verification; err != nil || made.Stop != journal.StopDiscussion || !slices.Equal(v.Differs, []journal.Subject{journal.Comments}) {
		t.Errorf("an edited summary that cannot be read again: %s, %+v, %v", made.Stop, v, err)
	}
}

// The change moves, comes back, and is otherwise in another way by then.
// Both are told, each as it was seen.
func TestAChangeThatMovesTwice(t *testing.T) {
	moved := func(w *world) { w.state.Pin.Source = pin.Destination }
	asked := func(w *world) { w.state.Verdict = forge.VerdictChangesRequested }
	first := journal.Observed{Source: pin.Destination, Destination: pin.Destination, Verdict: forge.VerdictNone}
	second := journal.Observed{Source: pin.Source, Destination: pin.Destination, Verdict: forge.VerdictChangesRequested}
	for name, tc := range map[string]struct {
		one, other func(*world)
		stop       journal.Stop
		want       []journal.Observed
	}{
		"the revisions first": {moved, asked, journal.StopMoved, []journal.Observed{first, second}},
		"the verdict first":   {asked, moved, journal.StopVerdict, []journal.Observed{second, first}},
	} {
		p := newPlace(t)
		usual, inspected := p.state, 0
		p.tr.after = func(_ int, event string) {
			switch {
			case event == "send comment" && len(p.sent) == 1:
				tc.one(p.world)
				inspected = 0
			case event == "inspect":
				if inspected++; inspected == 1 && len(p.sent) == 1 {
					p.state = usual
					tc.other(p.world)
				}
			}
		}
		r, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), r, id)
		if v := made.Verification; err != nil || made.Stop != tc.stop || !slices.Equal(v.Observed, tc.want) || !slices.Equal(v.Differs, []journal.Subject{journal.Revisions, journal.Verdict}) {
			t.Errorf("%s: %s, %+v, %v", name, made.Stop, v, err)
		}
	}
}

// What others said before the approval stays in the result, also where
// they take it back and where the end cannot be recorded.
func TestADiscussionThatMovesStaysInTheResult(t *testing.T) {
	for name, tc := range map[string]struct{ gone, broken bool }{"it stays": {}, "it is taken back": {gone: true}, "the end fails": {broken: true}, "both": {true, true}} {
		p := newPlace(t)
		before := 0
		p.tr.after = func(_ int, event string) {
			switch {
			case event == "send summary":
				before = len(p.discussion.Threads)
				p.discussion.Threads = append(p.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Author: forge.Account{ID: somebody}, Body: "wait"}}})
			case event == "threads" && before > 0 && tc.gone:
				p.discussion.Threads = p.discussion.Threads[:before]
			}
		}
		p.disk.fail = func(_ int, event string) fault {
			if tc.broken && strings.HasPrefix(event, "write end") {
				return undone
			}
			return works
		}
		r, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), r, id)
		stop := map[bool]journal.Stop{false: journal.StopDiscussion, true: journal.StopJournal}[tc.broken]
		if v := made.Verification; err != nil || made.Stop != stop || v.Result != journal.VerifiedChanged || !slices.Equal(v.Differs, []journal.Subject{journal.Discussion}) || len(p.sent) != 3 {
			t.Errorf("%s: %s, %+v, %v", name, made.Stop, v, err)
		}
	}

	// Whatever others say is nothing to a plan without an approval.
	p := newPlace(t)
	p.tr.after = func(_ int, event string) {
		if event == "send comment" {
			p.discussion.Threads = append(p.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Body: "wait"}}})
			p.discussion.Gaps = []forge.DiscussionGap{forge.MoreComments}
		}
	}
	r, id := prepared(t, "live", draftOf(forge.Keep, "", "one"))
	if made, err := p.submit(context.Background(), r, id); err != nil || made.Verification.Result != journal.VerifiedSame {
		t.Errorf("a comment alone: %+v, %v", made.Verification, err)
	}
	// A comment without an answer may be there, and only that one.
	for name, more := range map[string]bool{"the comment alone": false, "with another one": true} {
		p := newPlace(t)
		p.answer = func(int, forge.Receipt) (bool, forge.Receipt, error) { return true, forge.Receipt{}, errStop }
		p.tr.after = func(_ int, event string) {
			if event == "send comment" && more {
				p.discussion.Threads = append(p.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Author: forge.Account{ID: viewer}, Body: "x"}}})
			}
		}
		r, id := prepared(t, "live", everything)
		if made, err := p.submit(context.Background(), r, id); err != nil || slices.Contains(made.Verification.Differs, journal.Discussion) != more || slices.Contains(made.Verification.Missing, journal.Discussion) {
			t.Errorf("%s: %+v, %v", name, made.Verification, err)
		}
	}
}

// After everything was published the change is looked at once more. What is
// found then changes nothing of what was published, and nothing is taken
// back.
func TestTheVerification(t *testing.T) {
	type subjects = []journal.Subject
	for name, tc := range map[string]struct {
		change           func(*world)
		differs, missing subjects
	}{
		"nothing": {func(*world) {}, nil, nil},
		"another comparison": {func(w *world) {
			w.comparison.Files = slices.Clone(w.comparison.Files)
			w.comparison.Files[0].Patch = []byte("other\n")
		}, subjects{journal.Comparison}, nil},
		"a file with a gap":    {func(w *world) { w.comparison = holed }, subjects{journal.Comparison}, nil},
		"no comparison":        {func(w *world) { w.compareErr = errStop }, nil, subjects{journal.Comparison}},
		"the approval is gone": {func(w *world) { w.state.Verdict = forge.VerdictNone }, subjects{journal.Verdict}, nil},
		"other revisions":      {func(w *world) { w.state.Pin.Source = pin.Destination }, subjects{journal.Revisions}, subjects{journal.Comparison}},
		"it is merged":         {func(w *world) { w.inspectErr = &forge.Refusal{Reason: forge.NotOpen} }, subjects{journal.State}, subjects{journal.Revisions, journal.Author, journal.Verdict, journal.Comparison}},
		"it cannot be read":    {func(w *world) { w.inspectErr = errStop }, nil, subjects{journal.State, journal.Revisions, journal.Author, journal.Verdict, journal.Comparison}},
		"a comment is gone":    {func(w *world) { w.discussion.Threads = slices.Delete(w.discussion.Threads, 2, 3) }, subjects{journal.Comments}, nil},
		"a comment edited":     {func(w *world) { w.discussion.Threads[2].Comments[0].Body = "x" }, subjects{journal.Comments}, nil},
		"no discussion":        {func(w *world) { w.threadsErr = errStop }, nil, subjects{journal.Comments, journal.Discussion}},
		"a comment of others": {func(w *world) {
			w.discussion.Threads = append(w.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9", Author: forge.Account{ID: somebody}, Body: "wait"}}})
		}, subjects{journal.Discussion}, nil},
		"a comment that is not read": {func(w *world) {
			w.discussion.Threads, w.discussion.Gaps = w.discussion.Threads[:3], []forge.DiscussionGap{forge.MoreComments}
		}, nil, subjects{journal.Comments, journal.Discussion}},
		"all of them are read, and more are there": {func(w *world) { w.discussion.Gaps = []forge.DiscussionGap{forge.MoreComments} }, nil, subjects{journal.Discussion}},
	} {
		p := newPlace(t)
		p.tr.after = func(_ int, event string) {
			if event == "send approve" {
				tc.change(p.world)
			}
		}
		r, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), r, id)
		if err != nil || made.Result() != journal.ResultPublished || made.Stop != journal.StopCompleted || len(p.sent) != 4 {
			t.Fatalf("%s: %s, %s, %v", name, made.Result(), made.Stop, err)
		}
		if v := made.Verification; !slices.Equal(v.Differs, tc.differs) || !slices.Equal(v.Missing, tc.missing) {
			t.Errorf("%s: %+v", name, v)
		}
		if h := p.history(t); h[0].Verification.Result != made.Verification.Result {
			t.Errorf("%s: the journal has %+v", name, h[0].Verification)
		}
	}

	// An approval that nobody knows of may be there or not. Another verdict
	// is neither.
	for verdict, want := range map[forge.Verdict]journal.Verified{
		forge.VerdictNone: journal.VerifiedNot, forge.VerdictApproved: journal.VerifiedNot, forge.VerdictChangesRequested: journal.VerifiedChanged,
	} {
		p := newPlace(t)
		p.answer = func(n int, usual forge.Receipt) (bool, forge.Receipt, error) {
			if n == 4 {
				p.state.Verdict = verdict
				return false, forge.Receipt{}, errStop
			}
			return true, usual, nil
		}
		r, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), r, id)
		if err != nil || made.Result() != journal.ResultUncertain || made.Verification.Result != want || made.Steps[3].Outcome != journal.Unknown {
			t.Errorf("an approval without an answer, and the verdict %s: %s, %+v, %v", verdict, made.Result(), made.Verification, err)
		}
	}
}

// What the owner found settles a step, and decides whether the plan may be
// submitted again.
func TestAfterAFinding(t *testing.T) {
	for finding, again := range map[journal.Finding]bool{journal.FoundPublished: false, journal.FoundNotPublished: true} {
		p := newPlace(t)
		p.answer = func(int, forge.Receipt) (bool, forge.Receipt, error) {
			return finding == journal.FoundPublished, forge.Receipt{}, errStop
		}
		r, id := prepared(t, "live", everything)
		first, err := p.submit(context.Background(), r, id)
		if err != nil || first.Result() != journal.ResultUncertain {
			t.Fatalf("%s, %v", first.Result(), err)
		}
		p = p.calm()
		change, err := p.store().Open(first.Plan.Key())
		if err != nil {
			t.Fatal(err)
		}
		if err := change.Reconcile(first.ID, 1, finding); err != nil {
			t.Fatal(err)
		}
		change.Close()

		// The review that submitted it is closed, whatever was found.
		if same, err := p.submit(context.Background(), r, id); err != nil || same.ID != first.ID || same.Result() != journal.ResultUncertain {
			t.Errorf("%s: the same review: %+v, %v", finding, same, err)
		}
		other, id := prepared(t, "live", everything)
		made, err := p.submit(context.Background(), other, id)
		if err != nil || made.Replayed == again || (made.ID != first.ID) != again {
			t.Fatalf("%s: submitted again: %+v, %v", finding, made, err)
		}
		want := map[bool]journal.Result{true: journal.ResultPublished, false: journal.ResultPartial}[again]
		if made.Result() != want || len(p.sent) != map[bool]int{true: 5, false: 1}[again] {
			t.Errorf("%s: %s after %d steps", finding, made.Result(), len(p.sent))
		}
		if !again && (made.Steps[0].Outcome != journal.Unknown || made.Steps[0].Finding != finding) {
			t.Errorf("%s: the step is %+v", finding, made.Steps[0])
		}
	}
}

// Two configurations of one user, and two names for one repository, lead to
// one journal. The review that gets the submission of the other shows its
// own preview, with its own handles.
func TestAnotherReviewOfTheSamePlan(t *testing.T) {
	p := newPlace(t)
	r, id := prepared(t, "live", everything)
	first, err := p.submit(context.Background(), r, id)
	if err != nil {
		t.Fatal(err)
	}
	other := fresh(t, func(c *review.Captured) {
		c.Terms.Mode, c.Terms.Alias, c.Terms.Location, c.Terms.Credential = "live", "elsewhere", "/other/config.json", "env"
	})
	readAll(t, other)
	replace(t, other, everything)
	shown := preview(t, other)
	if shown.PlanID != id {
		t.Fatal("it is another plan")
	}
	p = p.calm()
	made, err := p.submit(context.Background(), other, id)
	if err != nil || !made.Replayed || made.ID != first.ID || made.Alias != "trial" || len(p.tr.events) != 0 || len(p.sent) != 4 {
		t.Fatalf("the replay is %+v, %v after %v", made, err, p.tr.events)
	}
	after := preview(t, other)
	if !after.Submitted || after.PlanID != id || !slices.Equal(after.Steps, shown.Steps) {
		t.Errorf("the review shows %+v", after)
	}
	if _, _, err := other.Submit(context.Background(), "plan_other", p.against(other)); !errors.Is(err, review.ErrOtherPlan) {
		t.Errorf("another plan: %v", err)
	}
	if _, err := other.Replace(everything, anySize); !errors.Is(err, review.ErrSubmitted) {
		t.Errorf("another draft: %v", err)
	}

	// A review that has not read everything keeps what it has not read.
	part := fresh(t, func(c *review.Captured) { c.Terms.Mode = "live" })
	only := draftOf(forge.Keep, "", "only")
	replace(t, part, only)
	id = preview(t, part).PlanID
	if _, err := p.submit(context.Background(), part, id); !errors.Is(err, review.ErrVerdictMoved) {
		t.Errorf("a review from before the approval: %v", err)
	}
	p.state.Verdict = forge.VerdictNone
	if _, err := p.submit(context.Background(), part, id); err != nil {
		t.Fatal(err)
	}
	second := fresh(t, func(c *review.Captured) { c.Terms.Mode = "live" })
	replace(t, second, only)
	preview(t, second)
	if made, err := p.submit(context.Background(), second, id); err != nil || !made.Replayed || !slices.Equal(made.Shown.Coverage.Unread, []string{second.Files[0].ID}) || made.Coverage.UnreadFiles != 1 {
		t.Errorf("the replay for a review with unread files: %+v, %v", made.Shown.Coverage, err)
	}
}

// Nobody else submits for a change while one submission is under way: not
// the same review, not another process and not a simulation. Another change
// goes on.
func TestASubmissionBesideAnother(t *testing.T) {
	p := newPlace(t)
	r, id := prepared(t, "live", everything)
	tried := 0
	p.tr.before = func(_ int, event string) {
		if !strings.HasPrefix(event, "send") {
			return
		}
		tried++
		quiet := &place{world: newWorld(&trace{}), dir: p.dir, disk: traced{tr: &trace{}}}
		for _, mode := range []string{"live", "dry-run"} {
			for _, draft := range []forge.Draft{everything, draftOf(forge.Keep, "", "other")} {
				other, plan := prepared(t, mode, draft)
				if _, err := quiet.submit(context.Background(), other, plan); !errors.Is(err, journal.ErrBusy) {
					t.Errorf("beside the step %d, in %s mode: %v", tried, mode, err)
				}
				if shown := preview(t, other); shown.Submitted {
					t.Error("a review is closed that was not submitted")
				}
			}
		}
		if len(quiet.sent) != 0 || len(quiet.tr.events) != 0 {
			t.Errorf("beside a submission: %v", quiet.tr.events)
		}
	}
	if _, err := p.submit(context.Background(), r, id); err != nil || tried != 4 {
		t.Errorf("the submission: %v, tried %d times", err, tried)
	}
}

// A repository in live mode is refused first of all where nothing can
// publish: the journal is not touched, and nothing is read.
func TestLiveModeWithoutAPublisher(t *testing.T) {
	p := newPlace(t)
	r, id := prepared(t, "live", everything)
	against := p.against(r)
	against.Publisher = nil
	against.Terms = func() (review.Terms, error) { t.Error("the configuration was read"); return review.Terms{}, nil }
	if _, _, err := r.Submit(context.Background(), id, against); !errors.Is(err, review.ErrLive) {
		t.Errorf("Submit = %v", err)
	}
	if h := p.history(t); h != nil || len(p.tr.events) != 0 {
		t.Errorf("the journal has %v after %v", h, p.tr.events)
	}
	// Something that cannot be had publishes nothing either.
	against = p.against(r)
	against.Publisher = func() (review.Publisher, error) { return nil, errStop }
	if _, _, err := r.Submit(context.Background(), id, against); !errors.Is(err, errStop) || len(p.sent) != 0 || len(p.history(t)) != 0 {
		t.Errorf("Submit = %v", err)
	}
}

// A simulation is recorded before anybody hears of it. It closes its own
// review once it was handed over, and stands in the way of no other.
func TestSimulationsAreRecorded(t *testing.T) {
	p := newPlace(t)
	r, id := prepared(t, "dry-run", everything)
	made, record, err := r.Submit(context.Background(), id, p.against(r))
	if err != nil || made.Live() || made.Verification != nil {
		t.Fatalf("Submit = %+v, %v", made, err)
	}
	if h := p.history(t); len(h) != 1 || h[0].ID != made.ID || h[0].Result() != journal.ResultSimulated || preview(t, r).Submitted {
		t.Errorf("before it was handed over: %+v", h)
	}
	// It was not handed over: the review is submitted once more.
	again, record, err := r.Submit(context.Background(), id, p.against(r))
	if err != nil || again.Replayed || again.ID == made.ID {
		t.Errorf("submitted once more: %+v, %v", again, err)
	}
	record()
	if same, _, err := r.Submit(context.Background(), id, p.against(r)); err != nil || !same.Replayed || same.ID != again.ID {
		t.Errorf("after it was handed over: %+v, %v", same, err)
	}
	other, id := prepared(t, "dry-run", everything)
	if third, err := p.submit(context.Background(), other, id); err != nil || third.Replayed {
		t.Errorf("another review: %+v, %v", third, err)
	}
	if h := p.history(t); len(h) != 3 || len(p.sent) != 0 {
		t.Errorf("%d submissions are recorded, and %d steps were sent", len(h), len(p.sent))
	}
	// A simulation that cannot be recorded is none.
	p.disk.fail = func(int, string) fault { return undone }
	last, id := prepared(t, "dry-run", everything)
	if _, err := p.submit(context.Background(), last, id); !errors.Is(err, journal.ErrUnusable) || preview(t, last).Submitted {
		t.Errorf("without a disk: %v", err)
	}
}
