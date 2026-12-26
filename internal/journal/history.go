// Package journal keeps what was submitted: a file for each change, which is
// only ever added to, private to the user and shared by every Hardline
// process of that user.
//
// The state of a submission is never written down. It is derived from the
// records, by one set of rules, for whoever asks: the submission that is
// under way, a later one that must not repeat it, and the owner who looks at
// the history. A record that these rules do not allow at its place is not
// written, and a file that has one is not relied on.
//
// The package sends nothing and knows no provider.
package journal

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Outcome is what is known of the effect of one step.
type Outcome string

const (
	// Simulated: nothing was sent, because the repository is in dry-run.
	Simulated Outcome = "simulated"
	Confirmed Outcome = "confirmed"
	// Rejected: the provider definitely refused, and nothing took effect.
	Rejected Outcome = "rejected"
	// Unknown: the step may have taken effect.
	Unknown Outcome = "unknown"
	// NotAttempted: nothing was sent for the step.
	NotAttempted Outcome = "not_attempted"
)

// Reason says why an outcome is not known, or why a step that was to be sent
// was not.
type Reason string

const (
	// NoAnswer: the step was sent, or may have been, and failed without an
	// answer that settles it.
	NoAnswer Reason = "no_answer"
	// InvalidReceipt: the answer does not say what it has to.
	InvalidReceipt Reason = "invalid_receipt"
	// Unrecorded: the journal has the intent and no outcome. The process
	// ended in between, or could not write the outcome.
	Unrecorded Reason = "unrecorded"
	// Cancelled: whoever submitted gave up, or the server was stopped,
	// before the step was sent.
	Cancelled Reason = "cancelled"
)

// Stop says why a submission sent nothing more.
type Stop string

const (
	StopSimulated  Stop = "simulated"
	StopCompleted  Stop = "completed" // every step is confirmed
	StopRejected   Stop = "rejected"
	StopUncertain  Stop = "uncertain"
	StopCancelled  Stop = "cancelled"
	StopClosed     Stop = "closed"
	StopMoved      Stop = "moved" // other revisions, or another repository
	StopAuthor     Stop = "author_moved"
	StopVerdict    Stop = "verdict_moved"
	StopDiscussion Stop = "discussion_moved"
	StopUnreadable Stop = "unreadable" // the change could not be checked

	// StopInterrupted: the journal has no end of the submission. It is
	// never written.
	StopInterrupted Stop = "interrupted"
	// StopJournal: the submission could not go on recording. It is what the
	// process says that saw it, and is never written either.
	StopJournal Stop = "journal_failed"
)

// between are the reasons to stop between two steps.
var between = []Stop{StopCancelled, StopClosed, StopMoved, StopAuthor, StopVerdict, StopDiscussion, StopUnreadable}

// Finding is what the owner established of a step whose outcome was unknown.
type Finding string

const (
	FoundPublished    Finding = "published"
	FoundNotPublished Finding = "not-published"
)

// Result is what became of a submission as a whole.
type Result string

const (
	ResultSimulated Result = "simulated"
	// ResultPublished: every effect took place.
	ResultPublished Result = "published"
	// ResultPartial: some effects took place, and the others did not.
	ResultPartial Result = "partial"
	// ResultRejected: nothing took effect, and the provider refused a step.
	ResultRejected Result = "rejected"
	// ResultUncertain: it is not known whether one of the effects took
	// place.
	ResultUncertain Result = "uncertain"
	// ResultNotAttempted: nothing was sent.
	ResultNotAttempted Result = "not_attempted"
	// ResultNotPublished: something was sent, and the owner found that it
	// did not take effect.
	ResultNotPublished Result = "not_published"
)

// Coverage is what had been captured and delivered of a review when its plan
// was submitted.
type Coverage struct {
	Files              int  `json:"files"`
	FilesWithGaps      int  `json:"files_with_gaps"`
	PatchesDelivered   int  `json:"patches_delivered"`
	UnreadFiles        int  `json:"unread_files"`
	DiscussionCaptured bool `json:"discussion_captured"` // whole
	Pages              int  `json:"discussion_pages"`
	PagesDelivered     int  `json:"discussion_pages_delivered"`
	Complete           bool `json:"complete"`
}

// Header is what a submission begins with.
type Header struct {
	Plan Plan
	// Alias is the name that the owner gave the repository.
	Alias string
	// Author is the identity of the account that wrote the change.
	Author   string
	Coverage Coverage
}

// Step is what is known of one step of a submission.
type Step struct {
	Outcome Outcome
	// RemoteID is the provider's identity of the comment that was
	// published.
	RemoteID string
	Reason   Reason
	// Finding is what the owner established, and Found when. The outcome
	// stays what it was.
	Finding Finding
	Found   time.Time
}

// Unresolved reports whether the step may have taken effect and nobody has
// established it.
func (s Step) Unresolved() bool { return s.Outcome == Unknown && s.Finding == "" }

// Published reports whether the step is established to have taken effect.
func (s Step) Published() bool { return s.Outcome == Confirmed || s.Finding == FoundPublished }

// Submission is one submission as the records tell it.
type Submission struct {
	ID string
	At time.Time
	// PlanID names the plan.
	PlanID string
	Header
	// Steps say of each step of the plan what is known of it.
	Steps []Step
	// Ended is when the end was recorded, and zero where none was.
	Ended        time.Time
	Stop         Stop
	Verification *Verification

	// intents is how many steps have a recorded intent, and waiting that
	// the last of them has no outcome.
	intents int
	waiting bool
}

// Clone returns a submission that shares nothing with this one.
func (s Submission) Clone() Submission {
	s.Plan, s.Steps = s.Plan.clone(), slices.Clone(s.Steps)
	if s.Verification != nil {
		v := s.Verification.clone()
		s.Verification = &v
	}
	return s
}

// Live reports whether the submission could publish.
func (s Submission) Live() bool { return s.Plan.Mode == Live }

// Result returns what became of the submission as a whole. It says nothing
// of the verification.
func (s Submission) Result() Result {
	if !s.Live() {
		if s.Stop == StopSimulated {
			return ResultSimulated
		}
		return ResultNotAttempted
	}
	published, rejected, refuted := 0, 0, 0
	for _, step := range s.Steps {
		switch {
		case step.Unresolved():
			return ResultUncertain
		case step.Published():
			published++
		case step.Outcome == Rejected:
			rejected++
		case step.Finding == FoundNotPublished:
			refuted++
		}
	}
	switch {
	case published == len(s.Steps):
		return ResultPublished
	case published > 0:
		return ResultPartial
	case rejected > 0:
		return ResultRejected
	case refuted > 0:
		return ResultNotPublished
	default:
		return ResultNotAttempted
	}
}

// Unresolved returns the number of the step whose outcome nobody has
// established, counted from one. There is at most one.
func (s Submission) Unresolved() (step int, ok bool) {
	for i, step := range s.Steps {
		if step.Unresolved() {
			return i + 1, true
		}
	}
	return 0, false
}

// Protects reports whether the plan of the submission must not be sent
// again: one of its effects took place, or may have.
func (s Submission) Protects() bool {
	return slices.ContainsFunc(s.Steps, func(step Step) bool { return step.Published() || step.Unresolved() })
}

// History is what the journal of one change says.
type History struct {
	// file is the name of the journal, which every plan in it has to lead
	// to.
	file        string
	records     int
	submissions []Submission
	// open is the submission that further records may belong to, and
	// unresolved the one that has a step without an established outcome.
	// Each is negative for none.
	open, unresolved int
	// ids says where each submission is, and protected which submission
	// protects a plan. comments are the remote identities of the confirmed
	// comments.
	ids       map[string]int
	protected map[string]int
	comments  map[string]bool
}

func newHistory(file string) *History {
	return &History{file: file, open: -1, unresolved: -1, ids: map[string]int{}, protected: map[string]int{}, comments: map[string]bool{}}
}

// Submissions returns every submission, the oldest first.
func (h *History) Submissions() []Submission {
	out := make([]Submission, len(h.submissions))
	for i, s := range h.submissions {
		out[i] = s.Clone()
	}
	return out
}

// Submission returns the submission with the identifier.
func (h *History) Submission(id string) (Submission, bool) {
	i, ok := h.ids[id]
	if !ok {
		return Submission{}, false
	}
	return h.submissions[i].Clone(), true
}

// Protected returns the submission that stands against sending the plan
// again, whatever was submitted after it.
func (h *History) Protected(plan string) (Submission, bool) {
	i, ok := h.protected[plan]
	if !ok {
		return Submission{}, false
	}
	return h.submissions[i].Clone(), true
}

// Unresolved returns the submission that has a step whose outcome nobody
// has established, and the number of the step. Nothing else is submitted for
// the change while there is one.
func (h *History) Unresolved() (s Submission, step int, ok bool) {
	if h.unresolved < 0 {
		return Submission{}, 0, false
	}
	s = h.submissions[h.unresolved].Clone()
	step, ok = s.Unresolved()
	return s, step, ok
}

// Published reports whether an earlier step was confirmed to have made the
// comment with that identity.
func (h *History) Published(remoteID string) bool { return h.comments[remoteID] }

func illegal(problem string) error { return errors.New(problem) }

// apply takes the next record into the history, or says why it cannot be
// the next one. Then the history is as it was.
func (h *History) apply(r record) error {
	at, err := r.time()
	if err != nil {
		return illegal("its time is not one")
	}
	if r.Seq != h.records+1 {
		return illegal("its number is not the next one")
	}
	if !ValidID(r.Submission) {
		return illegal("it names no submission")
	}
	index, known := h.ids[r.Submission]
	if r.Kind != kindSubmission && !known {
		return illegal("its submission is not in the journal")
	}
	var s Submission
	if known {
		s = h.submissions[index].Clone()
	}
	underWay := known && index == h.open

	switch r.Kind {
	case kindSubmission:
		if known {
			return illegal("its submission is in the journal already")
		}
		if r.Header == nil {
			return errForm
		}
		header := r.Header.read()
		if err := header.check(); err != nil {
			return err
		}
		if header.Plan.ID() != r.Header.PlanID {
			return illegal("the identifier is not that of the plan")
		}
		if header.Plan.Key().file() != h.file {
			return illegal("it belongs to the journal of another change")
		}
		if h.unresolved >= 0 {
			return illegal("a submission follows a step without an established outcome")
		}
		if _, protected := h.protected[r.Header.PlanID]; protected && header.Plan.Mode == Live {
			return illegal("a plan is submitted again that took effect")
		}
		s = Submission{ID: r.Submission, At: at, PlanID: r.Header.PlanID, Header: header, Stop: StopInterrupted}
		for range header.Plan.Steps {
			s.Steps = append(s.Steps, Step{Outcome: NotAttempted})
		}
		index = len(h.submissions)
		h.submissions = append(h.submissions, s)
		h.ids[s.ID], h.open = index, index

	case kindIntent:
		switch {
		case !underWay || !s.Live() || s.waiting:
			return illegal("an intent stands where none can")
		case s.intents > 0 && s.Steps[s.intents-1].Outcome != Confirmed:
			return illegal("an intent follows a step that was not confirmed")
		case r.Step != s.intents+1 || r.Step > len(s.Steps):
			return illegal("an intent is not that of the next step")
		case s.intents == 0 && !at.Equal(s.At):
			return illegal("the first intent was not recorded with its submission")
		}
		s.Steps[s.intents] = Step{Outcome: Unknown, Reason: Unrecorded}
		s.intents, s.waiting = s.intents+1, true

	case kindOutcome:
		if !underWay || !s.waiting || r.Step != s.intents {
			return illegal("an outcome stands where none can")
		}
		if err := h.checkOutcome(s.Plan.Steps[r.Step-1].Kind, r); err != nil {
			return err
		}
		s.Steps[r.Step-1] = Step{Outcome: r.Outcome, RemoteID: r.RemoteID, Reason: r.Reason}
		s.waiting = false
		if r.RemoteID != "" {
			h.comments[r.RemoteID] = true
		}

	case kindEnd:
		if !underWay || s.waiting {
			return illegal("an end stands where none can")
		}
		if !s.Live() && !at.Equal(s.At) {
			return illegal("the end of a simulation was not recorded with it")
		}
		if err := s.checkEnd(r); err != nil {
			return err
		}
		s.Ended, s.Stop = at, r.Stop
		if !s.Live() {
			for i := range s.Steps {
				s.Steps[i] = Step{Outcome: Simulated}
			}
		}
		if r.Verification != nil {
			v := r.Verification.clone()
			s.Verification = &v
		}
		h.open = -1

	case kindReconciled:
		if r.Finding != FoundPublished && r.Finding != FoundNotPublished {
			return illegal("the finding of the owner is none that there is")
		}
		if r.Step < 1 || r.Step > len(s.Steps) || !s.Steps[r.Step-1].Unresolved() {
			return illegal("a finding is not on a step without an established outcome")
		}
		s.Steps[r.Step-1].Finding, s.Steps[r.Step-1].Found = r.Finding, at
		// The process of whatever was under way is gone.
		h.open = -1

	default:
		return errForm
	}

	h.records++
	h.submissions[index] = s
	if s.Protects() {
		h.protected[s.PlanID] = index
	} else if h.protected[s.PlanID] == index {
		delete(h.protected, s.PlanID)
	}
	if _, ok := s.Unresolved(); ok {
		h.unresolved = index
	} else if h.unresolved == index {
		h.unresolved = -1
	}
	return nil
}

func (h *History) checkOutcome(kind forge.StepKind, r record) error {
	comment := kind != forge.StepApprove
	switch {
	case r.Outcome == Confirmed && r.Reason == "" && !comment && r.RemoteID == "":
	case r.Outcome == Confirmed && r.Reason == "" && comment && ValidRemoteID(r.RemoteID) && !h.comments[r.RemoteID]:
	case r.Outcome == Rejected && r.Reason == "" && r.RemoteID == "":
	case r.Outcome == Unknown && (r.Reason == NoAnswer || r.Reason == InvalidReceipt) && r.RemoteID == "":
	case r.Outcome == NotAttempted && r.Reason == Cancelled && r.RemoteID == "":
	default:
		return illegal("an outcome is none that the step can have")
	}
	return nil
}

func (s Submission) checkEnd(r record) error {
	bad := illegal("an end does not fit the steps before it")
	if !s.Live() {
		if r.Stop != StopSimulated || r.Verification != nil {
			return bad
		}
		return nil
	}
	if s.intents == 0 || r.Verification == nil {
		return bad
	}
	want := between
	switch last := s.Steps[s.intents-1].Outcome; {
	case last == Rejected:
		want = []Stop{StopRejected}
	case last == Unknown:
		want = []Stop{StopUncertain}
	case last == NotAttempted:
		want = []Stop{StopCancelled}
	case s.intents == len(s.Steps):
		want = []Stop{StopCompleted}
	}
	if !slices.Contains(want, r.Stop) {
		return bad
	}
	if !s.Explains(r.Stop, *r.Verification) {
		return illegal("a verification does not fit the end of its submission")
	}
	return nil
}

// Approves reports whether the plan has an approval.
func (p Plan) Approves() bool {
	return slices.ContainsFunc(p.Steps, func(step forge.Step) bool { return step.Kind == forge.StepApprove })
}

// check says whether a submission can begin with the header: whether this
// release could have admitted its plan under some configuration.
func (h Header) check() error {
	bad := illegal("its plan is none that Hardline makes")
	p := h.Plan
	// What the owner configured, by the rules of the configuration. A review
	// has the identities in lower case, and a plan its grants in order.
	if !config.Admits(p.Provider, p.Actor, h.Alias, p.Pin.Repo.Name, p.Pin.Repo.ID, config.Mode(p.Mode), p.Grants) ||
		p.Actor != strings.ToLower(p.Actor) || p.Pin.Repo.ID != strings.ToLower(p.Pin.Repo.ID) || !slices.IsSorted(p.Grants) {
		return bad
	}
	// What the provider said. Its own forms are not known here.
	for _, text := range []string{p.Pin.Change, p.Pin.Source, p.Pin.Destination, h.Author} {
		if text == "" {
			return bad
		}
	}
	if p.Pin.Semantics != forge.Topic || !validVerdict(p.Verdict) || len(p.Steps) == 0 || h.Author == p.Actor || !h.Fits() {
		return bad
	}
	// The comments, at most one summary, at most one approval.
	order := map[forge.StepKind]int{forge.StepComment: 1, forge.StepSummary: 2, forge.StepApprove: 3}
	last, comments, summary := 0, 0, false
	for _, step := range p.Steps {
		place := order[step.Kind]
		if place == 0 || place < last || place == last && step.Kind != forge.StepComment {
			return bad
		}
		if step.Kind == forge.StepApprove {
			if step.Body != "" || !summary || p.Verdict != forge.VerdictNone || !h.Coverage.Complete || !slices.Contains(p.Grants, GrantApprove) {
				return bad
			}
		} else {
			comments++
			if !published(step.Body, p.Disclosure) || comments > MaxComments || !slices.Contains(p.Grants, GrantComment) {
				return bad
			}
		}
		summary = summary || step.Kind == forge.StepSummary
		if step.On != (forge.ChangeRef{Repo: p.Pin.Repo, Change: p.Pin.Change}) {
			return bad
		}
		last = place
	}
	c := h.Coverage
	for _, n := range []int{c.Files, c.FilesWithGaps, c.PatchesDelivered, c.UnreadFiles, c.Pages, c.PagesDelivered} {
		if n < 0 {
			return bad
		}
	}
	// A discussion without a comment has a page as well.
	if c.Files > MaxFiles || c.Pages > MaxTalk || c.Pages == 0 || c.PagesDelivered > c.Pages || c.PatchesDelivered > c.Files || c.UnreadFiles > c.Files-c.PatchesDelivered || c.FilesWithGaps > c.Files || c.FilesWithGaps < c.withoutPages() ||
		c.Complete != (c.FilesWithGaps == 0 && c.PatchesDelivered == c.Files && c.DiscussionCaptured && c.PagesDelivered == c.Pages) {
		return bad
	}
	// The numbers are in their bounds here.
	if h.Opening() > MaxAnswer {
		return bad
	}
	return nil
}

const idKind = "submission_"

// ValidID reports whether a text can be the identifier of a submission: 128
// random bits in hexadecimal digits after the name of the kind.
func ValidID(id string) bool {
	bits, ok := strings.CutPrefix(id, idKind)
	return ok && len(bits) == 32 && strings.Trim(bits, "0123456789abcdef") == ""
}

// maxIdentity is how long an identity of the provider is at most that goes
// into a record after the first.
const maxIdentity = 256

// ValidRemoteID reports whether a text can be the identity of something at
// the provider: letters, digits and signs that need no escape anywhere.
func ValidRemoteID(id string) bool {
	if id == "" || len(id) > maxIdentity {
		return false
	}
	for _, c := range []byte(id) {
		if c <= ' ' || c > '~' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}
