package journal

import (
	"slices"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Subject is one thing that is looked at once a submission is over.
type Subject string

const (
	// State: whether the change is open.
	State Subject = "state"
	// Revisions: the whole pin, the names of the branches included.
	Revisions  Subject = "revisions"
	Author     Subject = "author"
	Verdict    Subject = "verdict"
	Comparison Subject = "comparison"
	// Comments: those that the submission published.
	Comments Subject = "comments"
	// Discussion: what others say, where the submission has an approval.
	Discussion Subject = "discussion"
	// Outcomes: a step whose outcome is not known. Nothing that is seen at
	// the provider settles it.
	Outcomes Subject = "outcomes"
)

var subjects = []Subject{State, Revisions, Author, Verdict, Comparison, Comments, Discussion, Outcomes}

// Verified is how a verification came out.
type Verified string

const (
	// VerifiedSame: everything was seen, and it agrees with what was
	// reviewed and what was confirmed.
	VerifiedSame Verified = "verified"
	// VerifiedChanged: something was seen that contradicts it.
	VerifiedChanged Verified = "changed"
	// VerifiedNot: something was not seen, and nothing contradicts.
	VerifiedNot Verified = "unverified"
)

// Verification is what was seen at the provider after a submission. It never
// changes what is known of a step.
type Verification struct {
	Result Verified `json:"result"`
	// Differs is what was seen to be otherwise, and Missing what could not
	// be seen.
	Differs []Subject `json:"differs"`
	Missing []Subject `json:"missing"`
	// Observed is what the change was each time that its revisions or the
	// verdict of the account were otherwise, in the order in which it was
	// seen: when the submission stopped for it, and afterwards. Two that are
	// the same are one.
	Observed []Observed `json:"observed,omitzero"`
}

// Observed is the state of a change that is not the expected one. A part
// that is empty was not seen, or cannot be written here.
type Observed struct {
	Source      string        `json:"source,omitzero"`
	Destination string        `json:"destination,omitzero"`
	Base        string        `json:"base,omitzero"`
	Verdict     forge.Verdict `json:"verdict,omitzero"`
}

// maxObserved is how many states a verification has at most.
const maxObserved = 2

// Seen returns the verification with that evidence. A subject that differs
// is not missing, whatever else could not be seen of it. A state that is nil
// is none.
func Seen(differs, missing []Subject, observed ...*forge.State) Verification {
	v := Verification{Result: VerifiedSame, Differs: []Subject{}, Missing: []Subject{}}
	for _, subject := range subjects {
		switch {
		case slices.Contains(differs, subject):
			v.Differs = append(v.Differs, subject)
		case slices.Contains(missing, subject):
			v.Missing = append(v.Missing, subject)
		}
	}
	v.Result = v.judged()
	if v.shows() {
		for _, state := range observed {
			if state == nil {
				continue
			}
			if o := observedOf(*state); o != (Observed{}) && !slices.Contains(v.Observed, o) {
				v.Observed = append(v.Observed, o)
			}
		}
	}
	return v
}

// observedOf returns what can be written of a state.
func observedOf(state forge.State) Observed {
	o := Observed{Verdict: state.Verdict}
	for _, part := range []struct {
		to   *string
		from string
	}{{&o.Source, state.Pin.Source}, {&o.Destination, state.Pin.Destination}, {&o.Base, state.Pin.Base}} {
		if ValidRemoteID(part.from) {
			*part.to = part.from
		}
	}
	if !validVerdict(o.Verdict) {
		o.Verdict = ""
	}
	return o
}

func (v Verification) judged() Verified {
	switch {
	case len(v.Differs) > 0:
		return VerifiedChanged
	case len(v.Missing) > 0:
		return VerifiedNot
	default:
		return VerifiedSame
	}
}

// shows reports whether the verification can have an observed state.
func (v Verification) shows() bool {
	return slices.Contains(v.Differs, Revisions) || slices.Contains(v.Differs, Verdict)
}

func validVerdict(v forge.Verdict) bool {
	return v == forge.VerdictNone || v == forge.VerdictApproved || v == forge.VerdictChangesRequested
}

func (v Verification) clone() Verification {
	v.Differs, v.Missing = slices.Clone(v.Differs), slices.Clone(v.Missing)
	v.Observed = slices.Clone(v.Observed)
	return v
}

// check says whether the verification can stand at the end of a submission
// that has a step without an established outcome, or has none.
func (v Verification) check(unresolved bool) error {
	bad := illegal("the verification is none that there is")
	again := Seen(v.Differs, v.Missing, nil)
	if v.Result != again.Result || !slices.Equal(v.Differs, again.Differs) || !slices.Equal(v.Missing, again.Missing) || slices.Contains(v.Missing, Outcomes) != unresolved || slices.Contains(v.Differs, Outcomes) {
		return bad
	}
	if v.Observed != nil && (!v.shows() || len(v.Observed) == 0 || len(v.Observed) > maxObserved || len(v.Observed) == 2 && v.Observed[0] == v.Observed[1]) {
		return bad
	}
	for _, o := range v.Observed {
		if o == (Observed{}) || o.Verdict != "" && !validVerdict(o.Verdict) {
			return bad
		}
		for _, revision := range []string{o.Source, o.Destination, o.Base} {
			if revision != "" && !ValidRemoteID(revision) {
				return bad
			}
		}
	}
	return nil
}

// Unseen returns the verification of a submission that nobody looked at
// afterwards: everything is missing that there was to see.
func (s Submission) Unseen() Verification {
	missing := []Subject{State, Revisions, Author, Verdict, Comparison}
	if s.commented() {
		missing = append(missing, Comments)
	}
	if s.Plan.Approves() {
		missing = append(missing, Discussion)
	}
	if _, unresolved := s.Unresolved(); unresolved {
		missing = append(missing, Outcomes)
	}
	return Seen(nil, missing)
}

// commented reports whether a comment of the submission was confirmed.
func (s Submission) commented() bool {
	return slices.ContainsFunc(s.Steps, func(step Step) bool { return step.RemoteID != "" })
}

// explains reports whether a submission with these steps can have stopped
// for the reason and have the verification: whether it says what the reason
// goes by, nothing that nobody looked for, and what one look sees together
// as one.
func (s Submission) explains(stop Stop, v Verification) bool {
	_, unresolved := s.Unresolved()
	if v.check(unresolved) != nil {
		return false
	}
	differs := func(any ...Subject) bool {
		return slices.ContainsFunc(any, func(one Subject) bool { return slices.Contains(v.Differs, one) })
	}
	missing := func(one Subject) bool { return slices.Contains(v.Missing, one) }
	if !s.commented() && (differs(Comments) || missing(Comments)) || !s.Plan.Approves() && (differs(Discussion) || missing(Discussion)) {
		return false
	}
	// The last look at the change shows all four of these or none, and
	// without it nothing was compared.
	blind, seeing := false, false
	for _, one := range []Subject{State, Revisions, Author, Verdict} {
		blind, seeing = blind || missing(one), seeing || !missing(one) && !differs(one)
	}
	if blind && (seeing || !missing(Comparison)) {
		return false
	}
	if !differs(Revisions) {
		for _, o := range v.Observed {
			pin := s.Plan.Pin
			if o.Source != "" && o.Source != pin.Source || o.Destination != "" && o.Destination != pin.Destination || o.Base != "" && o.Base != pin.Base {
				return false
			}
		}
	}
	switch stop {
	case StopCancelled:
		// Whoever gave up is not asked for any more.
		none := s.Unseen()
		return len(v.Differs) == 0 && slices.Equal(v.Missing, none.Missing)
	case StopClosed:
		return differs(State)
	case StopMoved:
		return differs(Revisions)
	case StopAuthor:
		return differs(Author)
	case StopVerdict:
		return differs(Verdict)
	case StopDiscussion:
		return s.Plan.Steps[s.intents].Kind == forge.StepApprove && differs(Comments, Discussion)
	default:
		return true
	}
}
