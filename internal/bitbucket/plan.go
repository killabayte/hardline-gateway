package bitbucket

import "github.com/killabayte/hardline-gateway/internal/forge"

// Plan returns the steps that publish a draft on a pull request: one for
// each comment in the order of the draft, one for the summary, which is a
// comment to Bitbucket, and the verdict last. It asks nobody and sends
// nothing.
func Plan(state forge.State, draft forge.Draft) ([]forge.Step, error) {
	on := forge.ChangeRef{Repo: state.Pin.Repo, Change: state.Pin.Change}
	var steps []forge.Step
	for _, body := range draft.Comments {
		steps = append(steps, forge.Step{Kind: forge.StepComment, On: on, Body: body})
	}
	if draft.Summary != "" {
		steps = append(steps, forge.Step{Kind: forge.StepSummary, On: on, Body: draft.Summary})
	}
	switch draft.Decision {
	case forge.Keep:
	case forge.Approve:
		steps = append(steps, forge.Step{Kind: forge.StepApprove, On: on})
	default:
		return nil, &forge.Refusal{Reason: forge.Unsupported}
	}
	return steps, nil
}
