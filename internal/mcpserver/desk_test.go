package mcpserver

import (
	"context"
	stdjson "encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// drafted opens a review of the one change of a forge, reads all of it, and
// sets and previews a draft with an approval.
func drafted(t *testing.T, g *gateway) (id, plan string) {
	t.Helper()
	id, file := reviewOf(t, g)
	succeeds(t, g, "read_patch", map[string]any{"review_id": id, "file_id": file})
	succeeds(t, g, "list_threads", map[string]any{"review_id": id})
	succeeds(t, g, "set_draft", draftFor(id, "first"))
	return id, planOf(t, g, id)
}

func draftFor(id, summary string) map[string]any {
	return map[string]any{"review_id": id, "comments": []any{}, "summary": summary, "decision": "approve"}
}

func succeeds(t *testing.T, g *gateway, tool string, arguments map[string]any) string {
	t.Helper()
	text, failed := through(t, g, context.Background(), tool, arguments, nil, nil)
	if failed {
		t.Fatalf("%s: %s", tool, text)
	}
	return text
}

func planOf(t *testing.T, g *gateway, id string) string {
	t.Helper()
	var shown struct {
		Plan      string `json:"plan_id"`
		Submitted bool   `json:"submitted"`
	}
	if err := stdjson.Unmarshal([]byte(succeeds(t, g, "show_draft", map[string]any{"review_id": id})), &shown); err != nil || shown.Submitted {
		t.Fatalf("the preview is %+v (%v)", shown, err)
	}
	return shown.Plan
}

// A caller that gives up while its call is under way leaves the review as
// it was, and the next call has the draft: no draft is replaced, no preview
// becomes the current one and nothing is submitted.
func TestNothingOfADraftIsRecordedForACallerThatJustGaveUp(t *testing.T) {
	for _, when := range []string{"before the work", "after the work"} {
		t.Run(when, func(t *testing.T) {
			f := holding("")
			g := gatewayFor(t, context.Background(), nil, f.Connect)
			id, plan := drafted(t, g)
			givesUp := func(tool string, arguments map[string]any, want string) {
				t.Helper()
				req := asked()
				before, after := req.giveUp, func() {}
				if when == "after the work" {
					before, after = nil, req.giveUp
				}
				if text, failed := through(t, g, req, tool, arguments, before, after); !failed || text != want {
					t.Errorf("%s for a caller that gave up: %s", tool, text)
				}
			}
			submit := map[string]any{"review_id": id, "plan_id": plan}

			givesUp("set_draft", draftFor(id, "second"), saidUnhanded)
			if got := planOf(t, g, id); got != plan {
				t.Error("the draft was replaced")
			}
			want := saidUnhanded
			if when == "before the work" {
				want = saidCancelled
			}
			before := f.asked()
			givesUp("submit_review", submit, want)
			if after := f.asked(); when == "before the work" && after != before {
				t.Errorf("the forge was asked %v, then %v", before, after)
			}
			// It is not submitted: it takes another draft.
			succeeds(t, g, "set_draft", draftFor(id, "third"))
			// The preview of that one is not handed over, so it is not the
			// current one, and neither is the plan of the first draft.
			givesUp("show_draft", map[string]any{"review_id": id}, saidUnhanded)
			r, _ := g.store.Review(id)
			shown, _, err := r.Preview(g.options.Plan)
			if err != nil || shown.PlanID == "" || shown.PlanID == plan {
				t.Fatalf("the plan is %q (%v)", shown.PlanID, err)
			}
			for _, old := range []string{plan, shown.PlanID} {
				if text, failed := through(t, g, context.Background(), "submit_review", map[string]any{"review_id": id, "plan_id": old}, nil, nil); !failed || text != textNotCurrent {
					t.Errorf("a plan that is not the current one: %s", text)
				}
			}
			submit["plan_id"] = planOf(t, g, id)
			succeeds(t, g, "submit_review", submit)
		})
	}
}

// A caller gives up in the middle of a submission: nothing more is asked of
// the forge, and nothing is submitted.
func TestASubmissionEndsWithItsCaller(t *testing.T) {
	for at, want := range map[string][2]int32{"the change": {1, 0}, "the discussion": {1, 1}} {
		f := holding("")
		g := gatewayFor(t, context.Background(), nil, f.Connect)
		id, plan := drafted(t, g)
		req, before := asked(), f.asked()
		f.on = func(call string, _ int32) {
			if call == at {
				req.giveUp()
			}
		}
		submit := map[string]any{"review_id": id, "plan_id": plan}
		if text, failed := through(t, g, req, "submit_review", submit, nil, nil); !failed || text != saidCancelled {
			t.Errorf("given up at %s: %s", at, text)
		}
		after := f.asked()
		if got := [2]int32{after[2] - before[2], after[4] - before[4]}; got != want || after[0] != 1 || after[1] != 1 {
			t.Errorf("given up at %s: asked %v, then %v", at, before, after)
		}
		f.on = nil
		if got := planOf(t, g, id); got != plan {
			t.Errorf("given up at %s: the plan is another one", at)
		}
		succeeds(t, g, "submit_review", submit)
	}
}

// After the end of the server no draft is taken, shown or submitted.
func TestNothingOfADraftIsRecordedAfterTheEnd(t *testing.T) {
	f := holding("")
	life, stop := context.WithCancel(context.Background())
	defer stop()
	g := gatewayFor(t, life, nil, f.Connect)
	id, plan := drafted(t, g)
	before := f.asked()
	stop()
	for tool, tc := range map[string]struct {
		arguments map[string]any
		want      string
	}{
		"set_draft":     {draftFor(id, "second"), saidUnhanded},
		"show_draft":    {map[string]any{"review_id": id}, saidUnhanded},
		"submit_review": {map[string]any{"review_id": id, "plan_id": plan}, saidCancelled},
	} {
		if text, failed := through(t, g, context.Background(), tool, tc.arguments, nil, nil); !failed || text != tc.want {
			t.Errorf("%s after the end: %s", tool, text)
		}
	}
	r, _ := g.store.Review(id)
	if shown, _, err := r.Preview(g.options.Plan); err != nil || shown.Submitted || shown.PlanID != plan || f.asked() != before {
		t.Errorf("after the end the review shows %+v (%v), and the forge was asked %v, then %v", shown, err, before, f.asked())
	}
}

// While one call has the draft of a review, the others are told so and
// change nothing. The review can be read meanwhile, and another review has
// a draft of its own.
func TestOneCallAtATimeHasTheDraft(t *testing.T) {
	f := holding("")
	defer f.letGo()
	g := gatewayFor(t, context.Background(), nil, f.Connect)
	id, plan := drafted(t, g)
	other, _ := drafted(t, g)
	entered := make(chan struct{})
	captures := f.inspect.Load()
	f.on = func(at string, n int32) {
		if at == "the change" && n == captures+1 {
			close(entered)
			<-f.release
		}
	}
	client := clientOf(t, g)
	submit := map[string]any{"review_id": id, "plan_id": plan}
	done := make(chan *mcp.CallToolResult, 1)
	go func() {
		res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "submit_review", Arguments: submit})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	soon(t, "the submission asks for the change", entered)
	for tool, arguments := range map[string]map[string]any{
		"set_draft": draftFor(id, "second"), "show_draft": {"review_id": id}, "submit_review": submit,
	} {
		if text, failed := through(t, g, context.Background(), tool, arguments, nil, nil); !failed || text != textBusy {
			t.Errorf("%s beside a submission: %s", tool, text)
		}
	}
	succeeds(t, g, "list_threads", map[string]any{"review_id": id})
	succeeds(t, g, "set_draft", draftFor(other, "second"))
	f.letGo()
	if res := <-done; res == nil || res.IsError {
		t.Fatalf("the submission: %+v", res)
	}
	if text, failed := through(t, g, context.Background(), "set_draft", draftFor(id, "second"), nil, nil); !failed || text != textSubmitted {
		t.Errorf("after the submission: %s", text)
	}
}
