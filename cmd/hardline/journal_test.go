//go:build darwin || linux

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	provider "github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
)

// notebook is a directory of journals for the commands that read them.
type notebook struct {
	t   *testing.T
	dir string
	now time.Time
}

func newNotebook(t *testing.T) *notebook {
	return &notebook{t: t, dir: filepath.Join(t.TempDir(), "journal"), now: time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)}
}

func (n *notebook) where() (string, error) { return n.dir, nil }

// store returns the journals, with a clock that goes on by a minute at
// every look.
func (n *notebook) store() *journal.Store {
	return journal.New(n.where, rand.Reader, func() time.Time {
		n.now = n.now.Add(time.Minute)
		return n.now
	})
}

func (n *notebook) must(err error) {
	n.t.Helper()
	if err != nil {
		n.t.Fatal(err)
	}
}

// plan is a header with one comment, a summary and an approval.
func (n *notebook) plan(mode, change, text string) journal.Header {
	repo := provider.Repo{Name: "workspace/disposable-repo", ID: trialID}
	on := provider.ChangeRef{Repo: repo, Change: change}
	return journal.Header{Alias: "trial", Author: "{99999999-8888-7777-6666-555555555555}",
		Coverage: journal.Coverage{Files: 1, PatchesDelivered: 1, DiscussionCaptured: true, Pages: 1, PagesDelivered: 1, Complete: true},
		Plan: journal.Plan{
			Provider: "bitbucket-cloud", Actor: actorID, Verdict: provider.VerdictNone, Mode: mode, Grants: []string{"approve", "comment"},
			Pin:   provider.Pin{Repo: repo, Change: change, Source: strings.Repeat("a", 40), Destination: strings.Repeat("b", 40), SourceBranch: "feature", TargetBranch: "main", Semantics: provider.Topic},
			Steps: []provider.Step{{Kind: provider.StepComment, On: on, Body: text}, {Kind: provider.StepSummary, On: on, Body: "Fine."}, {Kind: provider.StepApprove, On: on}},
		}}
}

func (n *notebook) simulated(change, text string) string {
	n.t.Helper()
	h := n.plan(journal.DryRun, change, text)
	c, err := n.store().Open(h.Plan.Key())
	n.must(err)
	defer c.Close()
	n.must(c.Simulate(h))
	return c.Submission().ID
}

// published records a submission in live mode whose steps ended like that,
// and its end where it has one.
func (n *notebook) published(change, text string, stop journal.Stop, steps ...journal.Step) string {
	n.t.Helper()
	h := n.plan(journal.Live, change, text)
	c, err := n.store().Open(h.Plan.Key())
	n.must(err)
	defer c.Close()
	n.must(c.Begin(h))
	open := false
	for i, step := range steps {
		if i > 0 {
			n.must(c.Intent())
		}
		n.must(c.Outcome(step))
		open = step.Outcome == journal.Unknown
	}
	if stop != "" {
		var missing []journal.Subject
		if open {
			missing = []journal.Subject{journal.Outcomes}
		}
		n.must(c.End(stop, journal.Seen(nil, missing, nil)))
	}
	return c.Submission().ID
}

func (n *notebook) run(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	p := &program{stdin: strings.NewReader("yes\n"), stdout: &out, stderr: &errs, network: offline, keychain: noKeychain, journal: n.where}
	code = p.run(args)
	return code, out.String(), errs.String()
}

// files returns the content of every file in the directory.
func (n *notebook) files() map[string]string {
	n.t.Helper()
	all := map[string]string{}
	entries, err := os.ReadDir(n.dir)
	if err != nil && !os.IsNotExist(err) {
		n.t.Fatal(err)
	}
	for _, entry := range entries {
		all[entry.Name()] = read(n.t, filepath.Join(n.dir, entry.Name()))
	}
	return all
}

func done(id string) journal.Step {
	return journal.Step{Outcome: journal.Confirmed, RemoteID: id}
}

var lost = journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}

// The list has every submission, the newest first, and says of a step that
// is open what the owner has to do. It shows no text of a draft.
func TestLogListsTheSubmissions(t *testing.T) {
	n := newNotebook(t)
	if code, out, errs := n.run("log"); code != exitOK || out != "Nothing was submitted yet.\n" || errs != "" {
		t.Errorf("log without a history = %d, %q, %q", code, out, errs)
	}
	if _, err := os.Stat(n.dir); !os.IsNotExist(err) {
		t.Errorf("log made the directory: %v", err)
	}
	dry := n.simulated("7", "SECRET-TEXT")
	full := n.published("8", "SECRET-TEXT", journal.StopCompleted, done("41"), done("42"), journal.Step{Outcome: journal.Confirmed})
	open := n.published("7", "SECRET-TEXT", journal.StopUncertain, done("51"), lost)
	cut := n.published("9", "SECRET-TEXT", "", done("61"))
	before := n.files()
	code, out, errs := n.run("log")
	// What the owner copies into a shell has to be one command.
	if code != exitOK || errs != "" || strings.Contains(out, "SECRET") || strings.ContainsAny(out, "|<>&;$") {
		t.Errorf("log = %d, %q", code, errs)
	}
	want := cut + `  2026-12-26 10:14:00 UTC  live  partial
  change "9" of "workspace/disposable-repo", configured as "trial"
  stopped: interrupted, verification: none was recorded
  1 comment: confirmed, "61" at the forge
  2 summary: not_attempted
  3 approve: not_attempted

` + open + `  TIME  live  uncertain
  change "7" of "workspace/disposable-repo", configured as "trial"
  stopped: uncertain, verification: unverified, not seen: outcomes
  1 comment: confirmed, "51" at the forge
  2 summary: unknown (no_answer)
  3 approve: not_attempted
  Step 2 may have taken effect. Nothing else is submitted for this change until you have looked at it at the forge and recorded what you found.
  It took effect:
    hardline reconcile ` + open + ` --step 2 --outcome published
  You established that it did not:
    hardline reconcile ` + open + ` --step 2 --outcome not-published

` + full + `  TIME  live  published
  change "8" of "workspace/disposable-repo", configured as "trial"
  stopped: completed, verification: verified
  1 comment: confirmed, "41" at the forge
  2 summary: confirmed, "42" at the forge
  3 approve: confirmed

` + dry + `  TIME  dry-run  simulated
  change "7" of "workspace/disposable-repo", configured as "trial"
  1 comment: simulated
  2 summary: simulated
  3 approve: simulated
`
	clocks := regexp.MustCompile(`2026-12-26 1\d:\d\d:00 UTC`)
	if got := clocks.ReplaceAllString(out, "TIME"); got != clocks.ReplaceAllString(want, "TIME") {
		t.Errorf("log says\n%s\nwant\n%s", got, want)
	}
	if after := n.files(); len(after) != 3 || len(before) != 3 {
		t.Errorf("there are %d journals", len(after))
	} else {
		for name := range before {
			if after[name] != before[name] {
				t.Errorf("log changed %s", name)
			}
		}
	}
}

// One submission is shown with everything, and every text that is not of
// this program in quotes: nothing in it reaches the terminal as it is.
func TestLogShowsASubmission(t *testing.T) {
	n := newNotebook(t)
	hostile := "one\x1b[2J\r\n\u202etwo\u009b\n"
	id := n.published("7\x1b]0;x\a", hostile, journal.StopUncertain, lost)
	code, out, errs := n.run("log", id)
	if code != exitOK || errs != "" {
		t.Fatalf("log = %d, %q", code, errs)
	}
	for _, r := range out {
		if r != '\n' && (r < ' ' || r > '~') {
			t.Errorf("the sign %U is shown as it is", r)
		}
	}
	for _, want := range []string{
		id + "\n", "  mode           live\n", "  result         uncertain\n", "  stopped        uncertain\n", "  verification   unverified, not seen: outcomes\n",
		`  account        "` + actorID + `" at "bitbucket-cloud"` + "\n", `  repository     "workspace/disposable-repo", "` + trialID + `", configured as "trial"` + "\n",
		`  change         "7\x1b]0;x\a"` + "\n", `  source         "` + strings.Repeat("a", 40) + `"` + "\n", `  branches       "feature" into "main", compared as "topic", base ""` + "\n",
		"  verdict before none\n", "  coverage       complete: true; files 1, with gaps 0, delivered 1, not read 0; discussion captured whole, pages 1, delivered 1\n",
		"  1 comment: unknown (no_answer)\n" + `      "one\x1b[2J\r\n"` + "\n" + `      "\u202etwo\u009b\n"` + "\n", "  2 summary: not_attempted\n" + `      "Fine."` + "\n",
		"  It took effect:\n    hardline reconcile " + id + " --step 1 --outcome published\n  You established that it did not:\n    hardline reconcile " + id + " --step 1 --outcome not-published\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log does not say %q:\n%s", want, out)
		}
	}
	if _, listed, _ := n.run("log"); strings.ContainsAny(listed, "\x1b\a\r") {
		t.Error("the list shows a control sign as it is")
	}

	for name, args := range map[string][]string{
		"no identifier": {"log", "x"}, "a cut one": {"log", id[:20]}, "two": {"log", id, id}, "an option": {"log", "--all"}, "the plan": {"log", "plan_x"},
	} {
		if code, out, errs := n.run(args...); code != exitUsage || out != "" || !strings.Contains(errs, "log takes") {
			t.Errorf("%s: %d, %q, %q", name, code, out, errs)
		}
	}
	if code, out, errs := n.run("log", "submission_"+strings.Repeat("0", 32)); code != exitFailure || out != "" || !strings.Contains(errs, "there is no such submission") {
		t.Errorf("another identifier: %d, %q, %q", code, out, errs)
	}
}

// What cannot be read is said, and does not hide the rest.
func TestLogOfAHistoryThatCannotBeReadWhole(t *testing.T) {
	n := newNotebook(t)
	good := n.simulated("7", "x")
	h := n.plan(journal.DryRun, "8", "y")
	held, err := n.store().Open(h.Plan.Key())
	n.must(err)
	defer held.Close()
	n.must(os.WriteFile(filepath.Join(n.dir, strings.Repeat("0", 64)+".jsonl"), []byte("{}\n"), 0o600))
	n.must(os.WriteFile(filepath.Join(n.dir, "no\x1b[2Jtes.txt"), nil, 0o600))
	for _, args := range [][]string{{"log"}, {"log", good}} {
		code, out, errs := n.run(args...)
		if code != exitFailure || !strings.Contains(out, good) {
			t.Errorf("%v = %d, %q", args, code, out)
		}
		for _, want := range []string{strings.Repeat("0", 64), `the file "no\x1b[2Jtes.txt" in the directory of the journals is not a journal`, "Run the command again in a moment.", "The history is not shown whole."} {
			if !strings.Contains(errs, want) {
				t.Errorf("%v does not say %q: %s", args, want, errs)
			}
		}
	}
	if code, _, errs := n.run("log", "submission_"+strings.Repeat("0", 32)); code != exitFailure || !strings.Contains(errs, "The history is not shown whole.") {
		t.Errorf("an unknown one: %d, %q", code, errs)
	}
	// A directory that others can read is no history at all.
	held.Close()
	n.must(os.Chmod(n.dir, 0o755))
	if code, out, errs := n.run("log"); code != exitFailure || out != "" || errs == "" {
		t.Errorf("an open directory: %d, %q, %q", code, out, errs)
	}
	var out, errs bytes.Buffer
	p := &program{stdout: &out, stderr: &errs, journal: noJournal}
	if code := p.run([]string{"log"}); code != exitFailure || out.String() != "" {
		t.Errorf("no directory: %d, %q, %q", code, out.String(), errs.String())
	}
}

// answers runs reconcile at a terminal and types an answer once it is asked
// for. meanwhile, where set, runs while the owner thinks.
func (n *notebook) answers(answer string, meanwhile func(), args ...string) (code int, stdout, stderr string) {
	t := n.t
	t.Helper()
	holder, input := terminal(t)
	go io.Copy(io.Discard, holder)
	var out, errs shared
	p := &program{stdin: input, stdout: &out, stderr: &errs, network: offline, keychain: noKeychain, journal: n.where}
	ended := make(chan int, 1)
	go func() { ended <- p.run(append([]string{"reconcile"}, args...)) }()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(errs.String(), "Type yes to record it: ") {
		select {
		case code = <-ended:
			input.Close()
			holder.Close()
			return code, out.String(), errs.String()
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("nothing was asked: %q", errs.String())
		}
		time.Sleep(time.Millisecond)
	}
	if meanwhile != nil {
		meanwhile()
	}
	go holder.Write([]byte(answer))
	select {
	case code = <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not end")
	}
	input.Close()
	holder.Close()
	return code, out.String(), errs.String()
}

// The owner sees which step it is, and confirms. What they found is
// recorded with the submission, which keeps the outcome that it had.
func TestReconcile(t *testing.T) {
	for finding, want := range map[string]struct {
		result journal.Result
		says   []string
	}{
		"published":     {journal.ResultPartial, []string{"this step TOOK EFFECT. Its plan is then never sent again."}},
		"not-published": {journal.ResultNotPublished, []string{"this step DID NOT take effect", "That you do not see it at the forge is not enough", "may still arrive", "may have been taken away since"}},
	} {
		n := newNotebook(t)
		id := n.published("7", "Why\x1b[2J?\nSo.", journal.StopUncertain, lost)
		beside := func() {
			// Nobody submits for the change while the owner thinks.
			if _, err := n.store().Open(n.plan(journal.Live, "7", "x").Plan.Key()); err == nil || !strings.Contains(err.Error(), "in use") {
				t.Errorf("beside the question: %v", err)
			}
		}
		code, out, errs := n.answers("yes\r", beside, id, "--step", "1", "--outcome", finding)
		if code != exitOK || out != "Recorded step 1 of "+id+" as "+finding+".\n" {
			t.Fatalf("%s: %d, %q, %q", finding, code, out, errs)
		}
		for _, text := range append(want.says, id, actorID, trialID, `change         "7"`, strings.Repeat("a", 40), "1 comment: unknown (no_answer)", `"Why\x1b[2J?\n"`, `"So."`) {
			if !strings.Contains(errs, text) {
				t.Errorf("%s: the question does not say %q: %s", finding, text, errs)
			}
		}
		if strings.Contains(errs, "\x1b") || strings.Contains(errs, "Fine.") {
			t.Errorf("%s: the question shows %q", finding, errs)
		}
		c, err := n.store().Open(n.plan(journal.Live, "7", "x").Plan.Key())
		n.must(err)
		s, _ := c.History().Submission(id)
		c.Close()
		if step := s.Steps[0]; s.Result() != want.result || step.Outcome != journal.Unknown || step.Finding != journal.Finding(finding) || step.Found.IsZero() {
			t.Errorf("%s: the submission is %+v", finding, s)
		}
		if _, shown, _ := n.run("log", id); !strings.Contains(shown, "found "+finding+" by the owner on 2026-") || strings.Contains(shown, "hardline reconcile") {
			t.Errorf("%s: log says %s", finding, shown)
		}
		// Once.
		before := n.files()
		for _, again := range []string{"published", "not-published"} {
			if code, out, errs := n.answers("yes\r", nil, id, "--step=1", "--outcome="+again); code != exitFailure || out != "" || !strings.Contains(errs, "is recorded already: "+finding) || !strings.Contains(errs, "Nothing was recorded.") {
				t.Errorf("%s and then %s: %d, %q, %q", finding, again, code, out, errs)
			}
		}
		for name, content := range n.files() {
			if before[name] != content {
				t.Errorf("%s: the journal changed", finding)
			}
		}
	}
}

// Whatever is not a plain yes at a terminal, for one open step of one
// submission, records nothing.
func TestReconcileThatIsRefused(t *testing.T) {
	n := newNotebook(t)
	id := n.published("7", "x", journal.StopUncertain, done("41"), lost)
	dry := n.simulated("8", "y")
	before := n.files()
	unchanged := func(what string) {
		t.Helper()
		for name, content := range n.files() {
			if before[name] != content {
				t.Fatalf("%s: the journal changed", what)
			}
		}
	}
	for _, answer := range []string{"\r", "y\r", "Yes\r", "YES\r", " yes\r", "yes \r", "yes yes\r", "no\r", "\x04", "yes\x04\x04"} {
		code, out, errs := n.answers(answer, nil, id, "--step", "2", "--outcome", "published")
		if code != exitFailure || out != "" || !strings.Contains(errs, "it was not confirmed\nNothing was recorded.") {
			t.Errorf("the answer %q: %d, %q, %q", answer, code, out, errs)
		}
		unchanged(answer)
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a confirmed step":     {[]string{id, "--step", "1", "--outcome", "published"}, "the outcome of the step is known: confirmed"},
		"a step not attempted": {[]string{id, "--step", "3", "--outcome", "published"}, "the outcome of the step is known: not_attempted"},
		"no such step":         {[]string{id, "--step", "4", "--outcome", "published"}, "the submission has no such step"},
		"a simulation":         {[]string{dry, "--step", "1", "--outcome", "published"}, "the outcome of the step is known: simulated"},
		"no such submission":   {[]string{"submission_" + strings.Repeat("0", 32), "--step", "1", "--outcome", "published"}, "there is no such submission"},
	} {
		if code, out, errs := n.answers("yes\r", nil, tc.args...); code != exitFailure || out != "" || !strings.Contains(errs, tc.want) || !strings.Contains(errs, "Nothing was recorded.") || strings.Contains(errs, "Type yes") {
			t.Errorf("%s: %d, %q, %q", name, code, out, errs)
		}
		unchanged(name)
	}
	// Without a terminal nobody confirms, whatever is piped in.
	if code, out, errs := n.run("reconcile", id, "--step", "2", "--outcome", "published"); code != exitFailure || out != "" || !strings.Contains(errs, "reconcile needs a terminal") {
		t.Errorf("without a terminal: %d, %q, %q", code, out, errs)
	}
	unchanged("without a terminal")

	marker := "SECRET-ARGUMENT"
	for name, args := range map[string][]string{
		"nothing": {}, "no step": {id, "--outcome", "published"}, "no outcome": {id, "--step", "2"}, "no identifier": {"--step", "2", "--outcome", "published"},
		"two identifiers": {id, id, "--step", "2", "--outcome", "published"}, "another identifier": {marker, "--step", "2", "--outcome", "published"},
		"step zero": {id, "--step", "0", "--outcome", "published"}, "a step with a sign": {id, "--step", "+2", "--outcome", "published"}, "a text": {id, "--step", marker, "--outcome", "published"},
		"another outcome": {id, "--step", "2", "--outcome", marker}, "an empty outcome": {id, "--step", "2", "--outcome="}, "no value": {id, "--step", "2", "--outcome"},
		"twice": {id, "--step", "2", "--step", "2", "--outcome", "published"}, "an option": {id, "--step", "2", "--outcome", "published", "--" + marker}, "yes": {id, "--step", "2", "--outcome", "published", "--yes"},
	} {
		code, out, errs := n.run(append([]string{"reconcile"}, args...)...)
		if code != exitUsage || out != "" || !strings.Contains(errs, "reconcile: ") || strings.Contains(errs, marker) {
			t.Errorf("%s: %d, %q, %q", name, code, out, errs)
		}
		unchanged(name)
	}

	// A change that somebody submits for right now is left alone.
	held, err := n.store().Open(n.plan(journal.Live, "7", "x").Plan.Key())
	n.must(err)
	if code, _, errs := n.answers("yes\r", nil, id, "--step", "2", "--outcome", "published"); code != exitFailure || !strings.Contains(errs, "in use") || !strings.Contains(errs, "Nothing was recorded.") {
		t.Errorf("a journal in use: %d, %q", code, errs)
	}
	held.Close()

	// While another journal cannot be read, nobody knows that this is the
	// only one with the submission.
	other, err := n.store().Open(n.plan(journal.DryRun, "8", "y").Plan.Key())
	n.must(err)
	if code, _, errs := n.answers("yes\r", nil, id, "--step", "2", "--outcome", "published"); code != exitFailure || !strings.Contains(errs, "in use") || !strings.Contains(errs, "every journal has to be read") || strings.Contains(errs, "Type yes") {
		t.Errorf("another journal in use: %d, %q", code, errs)
	}
	other.Close()
	unchanged("another journal in use")
	broken := filepath.Join(n.dir, strings.Repeat("0", 64)+".jsonl")
	n.must(os.WriteFile(broken, []byte("{}\n"), 0o600))
	if code, _, errs := n.answers("yes\r", nil, id, "--step", "2", "--outcome", "published"); code != exitFailure || !strings.Contains(errs, strings.Repeat("0", 64)) || !strings.Contains(errs, "every journal has to be read") {
		t.Errorf("a damaged journal beside it: %d, %q", code, errs)
	}
	n.must(os.Remove(broken))
	// The same submission in the journal of another change, as nobody but a
	// person makes it.
	twin := n.plan(journal.Live, "9", "x")
	c, err := journal.New(n.where, strings.NewReader(fromID(t, id)), time.Now).Open(twin.Plan.Key())
	n.must(err)
	n.must(c.Begin(twin))
	c.Close()
	if code, _, errs := n.answers("yes\r", nil, id, "--step", "2", "--outcome", "published"); code != exitFailure || !strings.Contains(errs, "more than one journal") {
		t.Errorf("the submission twice: %d, %q", code, errs)
	}
	// A file that is none of the journals says nothing of them.
	n.must(os.RemoveAll(n.dir))
	id = n.published("7", "x", journal.StopUncertain, lost)
	n.must(os.WriteFile(filepath.Join(n.dir, "notes.txt"), nil, 0o600))
	if code, out, errs := n.answers("yes\r", nil, id, "--step", "1", "--outcome", "published"); code != exitOK || out == "" {
		t.Errorf("beside another file: %d, %q, %q", code, out, errs)
	}
}

// fromID returns the bytes that an identifier was made from.
func fromID(t *testing.T, id string) string {
	t.Helper()
	bits, err := hex.DecodeString(strings.TrimPrefix(id, "submission_"))
	if err != nil {
		t.Fatal(err)
	}
	return string(bits)
}

// The executable keeps the submissions of the user below their own
// configuration directory. Its server is started with that journal, with
// what publishes, and with the longest discussion that Bitbucket gives
// whole.
func TestTheExecutableAndItsJournal(t *testing.T) {
	home := t.TempDir()
	run := func(args ...string) (string, error) {
		cmd := exec.Command(binary, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "xdg"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("log"); err != nil || out != "Nothing was submitted yet.\n" {
		t.Errorf("log = %q, %v", out, err)
	}
	if out, err := run("reconcile", "submission_"+strings.Repeat("0", 32), "--step", "1", "--outcome", "published"); err == nil || !strings.Contains(out, "reconcile needs a terminal") {
		t.Errorf("reconcile = %q, %v", out, err)
	}
	usual := map[string]string{"darwin": filepath.Join(home, "Library", "Application Support"), "linux": filepath.Join(home, "xdg")}
	for system, base := range usual {
		dir := filepath.Join(base, "hardline", "journal")
		n := &notebook{t: t, dir: dir, now: time.Now().UTC()}
		id := n.simulated("7", "x")
		out, err := run("log", id)
		if system == runtime.GOOS {
			if err != nil || !strings.HasPrefix(out, id+"\n") {
				t.Errorf("log of %s = %q, %v", dir, out, err)
			}
		} else if err == nil {
			t.Errorf("log reads %s", dir)
		}
	}
	p := &program{network: offline, keychain: noKeychain, journal: noJournal}
	if o := p.serving(nil); o.Publish == nil || o.Journal == nil || o.MaxDiscussion != 100 {
		t.Errorf("the server is started with %+v", o)
	}
}
