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
	// during runs in the middle of the call with that number, counted from
	// one over both kinds of call.
	during map[int]func()

	calls    []string
	changes  []forge.ChangeRef
	compared []forge.Pin
}

func (s *source) call(name string) int {
	s.calls = append(s.calls, name)
	if f := s.during[len(s.calls)]; f != nil {
		f()
	}
	return len(s.calls)
}

func (s *source) Inspect(_ context.Context, change forge.ChangeRef) (forge.State, error) {
	s.call("inspect")
	s.changes = append(s.changes, change)
	n := len(s.changes) - 1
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
	return c.Pin == (forge.Pin{}) && c.Comparison.Files == nil
}

// The change is inspected, compared and inspected again, and the capture is
// what was read in between.
func TestCapture(t *testing.T) {
	for name, comparison := range map[string]forge.Comparison{"a whole comparison": whole, "a comparison with gaps": holed, "a comparison of no file": {}} {
		t.Run(name, func(t *testing.T) {
			s := &source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: comparison}
			captured, err := review.Capture(context.Background(), s, change)
			if err != nil {
				t.Fatal(err)
			}
			if captured.Pin != pin || len(captured.Comparison.Files) != len(comparison.Files) || captured.Comparison.Complete() != comparison.Complete() {
				t.Errorf("Capture = %+v", captured)
			}
			if !slices.Equal(s.calls, []string{"inspect", "compare", "inspect"}) {
				t.Errorf("the calls were %v", s.calls)
			}
			// The comparison is that of the pin that the first inspection
			// gave, and both inspections are of the change that was named.
			if len(s.compared) != 1 || s.compared[0] != pin || !slices.Equal(s.changes, []forge.ChangeRef{change, change}) {
				t.Errorf("compared %+v after the inspections of %+v", s.compared, s.changes)
			}
		})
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
			captured, err := review.Capture(context.Background(), s, change)
			if r := refusal(t, err); r.Reason != forge.Moved || r.Cause != nil || !nothing(captured) {
				t.Errorf("%s, %s: Capture = %+v, %v", name, kind, captured, err)
			}
			if len(s.calls) != 3 {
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
		"the first inspection":                          {&source{states: []forge.State{{}, {}}, inspectErr: []error{closed}, comparison: whole}, closed, 1},
		"the comparison":                                {&source{states: []forge.State{{Pin: pin}, {Pin: pin}}, compareErr: large}, large, 2},
		"the comparison, with files all the same":       {&source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole, compareErr: large}, large, 2},
		"the second inspection":                         {&source{states: []forge.State{{Pin: pin}, {}}, inspectErr: []error{nil, closed}, comparison: whole}, closed, 3},
		"the second inspection, after gaps":             {&source{states: []forge.State{{Pin: pin}, {}}, inspectErr: []error{nil, gone}, comparison: holed}, gone, 3},
		"the second inspection, of a change that moved": {&source{states: []forge.State{{Pin: pin}, with(func(p *forge.Pin) { p.Source = "3333333333333333333333333333333333333333" })}, inspectErr: []error{nil, closed}, comparison: whole}, closed, 3},
	} {
		captured, err := review.Capture(context.Background(), tc.source, change)
		if err != tc.want || !nothing(captured) || len(tc.source.calls) != tc.calls {
			t.Errorf("%s: Capture = %+v, %v after %v; want %v after %d calls", name, captured, err, tc.source.calls, tc.want, tc.calls)
		}
	}
}

// A caller that gave up gets no capture, even when every step answered.
func TestCaptureOfACallerThatGaveUp(t *testing.T) {
	for during := 1; during <= 3; during++ {
		ctx, cancel := context.WithCancel(context.Background())
		s := &source{states: []forge.State{{Pin: pin}, {Pin: pin}}, comparison: whole, during: map[int]func(){during: cancel}}
		captured, err := review.Capture(ctx, s, change)
		r := refusal(t, err)
		if r.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || !nothing(captured) {
			t.Errorf("given up during call %d: Capture = %+v, %v", during, captured, err)
		}
	}
}
