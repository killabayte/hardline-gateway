package mcpserver

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// The arguments of set_draft.

// draftInput is the schema of the arguments of set_draft. The tool holds a
// call to the same rules itself.
var draftInput = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"review_id": map[string]any{"type": "string", "description": "The review_id that open_review returned in this session."},
		"comments": map[string]any{
			"type": "array", "maxItems": review.MaxComments,
			"description": "The general comments on the pull request, in the order in which they are published. An empty list is no comment.",
			"items": map[string]any{
				"type":       "object",
				"properties": map[string]any{"body": map[string]any{"type": "string", "description": "The text of the comment, at most 4096 bytes. It is published as it is, with the footer of Hardline under it where the owner has that on."}},
				"required":   []string{"body"}, "additionalProperties": false,
			},
		},
		"summary":  map[string]any{"type": "string", "description": "The comment that explains the decision, at most 4096 bytes. It is published after the other comments and before the approval. An approval needs one. Leave it out for none."},
		"decision": map[string]any{"type": "string", "enum": []forge.Decision{forge.Keep, forge.Approve}, "description": "keep leaves the verdict of the owner as it is. approve approves the pull request as the owner."},
	},
	"required":             []string{"review_id", "comments", "decision"},
	"additionalProperties": false,
}

// members reads one JSON object strictly: a member twice, or one that is not
// among the names, is refused.
func members(value []byte, names ...string) (map[string]jsontext.Value, bool) {
	out := map[string]jsontext.Value{}
	if jsontext.Value(value).Kind() != '{' || json.Unmarshal(value, &out) != nil {
		return nil, false
	}
	for name := range out {
		if !slices.Contains(names, name) {
			return nil, false
		}
	}
	return out, true
}

// textAt reads the member with that name, which has to be there and to be a
// text. A null is none.
func textAt(object map[string]jsontext.Value, name string) (text string, ok bool) {
	value := object[name]
	ok = value.Kind() == '"' && json.Unmarshal(value, &text) == nil
	return text, ok
}

// draftArguments reads the arguments of set_draft. What a later release will
// take is refused by its name, and never taken for something else.
func draftArguments(raw []byte) (id string, draft forge.Draft, err error) {
	bad := func(text said) (string, forge.Draft, error) { return "", forge.Draft{}, text }
	object, ok := members(raw, "review_id", "comments", "summary", "decision")
	if !ok {
		return bad(textArguments)
	}
	id, ok = textAt(object, "review_id")
	decision, given := textAt(object, "decision")
	if !ok || !given || object["comments"].Kind() != '[' {
		return bad(textArguments)
	}

	var entries []jsontext.Value
	if json.Unmarshal(object["comments"], &entries) != nil {
		return bad(textArguments)
	}
	comments := []string{}
	for _, entry := range entries {
		comment, ok := members(entry, "body", "anchor_id", "reply_to")
		if !ok {
			return bad(textArguments)
		}
		_, anchored := comment["anchor_id"]
		_, reply := comment["reply_to"]
		if anchored || reply {
			return bad(textPlacedComment)
		}
		body, ok := textAt(comment, "body")
		if !ok {
			return bad(textArguments)
		}
		comments = append(comments, body)
	}
	var summary *string
	if _, given := object["summary"]; given {
		text, ok := textAt(object, "summary")
		if !ok {
			return bad(textArguments)
		}
		summary = &text
	}

	switch forge.Decision(decision) {
	case forge.Keep, forge.Approve:
	case "request_changes", "withdraw_approval", "withdraw_request_changes", "decline":
		return bad(textLaterDecision)
	default:
		return bad(textArguments)
	}
	draft, err = review.NewDraft(comments, summary, forge.Decision(decision))
	return id, draft, err
}

// The tools.

// atDesk runs work with the draft of a review, which no other call has
// until the result of this one is settled. work returns the value of the
// result and what to do once it was handed over.
func (g *gateway) atDesk(id string, work func(*review.Review) (value any, install func(), err error)) (answer, error) {
	r, ok := g.store.Review(id)
	if !ok {
		return answer{}, said(textNoReview)
	}
	end, ok := r.Begin()
	if !ok {
		return answer{}, said(textBusy)
	}
	kept := false
	defer func() {
		if !kept {
			end()
		}
	}()
	value, install, err := work(r)
	if err != nil {
		return answer{}, err
	}
	kept = true
	return answer{value: value, settle: func(handed bool) {
		defer end()
		if handed {
			install()
		}
	}}, nil
}

func (g *gateway) setDraft(_ context.Context, raw []byte) (answer, error) {
	id, draft, err := draftArguments(raw)
	if err != nil {
		return answer{}, err
	}
	return g.atDesk(id, func(r *review.Review) (any, func(), error) {
		install, err := r.Replace(draft, func(steps []forge.Step) bool { return previewFits(r, steps) })
		if err != nil {
			return nil, nil, err
		}
		return draftOut{ReviewID: r.ID, Comments: len(draft.Comments), Summary: draft.Summary != "", Decision: string(draft.Decision)}, install, nil
	})
}

func (g *gateway) showDraft(_ context.Context, args map[string]string) (answer, error) {
	return g.atDesk(args["review_id"], func(r *review.Review) (any, func(), error) {
		preview, install, err := r.Preview(g.options.Plan)
		if err != nil {
			return nil, nil, err
		}
		return previewOf(r, preview), install, nil
	})
}

// submit checks a plan against the configuration and the forge as they are
// now, and simulates it. It has nothing that could send a change to the
// forge: what it is given to ask the forge with only reads.
func (g *gateway) submit(ctx context.Context, args map[string]string) (answer, error) {
	return g.atDesk(args["review_id"], func(r *review.Review) (any, func(), error) {
		made, record, err := r.Simulate(ctx, args["plan_id"], review.Against{
			Terms: func() (review.Terms, error) { return g.termsNow(r.Terms().Alias) },
			Source: func() (review.Source, error) {
				// The account was verified before the review was opened.
				account, err := g.verified(ctx)
				if err != nil {
					return nil, err
				}
				return readerOf(account, r.Terms().Repo)
			},
		})
		if err != nil {
			return nil, nil, err
		}
		return submissionOf(r, made), record, nil
	})
}

// readerOf returns what reads the changes of one repository.
func readerOf(account Forge, repo forge.Repo) (review.Source, error) {
	source, err := account.Reader(repo)
	if err != nil || source == nil {
		return nil, said(textInternal)
	}
	return source, nil
}

// termsOf returns what the configuration says of a repository. It may write
// an identity in upper case. The adapter takes one spelling.
func termsOf(cfg *config.Config, repository config.Repository) review.Terms {
	account := cfg.Account()
	return review.Terms{
		Location: cfg.Location(), Provider: account.Provider(), Credential: account.Credential(), Actor: strings.ToLower(account.ActorID()),
		Alias: repository.Alias(), Repo: forge.Repo{Name: repository.Name(), ID: strings.ToLower(repository.ID())},
		Mode: string(repository.Mode()), Grants: grantsOf(repository), Disclosure: repository.Disclosure(),
	}
}

// termsNow reads the configuration anew, from the path that the server was
// started with, and returns what it says of a repository by now. The server
// goes on by the configuration that it was started with.
func (g *gateway) termsNow(alias string) (review.Terms, error) {
	cfg, err := config.Load(g.options.Config.Path())
	if err != nil {
		return review.Terms{}, said(textConfiguration)
	}
	repository, err := cfg.Repository(alias)
	if err != nil {
		// No such repository any more, or one that is not bound.
		return review.Terms{}, review.ErrTerms
	}
	return termsOf(cfg, repository), nil
}

// grantsOf returns the actions that the configuration grants for the
// repository, in the fixed order of their names in the configuration.
func grantsOf(repository config.Repository) []string {
	grants := []string{}
	for _, action := range config.Actions() {
		if repository.Permits(action) == nil {
			grants = append(grants, string(action))
		}
	}
	return grants
}

// The results, as they are written.

type draftOut struct {
	ReviewID string `json:"review_id"`
	Comments int    `json:"comments"`
	Summary  bool   `json:"summary"`
	Decision string `json:"decision"`
}

type previewOut struct {
	ReviewID string `json:"review_id"`
	// Submitted: this is what was submitted, and nothing of it changes.
	Submitted bool `json:"submitted"`
	// PlanID is what submit_review takes. There is none where the policy
	// refuses the draft.
	PlanID      string         `json:"plan_id,omitzero"`
	Destination destinationOut `json:"destination"`
	ActorID     string         `json:"actor_id"`
	// ExpectedVerdict is what the account had said of the pull request when
	// that was captured, and has to have said still when the plan is
	// submitted.
	ExpectedVerdict string      `json:"expected_verdict"`
	Mode            string      `json:"mode"`
	Policy          policyOut   `json:"policy"`
	Effects         []effectOut `json:"effects"`
	Coverage        coverageOut `json:"coverage"`
}

// destinationOut is where every effect of a plan goes.
type destinationOut struct {
	Repo         string    `json:"repo"`
	Repository   string    `json:"repository"`
	RepositoryID string    `json:"repository_id"`
	Change       string    `json:"change"`
	Revisions    revisions `json:"revisions"`
}

type policyOut struct {
	Permitted bool     `json:"permitted"`
	Refusals  []string `json:"refusals"`
}

type effectOut struct {
	Step int    `json:"step"`
	Kind string `json:"kind"`
	// Body is the text as it is published, with the footer.
	Body string `json:"body,omitzero"`
}

type submissionOut struct {
	ReviewID string    `json:"review_id"`
	PlanID   string    `json:"plan_id"`
	Mode     string    `json:"mode"`
	Steps    []stepOut `json:"steps"`
}

type stepOut struct {
	Step    int    `json:"step"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
}

func previewOf(r *review.Review, preview review.Preview) previewOut {
	terms := r.Terms()
	out := previewOut{
		ReviewID: r.ID, Submitted: preview.Submitted, PlanID: preview.PlanID,
		Destination: destinationOut{Repo: terms.Alias, Repository: r.Pin.Repo.Name, RepositoryID: r.Pin.Repo.ID, Change: r.Pin.Change, Revisions: revisionsOf(r.Pin)},
		ActorID:     r.Actor, ExpectedVerdict: string(r.Verdict), Mode: terms.Mode,
		Policy: policyOut{Permitted: len(preview.Objections) == 0, Refusals: []string{}}, Effects: []effectOut{}, Coverage: coverageOf(preview.Coverage),
	}
	for _, objection := range preview.Objections {
		out.Policy.Refusals = append(out.Policy.Refusals, string(objection))
	}
	for i, step := range preview.Steps {
		out.Effects = append(out.Effects, effectOut{Step: i + 1, Kind: string(step.Kind), Body: step.Body})
	}
	return out
}

func submissionOf(r *review.Review, made review.Submission) submissionOut {
	out := submissionOut{ReviewID: r.ID, PlanID: made.PlanID, Mode: made.Mode, Steps: []stepOut{}}
	for i, kind := range made.Steps {
		out.Steps = append(out.Steps, stepOut{Step: i + 1, Kind: string(kind), Outcome: review.Simulated})
	}
	return out
}

// previewFits reports whether an answer has room for the preview of those
// steps, whatever the policy and the coverage say by the time that it is
// asked for. Of no steps it is the preview of the empty draft, which every
// review begins with.
func previewFits(r *review.Review, steps []forge.Step) bool {
	out := previewOf(r, review.Preview{Steps: steps, Objections: review.Objections(), PlanID: strings.Repeat("f", review.PlanWidth)})
	out.Coverage = widestCoverage
	_, size, err := result(out)
	return err == nil && size <= ownLimit
}

// draftText returns what a tool says of a failure of the draft, the preview
// or the submission of a review, and nothing for any other failure.
func draftText(err error) string {
	for _, known := range []struct {
		err  error
		text string
	}{
		{review.ErrDraftText, textDraftText},
		{review.ErrDraftCount, textDraftCount},
		{review.ErrDraftWide, textDraftWide},
		{review.ErrSubmitted, textSubmitted},
		{review.ErrOtherPlan, textSubmitted},
		{review.ErrLive, textLive},
		{review.ErrNotCurrent, textNotCurrent},
		{review.ErrTerms, textTerms},
		{review.ErrPinMoved, textPinMoved},
		{review.ErrAuthorMoved, textAuthorMoved},
		{review.ErrVerdictMoved, textVerdictMoved},
		{review.ErrDiscussionMoved, textDiscussionMoved},
		{review.ErrPolicy, textPolicy},
	} {
		if errors.Is(err, known.err) {
			return known.text
		}
	}
	return ""
}
