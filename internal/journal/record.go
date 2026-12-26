package journal

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"slices"
	"time"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// version is that of the form of a record.
const version = 1

// The kinds of record.
const (
	kindSubmission = "submission" // a plan is submitted from here on
	kindIntent     = "intent"     // one step may be sent, once
	kindOutcome    = "outcome"    // what is known of that step by now
	kindEnd        = "end"        // the submission is over
	kindReconciled = "reconciled" // what the owner found out of a step
)

// record is one line of a journal. A member that its kind does not have is
// absent.
type record struct {
	Version    int    `json:"version"`
	Seq        int    `json:"seq"`
	At         string `json:"at"`
	Submission string `json:"submission"`
	Kind       string `json:"kind"`

	Header       *headerJSON   `json:"header,omitzero"`
	Step         int           `json:"step,omitzero"` // counted from one
	Outcome      Outcome       `json:"outcome,omitzero"`
	RemoteID     string        `json:"remote_id,omitzero"`
	Reason       Reason        `json:"reason,omitzero"`
	Stop         Stop          `json:"stop,omitzero"`
	Verification *Verification `json:"verification,omitzero"`
	Finding      Finding       `json:"finding,omitzero"`
}

// headerJSON is a Header as it is written.
type headerJSON struct {
	PlanID          string          `json:"plan_id"`
	Provider        string          `json:"provider"`
	ActorID         string          `json:"actor_id"`
	Repo            string          `json:"repo"`
	Repository      string          `json:"repository"`
	RepositoryID    string          `json:"repository_id"`
	Change          string          `json:"change"`
	AuthorID        string          `json:"author_id"`
	Source          string          `json:"source"`
	Destination     string          `json:"destination"`
	SourceBranch    string          `json:"source_branch"`
	TargetBranch    string          `json:"target_branch"`
	Semantics       forge.Semantics `json:"semantics,omitzero"`
	Base            string          `json:"base,omitzero"`
	ExpectedVerdict forge.Verdict   `json:"expected_verdict"`
	Mode            string          `json:"mode"`
	Allowed         []string        `json:"allowed"`
	Disclosure      bool            `json:"disclosure"`
	Steps           []stepJSON      `json:"steps"`
	Coverage        Coverage        `json:"coverage"`
}

type stepJSON struct {
	Kind forge.StepKind `json:"kind"`
	Body string         `json:"body,omitzero"`
}

func written(h Header) *headerJSON {
	pin := h.Plan.Pin
	out := &headerJSON{
		PlanID: h.Plan.ID(), Provider: h.Plan.Provider, ActorID: h.Plan.Actor,
		Repo: h.Alias, Repository: pin.Repo.Name, RepositoryID: pin.Repo.ID, Change: pin.Change, AuthorID: h.Author,
		Source: pin.Source, Destination: pin.Destination, SourceBranch: pin.SourceBranch, TargetBranch: pin.TargetBranch, Semantics: pin.Semantics, Base: pin.Base,
		ExpectedVerdict: h.Plan.Verdict, Mode: h.Plan.Mode, Allowed: Sorted(h.Plan.Grants), Disclosure: h.Plan.Disclosure, Coverage: h.Coverage,
	}
	for _, step := range h.Plan.Steps {
		out.Steps = append(out.Steps, stepJSON{Kind: step.Kind, Body: step.Body})
	}
	return out
}

func (h *headerJSON) read() Header {
	on := forge.ChangeRef{Repo: forge.Repo{Name: h.Repository, ID: h.RepositoryID}, Change: h.Change}
	out := Header{Alias: h.Repo, Author: h.AuthorID, Coverage: h.Coverage, Plan: Plan{
		Provider: h.Provider, Actor: h.ActorID, Verdict: h.ExpectedVerdict, Mode: h.Mode, Grants: h.Allowed, Disclosure: h.Disclosure,
		Pin: forge.Pin{Repo: on.Repo, Change: on.Change, Source: h.Source, Destination: h.Destination, SourceBranch: h.SourceBranch, TargetBranch: h.TargetBranch, Semantics: h.Semantics, Base: h.Base},
	}}
	for _, step := range h.Steps {
		out.Plan.Steps = append(out.Plan.Steps, forge.Step{Kind: step.Kind, On: on, Body: step.Body})
	}
	return out
}

// moment is how a time is written: in UTC, to the millisecond.
const moment = "2006-01-02T15:04:05.000Z"

func (r record) time() (time.Time, error) {
	at, err := time.Parse(moment, r.At)
	if err == nil && at.Format(moment) != r.At {
		err = errors.New("another form")
	}
	return at, err
}

// encode returns the line of a record, with its line feed.
func encode(r record) ([]byte, error) {
	line, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

var errForm = errors.New("it is not a record of this release")

// decode reads one line, without its line feed. It takes exactly what
// encode would have written for some record, but for the space between and
// the order of the members: none is missing, unknown, there twice, empty or
// null where that is not written.
func decode(line []byte) (record, error) {
	var r record
	if json.Unmarshal(line, &r, json.RejectUnknownMembers(true)) != nil || r.Version != version {
		return record{}, errForm
	}
	again, err := json.Marshal(r)
	if err != nil {
		return record{}, errForm
	}
	given, meant := jsontext.Value(slices.Clone(line)), jsontext.Value(again)
	if given.Canonicalize() != nil || meant.Canonicalize() != nil || !bytes.Equal(given, meant) {
		return record{}, errForm
	}
	if r.shape() != r {
		return record{}, errForm
	}
	return r, nil
}

// shape returns the record with only what its kind has.
func (r record) shape() record {
	out := record{Version: r.Version, Seq: r.Seq, At: r.At, Submission: r.Submission, Kind: r.Kind}
	switch r.Kind {
	case kindSubmission:
		out.Header = r.Header
	case kindIntent:
		out.Step = r.Step
	case kindOutcome:
		out.Step, out.Outcome, out.RemoteID, out.Reason = r.Step, r.Outcome, r.RemoteID, r.Reason
	case kindEnd:
		out.Stop, out.Verification = r.Stop, r.Verification
	case kindReconciled:
		out.Step, out.Finding = r.Step, r.Finding
	}
	return out
}
