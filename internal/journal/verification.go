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
	// Outcomes: a step whose outcome is not known. Nothing that is seen at
	// the provider settles it.
	Outcomes Subject = "outcomes"
)

var subjects = []Subject{State, Revisions, Author, Verdict, Comparison, Comments, Outcomes}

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
	// Observed is what the change was, where its revisions or the verdict of
	// the account were otherwise.
	Observed *Observed `json:"observed,omitzero"`
}

// Observed is the state of a change that is not the expected one. A part
// that is empty was not seen, or cannot be written here.
type Observed struct {
	Source      string        `json:"source,omitzero"`
	Destination string        `json:"destination,omitzero"`
	Base        string        `json:"base,omitzero"`
	Verdict     forge.Verdict `json:"verdict,omitzero"`
}

// Seen returns the verification with that evidence. A subject that differs
// is not missing, whatever else could not be seen of it.
func Seen(differs, missing []Subject, observed *forge.State) Verification {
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
	if observed != nil && v.shows() {
		o := Observed{Verdict: observed.Verdict}
		for _, part := range []struct {
			to   *string
			from string
		}{{&o.Source, observed.Pin.Source}, {&o.Destination, observed.Pin.Destination}, {&o.Base, observed.Pin.Base}} {
			if ValidRemoteID(part.from) {
				*part.to = part.from
			}
		}
		if !validVerdict(o.Verdict) {
			o.Verdict = ""
		}
		if o != (Observed{}) {
			v.Observed = &o
		}
	}
	return v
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
	if v.Observed != nil {
		o := *v.Observed
		v.Observed = &o
	}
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
	if o := v.Observed; o != nil {
		if !v.shows() || *o == (Observed{}) || o.Verdict != "" && !validVerdict(o.Verdict) {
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
