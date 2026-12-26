package journal

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/privacy"
)

// quick is a disk that does not wait until anything lasts.
type quick struct{ disk }

func (quick) Sync(*os.File) error { return nil }

func storeIn(dir string, d Disk) *Store {
	return NewOn(d, func() (string, error) { return dir, nil }, rand.Reader, time.Now)
}

// header is that of a plan with two comments, a summary and an approval.
func header(mode string, change func(*Header)) Header {
	repo := forge.Repo{Name: "workspace/repo", ID: "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"}
	h := Header{Alias: "trial", Author: "{22222222-3333-4444-5555-666666666666}", Coverage: Coverage{Files: 1, PatchesDelivered: 1, DiscussionCaptured: true, Pages: 1, PagesDelivered: 1, Complete: true}, Plan: Plan{
		Provider: "bitbucket-cloud", Actor: "{11111111-2222-3333-4444-555555555555}", Verdict: forge.VerdictNone, Mode: mode, Grants: []string{"comment", "approve"}, Disclosure: true,
		Pin: forge.Pin{Repo: repo, Change: "7", Source: "aaaa", Destination: "bbbb", SourceBranch: "feature", TargetBranch: "main", Semantics: forge.Topic},
	}}
	on := forge.ChangeRef{Repo: repo, Change: "7"}
	h.Plan.Steps = []forge.Step{
		{Kind: forge.StepComment, On: on, Body: Published("first \"<&>\u2028\n\u0001", true)}, {Kind: forge.StepComment, On: on, Body: Published("second", true)},
		{Kind: forge.StepSummary, On: on, Body: Published("summary", true)}, {Kind: forge.StepApprove, On: on},
	}
	if change != nil {
		change(&h)
	}
	return h
}

func opened(t *testing.T, s *Store, h Header) *Change {
	t.Helper()
	c, err := s.Open(h.Plan.Key())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func confirmed(id string) Step { return Step{Outcome: Confirmed, RemoteID: id} }

var unknown = Step{Outcome: Unknown, Reason: NoAnswer}

// fileOf is the path of the journal of the usual change.
func fileOf(dir string) string { return filepath.Join(dir, header(Live, nil).Plan.Key().file()) }

func contentOf(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(fileOf(dir))
	must(t, err)
	return string(data)
}

// What was recorded is what is read, by the holder at every moment and by
// another process afterwards.
func TestASubmissionIsReadAsItWasRecorded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "above", "journal")
	h := header(Live, nil)
	c := opened(t, storeIn(dir, disk{}), h)
	must(t, c.Begin(h))
	for i, step := range []Step{confirmed("41"), confirmed("42"), confirmed("43"), {Outcome: Confirmed}} {
		if got := c.Submission(); got.Steps[i] != (Step{Outcome: Unknown, Reason: Unrecorded}) || got.Result() != ResultUncertain || !got.Protects() {
			t.Fatalf("after the intent of step %d: %+v", i+1, got)
		}
		must(t, c.Outcome(step))
		if i < 3 {
			must(t, c.Intent())
		}
	}
	if got := c.Submission(); got.Stop != StopInterrupted || !got.Ended.IsZero() || got.Result() != ResultPublished {
		t.Errorf("before the end: %+v", got)
	}
	state := &forge.State{Pin: forge.Pin{Source: "cccc", Destination: "bbbb"}, Verdict: forge.VerdictApproved}
	must(t, c.End(StopCompleted, Seen([]Subject{Revisions}, []Subject{Comparison}, state)))
	kept := c.Submission()
	c.Close()

	read, err := storeIn(dir, disk{}).Read(filepath.Base(fileOf(dir)))
	must(t, err)
	all := read.Submissions()
	if len(all) != 1 || !reflect.DeepEqual(all[0], kept) {
		t.Fatalf("read: %+v\nkept: %+v", all, kept)
	}
	want := h
	want.Plan.Grants = []string{"approve", "comment"}
	if !reflect.DeepEqual(kept.Header, want) || kept.PlanID != h.Plan.ID() || kept.Stop != StopCompleted || kept.Ended.IsZero() || !ValidID(kept.ID) {
		t.Errorf("the submission is %+v", kept)
	}
	v := kept.Verification
	if v.Result != VerifiedChanged || !slices.Equal(v.Differs, []Subject{Revisions}) || !slices.Equal(v.Missing, []Subject{Comparison}) || !slices.Equal(v.Observed, []Observed{{Source: "cccc", Destination: "bbbb", Verdict: forge.VerdictApproved}}) {
		t.Errorf("the verification is %+v", v)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o700, filepath.Dir(dir): 0o700, fileOf(dir): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v", path, info.Mode(), err)
		}
	}
	// What the history hands out is not what it keeps.
	all[0].Steps[0].Outcome, all[0].Plan.Steps[0].Body, all[0].Verification.Differs[0] = Rejected, "x", Author
	if again, _ := read.Submission(kept.ID); !reflect.DeepEqual(again, kept) {
		t.Error("the history changed with what it handed out")
	}
}

// The state of a submission follows from its records alone.
func TestResults(t *testing.T) {
	rejected := Step{Outcome: Rejected}
	unsent := Step{Outcome: NotAttempted, Reason: Cancelled}
	for name, tc := range map[string]struct {
		steps    []Step // the outcomes, one after the other
		intent   bool   // and one more intent
		finding  Finding
		want     Result
		protects bool
		open     int // the step without an established outcome
	}{
		"nothing was recorded after the intent": {nil, false, "", ResultUncertain, true, 1},
		"all confirmed":                         {[]Step{confirmed("1"), confirmed("2"), confirmed("3"), {Outcome: Confirmed}}, false, "", ResultPublished, true, 0},
		"one confirmed":                         {[]Step{confirmed("1")}, false, "", ResultPartial, true, 0},
		"one confirmed and one intent":          {[]Step{confirmed("1")}, true, "", ResultUncertain, true, 2},
		"rejected at once":                      {[]Step{rejected}, false, "", ResultRejected, false, 0},
		"rejected later":                        {[]Step{confirmed("1"), rejected}, false, "", ResultPartial, true, 0},
		"unknown":                               {[]Step{unknown}, false, "", ResultUncertain, true, 1},
		"unknown later":                         {[]Step{confirmed("1"), unknown}, false, "", ResultUncertain, true, 2},
		"cancelled before the first was sent":   {[]Step{unsent}, false, "", ResultNotAttempted, false, 0},
		"cancelled later":                       {[]Step{confirmed("1"), unsent}, false, "", ResultPartial, true, 0},
		"found published":                       {[]Step{unknown}, false, FoundPublished, ResultPartial, true, 0},
		"found not published":                   {[]Step{unknown}, false, FoundNotPublished, ResultNotPublished, false, 0},
		"found not published after a comment":   {[]Step{confirmed("1"), unknown}, false, FoundNotPublished, ResultPartial, true, 0},
		"the last one found published":          {[]Step{confirmed("1"), confirmed("2"), confirmed("3"), unknown}, false, FoundPublished, ResultPublished, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "journal")
			h := header(Live, nil)
			c := opened(t, storeIn(dir, quick{}), h)
			must(t, c.Begin(h))
			for i, step := range tc.steps {
				if i > 0 {
					must(t, c.Intent())
				}
				must(t, c.Outcome(step))
			}
			if tc.intent {
				must(t, c.Intent())
			}
			if tc.finding != "" {
				must(t, c.Reconcile(c.Submission().ID, len(tc.steps), tc.finding))
			}
			c.Close()

			again := opened(t, storeIn(dir, quick{}), h)
			s := again.History().Submissions()[0]
			if s.Result() != tc.want || s.Protects() != tc.protects || s.Stop != StopInterrupted {
				t.Errorf("%s, protects %v, stop %s", s.Result(), s.Protects(), s.Stop)
			}
			if earlier, ok := again.History().Protected(h.Plan.ID()); ok != tc.protects || ok && earlier.ID != s.ID {
				t.Errorf("the plan is protected: %v by %s", ok, earlier.ID)
			}
			earlier, step, ok := again.History().Unresolved()
			if step != tc.open || ok != (tc.open > 0) || ok && earlier.ID != s.ID {
				t.Errorf("not established: step %d of %q (%v)", step, earlier.ID, ok)
			}
			// A finding stays beside the outcome. It is no confirmation.
			if tc.finding != "" {
				if last := s.Steps[len(tc.steps)-1]; last.Outcome != Unknown || last.Finding != tc.finding || last.Found.IsZero() {
					t.Errorf("the step is %+v", last)
				}
			}
			// What stands open lets nothing else begin, not even a
			// simulation. What protects its plan lets others begin.
			err := again.Simulate(header(DryRun, nil))
			if (err == nil) != (tc.open == 0) {
				t.Errorf("a simulation after it: %v", err)
			}
		})
	}
}

// What was protected stays so, whatever is submitted after it, and what
// took no effect may be submitted again.
func TestProtectionOutlastsLaterHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	h := header(Live, nil)
	other := header(Live, func(h *Header) { h.Plan.Steps = h.Plan.Steps[1:2] })
	submit := func(h Header, step Step) string {
		t.Helper()
		c, err := storeIn(dir, quick{}).Open(h.Plan.Key())
		must(t, err)
		defer c.Close()
		must(t, c.Begin(h))
		must(t, c.Outcome(step))
		return c.Submission().ID
	}
	refused, first := submit(h, Step{Outcome: Rejected}), submit(h, confirmed("1"))
	submit(other, Step{Outcome: Rejected})
	second := submit(other, confirmed("2"))
	c := opened(t, storeIn(dir, quick{}), h)
	if s, ok := c.History().Protected(h.Plan.ID()); !ok || s.ID != first || first == refused {
		t.Errorf("the first plan is protected by %q (%v), not %q", s.ID, ok, first)
	}
	if s, ok := c.History().Protected(other.Plan.ID()); !ok || s.ID != second {
		t.Errorf("the second plan is protected by %q (%v)", s.ID, ok)
	}
	if !c.History().Published("1") || !c.History().Published("2") || c.History().Published("3") {
		t.Error("the published comments are others")
	}
	if err := c.Begin(h); !errors.Is(err, ErrUnusable) {
		t.Errorf("a protected plan begins again: %v", err)
	}
	c.Close()
	if n := strings.Count(contentOf(t, dir), `"kind":"submission"`); n != 4 {
		t.Errorf("the journal has %d submissions", n)
	}
}

// usualLines are the lines of a complete submission, and the header that it
// has.
func usualLines(t *testing.T, mode string) []string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "journal")
	h := header(mode, nil)
	c := opened(t, storeIn(dir, quick{}), h)
	if mode == DryRun {
		must(t, c.Simulate(h))
	} else {
		must(t, c.Begin(h))
		must(t, c.Outcome(confirmed("41")))
		must(t, c.Intent())
		must(t, c.Outcome(unknown))
		must(t, c.End(StopUncertain, Seen(nil, []Subject{Outcomes}, nil)))
		must(t, c.Reconcile(c.Submission().ID, 2, FoundPublished))
	}
	return strings.SplitAfter(strings.TrimSuffix(contentOf(t, dir), "\n"), "\n")
}

// A journal that says anything that Hardline does not write is not relied
// on: it can neither be read nor be added to, and it stays as it is.
func TestADamagedJournal(t *testing.T) {
	live, dry := usualLines(t, Live), usualLines(t, DryRun)
	for i := range live {
		live[i] = strings.TrimSuffix(live[i], "\n")
	}
	for i := range dry {
		dry[i] = strings.TrimSuffix(dry[i], "\n")
	}
	swap := func(lines []string, at int, old, new string) []string {
		t.Helper()
		lines = slices.Clone(lines)
		if !strings.Contains(lines[at], old) {
			t.Fatalf("line %d has no %s: %s", at+1, old, lines[at])
		}
		lines[at] = strings.Replace(lines[at], old, new, 1)
		return lines
	}
	// again numbers the lines anew, so that nothing but their order is
	// wrong.
	again := func(lines ...string) []string {
		var out []string
		for i, line := range lines {
			head, rest, _ := strings.Cut(line, `"seq":`)
			_, rest, _ = strings.Cut(rest, ",")
			out = append(out, head+`"seq":`+strconv.Itoa(i+1)+","+rest)
		}
		return out
	}
	id := live[0][strings.Index(live[0], idKind):][:len(idKind)+32]
	second := func(line string) string { return strings.Replace(line, id, idKind+strings.Repeat("0", 32), 1) }
	for name, tc := range map[string]struct{ lines []string }{
		"no JSON":                {[]string{"x"}},
		"an empty line":          {append([]string{""}, live...)},
		"a line in the middle":   {slices.Insert(slices.Clone(live), 2, "{}")},
		"a line that is gone":    {slices.Delete(slices.Clone(live), 1, 2)},
		"a line twice":           {slices.Insert(slices.Clone(live), 1, live[1])},
		"two lines swapped":      {[]string{live[0], live[2], live[1]}},
		"another version":        {swap(live, 1, `"version":1`, `"version":2`)},
		"an unknown member":      {swap(live, 1, `"step":1`, `"step":1,"more":1`)},
		"a member twice":         {swap(live, 1, `"step":1`, `"step":1,"step":1`)},
		"a member in capitals":   {swap(live, 1, `"step":1`, `"Step":1`)},
		"a member that is null":  {swap(live, 1, `"step":1`, `"step":null`)},
		"a member that is zero":  {swap(live, 1, `"step":1`, `"step":0`)},
		"a member that is empty": {swap(live, 1, `"step":1`, `"step":1,"reason":""`)},
		"a member of another":    {swap(live, 1, `"step":1`, `"step":1,"outcome":"unknown"`)},
		"a member too few":       {swap(live, 0, `"disclosure":true,`, ``)},
		"a list that is null":    {swap(live, 0, `"allowed":["approve","comment"]`, `"allowed":null`)},
		"an unknown kind":        {swap(live, 1, `"kind":"intent"`, `"kind":"sent"`)},
		"another form of time":   {swap(live, 1, `Z"`, `+00:00"`)},
		"no time":                {swap(live, 1, `"at":"2`, `"at":"x`)},
		"text that is none":      {swap(live, 0, "second", "\xff")},

		"no identifier":            {swap(live, 0, id, "submission_1")},
		"another submission":       {swap(live, 1, id, idKind+strings.Repeat("0", 32))},
		"a submission twice":       {again(live[0], live[0])},
		"another text":             {swap(live, 0, "second", "third")},
		"another plan":             {swap(live, 0, `"plan_id":"plan_`, `"plan_id":"plan_0`)},
		"another actor":            {swap(live, 0, `"actor_id":"{11111111-`, `"actor_id":"{11111112-`)},
		"a mode that is none":      {swap(live, 0, `"mode":"live"`, `"mode":"dry"`)},
		"grants in another order":  {swap(live, 0, `["approve","comment"]`, `["comment","approve"]`)},
		"no author":                {swap(live, 0, `"author_id":"{22222222-3333-4444-5555-666666666666}"`, `"author_id":""`)},
		"an impossible coverage":   {swap(live, 0, `"unread_files":0`, `"unread_files":1`)},
		"a coverage below zero":    {swap(live, 0, `"unread_files":0`, `"unread_files":-1`)},
		"a coverage without pages": {swap(live, 0, `"discussion_pages_delivered":1`, `"discussion_pages_delivered":0`)},

		"an intent of a simulation":          {again(dry[0], second(live[1]))},
		"an outcome without an intent":       {again(live[0], live[2])},
		"two intents":                        {again(live[0], live[1], live[3])},
		"an intent of a later step":          {again(live[0], live[3])},
		"an intent of the same step":         {again(live[0], live[1], live[2], live[1])},
		"an intent after an unknown outcome": {again(append(slices.Clone(live[:5]), swap(live, 3, `"step":2`, `"step":3`)[3])...)},
		"an outcome of another step":         {swap(live, 2, `"step":1`, `"step":2`)},
		"an outcome that is none":            {swap(live, 2, `"outcome":"confirmed"`, `"outcome":"done"`)},
		"a simulated step":                   {swap(live, 2, `"outcome":"confirmed","remote_id":"41"`, `"outcome":"simulated"`)},
		"a comment without its identity":     {swap(live, 2, `,"remote_id":"41"`, ``)},
		"a refused comment with an identity": {swap(live, 2, `"confirmed"`, `"rejected"`)},
		"an identity with a space":           {swap(live, 2, `"remote_id":"41"`, `"remote_id":"4 1"`)},
		"an identity twice":                  {append(slices.Clone(live[:4]), swap(live, 4, `"outcome":"unknown","reason":"no_answer"`, `"outcome":"confirmed","remote_id":"41"`)[4])},
		"an unknown outcome without reason":  {swap(live, 4, `,"reason":"no_answer"`, ``)},
		"a reason that is never written":     {swap(live, 4, `"reason":"no_answer"`, `"reason":"unrecorded"`)},
		"an end during a step":               {again(live[0], live[1], live[5])},
		"an end before a step":               {again(live[0], live[5])},
		"an end that does not fit":           {swap(live, 5, `"stop":"uncertain"`, `"stop":"completed"`)},
		"an end that is never written":       {swap(live, 5, `"stop":"uncertain"`, `"stop":"interrupted"`)},
		"an end that is a simulation":        {swap(live, 5, `"stop":"uncertain"`, `"stop":"simulated"`)},
		"a verification that is too good":    {swap(live, 5, `"result":"unverified"`, `"result":"verified"`)},
		"a verification that forgets":        {swap(live, 5, `"result":"unverified","differs":[],"missing":["outcomes"]`, `"result":"verified","differs":[],"missing":[]`)},
		"a verification of something else":   {swap(live, 5, `"outcomes"`, `"weather"`)},
		"an observation of nothing":          {swap(live, 5, `"missing":["outcomes"]`, `"missing":["outcomes"],"observed":[{"source":"a"}]`)},
		"no verification":                    {swap(live, 5, `,"verification":{"result":"unverified","differs":[],"missing":["outcomes"]}`, ``)},
		"two ends":                           {again(live[0], live[1], live[2], live[3], live[4], live[5], live[5])},
		"a step after the end":               {again(live[0], live[1], live[2], swap(live, 5, `"stop":"uncertain","verification":{"result":"unverified","differs":[],"missing":["outcomes"]}`, `"stop":"moved","verification":{"result":"changed","differs":["revisions"],"missing":["comparison"]}`)[5], live[3])},
		"an end of a simulation that stops":  {swap(dry, 1, `"stop":"simulated"`, `"stop":"completed"`)},

		"a finding on a confirmed step":      {swap(live, 6, `"step":2`, `"step":1`)},
		"a finding on no step":               {swap(live, 6, `"step":2`, `"step":9`)},
		"a finding that is none":             {swap(live, 6, `"finding":"published"`, `"finding":"maybe"`)},
		"two findings":                       {again(append(slices.Clone(live), live[6])...)},
		"an outcome after a finding":         {again(live[0], live[1], live[2], live[3], live[6], live[4])},
		"an end after a finding":             {again(live[0], live[1], live[2], live[3], live[6], live[5])},
		"a submission before the finding":    {again(append(slices.Clone(live[:6]), dry[0])...)},
		"a plan again that took effect":      {again(append(slices.Clone(live), second(live[0]))...)},
		"an intent of the submission before": {again(append(slices.Clone(live[:3]), dry[0], live[3])...)},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "journal")
			must(t, os.Mkdir(dir, 0o700))
			content := strings.Join(tc.lines, "\n") + "\n"
			must(t, os.WriteFile(fileOf(dir), []byte(content), 0o600))
			s := storeIn(dir, quick{})
			if c, err := s.Open(header(Live, nil).Plan.Key()); !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), ": line ") {
				t.Errorf("Open = %v, %v", c, err)
			}
			if h, err := s.Read(filepath.Base(fileOf(dir))); !errors.Is(err, ErrDamaged) || h != nil {
				t.Errorf("Read = %v, %v", h, err)
			}
			if contentOf(t, dir) != content {
				t.Error("the file was changed")
			}
		})
	}

	// The lines themselves are good, also with the members in another order
	// and with space between them.
	spaced := swap(live, 1, `"version":1,`, ``)
	spaced[1] = strings.Replace(spaced[1], `"step":1`, ` "step" : 1 , "version":1`, 1)
	for name, lines := range map[string][]string{"live": live, "a simulation": dry, "spaced": spaced, "one after the other": again(append(slices.Clone(live), dry...)...)} {
		dir := filepath.Join(t.TempDir(), "journal")
		must(t, os.Mkdir(dir, 0o700))
		must(t, os.WriteFile(fileOf(dir), []byte(strings.Join(lines, "\n")+"\n"), 0o600))
		if _, err := storeIn(dir, quick{}).Read(filepath.Base(fileOf(dir))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A plan that this release can never have admitted is in no journal, also
// where its identifier is the right one.
func TestAPlanThatCannotHaveBeenAdmitted(t *testing.T) {
	const most = int(^uint(0) >> 1)
	texts := func(steps ...string) func(*Header) {
		return func(h *Header) {
			on := h.Plan.Steps[0].On
			h.Plan.Steps = nil
			for _, text := range steps {
				h.Plan.Steps = append(h.Plan.Steps, forge.Step{Kind: forge.StepComment, On: on, Body: text})
			}
		}
	}
	on := func(h *Header, repo forge.Repo) {
		h.Plan.Pin.Repo = repo
		for i := range h.Plan.Steps {
			h.Plan.Steps[i].On.Repo = repo
		}
	}
	// So many files, and none with a patch.
	silent := func(files int) func(*Header) {
		return func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: files, FilesWithGaps: files, DiscussionCaptured: true, Pages: 1}
		}
	}
	x := Published("x", true)
	eleven := slices.Repeat([]string{x}, 11)
	for name, tc := range map[string]struct {
		change func(*Header)
		good   bool
	}{
		"the usual one":                    {func(*Header) {}, true},
		"an own change":                    {func(h *Header) { h.Author = h.Plan.Actor }, false},
		"an approval of what was not read": {func(h *Header) { h.Coverage.Complete, h.Coverage.PagesDelivered = false, 0 }, false},
		"a coverage that denies itself":    {func(h *Header) { h.Plan.Steps = h.Plan.Steps[:1]; h.Coverage.Complete = false }, false},
		"a coverage that overflows": {func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: 1, PatchesDelivered: 1, UnreadFiles: most, Pages: 1}
		}, false},
		"more delivered than there is": {func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: 1, PatchesDelivered: 2, Pages: 1}
		}, false},
		"a discussion without a page": {func(h *Header) { h.Coverage.Pages, h.Coverage.PagesDelivered = 0, 0 }, false},
		"a comment with little coverage": {func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: 1, UnreadFiles: 1, Pages: 1}
		}, true},
		"an approval without a summary":     {func(h *Header) { h.Plan.Steps = slices.Delete(h.Plan.Steps, 2, 3) }, false},
		"an approval of what is approved":   {func(h *Header) { h.Plan.Verdict = forge.VerdictApproved }, false},
		"an approval in place of a request": {func(h *Header) { h.Plan.Verdict = forge.VerdictChangesRequested }, false},
		"a comment on what is approved":     {func(h *Header) { h.Plan.Verdict, h.Plan.Steps = forge.VerdictApproved, h.Plan.Steps[:3] }, true},
		"an approval that was not granted":  {func(h *Header) { h.Plan.Grants = []string{"comment"} }, false},
		"a comment that was not granted":    {func(h *Header) { h.Plan.Grants, h.Plan.Steps = []string{"approve"}, h.Plan.Steps[:1] }, false},
		"ten comments":                      {texts(eleven[:10]...), true},
		"eleven comments":                   {texts(eleven...), false},
		"a text without the footer":         {texts("x"), false},
		"the footer alone":                  {texts(Published("", true)), false},
		"a text that shows nothing":         {texts(Published(" \n", true)), false},
		"a text with a NUL":                 {texts(Published("x\x00", true)), false},
		"the longest text":                  {texts(Published(strings.Repeat("x", MaxText), true)), true},
		"a text that is longer":             {texts(Published(strings.Repeat("x", MaxText+1), true)), false},
		"a plain text without disclosure":   {func(h *Header) { texts("x")(h); h.Plan.Disclosure = false }, true},
		"a grant that nobody can give":      {func(h *Header) { h.Plan.Grants = []string{"approve", "comment", "merge"} }, false},
		"every grant that there is": {func(h *Header) {
			h.Plan.Grants = []string{"approve", "comment", "decline", "request_changes", "withdraw_approval", "withdraw_request_changes"}
		}, true},
		"as many files as can be opened":   {func(h *Header) { h.Coverage.Files, h.Coverage.PatchesDelivered = 166, 166 }, true},
		"one file more than can be opened": {func(h *Header) { h.Coverage.Files, h.Coverage.PatchesDelivered = 167, 167 }, false},
		"200 files that were read":         {func(h *Header) { h.Coverage.Files, h.Coverage.PatchesDelivered = 200, 200 }, false},
		"many files without a patch":       {silent(198), true},
		"one more of them":                 {silent(199), false},
		"a file without a page and a gap": {func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: 3, FilesWithGaps: 1, PatchesDelivered: 1, DiscussionCaptured: true, Pages: 1}
		}, false},
		"files that say why": {func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: 3, FilesWithGaps: 2, PatchesDelivered: 1, DiscussionCaptured: true, Pages: 1}
		}, true},
		"gaps beside 157 patches": {func(h *Header) {
			h.Plan.Steps = h.Plan.Steps[:1]
			h.Coverage = Coverage{Files: 157, FilesWithGaps: 157, PatchesDelivered: 157, DiscussionCaptured: true, Pages: 1, PagesDelivered: 1}
		}, false},
		"as many files as a number holds": {silent(most), false},
		"100 files":                       {func(h *Header) { h.Coverage.Files, h.Coverage.PatchesDelivered = 100, 100 }, true},
		"100 files on a long branch": {func(h *Header) {
			h.Coverage.Files, h.Coverage.PatchesDelivered = 100, 100
			h.Plan.Pin.SourceBranch = strings.Repeat("b", 16000)
		}, false},
		"as long a discussion as can be": {func(h *Header) { h.Coverage.Pages, h.Coverage.PagesDelivered = 1000, 1000 }, true},
		"one page more":                  {func(h *Header) { h.Coverage.Pages, h.Coverage.PagesDelivered = 1001, 1001 }, false},
		"two million pages":              {func(h *Header) { h.Coverage.Pages, h.Coverage.PagesDelivered = 2_000_000, 2_000_000 }, false},
		"one file more":                  {func(h *Header) { h.Coverage.Files, h.Coverage.PatchesDelivered = 201, 201 }, false},
		"ten of the longest texts": {func(h *Header) {
			texts(slices.Repeat([]string{strings.Repeat("x", MaxText)}, 10)...)(h)
			h.Plan.Disclosure = false
		}, false},
		"five of the longest texts": {func(h *Header) {
			texts(slices.Repeat([]string{strings.Repeat("x", MaxText)}, 5)...)(h)
			h.Plan.Disclosure = false
		}, true},
		"five of them on a long branch": {func(h *Header) {
			texts(slices.Repeat([]string{strings.Repeat("x", MaxText)}, 5)...)(h)
			h.Plan.Disclosure = false
			h.Plan.Pin.SourceBranch = strings.Repeat("b", 20000)
		}, false},
		"another provider":                    {func(h *Header) { h.Plan.Provider = "github" }, false},
		"an alias that is none":               {func(h *Header) { h.Alias = "The Trial" }, false},
		"a repository without a workspace":    {func(h *Header) { on(h, forge.Repo{Name: "repo", ID: h.Plan.Pin.Repo.ID}) }, false},
		"a repository without an identity":    {func(h *Header) { on(h, forge.Repo{Name: "workspace/repo"}) }, false},
		"an identity in upper case":           {func(h *Header) { on(h, forge.Repo{Name: "workspace/repo", ID: strings.ToUpper(h.Plan.Pin.Repo.ID)}) }, false},
		"an account in upper case":            {func(h *Header) { h.Plan.Actor = "{AAAAAAAA-2222-3333-4444-555555555555}" }, false},
		"an account that is not bound":        {func(h *Header) { h.Plan.Actor = "" }, false},
		"another comparison":                  {func(h *Header) { h.Plan.Pin.Semantics = "direct" }, false},
		"a text that is long and undisclosed": {func(h *Header) { texts(Published(strings.Repeat("x", MaxText), true))(h); h.Plan.Disclosure = false }, false},
	} {
		for _, mode := range []string{Live, DryRun} {
			h := header(mode, tc.change)
			dir := filepath.Join(t.TempDir(), "journal")
			must(t, os.Mkdir(dir, 0o700))
			// The line as it would be, with the right identifier.
			line, err := encode(record{Version: version, Seq: 1, At: moment, Submission: idKind + strings.Repeat("0", 32), Kind: kindSubmission, Header: written(h)})
			must(t, err)
			must(t, os.WriteFile(filepath.Join(dir, h.Plan.Key().file()), line, 0o600))
			if _, err := storeIn(dir, quick{}).Read(h.Plan.Key().file()); (err == nil) != tc.good || err != nil && !errors.Is(err, ErrDamaged) {
				t.Errorf("%s, %s: %v", name, mode, err)
			}
		}
	}
}

// An end is read only where the steps before it, the reason to stop and the
// verification can go together.
func TestAnEndFitsItsSubmission(t *testing.T) {
	type list = []Subject
	state := func(source string, verdict forge.Verdict) *forge.State {
		return &forge.State{Pin: forge.Pin{Source: source, Destination: "bbbb"}, Verdict: verdict}
	}
	blind := list{State, Revisions, Author, Verdict, Comparison}
	two := func(h *Header) { h.Plan.Steps = h.Plan.Steps[:2] }
	everyStep := []Step{confirmed("1"), confirmed("2"), confirmed("3"), {Outcome: Confirmed}}
	for name, tc := range map[string]struct {
		change func(*Header)
		steps  []Step
		stop   Stop
		v      Verification
		good   bool
	}{
		"another author, and nothing differs":         {two, []Step{confirmed("1")}, StopAuthor, Seen(nil, nil), false},
		"another author":                              {two, []Step{confirmed("1")}, StopAuthor, Seen(list{Author}, nil), true},
		"another verdict, and the author differs":     {two, []Step{confirmed("1")}, StopVerdict, Seen(list{Author}, nil), false},
		"another verdict":                             {two, []Step{confirmed("1")}, StopVerdict, Seen(list{Verdict}, nil, state("aaaa", forge.VerdictApproved)), true},
		"another verdict, seen with other revisions":  {two, []Step{confirmed("1")}, StopVerdict, Seen(list{Verdict}, nil, state("cccc", forge.VerdictApproved)), false},
		"it moved, and nothing differs":               {two, []Step{confirmed("1")}, StopMoved, Seen(nil, list{Comparison}), false},
		"it moved, and came back otherwise":           {two, []Step{confirmed("1")}, StopMoved, Seen(list{Revisions, Verdict}, nil, state("cccc", forge.VerdictNone), state("aaaa", forge.VerdictApproved)), true},
		"it was closed, and is open":                  {two, []Step{confirmed("1")}, StopClosed, Seen(nil, nil), false},
		"it was closed":                               {two, []Step{confirmed("1")}, StopClosed, Seen(list{State}, blind), true},
		"a discussion before a comment":               {nil, []Step{confirmed("1")}, StopDiscussion, Seen(list{Discussion}, nil), false},
		"a discussion before the approval":            {nil, []Step{confirmed("1"), confirmed("2"), confirmed("3")}, StopDiscussion, Seen(list{Discussion}, nil), true},
		"an own comment before the approval":          {nil, []Step{confirmed("1"), confirmed("2"), confirmed("3")}, StopDiscussion, Seen(list{Comments}, nil), true},
		"a discussion that is the same":               {nil, []Step{confirmed("1"), confirmed("2"), confirmed("3")}, StopDiscussion, Seen(nil, nil), false},
		"a discussion that nobody asks for":           {two, []Step{confirmed("1"), confirmed("2")}, StopCompleted, Seen(list{Discussion}, nil), false},
		"comments where none was confirmed":           {two, []Step{{Outcome: Rejected}}, StopRejected, Seen(list{Comments}, nil), false},
		"it could not be read":                        {two, []Step{confirmed("1")}, StopUnreadable, Seen(nil, blind), true},
		"it could not be read, and is there again":    {two, []Step{confirmed("1")}, StopUnreadable, Seen(nil, nil), true},
		"one part of one look is missing":             {two, []Step{confirmed("1")}, StopUnreadable, Seen(nil, list{Author, Comparison}), false},
		"it was not seen, and it was compared":        {two, []Step{confirmed("1")}, StopUnreadable, Seen(nil, blind[:4]), false},
		"approved, and seen without a verdict":        {nil, everyStep, StopCompleted, Seen(list{Revisions}, list{Comparison}, state("cccc", forge.VerdictNone)), false},
		"approved, and seen approved":                 {nil, everyStep, StopCompleted, Seen(list{Revisions}, list{Comparison}, state("cccc", forge.VerdictApproved)), true},
		"approved, and other revisions compared":      {nil, everyStep, StopCompleted, Seen(list{Revisions}, nil, state("cccc", forge.VerdictApproved)), false},
		"approved, and seen twice":                    {nil, everyStep, StopCompleted, Seen(list{Revisions}, list{Comparison}, state("cccc", forge.VerdictApproved), state("dddd", forge.VerdictApproved)), false},
		"it moved, and other revisions stay":          {two, []Step{confirmed("1")}, StopMoved, Seen(list{Revisions}, nil, state("cccc", forge.VerdictNone)), true},
		"it moved, and moved on":                      {two, []Step{confirmed("1")}, StopMoved, Seen(list{Revisions}, list{Comparison}, state("cccc", forge.VerdictNone), state("dddd", forge.VerdictNone)), true},
		"it moved on, and the last was compared":      {two, []Step{confirmed("1")}, StopMoved, Seen(list{Revisions}, nil, state("cccc", forge.VerdictNone), state("dddd", forge.VerdictNone)), false},
		"it moved, and no state is told":              {two, []Step{confirmed("1")}, StopMoved, Seen(list{Revisions}, nil), true},
		"the verdict moved, and no state is told":     {two, []Step{confirmed("1")}, StopVerdict, Seen(list{Verdict}, nil), false},
		"it is not known whether it is approved":      {nil, append(slices.Clone(everyStep[:3]), unknown), StopUncertain, Seen(nil, list{Outcomes}), true},
		"it is not known, and changes are asked for":  {nil, append(slices.Clone(everyStep[:3]), unknown), StopUncertain, Seen(list{Verdict}, list{Outcomes}, state("aaaa", forge.VerdictChangesRequested)), true},
		"it is not known, and the approval is wrong":  {nil, append(slices.Clone(everyStep[:3]), unknown), StopUncertain, Seen(list{Verdict}, list{Outcomes}, state("aaaa", forge.VerdictApproved)), false},
		"a comment is missing in a whole discussion":  {nil, everyStep, StopCompleted, Seen(nil, list{Comments}), false},
		"a comment is missing in a part of it":        {nil, everyStep, StopCompleted, Seen(nil, list{Comments, Discussion}), true},
		"given up, and verified":                      {two, []Step{confirmed("1")}, StopCancelled, Seen(nil, nil), false},
		"given up, and something differs":             {two, []Step{confirmed("1")}, StopCancelled, Seen(list{Revisions}, append(list{Comments}, blind...)), false},
		"given up":                                    {two, []Step{confirmed("1")}, StopCancelled, Seen(nil, append(list{Comments}, blind...)), true},
		"given up before the step, and verified":      {two, []Step{{Outcome: NotAttempted, Reason: Cancelled}}, StopCancelled, Seen(nil, nil), false},
		"given up before the step":                    {two, []Step{{Outcome: NotAttempted, Reason: Cancelled}}, StopCancelled, Seen(nil, blind), true},
		"given up before the step, with a discussion": {nil, []Step{{Outcome: NotAttempted, Reason: Cancelled}}, StopCancelled, Seen(nil, append(list{Discussion}, blind...)), true},
	} {
		h := header(Live, tc.change)
		dir := filepath.Join(t.TempDir(), "journal")
		c := opened(t, storeIn(dir, quick{}), h)
		must(t, c.Begin(h))
		for i, step := range tc.steps {
			if i > 0 {
				must(t, c.Intent())
			}
			must(t, c.Outcome(step))
		}
		if err := c.End(tc.stop, tc.v); (err == nil) != tc.good {
			t.Errorf("%s: recorded: %v", name, err)
		}
		c.Close()
		// The same as a line that somebody else wrote.
		if !tc.good {
			line, err := encode(record{Version: version, Seq: strings.Count(contentOf(t, dir), "\n") + 1, At: moment, Submission: strings.Split(contentOf(t, dir), `"`)[strings.Count(contentOf(t, dir)[:strings.Index(contentOf(t, dir), idKind)], `"`)], Kind: kindEnd, Stop: tc.stop, Verification: &tc.v})
			must(t, err)
			must(t, os.WriteFile(fileOf(dir), []byte(contentOf(t, dir)+string(line)), 0o600))
		}
		if _, err := storeIn(dir, quick{}).Read(filepath.Base(fileOf(dir))); (err == nil) != tc.good {
			t.Errorf("%s: read: %v", name, err)
		}
	}
}

// What is written in one piece has one time.
func TestRecordsOfOnePieceHaveOneTime(t *testing.T) {
	for _, mode := range []string{Live, DryRun} {
		lines := usualLines(t, mode)
		at := lines[1][strings.Index(lines[1], `"at":"`)+6:][:len(moment)]
		lines[1] = strings.Replace(lines[1], at, "2001-01-01T00:00:00.000Z", 1)
		dir := filepath.Join(t.TempDir(), "journal")
		must(t, os.Mkdir(dir, 0o700))
		for n, good := range map[int]bool{1: true, 2: false} {
			must(t, os.WriteFile(fileOf(dir), []byte(strings.TrimSuffix(strings.Join(lines[:n], ""), "\n")+"\n"), 0o600))
			if h, err := storeIn(dir, quick{}).Read(filepath.Base(fileOf(dir))); (err == nil) != good || good && h.Submissions()[0].Result() != ResultNotAttempted {
				t.Errorf("%s, %d lines: %v", mode, n, err)
			}
		}
	}
}

// The journal of one change is not taken for that of another.
func TestAJournalBelongsToItsChange(t *testing.T) {
	keys := map[string]bool{}
	for name, change := range map[string]func(*Header){
		"the same":           nil,
		"another provider":   func(h *Header) { h.Plan.Provider = "other" },
		"another account":    func(h *Header) { h.Plan.Actor = "{3333}" },
		"another repository": func(h *Header) { h.Plan.Pin.Repo.ID = "{bbbb}" },
		"another change":     func(h *Header) { h.Plan.Pin.Change = "8" },
	} {
		h := header(Live, change)
		keys[h.Plan.Key().file()] = true
		dir := filepath.Join(t.TempDir(), "journal")
		must(t, os.Mkdir(dir, 0o700))
		must(t, os.WriteFile(filepath.Join(dir, h.Plan.Key().file()), []byte(strings.Join(usualLines(t, Live), "")+"\n"), 0o600))
		_, err := storeIn(dir, quick{}).Open(h.Plan.Key())
		if same := name == "the same"; same != (err == nil) || !same && !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The name that the owner gives a repository, and the one that the
	// provider gives it, make no other journal.
	h := header(Live, func(h *Header) { h.Alias, h.Plan.Pin.Repo.Name = "x", "workspace/renamed" })
	if len(keys) != 5 || !keys[h.Plan.Key().file()] {
		t.Errorf("%d journals", len(keys))
	}
}

// What a process did not write to its end is no record. It is taken away
// before the next one, and only then.
func TestATornLine(t *testing.T) {
	whole := strings.Join(usualLines(t, Live), "") + "\n"
	for _, rest := range []string{`{"version":1,"seq":8`, "\x00\x00\x00", " "} {
		dir := filepath.Join(t.TempDir(), "journal")
		must(t, os.Mkdir(dir, 0o700))
		must(t, os.WriteFile(fileOf(dir), []byte(whole+rest), 0o600))
		s := storeIn(dir, quick{})
		if h, err := s.Read(filepath.Base(fileOf(dir))); err != nil || len(h.Submissions()) != 1 {
			t.Fatalf("Read = %v, %v", h, err)
		}
		c := opened(t, s, header(DryRun, nil))
		if contentOf(t, dir) != whole+rest {
			t.Error("the file was changed by reading it")
		}
		must(t, c.Simulate(header(DryRun, nil)))
		c.Close()
		if got := contentOf(t, dir); !strings.HasPrefix(got, whole+`{"version":1,"seq":8,`) || strings.Count(got, "\n") != 9 {
			t.Errorf("after the next submission: %q", got[len(whole):])
		}
		if h, err := s.Read(filepath.Base(fileOf(dir))); err != nil || len(h.Submissions()) != 2 {
			t.Errorf("Read = %v, %v", h, err)
		}
	}
}

// noted is a disk that keeps what was done to which file, and does the
// operation with the number short of its end.
type noted struct {
	done  *[]string
	short int
}

func (n noted) note(what string, f *os.File) bool {
	*n.done = append(*n.done, what+" "+f.Name())
	return len(*n.done) == n.short
}

func (n noted) Write(f *os.File, lines []byte) (int, error) {
	if n.note("write", f) {
		return f.Write(lines[:len(lines)-3])
	}
	return f.Write(lines)
}
func (n noted) Sync(f *os.File) error { n.note("sync", f); return nil }
func (n noted) Truncate(f *os.File, size int64) error {
	n.note("truncate", f)
	return f.Truncate(size)
}

// Before the first record a process makes everything last that it goes by:
// the journal as it found it, the name of it and the names of the
// directories above. Whoever made them may have ended before it could.
func TestWhatIsMadeToLast(t *testing.T) {
	above := t.TempDir()
	dir := filepath.Join(above, "hardline", "journal")
	h := header(DryRun, nil)
	var done []string
	s := storeIn(dir, noted{done: &done})
	file := "sync " + fileOf(dir)
	written := []string{"write " + fileOf(dir), file}
	names := []string{file, "sync " + filepath.Join(dir, "."), "sync " + filepath.Dir(dir), "sync " + above}
	clean := func(from []string) (out []string) {
		for _, one := range from {
			what, path, _ := strings.Cut(one, " ")
			out = append(out, what+" "+filepath.Clean(path))
		}
		return out
	}
	simulate := func(s *Store) []string {
		t.Helper()
		done = nil
		c := opened(t, s, h)
		must(t, c.Simulate(h))
		c.Close()
		return clean(done)
	}
	first := simulate(s)
	if n := len(names); len(first) < n+2 || !slices.Equal(first[:n], names) || !slices.Equal(first[len(first)-2:], written) {
		t.Errorf("a new journal: %q", first)
	}
	// The directories last by now for this process, and not for another.
	if again := simulate(s); !slices.Equal(again, append(slices.Clone(names[:2]), written...)) {
		t.Errorf("the same process again: %q", again)
	}
	if other := simulate(storeIn(dir, noted{done: &done})); !slices.Equal(other, first) {
		t.Errorf("another process: %q", other)
	}
}

// Where nobody can say whether a directory above can hold a name that does
// not last yet, nothing is recorded, and the question stays open.
func TestADirectoryThatCannotBeChecked(t *testing.T) {
	defer func(was func(string) (bool, error)) { writable = was }(writable)
	h := header(Live, nil)
	dir := filepath.Join(t.TempDir(), "hardline", "journal")
	s := storeIn(dir, quick{})
	for range 2 {
		writable = func(string) (bool, error) { return false, syscall.EIO }
		c := opened(t, s, h)
		if err := c.Begin(h); !errors.Is(err, ErrUnusable) || contentOf(t, dir) != "" {
			t.Errorf("Begin = %v, and the journal has %q", err, contentOf(t, dir))
		}
		c.Close()
	}
	writable = func(string) (bool, error) { return false, nil }
	c := opened(t, s, h)
	must(t, c.Begin(h))
	if can, err := privacy.Writable(filepath.Join(dir, "gone")); can || err == nil {
		t.Errorf("a directory that is not there: %v, %v", can, err)
	}
	if can, err := privacy.Writable(dir); !can || err != nil {
		t.Errorf("an own directory: %v, %v", can, err)
	}
	if os.Getuid() != 0 {
		if can, err := privacy.Writable("/"); can || err != nil {
			t.Errorf("the root: %v, %v", can, err)
		}
	}
}

// What the umask takes away from a new directory is not given back by its
// name. The journal is refused then, or works, and nothing else changes.
func TestADirectoryUnderAnUmask(t *testing.T) {
	above := t.TempDir()
	was := syscall.Umask(0o377)
	_, err := storeIn(filepath.Join(above, "journal"), quick{}).Open(header(Live, nil).Plan.Key())
	syscall.Umask(was)
	if os.Getuid() != 0 && !errors.Is(err, ErrUnusable) {
		t.Errorf("Open = %v", err)
	}
	if info, err := os.Stat(filepath.Join(above, "journal")); err != nil || info.Mode().Perm() != 0o400 {
		t.Errorf("the directory is %v, %v", info.Mode(), err)
	}
}

// After a failure nothing more is written, whatever is asked for: the file
// may have any part of what failed.
func TestNothingIsWrittenAfterAFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	h := header(Live, nil)
	var done []string
	c := opened(t, storeIn(dir, quick{}), h)
	must(t, c.Begin(h))
	c.store.disk = noted{done: &done, short: 1}
	if err := c.Outcome(confirmed("1")); !errors.Is(err, ErrUnusable) {
		t.Errorf("a write that was cut without an error: %v", err)
	}
	was := contentOf(t, dir)
	for name, err := range map[string]error{"the outcome": c.Outcome(confirmed("1")), "an intent": c.Intent(), "the end": c.End(StopCompleted, Seen(nil, nil, nil)), "a finding": c.Reconcile(c.Submission().ID, 1, FoundPublished)} {
		if !errors.Is(err, ErrUnusable) {
			t.Errorf("%s after it: %v", name, err)
		}
	}
	if s := c.Submission(); len(done) != 1 || contentOf(t, dir) != was || s.Stop != StopJournal || s.Steps[0].Outcome != Unknown {
		t.Errorf("after a failure it did %q, and says %+v", done, s)
	}
}

// One holder has the journal of a change. Others are told at once, also in
// the same process, and other changes go on. Those who only read do not
// stand in each other's way.
func TestOneHolderAtATime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	h := header(DryRun, nil)
	name := h.Plan.Key().file()
	one, two := storeIn(dir, quick{}), storeIn(dir, quick{})
	c := opened(t, one, h)
	for _, s := range []*Store{one, two} {
		if _, err := s.Open(h.Plan.Key()); !errors.Is(err, ErrBusy) {
			t.Errorf("a second holder: %v", err)
		}
		if _, err := s.OpenFile(name); !errors.Is(err, ErrBusy) {
			t.Errorf("a second holder by the name: %v", err)
		}
		if _, err := s.Read(name); !errors.Is(err, ErrBusy) {
			t.Errorf("a reader beside the holder: %v", err)
		}
	}
	other := header(DryRun, func(h *Header) {
		h.Plan.Pin.Change = "8"
		for i := range h.Plan.Steps {
			h.Plan.Steps[i].On.Change = "8"
		}
	})
	d := opened(t, two, other)
	must(t, d.Simulate(other))
	must(t, c.Simulate(h))
	c.Close()
	must(t, opened(t, two, h).Simulate(h))

	// Two who read, and one who submits meanwhile.
	d.Close()
	p, err := one.open(false)
	must(t, err)
	defer p.close()
	f, _, _, _, err := p.file(other.Plan.Key().file(), false, false)
	must(t, err)
	if _, err := two.Read(other.Plan.Key().file()); err != nil {
		t.Errorf("two who read: %v", err)
	}
	if _, err := two.Open(other.Plan.Key()); !errors.Is(err, ErrBusy) {
		t.Errorf("a submission while the journal is read: %v", err)
	}
	f.Close()
	opened(t, two, other)
}

// A program that this process starts has its open files for a moment, and
// the lock with them. Whoever gives the journal back gives it back all the
// same.
func TestAJournalIsFreeOnceItIsGivenBack(t *testing.T) {
	h := header(DryRun, nil)
	dir := filepath.Join(t.TempDir(), "journal")
	s := storeIn(dir, quick{})
	c := opened(t, s, h)
	must(t, c.Simulate(h))
	child, err := syscall.Dup(int(c.f.Fd()))
	must(t, err)
	defer syscall.Close(child)
	if _, err := s.Open(h.Plan.Key()); !errors.Is(err, ErrBusy) {
		t.Errorf("while it is held: %v", err)
	}
	c.Close()
	next, err := s.Open(h.Plan.Key())
	if err != nil {
		t.Fatalf("after it was given back: %v", err)
	}
	next.Close()
}

// A journal, or a directory of them, that others could read or change, or
// that is not what its name says, is not used.
func TestAJournalThatIsNotPrivate(t *testing.T) {
	h := header(DryRun, nil)
	name := h.Plan.Key().file()
	for what, spoil := range map[string]func(dir string) error{
		"a file for others":      func(dir string) error { return os.Chmod(filepath.Join(dir, name), 0o640) },
		"a directory for others": func(dir string) error { return os.Chmod(dir, 0o750) },
		"a file with two names": func(dir string) error {
			return os.Link(filepath.Join(dir, name), filepath.Join(dir, "other"))
		},
		"a link in the place of the file": func(dir string) error {
			return errors.Join(os.Rename(filepath.Join(dir, name), filepath.Join(dir, "other")), os.Symlink("other", filepath.Join(dir, name)))
		},
		"a link in the place of the directory": func(dir string) error {
			return errors.Join(os.Rename(dir, dir+"x"), os.Symlink(dir+"x", dir))
		},
		"a directory in the place of the file": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, name)), os.Mkdir(filepath.Join(dir, name), 0o700))
		},
		"a pipe in the place of the file": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, name)), syscall.Mkfifo(filepath.Join(dir, name), 0o600))
		},
		"a file in the place of the directory": func(dir string) error {
			return errors.Join(os.Rename(dir, dir+"x"), os.WriteFile(dir, nil, 0o600))
		},
		"a pipe in the place of the directory": func(dir string) error {
			return errors.Join(os.Rename(dir, dir+"x"), syscall.Mkfifo(dir, 0o600))
		},
		"another user": func(string) error { uid = func() int { return os.Getuid() + 1 }; return nil },
	} {
		t.Run(what, func(t *testing.T) {
			defer func() { uid = os.Getuid }()
			dir := filepath.Join(t.TempDir(), "journal")
			s := storeIn(dir, quick{})
			c := opened(t, s, h)
			must(t, c.Simulate(h))
			c.Close()
			must(t, spoil(dir))
			if _, err := s.Open(h.Plan.Key()); !errors.Is(err, ErrUnusable) {
				t.Errorf("Open = %v", err)
			}
			if _, err := s.Read(name); !errors.Is(err, ErrUnusable) {
				t.Errorf("Read = %v", err)
			}
		})
	}
}

// Without a place to be found there is no journal, and none is made
// anywhere else. Where nothing was submitted yet there is none either, and
// looking for it makes none.
func TestThePlaceOfTheJournals(t *testing.T) {
	h := header(DryRun, nil)
	here := t.TempDir()
	t.Chdir(here)
	for name, where := range map[string]func() (string, error){
		"not found":    func() (string, error) { return "journal", errors.New("no home") },
		"not absolute": func() (string, error) { return "journal", nil },
	} {
		s := NewOn(quick{}, where, rand.Reader, time.Now)
		if _, err := s.Open(h.Plan.Key()); !errors.Is(err, ErrUnusable) {
			t.Errorf("%s: Open = %v", name, err)
		}
		if _, _, err := s.Names(); !errors.Is(err, ErrUnusable) {
			t.Errorf("%s: Names = %v", name, err)
		}
	}
	dir := filepath.Join(here, "journal")
	s := storeIn(dir, quick{})
	if names, others, err := s.Names(); err != nil || names != nil || others != nil {
		t.Errorf("Names = %v, %v, %v", names, others, err)
	}
	if entries, _ := os.ReadDir(here); len(entries) != 0 {
		t.Errorf("there is %v", entries)
	}
	if _, err := s.OpenFile(h.Plan.Key().file()); !errors.Is(err, ErrUnusable) {
		t.Errorf("OpenFile = %v", err)
	}
	opened(t, s, h).Close()
	for _, name := range []string{".hidden", "other"} {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	if names, others, err := s.Names(); err != nil || !slices.Equal(names, []string{h.Plan.Key().file()}) || !slices.Equal(others, []string{"other"}) {
		t.Errorf("Names = %v, %v, %v", names, others, err)
	}
	for _, name := range []string{"other", "../journal/" + h.Plan.Key().file(), ""} {
		if _, err := s.Read(name); !errors.Is(err, ErrUnusable) {
			t.Errorf("Read(%q) = %v", name, err)
		}
		if _, err := s.OpenFile(name); !errors.Is(err, ErrUnusable) {
			t.Errorf("OpenFile(%q) = %v", name, err)
		}
	}

	t.Setenv("HOME", here)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(here, "xdg"))
	if dir, err := DefaultDir(); err != nil || !strings.HasPrefix(dir, here) || !strings.HasSuffix(dir, filepath.Join("hardline", "journal")) {
		t.Errorf("DefaultDir = %q, %v", dir, err)
	}
}

// A submission begins only where everything has room that it may have to
// record, and what is there can be read and settled still.
func TestAFullJournal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "journal")
	s := storeIn(dir, quick{})
	text := strings.Repeat("x", 4096)
	large := header(DryRun, func(h *Header) {
		for i := range 3 {
			h.Plan.Steps[i].Body = Published(text, true)
		}
	})
	live := header(Live, func(h *Header) { h.Plan.Steps = h.Plan.Steps[:1] })
	size := func() int64 {
		info, err := os.Stat(fileOf(dir))
		must(t, err)
		return info.Size()
	}
	fill := func(until int64) {
		t.Helper()
		for c := opened(t, s, large); ; {
			c.own = -1
			if err := c.Simulate(large); err != nil {
				t.Fatal(err)
			}
			if size() > until {
				c.Close()
				return
			}
		}
	}
	// One live step may need its outcome, the end and a finding.
	fill(limit - 3*smallRecord - 1000)
	before := size()
	c := opened(t, s, live)
	if err := c.Begin(live); !errors.Is(err, ErrFull) || size() != before {
		t.Fatalf("Begin = %v with %d bytes left", err, limit-before)
	}
	c.Close()
	for {
		c := opened(t, s, large)
		err := c.Simulate(large)
		c.Close()
		if errors.Is(err, ErrFull) {
			break
		}
		must(t, err)
	}
	if size() > limit || size() < limit-20<<10 {
		t.Errorf("the journal has %d bytes", size())
	}
	if _, err := s.Read(filepath.Base(fileOf(dir))); err != nil {
		t.Errorf("a full journal cannot be read: %v", err)
	}

	// Exactly as much room as is needed, and everything is recorded.
	must(t, os.Remove(fileOf(dir)))
	fill(limit - 100<<10)
	c = opened(t, s, live)
	first, err := encode(record{Version: 1, Seq: c.history.records + 1, At: time.Now().UTC().Format(moment), Submission: idKind + strings.Repeat("0", 32), Kind: kindSubmission, Header: written(live)})
	must(t, err)
	second, err := encode(record{Version: 1, Seq: c.history.records + 2, At: time.Now().UTC().Format(moment), Submission: idKind + strings.Repeat("0", 32), Kind: kindIntent, Step: 1})
	must(t, err)
	needed := int64(len(first)+len(second)) + 3*smallRecord
	c.size = limit - needed + 1
	if err := c.Begin(live); !errors.Is(err, ErrFull) {
		t.Errorf("one byte too few: %v", err)
	}
	c.size, c.ready = limit-needed, true
	must(t, c.Begin(live))
	id := c.Submission().ID
	must(t, c.Outcome(unknown))
	must(t, c.End(StopUncertain, Seen(nil, []Subject{Outcomes}, nil)))
	must(t, c.Reconcile(id, 1, FoundPublished))

	// A file beyond the limit is none of Hardline.
	c.Close()
	must(t, os.Truncate(fileOf(dir), limit+1))
	if _, err := s.Read(filepath.Base(fileOf(dir))); !errors.Is(err, ErrDamaged) {
		t.Errorf("a file that is too large: %v", err)
	}
}

// Every record but the first fits what is kept free for it, with the
// longest that it can have.
func TestTheLargestRecords(t *testing.T) {
	long := strings.Repeat("&", maxIdentity)
	state := &forge.State{Pin: forge.Pin{Source: long, Destination: long, Base: long}, Verdict: forge.VerdictChangesRequested}
	v := Seen(subjects[:7], subjects[7:], state, &forge.State{Pin: forge.Pin{Source: long, Destination: long, Base: "b"}, Verdict: forge.VerdictChangesRequested})
	if len(v.Observed) != maxObserved {
		t.Fatalf("observed %+v", v.Observed)
	}
	for _, r := range []record{
		{Kind: kindIntent, Step: MaxSteps},
		{Kind: kindOutcome, Step: MaxSteps, Outcome: NotAttempted, RemoteID: long, Reason: InvalidReceipt},
		{Kind: kindEnd, Stop: StopDiscussion, Verification: &v},
		{Kind: kindReconciled, Step: MaxSteps, Finding: FoundNotPublished},
	} {
		r.Version, r.Seq, r.At, r.Submission = version, limit, moment, idKind+strings.Repeat("0", 32)
		if line, err := encode(r); err != nil || len(line) > smallRecord {
			t.Errorf("%s: %d bytes, %v", r.Kind, len(line), err)
		}
	}
	// What cannot be written without an escape is left out.
	state.Pin.Source = "a\"b"
	if v := Seen([]Subject{Revisions}, nil, state); v.Observed[0].Source != "" || v.Observed[0].Destination != long {
		t.Errorf("observed %+v", v.Observed)
	}
}

// What a verification says follows from what was seen.
func TestSeen(t *testing.T) {
	state := &forge.State{Pin: forge.Pin{Source: "a"}, Verdict: forge.VerdictNone}
	for _, tc := range []struct {
		differs, missing []Subject
		want             Verified
		observed         bool
	}{
		{nil, nil, VerifiedSame, false},
		{nil, []Subject{Comments, State, Comments}, VerifiedNot, false},
		{[]Subject{Author}, []Subject{State}, VerifiedChanged, false},
		{[]Subject{Verdict, Verdict}, []Subject{Verdict}, VerifiedChanged, true},
		{[]Subject{Revisions}, nil, VerifiedChanged, true},
	} {
		v := Seen(tc.differs, tc.missing, state)
		if v.Result != tc.want || (v.Observed != nil) != tc.observed || v.check(false) != nil {
			t.Errorf("Seen(%v, %v) = %+v (%v)", tc.differs, tc.missing, v, v.check(false))
		}
		for _, subject := range v.Missing {
			if slices.Contains(v.Differs, subject) {
				t.Errorf("%s differs and is missing", subject)
			}
		}
	}
}
