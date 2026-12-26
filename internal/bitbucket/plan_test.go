package bitbucket_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// A draft becomes the comments in their order, the summary and the
// approval, each on the pull request of the state. A decision that this
// release does not carry out makes no plan at all.
func TestPlan(t *testing.T) {
	state := forge.State{Pin: forge.Pin{Repo: bound, Change: "7"}}
	on := forge.ChangeRef{Repo: bound, Change: "7"}
	comment := func(body string) forge.Step { return forge.Step{Kind: forge.StepComment, On: on, Body: body} }
	summary, approve := forge.Step{Kind: forge.StepSummary, On: on, Body: "s"}, forge.Step{Kind: forge.StepApprove, On: on}
	for name, tc := range map[string]struct {
		draft forge.Draft
		want  []forge.Step
	}{
		"everything":     {forge.Draft{Comments: []string{"b", "a"}, Summary: "s", Decision: forge.Approve}, []forge.Step{comment("b"), comment("a"), summary, approve}},
		"keep":           {forge.Draft{Comments: []string{"a"}, Summary: "s", Decision: forge.Keep}, []forge.Step{comment("a"), summary}},
		"nothing":        {forge.Draft{Decision: forge.Keep}, nil},
		"approval alone": {forge.Draft{Decision: forge.Approve}, []forge.Step{approve}},
	} {
		if steps, err := bitbucket.Plan(state, tc.draft); err != nil || !slices.Equal(steps, tc.want) {
			t.Errorf("%s: Plan = %+v, %v", name, steps, err)
		}
	}
	for _, decision := range []forge.Decision{"", "request_changes", "withdraw_approval", "withdraw_request_changes", "decline", "merge"} {
		steps, err := bitbucket.Plan(state, forge.Draft{Comments: []string{"a"}, Decision: decision})
		var refusal *forge.Refusal
		if !errors.As(err, &refusal) || refusal.Reason != forge.Unsupported || steps != nil {
			t.Errorf("%q: Plan = %+v, %v", decision, steps, err)
		}
	}
}
