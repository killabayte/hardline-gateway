package review_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

var (
	repo   = forge.Repo{Name: "workspace/repo", ID: "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"}
	change = forge.ChangeRef{Repo: repo, Change: "7"}
	viewer = "{11111111-2222-3333-4444-555555555555}"
	pin    = forge.Pin{
		Repo: repo, Change: "7",
		Source: "1111111111111111111111111111111111111111", Destination: "2222222222222222222222222222222222222222",
		SourceBranch: "feature", TargetBranch: "main", Semantics: forge.Topic,
	}
	whole = forge.Comparison{Files: []forge.FileChange{{Status: forge.Modified, OldPath: "a", NewPath: "a", Added: 1, Patch: []byte("patch")}}}
	holed = forge.Comparison{Files: []forge.FileChange{{Status: forge.Modified, OldPath: "a", NewPath: "a", Added: 1, Gaps: []forge.Gap{forge.NoPatch}}}}
)

// source is a scripted adapter. It records what it is asked.
type source struct {
	states     []forge.State // one for each inspection
	inspectErr []error
	comparison forge.Comparison
	compareErr error
	discussion forge.ThreadSet
	threadsErr error
	// during runs in the middle of the call with that number, counted from
	// one over both kinds of call.
	during map[int]func()

	calls     []string
	changes   []forge.ChangeRef // of the inspections and of the discussion
	actors    []string          // of the inspections
	inspected int
	compared  []forge.Pin
}

func (s *source) call(name string) int {
	s.calls = append(s.calls, name)
	if f := s.during[len(s.calls)]; f != nil {
		f()
	}
	return len(s.calls)
}

func (s *source) Inspect(_ context.Context, change forge.ChangeRef, actor string) (forge.State, error) {
	s.call("inspect")
	s.actors = append(s.actors, actor)
	s.changes = append(s.changes, change)
	n := s.inspected
	s.inspected++
	if n < len(s.inspectErr) && s.inspectErr[n] != nil {
		return forge.State{}, s.inspectErr[n]
	}
	return s.states[n], nil
}

func (s *source) Compare(_ context.Context, pin forge.Pin) (forge.Comparison, error) {
	s.call("compare")
	s.compared = append(s.compared, pin)
	return s.comparison, s.compareErr
}

func (s *source) Threads(_ context.Context, change forge.ChangeRef) (forge.ThreadSet, error) {
	s.call("threads")
	s.changes = append(s.changes, change)
	return s.discussion, s.threadsErr
}

func with(change func(*forge.Pin)) forge.State {
	p := pin
	change(&p)
	return forge.State{Pin: p}
}

func refusal(t *testing.T, err error) *forge.Refusal {
	t.Helper()
	var r *forge.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("the error is %#v, want a *forge.Refusal", err)
	}
	return r
}

func nothing(c review.Captured) bool {
	return c.Pin == (forge.Pin{}) && c.Actor == "" && c.Verdict == "" && c.Meta == (forge.Meta{}) && c.Comparison.Files == nil && c.Discussion.Threads == nil && c.Discussion.Gaps == nil
}

// The change is inspected, its difference and its discussion are read, and it
// is inspected again. The capture is what was read in between.
func TestCapture(t *testing.T) {
	talk := forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{{ID: "1", Body: "a comment"}}, Resolution: forge.ThreadUnresolved}}}
	part := forge.ThreadSet{Gaps: []forge.DiscussionGap{forge.MoreComments}}
	for name, comparison := range map[string]forge.Comparison{"a whole comparison": whole, "a comparison with gaps": holed, "a comparison of no file": {}} {
		for kind, discussion := range map[string]forge.ThreadSet{"no discussion": {}, "a discussion": talk, "a part of a discussion": part} {
			t.Run(name+", "+kind, func(t *testing.T) {
				s := &source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: comparison, discussion: discussion}
				captured, err := review.Capture(context.Background(), s, change, viewer)
				if err != nil {
					t.Fatal(err)
				}
				if captured.Pin != pin || len(captured.Comparison.Files) != len(comparison.Files) || captured.Comparison.Complete() != comparison.Complete() {
					t.Errorf("Capture = %+v", captured)
				}
				if len(captured.Discussion.Threads) != len(discussion.Threads) || captured.Discussion.Complete() != discussion.Complete() {
					t.Errorf("the discussion is %+v, want %+v", captured.Discussion, discussion)
				}
				if captured.Actor != viewer || !slices.Equal(s.actors, []string{viewer, viewer}) {
					t.Errorf("captured for %q, inspected for %v", captured.Actor, s.actors)
				}
				if !slices.Equal(s.calls, []string{"inspect", "compare", "threads", "inspect"}) {
					t.Errorf("the calls were %v", s.calls)
				}
				// The comparison is that of the pin that the first
				// inspection gave. The inspections and the discussion are
				// of the change that was named.
				if len(s.compared) != 1 || s.compared[0] != pin || !slices.Equal(s.changes, []forge.ChangeRef{change, change, change}) {
					t.Errorf("compared %+v after the inspections of %+v", s.compared, s.changes)
				}
			})
		}
	}
}

// What the change says of itself is no part of the pin. It may differ
// between the two inspections, and the capture has what the second one said.
func TestCaptureTakesTheWordsOfTheSecondInspection(t *testing.T) {
	first := forge.Meta{Title: "before", Description: "as it was", Author: forge.Account{ID: "{1}", Name: "one"}}
	second := forge.Meta{Title: "after", Description: "as it is", Author: forge.Account{ID: "{2}", Name: "two"}}
	s := &source{states: []forge.State{{Pin: pin, Meta: first, Verdict: forge.VerdictNone}, {Pin: pin, Meta: second, Verdict: forge.VerdictApproved}}, comparison: whole}
	captured, err := review.Capture(context.Background(), s, change, viewer)
	if err != nil || captured.Meta != second || captured.Verdict != forge.VerdictApproved || captured.Pin != pin {
		t.Errorf("Capture = %+v, %v; want the words and the verdict of the second inspection", captured, err)
	}
}

// Whatever of the pin differs at the end, the capture is of a change that
// moved.
func TestCaptureRefusesAChangeThatMoved(t *testing.T) {
	for name, after := range map[string]forge.State{
		"another source":           with(func(p *forge.Pin) { p.Source = "3333333333333333333333333333333333333333" }),
		"another destination":      with(func(p *forge.Pin) { p.Destination = "3333333333333333333333333333333333333333" }),
		"the two sides exchanged":  with(func(p *forge.Pin) { p.Source, p.Destination = p.Destination, p.Source }),
		"another source branch":    with(func(p *forge.Pin) { p.SourceBranch = "feature-2" }),
		"another target branch":    with(func(p *forge.Pin) { p.TargetBranch = "develop" }),
		"another way of comparing": with(func(p *forge.Pin) { p.Semantics = "merge" }),
		"another base":             with(func(p *forge.Pin) { p.Base = "4444444444444444444444444444444444444444" }),
		"another change":           with(func(p *forge.Pin) { p.Change = "8" }),
		"another identity":         with(func(p *forge.Pin) { p.Repo.ID = "{99999999-8888-7777-6666-555555555555}" }),
		"another name":             with(func(p *forge.Pin) { p.Repo.Name = "workspace/other" }),
		"nothing at all":           {},
	} {
		for kind, comparison := range map[string]forge.Comparison{"whole": whole, "with gaps": holed} {
			s := &source{states: []forge.State{{Pin: pin}, after}, comparison: comparison}
			captured, err := review.Capture(context.Background(), s, change, viewer)
			if r := refusal(t, err); r.Reason != forge.Moved || r.Cause != nil || !nothing(captured) {
				t.Errorf("%s, %s: Capture = %+v, %v", name, kind, captured, err)
			}
			if len(s.calls) != 4 {
				t.Errorf("%s, %s: the calls were %v", name, kind, s.calls)
			}
		}
	}
}

// A step that fails ends the capture with the error of that step, and no
// later step is taken.
func TestCaptureKeepsTheReasonOfAFailure(t *testing.T) {
	closed := &forge.Refusal{Reason: forge.NotOpen}
	gone := &forge.Refusal{Reason: forge.Unavailable, Cause: errors.New("not found")}
	large := &forge.Refusal{Reason: forge.TooLarge}
	for name, tc := range map[string]struct {
		source *source
		want   error
		calls  int
	}{
		"the first inspection":                           {&source{states: []forge.State{{}, {}}, inspectErr: []error{closed}, comparison: whole}, closed, 1},
		"the comparison":                                 {&source{states: []forge.State{{Pin: pin}, {Pin: pin}}, compareErr: large}, large, 2},
		"the comparison, with files all the same":        {&source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole, compareErr: large}, large, 2},
		"the discussion":                                 {&source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole, threadsErr: gone}, gone, 3},
		"the discussion, with a part of it all the same": {&source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole, discussion: forge.ThreadSet{Threads: []forge.Thread{{}}}, threadsErr: large}, large, 3},
		"the second inspection":                          {&source{states: []forge.State{{Pin: pin}, {}}, inspectErr: []error{nil, closed}, comparison: whole}, closed, 4},
		"the second inspection, after gaps":              {&source{states: []forge.State{{Pin: pin}, {}}, inspectErr: []error{nil, gone}, comparison: holed}, gone, 4},
		"the second inspection, of a change that moved":  {&source{states: []forge.State{{Pin: pin}, with(func(p *forge.Pin) { p.Source = "3333333333333333333333333333333333333333" })}, inspectErr: []error{nil, closed}, comparison: whole}, closed, 4},
	} {
		captured, err := review.Capture(context.Background(), tc.source, change, viewer)
		if err != tc.want || !nothing(captured) || len(tc.source.calls) != tc.calls {
			t.Errorf("%s: Capture = %+v, %v after %v; want %v after %d calls", name, captured, err, tc.source.calls, tc.want, tc.calls)
		}
	}
}

// A caller that gave up gets no capture, even when every step answered.
func TestCaptureOfACallerThatGaveUp(t *testing.T) {
	for during := 1; during <= 4; during++ {
		ctx, cancel := context.WithCancel(context.Background())
		s := &source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole, during: map[int]func(){during: cancel}}
		captured, err := review.Capture(ctx, s, change, viewer)
		r := refusal(t, err)
		if r.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || !nothing(captured) {
			t.Errorf("given up during call %d: Capture = %+v, %v", during, captured, err)
		}
		// The source answered that call all the same, as a forge may whose
		// answer was under way. Nothing more is asked of it.
		if len(s.calls) != during {
			t.Errorf("given up during call %d: the source was asked %v", during, s.calls)
		}
	}
	// And nothing at all of a caller that gave up before.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	s := &source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole}
	if captured, err := review.Capture(gone, s, change, viewer); refusal(t, err).Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || !nothing(captured) || len(s.calls) != 0 {
		t.Errorf("given up before: Capture = %+v, %v, after %v", captured, err, s.calls)
	}
}
