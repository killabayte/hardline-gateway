package mcpserver_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/mcpserver"
	"github.com/killabayte/hardline-gateway/internal/review"
)

const (
	footer = "\n\nReviewed with an AI agent on behalf of the account owner."

	saidArguments  = "the arguments are not what this tool takes"
	saidPlaced     = "anchor_id and reply_to are not supported in this release. Every comment is a general one. The draft was not changed"
	saidLater      = "this decision is not supported in this release, which takes keep and approve. The draft was not changed"
	saidText       = "a text of the draft shows nothing, has more than 4096 bytes or holds a character that is none. The draft was not changed"
	saidCount      = "a draft has at most ten comments, the summary included. The draft was not changed"
	saidWide       = "the preview of this draft would be larger than one answer of this release may be. The draft was not changed. Write shorter texts"
	saidSubmitted  = "this review was submitted. It takes no other draft and no other plan. Open a fresh review"
	saidNotCurrent = "this is not the plan of the current preview of the review. Call show_draft and submit the plan_id that it returns"
	saidLive       = "the repository is in live mode, and this server has nothing that publishes. Nothing was sent"
	saidUnreadable = "the configuration could not be read, so nothing was submitted. The owner runs: hardline doctor"
	saidTerms      = "the configuration is not the one that this review was opened under, so nothing was submitted. The owner starts the MCP server again, and a fresh review has to be opened there"
	saidPin        = "the pull request moved since it was captured, so nothing was submitted. Open a fresh review"
	saidAuthor     = "the forge names another author of the pull request than when it was captured, so nothing was submitted. Open a fresh review"
	saidVerdict    = "the verdict of the owner on the pull request is another one than when it was captured, so nothing was submitted. Open a fresh review"
	saidDiscussion = "the discussion of the pull request is not the one that was captured, or could not be read whole, so nothing was submitted. An approval needs the discussion that was read. Open a fresh review"
)

// trial is the content of a configuration for the stand.
func trial(mode, allow string, disclosure bool) string {
	return fmt.Sprintf(`{"account": {"provider": "bitbucket-cloud", "actor_id": "%s", "credential": "keychain"},
		"repositories": {"trial": {"repository": "%s", "repository_id": "%s", "mode": "%s", "allow": [%s], "disclosure": %v}}}`, actor, repoName, repoID, mode, allow, disclosure)
}

var both = trial("dry-run", `"comment", "approve"`, true)

// the inspection and the reading of the discussion, as they arrive.
var (
	inspection = []string{
		"GET " + byName + "pullrequests/7", "GET " + byName + "commit/" + source[:12], "GET " + byName + "commit/" + target[:12], "GET " + byID + "refs/branches",
	}
	discussion = "GET " + byID + "pullrequests/7/comments"
)

// paths are requests without their queries, with the braces of an identity as
// they are written elsewhere.
func paths(requests []string) []string {
	var out []string
	for _, r := range requests {
		path, _, _ := strings.Cut(r, "?")
		out = append(out, strings.NewReplacer("%7B", "{", "%7D", "}").Replace(path))
	}
	return out
}

func body(text string) map[string]any { return map[string]any{"body": text} }

func draft(id, decision, summary string, comments ...string) map[string]any {
	list := []any{}
	for _, text := range comments {
		list = append(list, body(text))
	}
	out := map[string]any{"review_id": id, "comments": list, "decision": decision}
	if summary != "" {
		out["summary"] = summary
	}
	return out
}

// readWhole opens a review and reads every page of it.
func (s *session) readWhole() string {
	s.t.Helper()
	opened := s.open()
	id := text(s.t, opened.value, "review_id")
	for i := range list(s.t, opened.value, "files") {
		arguments := map[string]any{"review_id": id, "file_id": text(s.t, opened.value, "files", i, "file_id")}
		for {
			read := s.succeeds("read_patch", arguments)
			next, more := read.value["next_cursor"]
			if !more {
				break
			}
			arguments["cursor"] = next
		}
	}
	s.succeeds("list_threads", map[string]any{"review_id": id})
	return id
}

func (s *session) succeeds(tool string, arguments any) reply {
	s.t.Helper()
	got := s.call(tool, arguments)
	if got.failed {
		s.t.Fatalf("%s: %s", tool, got.text)
	}
	return got
}

func (s *session) refuses(what, tool string, arguments any, want string) {
	s.t.Helper()
	if got := s.call(tool, arguments); !got.failed || got.text != want {
		s.t.Errorf("%s: %s says %s\nwant %s", what, tool, got.text, want)
	}
}

// repeated is a result of submit_review as the next call has it.
func repeated(first reply) string {
	return strings.Replace(first.text, `"replayed":false`, `"replayed":true`, 1)
}

func submission(id, plan string) map[string]any {
	return map[string]any{"review_id": id, "plan_id": plan}
}

// prepared is a review that was read whole, with a draft that was previewed,
// and its plan.
func (s *session) prepared(decision string) (id, plan string) {
	s.t.Helper()
	id = s.readWhole()
	s.succeeds("set_draft", draft(id, decision, "It reads well.", "Why not a flag?"))
	return id, text(s.t, s.succeeds("show_draft", map[string]any{"review_id": id}).value, "plan_id")
}

// One review from its opening to a submission in dry-run that is asked for
// twice, message by message, as the file of the repository has it.
func TestTranscriptOfADraft(t *testing.T) {
	st := newStand(t)
	st.set(func(s *stand) {
		s.title, s.description, s.author = "Add the greeting", "It greets.", "Mallory"
		s.files = []added{{path: "cmd/greet/main.go", lines: []string{"package main", "", "func main() { println(\"hello\") }"}}}
		s.comments = page(note(41, hostile, `, "user": {"uuid": "`+stranger+`", "display_name": "Mallory"}, "created_on": "2026-12-01T10:00:00+00:00"`))
	})
	s := start(t, st, configuredAs(t, both))
	id := s.readWhole()
	s.succeeds("set_draft", draft(id, "approve", "Small and clear. I read all of it.", "Why not a flag for the name?", "`println` writes to standard error: is that meant?"))
	shown := s.succeeds("show_draft", map[string]any{"review_id": id})
	if got := list(t, shown.value, "effects"); len(got) != 4 || at(t, shown.value, "policy", "permitted") != true {
		t.Errorf("the preview is %s", shown.text)
	}
	plan := submission(id, text(t, shown.value, "plan_id"))
	first := s.succeeds("submit_review", plan)
	if again := s.succeeds("submit_review", plan); again.text != repeated(first) {
		t.Errorf("submitted again: %s\nfirst: %s", again.text, first.text)
	}
	s.recorded("testdata/transcript-draft.jsonl")
}

// What show_draft says of a plan: everything that it depends on, and every
// effect with its text once.
func TestAPreviewSaysWhatWouldBePublished(t *testing.T) {
	s := start(t, newStand(t), configuredAs(t, both))
	id := s.readWhole()
	set := s.succeeds("set_draft", draft(id, "approve", " Fine \"<b>\"\n", "second", "first"))
	if !equalJSON(set.value, map[string]any{"review_id": id, "comments": 2, "summary": true, "decision": "approve"}) {
		t.Errorf("set_draft says %s", set.text)
	}
	shown := s.succeeds("show_draft", map[string]any{"review_id": id})
	plan := text(t, shown.value, "plan_id")
	want := map[string]any{
		"review_id": id, "submitted": false, "plan_id": plan, "actor_id": actor, "expected_verdict": "none", "mode": "dry-run",
		"destination": map[string]any{"repo": "trial", "repository": repoName, "repository_id": repoID, "change": "7",
			"revisions": map[string]any{"source": source, "destination": target, "source_branch": "feature/one", "target_branch": "main", "comparison": "topic"}},
		"policy": map[string]any{"permitted": true, "refusals": []any{}},
		"effects": []any{
			map[string]any{"step": 1, "kind": "comment", "body": "second" + footer},
			map[string]any{"step": 2, "kind": "comment", "body": "first" + footer},
			map[string]any{"step": 3, "kind": "summary", "body": " Fine \"<b>\"\n" + footer},
			map[string]any{"step": 4, "kind": "approve"},
		},
		"coverage": shown.value["coverage"],
	}
	if !equalJSON(shown.value, want) || at(t, shown.value, "coverage", "coverage_complete") != true || len(plan) != review.PlanWidth {
		t.Errorf("show_draft says %s", shown.text)
	}
	submitted := s.succeeds("submit_review", submission(id, plan))
	steps := []any{}
	for i, kind := range []string{"comment", "comment", "summary", "approve"} {
		steps = append(steps, map[string]any{"step": i + 1, "kind": kind, "outcome": "simulated"})
	}
	if name := text(t, submitted.value, "submission_id"); !journal.ValidID(name) || !equalJSON(submitted.value, map[string]any{
		"review_id": id, "submission_id": name, "plan_id": plan, "mode": "dry-run", "replayed": false, "result": "simulated", "stopped": "simulated", "steps": steps,
	}) {
		t.Errorf("submit_review says %s", submitted.text)
	}
	// The same preview from here on, marked as submitted.
	want["submitted"] = true
	if after := s.succeeds("show_draft", map[string]any{"review_id": id}); !equalJSON(after.value, want) {
		t.Errorf("after the submission show_draft says %s", after.text)
	}
}

// An approval needs a discussion that Bitbucket still gives whole, on one
// page of a hundred comments, with those of the draft in it.
func TestAnApprovalOnALongDiscussion(t *testing.T) {
	st := newStand(t)
	s := start(t, st, configuredAs(t, both))
	for there, permitted := range map[int]bool{98: true, 99: false} {
		var notes []string
		for i := range there {
			notes = append(notes, note(i+1, "x", ""))
		}
		st.set(func(s *stand) { s.comments = page(notes...) })
		id := s.readWhole()
		s.succeeds("set_draft", draft(id, "approve", "s", "one"))
		shown := s.succeeds("show_draft", map[string]any{"review_id": id})
		want := map[string]any{"permitted": true, "refusals": []string{}}
		if !permitted {
			want = map[string]any{"permitted": false, "refusals": []string{"discussion_too_long"}}
		}
		if _, plan := shown.value["plan_id"]; plan != permitted || !equalJSON(at(t, shown.value, "policy"), want) {
			t.Errorf("%d comments and two more: %s", there, shown.text)
		}
	}
}

// What the policy refuses is shown with its reasons and without a plan.
func TestAPreviewThatThePolicyRefuses(t *testing.T) {
	st := newStand(t)
	allowed := start(t, st, configuredAs(t, both))
	approveAlone := start(t, st, configuredAs(t, trial("dry-run", `"approve"`, true)))
	from := `"uuid": "` + stranger + `", `
	for name, tc := range map[string]struct {
		s                *session
		author, verdicts string
		unread           bool
		decision         string
		want             []string
	}{
		"an own change":              {allowed, `"uuid": "` + actor + `", `, `[]`, false, "keep", []string{"own_change"}},
		"an author without a UUID":   {allowed, ``, `[]`, false, "keep", []string{"author_unknown"}},
		"approved before":            {allowed, from, `[` + verdict(actor, true, `"approved"`) + `]`, false, "approve", []string{"already_approved"}},
		"changes requested before":   {allowed, from, `[` + verdict(actor, false, `"changes_requested"`) + `]`, false, "approve", []string{"withdrawal_required"}},
		"an approval before reading": {allowed, from, `[]`, true, "approve", []string{"incomplete_coverage"}},
		"approve without comment":    {approveAlone, from, `[]`, false, "approve", []string{"comment_not_permitted"}},
	} {
		st.set(func(s *stand) { s.authorID, s.verdicts = tc.author, tc.verdicts })
		var id string
		if tc.unread {
			id = text(t, tc.s.open().value, "review_id")
		} else {
			id = tc.s.readWhole()
		}
		tc.s.succeeds("set_draft", draft(id, tc.decision, "s"))
		shown := tc.s.succeeds("show_draft", map[string]any{"review_id": id})
		if _, plan := shown.value["plan_id"]; plan || !equalJSON(at(t, shown.value, "policy"), map[string]any{"permitted": false, "refusals": tc.want}) {
			t.Errorf("%s: %s", name, shown.text)
		}
		tc.s.refuses(name, "submit_review", submission(id, ""), saidNotCurrent)
	}
}

// set_draft takes its arguments and nothing else, at every level, and says
// what a later release will take. What it refuses changes nothing: the
// draft and its preview stay.
func TestADraftThatIsRefusedChangesNothing(t *testing.T) {
	st := newStand(t)
	s := start(t, st, configuredAs(t, both))
	id, plan := s.prepared("approve")
	before := s.succeeds("show_draft", map[string]any{"review_id": id}).text
	asked := len(st.requests())
	with := func(members string) json.RawMessage {
		return json.RawMessage(`{"review_id": "` + id + `", ` + members + `}`)
	}
	comments := func(list string) json.RawMessage { return with(`"decision": "keep", "comments": ` + list) }
	x := strings.Repeat("x", 4097)
	// Six of the longest texts would fit beside the coverage of this small
	// review. What a draft may have does not depend on what was read.
	six := strings.TrimSuffix(strings.Repeat(`{"body": "`+x[1:]+`"},`, 6), ",")
	for name, tc := range map[string]struct {
		arguments json.RawMessage
		want      string
	}{
		"nothing":                             {json.RawMessage(`{}`), saidArguments},
		"a list":                              {json.RawMessage(`[]`), saidArguments},
		"no review":                           {json.RawMessage(`{"comments": [], "decision": "keep"}`), saidArguments},
		"a review that is a number":           {json.RawMessage(`{"review_id": 1, "comments": [], "decision": "keep"}`), saidArguments},
		"no comments":                         {with(`"decision": "keep"`), saidArguments},
		"comments that are null":              {comments(`null`), saidArguments},
		"comments that are an object":         {comments(`{}`), saidArguments},
		"comments that are a text":            {comments(`"a"`), saidArguments},
		"the comments twice":                  {with(`"decision": "keep", "comments": [], "comments": []`), saidArguments},
		"a comment that is null":              {comments(`[null]`), saidArguments},
		"a comment that is a text":            {comments(`["a"]`), saidArguments},
		"a comment that is a list":            {comments(`[[]]`), saidArguments},
		"a comment without a text":            {comments(`[{}]`), saidArguments},
		"a text that is null":                 {comments(`[{"body": null}]`), saidArguments},
		"a text that is a number":             {comments(`[{"body": 1}]`), saidArguments},
		"a text twice":                        {comments(`[{"body": "a", "body": "b"}]`), saidArguments},
		"a text under another name":           {comments(`[{"Body": "a"}]`), saidArguments},
		"a member that is not taken":          {comments(`[{"body": "a", "path": "one.txt"}]`), saidArguments},
		"a sound comment before a bad one":    {comments(`[{"body": "a"}, {"body": 1}]`), saidArguments},
		"half of a character":                 {comments(`[{"body": "\ud800"}]`), saidArguments},
		"a place":                             {comments(`[{"body": "a", "anchor_id": "x"}]`), saidPlaced},
		"a place that is null":                {comments(`[{"body": "a", "anchor_id": null}]`), saidPlaced},
		"an answer":                           {comments(`[{"body": "a", "reply_to": "comment_1"}]`), saidPlaced},
		"no decision":                         {with(`"comments": []`), saidArguments},
		"a decision that is null":             {with(`"comments": [], "decision": null`), saidArguments},
		"a decision that is none":             {with(`"comments": [], "decision": "merge"`), saidArguments},
		"a decision that is empty":            {with(`"comments": [], "decision": ""`), saidArguments},
		"a decision in capitals":              {with(`"comments": [], "decision": "Approve"`), saidArguments},
		"a request for changes":               {with(`"comments": [], "decision": "request_changes"`), saidLater},
		"a withdrawal of an approval":         {with(`"comments": [], "decision": "withdraw_approval"`), saidLater},
		"a withdrawal of a request":           {with(`"comments": [], "decision": "withdraw_request_changes"`), saidLater},
		"a decline":                           {with(`"comments": [], "decision": "decline"`), saidLater},
		"a summary that is null":              {with(`"comments": [], "decision": "keep", "summary": null`), saidArguments},
		"a summary that is a list":            {with(`"comments": [], "decision": "keep", "summary": []`), saidArguments},
		"a member of no tool":                 {with(`"comments": [], "decision": "keep", "force": "yes"`), saidArguments},
		"a summary that is empty":             {with(`"comments": [], "decision": "keep", "summary": ""`), saidText},
		"a comment of space":                  {comments(`[{"body": " \n"}]`), saidText},
		"a summary that nobody sees":          {with(`"comments": [], "decision": "approve", "summary": "\u200b"`), saidText},
		"a comment that is too long":          {comments(`[{"body": "` + x + `"}]`), saidText},
		"a comment with a NUL":                {comments(`[{"body": "a\u0000"}]`), saidText},
		"eleven comments":                     {comments(`[` + strings.TrimSuffix(strings.Repeat(`{"body": "a"},`, 11), ",") + `]`), saidCount},
		"ten comments and a summary":          {with(`"decision": "keep", "summary": "s", "comments": [` + strings.TrimSuffix(strings.Repeat(`{"body": "a"},`, 10), ",") + `]`), saidCount},
		"a draft that is too wide":            {comments(`[` + strings.TrimSuffix(strings.Repeat(`{"body": "`+strings.Repeat(`\"`, 4096)+`"},`, 10), ",") + `]`), saidWide},
		"a draft that is wide for any review": {comments(`[` + six + `]`), saidWide},
		"another review":                      {json.RawMessage(`{"review_id": "review_x", "comments": [], "decision": "keep"}`), "no such review in this process. A review ends with the process that opened it"},
	} {
		s.refuses(name, "set_draft", tc.arguments, tc.want)
	}
	// The two others take texts alone.
	s.refuses("a flag", "submit_review", map[string]any{"review_id": id, "plan_id": plan, "force": "yes"}, saidArguments)
	s.refuses("a text", "submit_review", map[string]any{"review_id": id, "plan_id": plan, "summary": "s"}, saidArguments)
	s.refuses("no plan", "submit_review", map[string]any{"review_id": id}, saidArguments)
	s.refuses("a text", "show_draft", map[string]any{"review_id": id, "summary": "s"}, saidArguments)

	if after := s.succeeds("show_draft", map[string]any{"review_id": id}).text; after != before {
		t.Errorf("the preview was %s\nand is %s", before, after)
	}
	if got := len(st.requests()); got != asked {
		t.Errorf("%d requests", got-asked)
	}
	s.succeeds("submit_review", submission(id, plan))
}

// What each call asks of the forge once a review is open, to the last
// request: a submission reads and nothing writes. Every request is a GET.
func TestWhatADraftAsksOfTheForge(t *testing.T) {
	for decision, want := range map[string][]string{"keep": inspection, "approve": append(slices.Clone(inspection), discussion)} {
		st := newStand(t)
		s := start(t, st, configuredAs(t, both))
		id := s.readWhole()
		seen := len(st.requests())
		since := func() []string {
			all := paths(st.requests())
			out := all[seen:]
			seen = len(all)
			return out
		}
		show := map[string]any{"review_id": id}
		s.refuses("before any preview", "submit_review", submission(id, "plan_"+strings.Repeat("0", 64)), saidNotCurrent)
		s.succeeds("show_draft", show)
		s.succeeds("set_draft", draft(id, decision, "s", "c"))
		plan := text(t, s.succeeds("show_draft", show).value, "plan_id")
		s.refuses("another plan", "submit_review", submission(id, plan+"0"), saidNotCurrent)
		s.succeeds("set_draft", draft(id, decision, "s", "c"))
		s.refuses("a draft set again", "submit_review", submission(id, plan), saidNotCurrent)
		if again := text(t, s.succeeds("show_draft", show).value, "plan_id"); again != plan {
			t.Error("the same draft has another plan")
		}
		if got := since(); len(got) != 0 {
			t.Errorf("%s: before the submission the forge was asked %v", decision, got)
		}
		first := s.succeeds("submit_review", submission(id, plan))
		if got := since(); !slices.Equal(got, want) {
			t.Errorf("%s: the submission asked\n%s\nwant\n%s", decision, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if again := s.succeeds("submit_review", submission(id, plan)); again.text != repeated(first) {
			t.Errorf("%s: submitted again: %s", decision, again.text)
		}
		s.refuses("another plan after it", "submit_review", submission(id, plan+"0"), saidSubmitted)
		s.refuses("another draft after it", "set_draft", draft(id, "keep", "s"), saidSubmitted)
		s.succeeds("show_draft", show)
		s.succeeds("list_threads", show)
		if got := since(); len(got) != 0 || s.connects.Load() != 1 {
			t.Errorf("%s: after the submission the forge was asked %v, the credential %d times", decision, got, s.connects.Load())
		}
		for _, r := range st.fixture.Requests() {
			if r.Method != "GET" {
				t.Errorf("a %s arrived", r.Method)
			}
		}
	}
}

// The configuration is read once more before a submission and has to say of
// this repository what it said when the review was opened. Where it does
// not, the forge is not asked.
func TestASubmissionUnderAnotherConfiguration(t *testing.T) {
	st := newStand(t)
	path := filepath.Join(t.TempDir(), "config.json")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(both)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, st, cfg)
	id, plan := s.prepared("approve")
	asked := len(st.requests())
	put := func(old, new string) func() {
		return func() {
			if strings.Count(both, old) != 1 {
				t.Fatalf("the configuration has %q %d times", old, strings.Count(both, old))
			}
			write(strings.Replace(both, old, new, 1))
		}
	}
	for name, tc := range map[string]struct {
		change func()
		want   string
	}{
		"a file that is gone":             {func() { os.Remove(path) }, saidUnreadable},
		"a file that is no JSON":          {func() { write("{") }, saidUnreadable},
		"a member that is not known":      {put(`"mode":`, `"note": "x", "mode":`), saidUnreadable},
		"a file that others may read":     {func() { os.Chmod(path, 0o644) }, saidUnreadable},
		"another account":                 {put(actor, stranger), saidTerms},
		"an account that is not bound":    {put(actor, ""), saidTerms},
		"another store of the credential": {put(`"keychain"`, `"env"`), saidTerms},
		"another repository":              {put(repoID, stranger), saidTerms},
		"a repository that is not bound":  {put(repoID, ""), saidTerms},
		"another name of the repository":  {put(repoName, "workspace/other"), saidTerms},
		"no such repository any more":     {put(`"trial"`, `"other"`), saidTerms},
		"live mode":                       {put(`"dry-run"`, `"live"`), saidTerms},
		"a grant less":                    {put(`"comment", "approve"`, `"comment"`), saidTerms},
		"a grant more":                    {put(`"approve"]`, `"approve", "decline"]`), saidTerms},
		"no disclosure":                   {put(`"disclosure": true`, `"disclosure": false`), saidTerms},
	} {
		tc.change()
		s.refuses(name, "submit_review", submission(id, plan), tc.want)
		os.Remove(path)
		write(both)
	}
	if got := len(st.requests()); got != asked {
		t.Errorf("%d requests under another configuration", got-asked)
	}
	// A change that says the same of this repository does not matter.
	write(strings.NewReplacer(`"comment", "approve"`, `"approve", "comment"`, actor, strings.ToUpper(actor), repoID, strings.ToUpper(repoID),
		`"repositories": {`, `"repositories": {"another": {"repository": "workspace/another", "repository_id": "", "mode": "dry-run", "allow": [], "disclosure": false}, `).Replace(both))
	s.succeeds("submit_review", submission(id, plan))
}

// The path that the server was started with may lead to another file by
// now. That is another configuration, whatever it says.
func TestASubmissionUnderAConfigurationInAnotherPlace(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "config.json"), []byte(both), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	lead := func(to string) {
		t.Helper()
		os.Remove(link)
		if err := os.Symlink(filepath.Join(dir, to), link); err != nil {
			t.Fatal(err)
		}
	}
	lead("one")
	cfg, err := config.Load(filepath.Join(link, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, newStand(t), cfg)
	id, plan := s.prepared("keep")
	lead("two")
	s.refuses("another place", "submit_review", submission(id, plan), saidTerms)
	lead("one")
	s.succeeds("submit_review", submission(id, plan))
}

// The pull request as the forge has it at the submission. What matters
// refuses it with a reason and records nothing, and what does not lets it
// through.
func TestASubmissionOfAChangeThatIsNotTheSame(t *testing.T) {
	const newHead = "ffffffffffff1d7dce0f1b8a78bb58108e37d113"
	for name, tc := range map[string]struct {
		change  func(*stand)
		approve string
		keep    string
	}{
		"a new commit":          {func(s *stand) { s.head = newHead }, saidPin, saidPin},
		"merged":                {func(s *stand) { s.state = "MERGED" }, "the change is not open", "the change is not open"},
		"another author":        {func(s *stand) { s.authorID = `"uuid": "` + actor + `", ` }, saidAuthor, saidAuthor},
		"no author":             {func(s *stand) { s.authorID = `` }, saidAuthor, saidAuthor},
		"approved by the owner": {func(s *stand) { s.verdicts = `[` + verdict(actor, true, `"approved"`) + `]` }, saidVerdict, saidVerdict},
		"no participants": {func(s *stand) { s.verdicts = `null` },
			"an answer of the forge is not what its request expects", "an answer of the forge is not what its request expects"},
		"a new comment":             {func(s *stand) { s.comments = page(note(1, "stop", "")) }, saidDiscussion, ""},
		"more comments than a page": {func(s *stand) { s.comments = strings.Replace(page(), `"size": 0`, `"size": 1`, 1) }, saidDiscussion, ""},
		"other words, and approved by somebody else": {func(s *stand) {
			s.title, s.description, s.author, s.verdicts = "x", "y", "z", `[`+verdict(stranger, true, `"approved"`)+`]`
		}, "", ""},
	} {
		for decision, want := range map[string]string{"approve": tc.approve, "keep": tc.keep} {
			st := newStand(t)
			s := start(t, st, configuredAs(t, both))
			id, plan := s.prepared(decision)
			st.set(tc.change)
			got := s.call("submit_review", submission(id, plan))
			if got.failed != (want != "") || got.failed && got.text != want {
				t.Errorf("%s, %s: %s\nwant %s", name, decision, got.text, want)
			}
			if !got.failed {
				continue
			}
			if shown := s.succeeds("show_draft", map[string]any{"review_id": id}); shown.value["submitted"] != false {
				t.Errorf("%s, %s: the review counts as submitted", name, decision)
			}
			// The forge says again what it said, and the plan goes through.
			st.usualAnswers()
			s.succeeds("submit_review", submission(id, plan))
		}
	}
	// A forge that fails is no reason to submit.
	st := newStand(t)
	s := start(t, st, configuredAs(t, both))
	id, plan := s.prepared("approve")
	for _, path := range []string{byName + "pullrequests/7", byID + "pullrequests/7/comments"} {
		st.set(func(s *stand) { s.status = map[string]int{path: 500} })
		if got := s.call("submit_review", submission(id, plan)); !got.failed || !strings.HasPrefix(got.text, "the forge could not be read") || strings.Contains(got.text, "REMOTE-TEXT") {
			t.Errorf("%s fails: %s", path, got.text)
		}
	}
	st.set(func(s *stand) { s.status = nil })
	s.succeeds("submit_review", submission(id, plan))
}

// A repository in live mode is drafted for and previewed as any other, and
// its submission is refused before anything is read or asked.
func TestALiveRepositoryIsPreviewedAndNotSubmitted(t *testing.T) {
	st := newStand(t)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(trial("live", `"comment", "approve"`, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, st, cfg)
	id, plan := s.prepared("approve")
	shown := s.succeeds("show_draft", map[string]any{"review_id": id})
	if text(t, shown.value, "mode") != "live" || text(t, shown.value, "effects", 0, "body") != "Why not a flag?" {
		t.Errorf("show_draft says %s", shown.text)
	}
	asked := len(st.requests())
	// The configuration is not even read: it is gone.
	os.Remove(path)
	for _, id2 := range []string{plan, "plan_x"} {
		s.refuses("live", "submit_review", submission(id, id2), saidLive)
	}
	if got := len(st.requests()); got != asked {
		t.Errorf("%d requests", got-asked)
	}
	if string(config.ModeDryRun) != review.ModeDryRun {
		t.Errorf("the configuration calls it %q", config.ModeDryRun)
	}
}

// Whatever draft is taken, its preview fits an answer, with as many unread
// files as there can be: the widest texts that set_draft takes are shown.
func TestEveryDraftThatIsTakenCanBeShown(t *testing.T) {
	st := newStand(t)
	st.set(func(s *stand) {
		s.files = nil
		for i := range 150 {
			s.files = append(s.files, added{path: fmt.Sprintf("f%d", i), lines: []string{"x"}})
		}
	})
	cfg := configuredAs(t, both)
	for name, unit := range map[string]string{"letters": "x", "quotes": `"`, "control characters": "\x01", "wide characters": "я"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, st, cfg)
			id := text(t, s.open().value, "review_id")
			taken, refused := 0, 10*(4095/len(unit))+1
			for refused-taken > 1 {
				n := (taken + refused) / 2
				var comments []string
				for left := n; left > 0; {
					k := min(left, 4095/len(unit))
					// Each text begins with a letter, since one has to show.
					comments, left = append(comments, "a"+strings.Repeat(unit, k)), left-k
				}
				got := s.call("set_draft", draft(id, "keep", "", comments...))
				switch {
				case got.failed && got.text != saidWide:
					t.Fatalf("%s: %d of them: %s", name, n, got.text)
				case got.failed:
					refused = n
				default:
					taken = n
					// call checks that the answer keeps to its limit.
					if shown := s.succeeds("show_draft", map[string]any{"review_id": id}); len(list(t, shown.value, "coverage", "unread_files")) != 150 {
						t.Fatalf("the coverage is %v", at(t, shown.value, "coverage"))
					}
				}
			}
			if taken == 0 || taken == 10*(4095/len(unit)) {
				t.Errorf("%s: the edge was not found: %d", name, taken)
			}
			t.Logf("%s: %d bytes in all are taken, %d are not (the limit of an answer is %d)", name, taken*len(unit), refused*len(unit), mcpserver.ResultLimit)
		})
	}
}

// Every review that is open can be shown and cleared from its first moment:
// a change whose own words leave no room for the empty preview is refused
// when it is opened, and holds no place. Its branch name is what is long
// here, since an answer never cuts one.
func TestEveryReviewThatIsOpenedCanBeShown(t *testing.T) {
	cfg := configuredAs(t, both)
	st := newStand(t)
	named := func(n int) {
		st.set(func(s *stand) { s.files, s.title, s.description, s.branch = nil, "", "", strings.Repeat("x", n) })
	}
	open := map[string]any{"repo": "trial", "change": "7"}
	const wide = "the review is larger than one answer of this release may be"
	taken, refused := 1, 31440
	for refused-taken > 1 {
		n := (taken + refused) / 2
		named(n)
		s := start(t, st, cfg)
		opened := s.call("open_review", open)
		if opened.failed {
			if refused = n; opened.text != wide {
				t.Fatalf("a name of %d: %s", n, opened.text)
			}
			continue
		}
		taken = n
		id := text(t, opened.value, "review_id")
		shown := s.succeeds("show_draft", map[string]any{"review_id": id})
		if !equalJSON(at(t, shown.value, "policy", "refusals"), []string{"nothing_to_submit"}) {
			t.Fatalf("a name of %d: %s", n, shown.text)
		}
		s.succeeds("set_draft", draft(id, "keep", ""))
	}
	t.Logf("a branch name of %d is taken, one of %d is not", taken, refused)

	// One session: more refusals than reviews may be open, and a place for
	// the next one.
	s := start(t, st, cfg)
	for _, n := range append(slices.Repeat([]int{refused}, mcpserver.MaxReviews), 31440) {
		named(n)
		if got := s.call("open_review", open); !got.failed || got.text != wide {
			t.Fatalf("a name of %d: %s", n, got.text)
		}
	}
	named(20)
	s.succeeds("show_draft", map[string]any{"review_id": text(t, s.open().value, "review_id")})
}
