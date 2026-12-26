package review

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

const (
	// MaxComments is how many comments one draft has at most, the summary
	// among them.
	MaxComments = 10
	// MaxText is how many bytes of UTF-8 one text of a draft has at most,
	// before the footer.
	MaxText = 4 << 10
	// Footer says in every published text who wrote it, where the owner has
	// not switched that off.
	Footer = "Reviewed with an AI agent on behalf of the account owner."
	// ModeDryRun is the mode in which a submission is simulated.
	ModeDryRun = "dry-run"

	// The grants that this release knows how to use.
	grantComment = "comment"
	grantApprove = "approve"
)

// The failures of an operation on a draft. Their texts are written here and
// hold nothing that anybody sent.
var (
	ErrDraftText  = errors.New("a text of the draft shows nothing, is too long or is no text")
	ErrDraftCount = errors.New("the draft has more comments than one may have")
	// ErrDraftWide: the preview of the draft does not fit one answer.
	ErrDraftWide = errors.New("the preview of the draft is larger than one answer may be")
	// ErrSubmitted: the review was submitted, and nothing of it changes.
	ErrSubmitted = errors.New("the review was submitted")
	// ErrPlan: the steps of the adapter are not what the draft asks for.
	ErrPlan = errors.New("the plan is not that of the draft")
)

// Terms are what the configuration of the owner says that a publication
// depends on: where it stands, whose account it is, and what it grants for
// the repository of the review.
type Terms struct {
	Location   string // the one name of the configuration file
	Provider   string
	Credential string // the store of the credential, never the credential
	Actor      string // the identity of the account, in lower case
	Alias      string
	Repo       forge.Repo // with the identity in lower case
	Mode       string
	Grants     []string // the names of the granted actions, in any order
	Disclosure bool
}

// same reports whether the two say the same. The order of the grants says
// nothing.
func (t Terms) same(as Terms) bool {
	return t.Location == as.Location && t.Provider == as.Provider && t.Credential == as.Credential && t.Actor == as.Actor &&
		t.Alias == as.Alias && t.Repo == as.Repo && t.Mode == as.Mode && t.Disclosure == as.Disclosure &&
		slices.Equal(sorted(t.Grants), sorted(as.Grants))
}

func (t Terms) grant(action string) bool { return slices.Contains(t.Grants, action) }

func sorted(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return names
}

// shows reports whether a reader sees the character: a letter, a digit, a
// sign or a symbol. Space, control and formatting characters show nothing,
// and neither do marks without what they stand on, nor the letters and the
// one symbol that Unicode has for an empty place.
func shows(r rune) bool {
	const brailleBlank = '\u2800'
	return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) && r != brailleBlank
}

// NewDraft returns the draft with those texts, exactly as they are. A
// summary that is nil is none. A text that is given has to have a character
// that shows.
func NewDraft(comments []string, summary *string, decision forge.Decision) (forge.Draft, error) {
	draft := forge.Draft{Comments: slices.Clone(comments), Decision: decision}
	if summary != nil {
		if *summary == "" {
			return forge.Draft{}, ErrDraftText
		}
		draft.Summary = *summary
	}
	if err := check(draft); err != nil {
		return forge.Draft{}, err
	}
	return draft, nil
}

// check holds a draft to the rules for its texts, their number and its
// decision. An empty summary is none.
func check(draft forge.Draft) error {
	texts := slices.Clone(draft.Comments)
	if draft.Summary != "" {
		texts = append(texts, draft.Summary)
	}
	if len(texts) > MaxComments {
		return ErrDraftCount
	}
	for _, text := range texts {
		if len(text) > MaxText || !utf8.ValidString(text) || strings.ContainsRune(text, 0) || !strings.ContainsFunc(text, shows) {
			return ErrDraftText
		}
	}
	if draft.Decision != forge.Keep && draft.Decision != forge.Approve {
		return &forge.Refusal{Reason: forge.Unsupported}
	}
	return nil
}

// rendered returns the draft with the texts as they are published: with the
// footer under every one of them, or word for word as they were given. What
// a text says itself makes no difference.
func rendered(draft forge.Draft, disclosure bool) forge.Draft {
	if !disclosure {
		return draft
	}
	out := forge.Draft{Decision: draft.Decision}
	for _, body := range draft.Comments {
		out.Comments = append(out.Comments, body+"\n\n"+Footer)
	}
	if draft.Summary != "" {
		out.Summary = draft.Summary + "\n\n" + Footer
	}
	return out
}

// steps returns what a rendered draft asks for, one step for each effect:
// the comments in their order, the summary, the verdict.
func steps(on forge.ChangeRef, draft forge.Draft) []forge.Step {
	var out []forge.Step
	for _, body := range draft.Comments {
		out = append(out, forge.Step{Kind: forge.StepComment, On: on, Body: body})
	}
	if draft.Summary != "" {
		out = append(out, forge.Step{Kind: forge.StepSummary, On: on, Body: draft.Summary})
	}
	if draft.Decision == forge.Approve {
		out = append(out, forge.Step{Kind: forge.StepApprove, On: on})
	}
	return out
}

// Planner turns a draft into the steps of a provider. It asks nobody. Of
// what the change says of itself it is given the author alone.
type Planner func(state forge.State, draft forge.Draft) ([]forge.Step, error)

// Objection is one reason of the policy why a plan may not be submitted.
type Objection string

const (
	NothingToSubmit     Objection = "nothing_to_submit"
	AuthorNotKnown      Objection = "author_unknown"
	OwnChange           Objection = "own_change"
	CommentNotPermitted Objection = "comment_not_permitted"
	ApproveNotPermitted Objection = "approve_not_permitted"
	AlreadyApproved     Objection = "already_approved"
	WithdrawalRequired  Objection = "withdrawal_required"
	SummaryRequired     Objection = "summary_required"
	IncompleteCoverage  Objection = "incomplete_coverage"
)

// Objections returns every objection that there is, in the order in which a
// preview has them.
func Objections() []Objection {
	return []Objection{NothingToSubmit, AuthorNotKnown, OwnChange, CommentNotPermitted, ApproveNotPermitted, AlreadyApproved, WithdrawalRequired, SummaryRequired, IncompleteCoverage}
}

// objections evaluates the policy: what stands against submitting the draft
// under the terms, given who wrote the change, what the account has said of
// it and what was read of it. It is the one place where that is decided,
// for a preview and for a submission alike.
func objections(terms Terms, draft forge.Draft, by Authorship, verdict forge.Verdict, coverage Coverage) []Objection {
	comments := len(draft.Comments) > 0 || draft.Summary != ""
	approve := draft.Decision == forge.Approve
	if !comments && !approve {
		return []Objection{NothingToSubmit}
	}
	stands := map[Objection]bool{
		AuthorNotKnown:      by == AuthorUnknown,
		OwnChange:           by == AuthorSelf,
		CommentNotPermitted: comments && !terms.grant(grantComment),
		ApproveNotPermitted: approve && !terms.grant(grantApprove),
		AlreadyApproved:     approve && verdict == forge.VerdictApproved,
		// Any verdict but these two is one that an approval would replace.
		WithdrawalRequired: approve && verdict != forge.VerdictApproved && verdict != forge.VerdictNone,
		SummaryRequired:    approve && draft.Summary == "",
		IncompleteCoverage: approve && !coverage.Complete,
	}
	var out []Objection
	for _, objection := range Objections() {
		if stands[objection] {
			out = append(out, objection)
		}
	}
	return out
}

// Preview is what a submission of the draft would do.
type Preview struct {
	// Steps are the effects in their order, with the texts as they are
	// published.
	Steps      []forge.Step
	Coverage   Coverage
	Objections []Objection
	// PlanID names the plan. It is empty where anything stands against it.
	PlanID string
	// Submitted: this is the preview that was submitted.
	Submitted bool
}

// clone returns a preview that shares nothing with this one. What the review
// keeps of a preview and what it hands out are never the same.
func (p Preview) clone() Preview {
	p.Steps, p.Objections = slices.Clone(p.Steps), slices.Clone(p.Objections)
	p.Coverage.Unread, p.Coverage.Discussion.Gaps = slices.Clone(p.Coverage.Unread), slices.Clone(p.Coverage.Discussion.Gaps)
	return p
}

// Begin takes the draft of the review for one operation, up to the end of
// its settlement. ok is false while another operation has it. end gives it
// back, and has to be called.
//
// Whoever has it alone changes the draft, previews it or submits it. So no
// older preview can become the current one after the draft was replaced, and
// no two submissions pass the same checks. The pages of the review are read
// without it.
func (r *Review) Begin() (end func(), ok bool) {
	if !r.desk.TryLock() {
		return nil, false
	}
	return r.desk.Unlock, true
}

// Terms returns what the review was opened under.
func (r *Review) Terms() Terms {
	terms := r.terms
	terms.Grants = slices.Clone(terms.Grants)
	return terms
}

// Replace returns what puts the draft in the place of the one that the
// review has, whole, and forgets the preview, also where the two are equal.
// Nothing has changed before that is called. fits says whether an answer
// has room for the preview of the steps. A draft that breaks the rules of
// NewDraft is refused, wherever it comes from.
//
// The caller has the draft of the review by Begin.
func (r *Review) Replace(draft forge.Draft, fits func([]forge.Step) bool) (install func(), err error) {
	if r.submission != nil {
		return nil, ErrSubmitted
	}
	draft.Comments = slices.Clone(draft.Comments)
	if err := check(draft); err != nil {
		return nil, err
	}
	if !fits(steps(r.on(), rendered(draft, r.terms.Disclosure))) {
		return nil, ErrDraftWide
	}
	return func() { r.draft, r.current = draft, nil }, nil
}

// Preview returns what a submission of the draft would do, and what makes
// its plan the current one. A plan that anything stands against has no
// identifier and never becomes current: after its preview there is none. Of
// a review that was submitted it is what was submitted.
//
// It works from the capture, from what was delivered by now and from the
// terms of the review. The caller has the draft of the review by Begin.
func (r *Review) Preview(plan Planner) (preview Preview, install func(), err error) {
	if r.submission != nil {
		return r.submission.Shown.clone(), func() {}, nil
	}
	// What is published is what the draft asks for, all of it, in its order
	// and nothing else, whatever the adapter makes of it. So the steps are
	// made here before the adapter is asked, it gets a draft of its own to
	// work with, and its answer is compared and not kept.
	asked := rendered(r.draft, r.terms.Disclosure)
	want := steps(r.on(), asked)
	asked.Comments = slices.Clone(asked.Comments)
	made, err := plan(forge.State{Pin: r.Pin, Verdict: r.Verdict, Meta: forge.Meta{Author: r.Author}}, asked)
	if err != nil {
		return Preview{}, nil, err
	}
	if !slices.Equal(made, want) {
		return Preview{}, nil, ErrPlan
	}
	preview = Preview{Steps: want, Coverage: r.Coverage()}
	preview.Objections = objections(r.terms, r.draft, r.Authorship(), r.Verdict, preview.Coverage)
	if len(preview.Objections) > 0 {
		return preview, func() { r.current = nil }, nil
	}
	preview.PlanID = planID(r.terms, r.Pin, r.Verdict, want)
	kept := preview.clone()
	return preview, func() { r.current = &kept }, nil
}

// on names the change of the review.
func (r *Review) on() forge.ChangeRef {
	return forge.ChangeRef{Repo: r.Pin.Repo, Change: r.Pin.Change}
}

// planKind begins the identifier of a plan, and PlanWidth is its length.
const (
	planKind  = "plan_"
	PlanWidth = len(planKind) + 2*sha256.Size
)

// planID names a plan by everything that it depends on: SHA-256 over
//
//	"hardline plan 1", the provider, the account,
//	the pin: repository name and identity, change, source, destination,
//	    source branch, target branch, semantics, base,
//	the verdict that the account is expected to have,
//	the mode, the number of grants, the grants in alphabetical order, the
//	    disclosure as "on" or "off",
//	the number of steps, and of each step its kind, the repository name and
//	    identity, the change and the text.
//
// Every text is preceded by its length in bytes and every number stands
// alone, each as eight bytes, the highest first. So no two different plans
// are written alike.
//
// It has no handle of the review, no coverage, no time and nothing of the
// process: the same plan has the same name in every process. That a plan
// was previewed is known to the review and is not shown by its name.
func planID(terms Terms, pin forge.Pin, verdict forge.Verdict, steps []forge.Step) string {
	d := digest{sha256.New()}
	d.text("hardline plan 1", terms.Provider, terms.Actor,
		pin.Repo.Name, pin.Repo.ID, pin.Change, pin.Source, pin.Destination, pin.SourceBranch, pin.TargetBranch, string(pin.Semantics), pin.Base,
		string(verdict), terms.Mode)
	d.number(int64(len(terms.Grants)))
	d.text(sorted(terms.Grants)...)
	d.text(map[bool]string{true: "on", false: "off"}[terms.Disclosure])
	d.number(int64(len(steps)))
	for _, step := range steps {
		d.text(string(step.Kind), step.On.Repo.Name, step.On.Repo.ID, step.On.Change, step.Body)
	}
	return planKind + hex.EncodeToString(d.Sum(nil))
}

// digest writes texts and numbers into a hash so that where one ends and
// the next begins is a part of what is hashed.
type digest struct{ hash.Hash }

func (d digest) number(n int64) {
	var bytes [8]byte
	binary.BigEndian.PutUint64(bytes[:], uint64(n))
	d.Write(bytes[:])
}

func (d digest) text(texts ...string) {
	for _, text := range texts {
		d.number(int64(len(text)))
		d.Write([]byte(text))
	}
}
