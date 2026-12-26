package journal

import (
	"slices"

	"github.com/killabayte/hardline-gateway/internal/digest"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// The modes of a repository, as the configuration names them.
const (
	DryRun = "dry-run"
	Live   = "live"
)

// Plan is everything that a submission would do and that it depends on.
type Plan struct {
	Provider string
	// Actor is the identity of the account that everything is done as.
	Actor string
	Pin   forge.Pin
	// Verdict is the one that the account is expected to have.
	Verdict forge.Verdict
	Mode    string
	// Grants are the names of the granted actions, in any order.
	Grants     []string
	Disclosure bool
	// Steps are the effects in their order, with the texts as they are
	// published.
	Steps []forge.Step
}

// planKind begins the identifier of a plan, and PlanWidth is its length.
const (
	planKind  = "plan_"
	PlanWidth = len(planKind) + 2*digest.Size
)

// ID names a plan by everything that it depends on: SHA-256 over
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
func (p Plan) ID() string {
	d := digest.New()
	d.Text("hardline plan 1", p.Provider, p.Actor,
		p.Pin.Repo.Name, p.Pin.Repo.ID, p.Pin.Change, p.Pin.Source, p.Pin.Destination, p.Pin.SourceBranch, p.Pin.TargetBranch, string(p.Pin.Semantics), p.Pin.Base,
		string(p.Verdict), p.Mode)
	d.Number(int64(len(p.Grants)))
	d.Text(Sorted(p.Grants)...)
	d.Text(map[bool]string{true: "on", false: "off"}[p.Disclosure])
	d.Number(int64(len(p.Steps)))
	for _, step := range p.Steps {
		d.Text(string(step.Kind), step.On.Repo.Name, step.On.Repo.ID, step.On.Change, step.Body)
	}
	return planKind + d.Hex()
}

// Sorted returns a copy of the names in alphabetical order.
func Sorted(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return names
}

// clone returns a plan that shares nothing with this one.
func (p Plan) clone() Plan {
	p.Grants, p.Steps = slices.Clone(p.Grants), slices.Clone(p.Steps)
	return p
}

// Key names one change under one account. Whoever publishes there goes by
// one journal, from whatever configuration they do it.
type Key struct {
	Provider   string
	Actor      string
	Repository string // the provider's identity of the repository
	Change     string
}

// Key returns the key of the change that the plan is for.
func (p Plan) Key() Key {
	return Key{Provider: p.Provider, Actor: p.Actor, Repository: p.Pin.Repo.ID, Change: p.Pin.Change}
}

const fileEnd = ".jsonl"

// file is the name of the journal of the change.
func (k Key) file() string {
	d := digest.New()
	d.Text("hardline journal 1", k.Provider, k.Actor, k.Repository, k.Change)
	return d.Hex() + fileEnd
}
