package review_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// trace is everything that a submission does outside of itself, in its
// order: what it asks of the forge, what it sends, and what it does to its
// journal. A test can step in before and after each of them.
type trace struct {
	events        []string
	before, after func(n int, event string)
}

func (tr *trace) around(event string, work func()) {
	tr.events = append(tr.events, event)
	n := len(tr.events)
	if tr.before != nil {
		tr.before(n, event)
	}
	work()
	if tr.after != nil {
		tr.after(n, event)
	}
}

// from returns the events after the one with the number that begin with one
// of the words.
func (tr *trace) from(n int, words ...string) []string {
	var out []string
	for _, event := range tr.events[min(n, len(tr.events)):] {
		if slices.Contains(words, strings.Fields(event)[0]) {
			out = append(out, event)
		}
	}
	return out
}

// world is a forge with one change. It keeps what is done to it, whatever
// becomes of who did it.
type world struct {
	mu         sync.Mutex
	tr         *trace
	state      forge.State
	comparison forge.Comparison
	discussion forge.ThreadSet
	// sent has every step that arrived, and took those that took effect.
	sent, took []forge.Step
	next       int
	// What a test says in the place of the usual answers. threads runs
	// before each answer with the discussion, and answer decides on a step:
	// whether it takes effect, and what comes back.
	inspectErr, compareErr, threadsErr error
	// late, when a test sets it, changes what the discussion shows, or fails.
	late     func(ctx context.Context, set *forge.ThreadSet) error
	answer   func(n int, usual forge.Receipt) (took bool, receipt forge.Receipt, err error)
	problems []string
	// outside is told of every step that took effect or did not.
	outside func(step forge.Step)
}

func newWorld(tr *trace) *world {
	c := captured()
	return &world{tr: tr, state: forge.State{Pin: c.Pin, Verdict: c.Verdict, Meta: c.Meta}, comparison: c.Comparison, discussion: talk(), next: 100}
}

func (w *world) Inspect(ctx context.Context, on forge.ChangeRef, actor string) (state forge.State, err error) {
	w.tr.around("inspect", func() {
		if on != change || actor != viewer {
			w.problems = append(w.problems, "another change or account was asked for")
		}
		state, err = w.state, w.inspectErr
	})
	return state, err
}

func (w *world) Compare(_ context.Context, asked forge.Pin) (c forge.Comparison, err error) {
	w.tr.around("compare", func() {
		if asked != pin {
			w.problems = append(w.problems, "another pin was compared")
		}
		c, err = w.comparison, w.compareErr
	})
	return c, err
}

func (w *world) Threads(ctx context.Context, on forge.ChangeRef) (set forge.ThreadSet, err error) {
	w.tr.around("threads", func() {
		set = forge.ThreadSet{Gaps: slices.Clone(w.discussion.Gaps)}
		for _, thread := range w.discussion.Threads {
			thread.Comments = slices.Clone(thread.Comments)
			set.Threads = append(set.Threads, thread)
		}
		if err = w.threadsErr; w.late != nil {
			err = w.late(ctx, &set)
		}
	})
	return set, err
}

// takes does to the change what the step asks for.
func (w *world) takes(id string, step forge.Step) {
	w.took = append(w.took, step)
	if step.Kind == forge.StepApprove {
		w.state.Verdict = forge.VerdictApproved
		return
	}
	w.discussion.Threads = append(w.discussion.Threads, forge.Thread{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: id, Author: forge.Account{ID: viewer}, Body: step.Body}}})
}

func (w *world) Send(ctx context.Context, on forge.Pin, step forge.Step) (receipt forge.Receipt, err error) {
	w.tr.around("send "+string(step.Kind), func() {
		until, limited := ctx.Deadline()
		if !limited || time.Until(until) > 30*time.Second || on != pin || step.On != change {
			w.problems = append(w.problems, fmt.Sprintf("the step %+v was sent until %v on %+v", step, until, on))
		}
		w.sent = append(w.sent, step)
		w.next++
		usual := forge.Receipt{Effect: forge.TookEffect}
		if step.Kind != forge.StepApprove {
			usual.ID = strconv.Itoa(w.next)
		}
		took := true
		receipt = usual
		if w.answer != nil {
			took, receipt, err = w.answer(len(w.sent), usual)
		}
		if took {
			w.takes(usual.ID, step)
		}
		if w.outside != nil {
			w.outside(step)
		}
	})
	// Whoever gave up meanwhile does not end what was sent.
	if ctx.Err() != nil {
		w.problems = append(w.problems, "the context of a step that was sent has ended")
	}
	return receipt, err
}

// fault is how an operation of the disk goes wrong.
type fault int

const (
	works  fault = iota
	undone       // it fails, and nothing was done
	partly       // it fails, and a part was done
	wholly       // it fails, and everything was done
)

var errDisk = errors.New("the disk failed")

// traced is a disk whose operations are in a trace, and fail where a test
// says so. It waits until something lasts only where it is told to.
type traced struct {
	tr   *trace
	fail func(n int, event string) fault
	// lasts: a synchronization is made and not only noted.
	lasts bool
}

func (d traced) do(event string, whole, part func()) error {
	var err error
	d.tr.around(event, func() {
		bad := works
		if d.fail != nil {
			bad = d.fail(len(d.tr.events), event)
		}
		if bad != works {
			err = errDisk
		}
		switch bad {
		case works, wholly:
			whole()
		case partly:
			part()
		}
	})
	return err
}

func (d traced) Write(f *os.File, lines []byte) (n int, err error) {
	event := "write"
	for line := range strings.Lines(string(lines)) {
		_, kind, _ := strings.Cut(line, `"kind":"`)
		kind, _, _ = strings.Cut(kind, `"`)
		event += " " + kind
	}
	err = d.do(event, func() { n, _ = f.Write(lines) }, func() { n, _ = f.Write(lines[:len(lines)-7]) })
	return n, err
}

func (d traced) Sync(f *os.File) error {
	var err error
	failed := d.do("sync", func() {
		if d.lasts {
			err = f.Sync()
		}
	}, func() {})
	return errors.Join(failed, err)
}

func (d traced) Truncate(f *os.File, size int64) (err error) {
	if failed := d.do("truncate", func() { err = f.Truncate(size) }, func() {}); failed != nil {
		return failed
	}
	return err
}

// place is one world with one directory of journals.
type place struct {
	*world
	dir  string
	disk traced
}

func newPlace(t *testing.T) *place {
	t.Helper()
	tr := &trace{}
	p := &place{world: newWorld(tr), dir: filepath.Join(t.TempDir(), "journal"), disk: traced{tr: tr}}
	t.Cleanup(func() {
		for _, problem := range p.problems {
			t.Error(problem)
		}
	})
	return p
}

// calm is the same world and the same journals, as another process finds
// them: nothing goes wrong any more.
func (p *place) calm() *place {
	tr := &trace{}
	p.tr, p.inspectErr, p.compareErr, p.threadsErr, p.answer, p.late = tr, nil, nil, nil, nil, nil
	return &place{world: p.world, dir: p.dir, disk: traced{tr: tr}}
}

func (p *place) store() *journal.Store { return storeIn(p.dir, p.disk) }

// against is what a submission works with, in live mode as well.
func (p *place) against(r *review.Review) review.Against {
	return review.Against{
		Terms:     func() (review.Terms, error) { return r.Terms(), nil },
		Source:    func() (review.Source, error) { return p.world, nil },
		Journal:   p.store(),
		Publisher: func() (review.Publisher, error) { return p.world, nil },
	}
}

func (p *place) submit(ctx context.Context, r *review.Review, plan string) (review.Submission, error) {
	made, record, err := r.Submit(ctx, plan, p.against(r))
	if err == nil {
		record()
	}
	return made, err
}

// history reads the journal of the change.
func (p *place) history(t *testing.T) []journal.Submission {
	t.Helper()
	s := storeIn(p.dir, quick{})
	names, _, err := s.Names()
	if err != nil || len(names) > 1 {
		t.Fatalf("the journals are %v, %v", names, err)
	}
	if len(names) == 0 {
		return nil
	}
	h, err := s.Read(names[0])
	if err != nil {
		t.Fatal(err)
	}
	return h.Submissions()
}

// prepared is a review of the change as it was captured at first, in that
// mode, read whole, with a draft and its preview.
func prepared(t *testing.T, mode string, draft forge.Draft) (*review.Review, string) {
	t.Helper()
	r := fresh(t, func(c *review.Captured) { c.Terms.Mode = mode })
	readAll(t, r)
	replace(t, r, draft)
	return r, preview(t, r).PlanID
}

// everything is a draft with every kind of step.
var everything = draftOf(forge.Approve, "the summary", "one", "two")

// times is how often a step is among those.
func times(step forge.Step, among []forge.Step) int {
	n := 0
	for _, one := range among {
		if one == step {
			n++
		}
	}
	return n
}

// honest checks what is said of the steps of a submission against what
// happened: nothing is said to be so that is not, and nothing that happened
// is passed over.
func (w *world) honest(t *testing.T, what string, s journal.Submission) {
	t.Helper()
	for i, step := range s.Steps {
		planned := s.Plan.Steps[i]
		sent, done := times(planned, w.sent), times(planned, w.took) == 1
		ok := map[journal.Outcome]bool{
			journal.Confirmed: sent == 1 && done, journal.Rejected: sent == 1 && !done,
			journal.Unknown: true, journal.NotAttempted: sent == 0 && !done,
		}[step.Outcome]
		if !ok || sent > 1 {
			t.Errorf("%s: step %d is %s, was sent %d times and took effect: %v", what, i+1, step.Outcome, sent, done)
		}
	}
}

// another submits the same plan from another process and a fresh review,
// with nothing in its way. Whatever happened before, no step is sent twice:
// either the earlier submission is what comes back, or nothing was sent and
// the whole plan is published now.
func (p *place) another(t *testing.T, what string, draft forge.Draft) {
	t.Helper()
	before := len(p.sent)
	earlier := p.history(t)
	q := p.calm()
	r, id := prepared(t, "live", draft)
	made, err := q.submit(context.Background(), r, id)
	if err != nil {
		t.Errorf("%s: submitted again: %v", what, err)
		return
	}
	if made.Replayed {
		last := earlier[len(earlier)-1]
		if len(p.sent) != before || made.ID != last.ID || len(q.tr.events) != 0 {
			t.Errorf("%s: the replay of %s sent %d steps and did %v", what, made.ID, len(p.sent)-before, q.tr.events)
		}
		p.honest(t, what+", replayed", made.Submission)
	} else if before != 0 || made.Result() != journal.ResultPublished || made.Verification.Result != journal.VerifiedSame {
		t.Errorf("%s: %d steps had been sent, and the plan was submitted again: %s", what, before, made.Result())
	}
	for _, step := range made.Plan.Steps {
		if times(step, p.sent) > 1 {
			t.Errorf("%s: the step %+v was sent %d times", what, step, times(step, p.sent))
		}
	}
	// Another plan does not get past a step that may have taken effect, and
	// neither does a simulation.
	_, open := made.Unresolved()
	for _, mode := range []string{"live", "dry-run"} {
		// A comment more is another plan. The verdict may be another one by
		// now, so the review is refused for that where nothing else is.
		other, id := prepared(t, mode, draftOf(forge.Keep, "", "three"))
		_, err = q.submit(context.Background(), other, id)
		var unresolved *review.UnresolvedError
		if errors.As(err, &unresolved) != open || open && unresolved.Submission != made.ID {
			t.Errorf("%s: another plan in %s mode: %v", what, mode, err)
		}
	}
}
