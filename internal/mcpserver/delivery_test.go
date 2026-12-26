package mcpserver

import (
	"context"
	"crypto/rand"
	stdjson "encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

const (
	testActor = "{11111111-2222-3333-4444-555555555555}"
	testRepo  = "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"
)

// still is a forge that says the same of its one change whenever it is
// asked.
type still struct {
	files    []forge.FileChange
	comments int
}

func (s still) Viewer(context.Context) (string, error)   { return testActor, nil }
func (s still) Reader(forge.Repo) (review.Source, error) { return s, nil }
func (s still) Compare(context.Context, forge.Pin) (forge.Comparison, error) {
	return forge.Comparison{Files: s.files}, nil
}

func (s still) Inspect(_ context.Context, change forge.ChangeRef, _ string) (forge.State, error) {
	return forge.State{Pin: forge.Pin{
		Repo: change.Repo, Change: change.Change,
		Source: strings.Repeat("a", 40), Destination: strings.Repeat("b", 40),
		SourceBranch: "feature", TargetBranch: "main", Semantics: forge.Topic,
	}}, nil
}

func (s still) Threads(context.Context, forge.ChangeRef) (forge.ThreadSet, error) {
	var set forge.ThreadSet
	for i := range s.comments {
		set.Threads = append(set.Threads, forge.Thread{
			Comments:   []forge.Comment{{ID: strconv.Itoa(i + 1), Body: strings.Repeat("x", threadPage/2)}},
			Resolution: forge.ThreadUnresolved,
		})
	}
	return set, nil
}

// gatewayOf returns a gateway for a forge, with a configuration that is
// bound to it.
func gatewayOf(t *testing.T, f Forge) *gateway {
	t.Helper()
	return gatewayFor(t, context.Background(), nil, func(context.Context) (Forge, error) { return f, nil })
}

// boundConfig loads a configuration whose account and repository are bound.
func boundConfig(t *testing.T) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	content := `{"account": {"provider": "bitbucket-cloud", "actor_id": "` + testActor + `", "credential": "keychain"},
		"repositories": {"trial": {"repository": "workspace/disposable-repo", "repository_id": "` + testRepo + `", "mode": "dry-run", "allow": ["comment", "approve"], "disclosure": true}}}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// gatewayFor returns a gateway that lives as long as life. A call that has
// passed the checks of its arguments, and goes on to wait for its turn,
// says so on checked.
func gatewayFor(t *testing.T, life context.Context, checked chan<- struct{}, connect func(context.Context) (Forge, error)) *gateway {
	t.Helper()
	valid := func(string) bool {
		if checked != nil {
			checked <- struct{}{}
		}
		return true
	}
	g, err := newGateway(life, Options{Version: "test", Config: boundConfig(t), ValidChange: valid, MaxDiscussion: bitbucket.MaxDiscussion, Plan: bitbucket.Plan, Connect: connect, Journal: journalIn(t.TempDir())}, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// journalIn returns the submissions that are kept below a directory.
func journalIn(dir string) *journal.Store {
	return journal.New(func() (string, error) { return filepath.Join(dir, "journal"), nil }, rand.Reader, time.Now)
}

// called calls a tool of the gateway as the server does, and returns the
// result as it is and, where the call succeeded, as a value.
func called(t *testing.T, ctx context.Context, run func(context.Context, map[string]string) (answer, error), required, optional []string, args map[string]string) (*mcp.CallToolResult, map[string]any) {
	t.Helper()
	raw, err := stdjson.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res := serve(ctx, raw, required, optional, run)
	if res.IsError {
		return res, nil
	}
	var value map[string]any
	if err := stdjson.Unmarshal(res.StructuredContent.(stdjson.RawMessage), &value); err != nil {
		t.Fatal(err)
	}
	return res, value
}

func longPatch(lines int) []byte {
	return []byte("@@ -0,0 +1," + "9" + " @@\n" + strings.Repeat("+a line of a file that is longer than one page\n", lines))
}

// A page counts as delivered when its result was handed over, and at no
// other time: a caller that gave up before that has not read it.
func TestWhatIsNotHandedOverIsNotDelivered(t *testing.T) {
	g := gatewayOf(t, still{comments: 6, files: []forge.FileChange{
		{Status: forge.Added, NewPath: "given-up.txt", Added: 1, Patch: longPatch(1500)},
		{Status: forge.Added, NewPath: "read.txt", Added: 1, Patch: longPatch(1500)},
	}})
	live := context.Background()
	gone, cancel := context.WithCancel(live)
	cancel()
	open := []string{"repo", "change"}
	patch, threads, cursor := []string{"review_id", "file_id"}, []string{"review_id"}, []string{"cursor"}

	// A review that is not handed over is no review, and holds no place:
	// neither one whose caller gave up before it was asked for, nor one
	// that was captured whole and then not wanted.
	if res, _ := called(t, gone, g.open, open, nil, map[string]string{"repo": "trial", "change": "7"}); !res.IsError {
		t.Fatalf("a review that was given up: %+v", res)
	}
	unwanted, err := g.open(live, map[string]string{"repo": "trial", "change": "7"})
	if err != nil {
		t.Fatal(err)
	}
	unwanted.settle(false)
	if _, held := g.store.Review(unwanted.value.(openOut).ReviewID); held {
		t.Fatal("a review that was not handed over is held")
	}
	var opened map[string]any
	for i := range maxReviews {
		if _, opened = called(t, live, g.open, open, nil, map[string]string{"repo": "trial", "change": "7"}); opened == nil {
			t.Fatalf("no review %d after one that was given up", i+1)
		}
	}
	if res, _ := called(t, live, g.open, open, nil, map[string]string{"repo": "trial", "change": "7"}); !res.IsError || textOfResult(t, res) != textFull {
		t.Fatalf("one review more than may be: %+v", res)
	}
	id := opened["review_id"].(string)
	files := opened["files"].([]any)
	givenUp, read := files[0].(map[string]any)["file_id"].(string), files[1].(map[string]any)["file_id"].(string)
	before := opened["coverage"]

	// every asks for each page of a list under the context, many times
	// at once.
	every := func(ctx context.Context, run func(context.Context, map[string]string) (answer, error), required []string, args map[string]string) {
		t.Helper()
		var cursors []string
		// The cursors come from calls that are wanted. Asking is no
		// delivery either: the result of these calls is thrown away
		// before it is settled.
		at := map[string]string{}
		for {
			for k, v := range args {
				at[k] = v
			}
			a, err := run(live, at)
			if err != nil {
				t.Fatal(err)
			}
			a.settle(false)
			next := ""
			switch v := a.value.(type) {
			case patchOut:
				next = v.Next
			case threadsOut:
				next = v.Next
			}
			if next == "" {
				break
			}
			cursors = append(cursors, next)
			at = map[string]string{"cursor": next}
		}
		var wait sync.WaitGroup
		for range 8 {
			wait.Go(func() {
				for i := -1; i < len(cursors); i++ {
					call := map[string]string{}
					for k, v := range args {
						call[k] = v
					}
					if i >= 0 {
						call["cursor"] = cursors[i]
					}
					res, _ := called(t, ctx, run, required, cursor, call)
					if res.IsError != (ctx.Err() != nil) {
						t.Errorf("a call came back as %+v", res)
					}
				}
			})
		}
		wait.Wait()
	}
	coverage := func() any {
		t.Helper()
		// A call that is given up says nothing, so the coverage is asked
		// of the review itself.
		r, _ := g.store.Review(id)
		var value any
		raw, _ := stdjson.Marshal(coverageOf(r.Coverage()))
		stdjson.Unmarshal(raw, &value)
		return value
	}
	same := func(a, b any) bool {
		x, _ := stdjson.Marshal(a)
		y, _ := stdjson.Marshal(b)
		return string(x) == string(y)
	}

	// Every page of one file and of the discussion, to callers that gave
	// up: nothing is delivered.
	every(gone, g.readPatch, patch, map[string]string{"review_id": id, "file_id": givenUp})
	every(gone, g.listThreads, threads, map[string]string{"review_id": id})
	if got := coverage(); !same(got, before) {
		t.Errorf("after calls that were given up the coverage went from %v to %v", before, got)
	}
	// Every page of the other file, to callers that wait for it.
	every(live, g.readPatch, patch, map[string]string{"review_id": id, "file_id": read})
	want := map[string]any{
		"files": 2, "files_with_gaps": 0, "patches_delivered": 1, "unread_files": []any{givenUp},
		"discussion": map[string]any{"captured": "complete", "gaps": []any{}, "pages": 3, "pages_delivered": 0}, "coverage_complete": false,
	}
	if got := coverage(); !same(got, want) {
		t.Errorf("after one file was read the coverage is %v", got)
	}
	// And then the rest.
	every(live, g.readPatch, patch, map[string]string{"review_id": id, "file_id": givenUp})
	every(live, g.listThreads, threads, map[string]string{"review_id": id})
	want = map[string]any{
		"files": 2, "files_with_gaps": 0, "patches_delivered": 2, "unread_files": []any{},
		"discussion": map[string]any{"captured": "complete", "gaps": []any{}, "pages": 3, "pages_delivered": 3}, "coverage_complete": true,
	}
	if got := coverage(); !same(got, want) {
		t.Errorf("after everything was read the coverage is %v", got)
	}
	// Calls that are given up afterwards take nothing back.
	every(gone, g.readPatch, patch, map[string]string{"review_id": id, "file_id": read})
	if got := coverage(); !same(got, want) {
		t.Errorf("the coverage went back to %v", got)
	}
}

// The coverage in a result counts the page of that result, and of other
// calls only what was handed over by then.
func TestTheCoverageOfAResultCountsItsOwnPage(t *testing.T) {
	g := gatewayOf(t, still{files: []forge.FileChange{{Status: forge.Added, NewPath: "one.txt", Added: 1, Patch: []byte("@@ -0,0 +1 @@\n+x\n")}}})
	live := context.Background()
	_, opened := called(t, live, g.open, []string{"repo", "change"}, nil, map[string]string{"repo": "trial", "change": "7"})
	id, file := opened["review_id"].(string), opened["files"].([]any)[0].(map[string]any)["file_id"].(string)
	args := map[string]string{"review_id": id, "file_id": file}

	// Two calls for the one page are answered before either is settled.
	first, err := g.readPatch(live, args)
	if err != nil {
		t.Fatal(err)
	}
	second, err := g.readPatch(live, args)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []answer{first, second} {
		if got := a.value.(patchOut).Coverage; got.PatchesDelivered != 1 || len(got.UnreadFiles) != 0 {
			t.Errorf("a result says of its own page: %+v", got)
		}
	}
	// The first is not handed over. What it said is not true of the
	// review, and the discussion does not count the file.
	first.settle(false)
	talk, err := g.listThreads(live, map[string]string{"review_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if got := talk.value.(threadsOut).Coverage; got.PatchesDelivered != 0 || len(got.UnreadFiles) != 1 || got.Complete {
		t.Errorf("before a page was handed over the coverage is %+v", got)
	}
	talk.settle(false)
	second.settle(true)
	talk, err = g.listThreads(live, map[string]string{"review_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if got := talk.value.(threadsOut).Coverage; got.PatchesDelivered != 1 || len(got.UnreadFiles) != 0 || !got.Complete {
		t.Errorf("with the page of this result the coverage is %+v", got)
	}
	r, _ := g.store.Review(id)
	if r.Coverage().Complete {
		t.Error("the review is covered by a page that was not handed over")
	}
	talk.settle(true)
	if !r.Coverage().Complete {
		t.Error("the review is not covered after everything was handed over")
	}
}
