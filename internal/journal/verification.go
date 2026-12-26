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

// Verdicts returns those that the account can have after the steps: the one
// that it had, the approval once that was confirmed, and either while it is
// not known whether the approval took effect.
func (s Submission) Verdicts() []forge.Verdict {
	verdicts := []forge.Verdict{s.Plan.Verdict}
	for i, step := range s.Steps {
		switch {
		case s.Plan.Steps[i].Kind != forge.StepApprove:
		case step.Outcome == Confirmed:
			return []forge.Verdict{forge.VerdictApproved}
		case step.Unresolved():
			verdicts = append(verdicts, forge.VerdictApproved)
		}
	}
	return verdicts
}

// glance is what one look can come to: the subjects that it shows to be
// otherwise, and whether it shows the change, with its revisions, its author
// and the verdict. A look that shows no change may still show that this is
// closed, or about another repository by now.
type glance struct {
	differs []Subject
	sees    bool
}

func (g glance) has(subject Subject) bool { return slices.Contains(g.differs, subject) }

// shows reports whether the glance is told with the state that it saw.
func (g glance) shows() bool { return g.sees && (g.has(Revisions) || g.has(Verdict)) }

// glances are all that a look at the change can come to.
var glances = func() []glance {
	all := []glance{{}, {differs: []Subject{State}}, {differs: []Subject{Revisions}}}
	for n := range 8 {
		one := glance{sees: true}
		for i, subject := range []Subject{Revisions, Author, Verdict} {
			if n>>i&1 == 1 {
				one.differs = append(one.differs, subject)
			}
		}
		all = append(all, one)
	}
	return all
}()

// stoppedBy returns what the look can have come to that ended the
// submission for that reason. For a reason that is no finding of a look it
// is the one that shows nothing.
func (s Submission) stoppedBy(stop Stop) []glance {
	// The first of the subjects that differs is the reason.
	first := func(subject Subject, before ...Subject) (some []glance) {
		for _, g := range glances {
			if g.has(subject) && !slices.ContainsFunc(before, g.has) {
				some = append(some, g)
			}
		}
		return some
	}
	switch stop {
	case StopClosed:
		return first(State)
	case StopMoved:
		return first(Revisions)
	case StopAuthor:
		return first(Author, Revisions)
	case StopVerdict:
		return first(Verdict, Revisions, Author)
	case StopDiscussion:
		// It is looked at before an approval, and nowhere else.
		if s.Plan.Steps[s.intents].Kind != forge.StepApprove {
			return nil
		}
		return []glance{{differs: []Subject{Discussion}}, {differs: []Subject{Comments}}, {differs: []Subject{Comments, Discussion}}}
	default:
		return []glance{{}}
	}
}

// Explains reports whether a submission with these steps can have stopped
// for the reason and have the verification.
//
// A verification is made of at most two looks: the one that ended the
// submission, and the last one. So it can stand where there are two such
// looks that give it, and nowhere else. What a publication records and what
// the journal is read by are the same rules.
func (s Submission) Explains(stop Stop, v Verification) bool {
	_, unresolved := s.Unresolved()
	if v.check(unresolved) != nil {
		return false
	}
	if stop == StopCancelled {
		// Whoever gave up is not asked for any more.
		return len(v.Differs) == 0 && slices.Equal(v.Missing, s.Unseen().Missing)
	}
	for _, ended := range s.stoppedBy(stop) {
		for _, last := range glances {
			if s.gives(ended, last, v) {
				return true
			}
		}
	}
	return false
}

// gives reports whether the two looks give the verification, whatever the
// comparison and the discussion came to where they were read.
func (s Submission) gives(ended, last glance, v Verification) bool {
	differs := func(subject Subject) bool { return slices.Contains(v.Differs, subject) }
	missing := func(subject Subject) bool { return slices.Contains(v.Missing, subject) }
	for _, subject := range []Subject{State, Revisions, Author, Verdict} {
		if found := ended.has(subject) || last.has(subject); found != differs(subject) || missing(subject) != (!found && !last.sees) {
			return false
		}
	}
	// Only the reviewed revisions are compared.
	if !missing(Comparison) && (!last.sees || last.has(Revisions)) {
		return false
	}
	for subject, looked := range map[Subject]bool{Comments: s.commented(), Discussion: s.Plan.Approves()} {
		if ended.has(subject) && !differs(subject) || !looked && (differs(subject) || missing(subject)) {
			return false
		}
	}
	// A comment is missing where the discussion was not read whole, and then
	// nothing is known of the rest but what was found before.
	if missing(Comments) && s.Plan.Approves() && !missing(Discussion) && !ended.has(Discussion) {
		return false
	}
	return s.tells(ended, last, v.Observed)
}

// tells reports whether the two looks give those states, in that order.
func (s Submission) tells(ended, last glance, observed []Observed) bool {
	// Of a state of which nothing can be written there is none.
	nothing := []Observed{{}}
	some := append(slices.Clone(observed), nothing...)
	of := func(g glance) []Observed {
		if g.shows() {
			return some
		}
		return nothing
	}
	for _, one := range of(ended) {
		if ended.shows() && !s.canShow(ended, one, s.Plan.Verdict) {
			continue
		}
		for _, other := range of(last) {
			if last.shows() && !s.canShow(last, other, s.Verdicts()...) {
				continue
			}
			var both []Observed
			for _, o := range []Observed{one, other} {
				if o != (Observed{}) && !slices.Contains(both, o) {
					both = append(both, o)
				}
			}
			if slices.Equal(both, observed) {
				return true
			}
		}
	}
	return false
}

// canShow reports whether a look that came to this can have seen that state,
// where the account should have had one of the verdicts. Other revisions
// differ, and the same can: the names of the branches are not in the state.
func (s Submission) canShow(g glance, o Observed, verdicts ...forge.Verdict) bool {
	usual := observedOf(forge.State{Pin: s.Plan.Pin, Verdict: o.Verdict})
	return (g.has(Revisions) || o == usual) && g.has(Verdict) != slices.Contains(verdicts, o.Verdict)
}
