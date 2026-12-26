// Package review is the core of a review: what is reviewed, what was
// delivered of it, and what may be published. It knows no provider. It asks
// an adapter through the interfaces that it declares here.
package review

import (
	"context"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Source is what a capture asks of an adapter.
type Source interface {
	// Inspect says what the change is now: its pin, with full revisions,
	// and the verdict that the account with the identity actor has given.
	// The actor is named in the one spelling that the source itself uses
	// for the identities that it returns. Another spelling is refused.
	Inspect(ctx context.Context, change forge.ChangeRef, actor string) (forge.State, error)
	// Compare returns the difference of a pin.
	Compare(ctx context.Context, pin forge.Pin) (forge.Comparison, error)
	// Threads returns the discussion of the change as it is now.
	Threads(ctx context.Context, change forge.ChangeRef) (forge.ThreadSet, error)
}

// Captured is the input of one review. It does not change afterwards.
type Captured struct {
	Pin forge.Pin
	// Actor is the identity of the account that the change was captured
	// for, and Verdict what it had said of the change by the second
	// inspection.
	Actor   string
	Verdict forge.Verdict
	// Meta is what the change said of itself at the second inspection.
	Meta       forge.Meta
	Comparison forge.Comparison
	// Discussion is what was there between the two inspections. The pin
	// says nothing of it: a comment may come or go while the revisions stay.
	Discussion forge.ThreadSet
	// Terms are those that the change is reviewed under. Whoever captures
	// it for a review adds them.
	Terms Terms
}

// Capture takes the change as it is now, for the account with the identity
// actor.
//
// The change is inspected before and after its difference and its discussion
// are read, and each time its revisions are resolved anew. The capture stands
// only when the two pins are equal in everything: then the difference that
// was read between them is that of the pin. A capture that failed or moved
// gives nothing, also when everything in between was read whole.
func Capture(ctx context.Context, from Source, change forge.ChangeRef, actor string) (Captured, error) {
	// A caller that gave up is asked nothing more for: each step begins
	// only while the capture is wanted still, whatever the source itself
	// makes of a context that has ended.
	if err := gaveUp(ctx); err != nil {
		return Captured{}, err
	}
	before, err := from.Inspect(ctx, change, actor)
	if err != nil {
		return Captured{}, err
	}
	if err := gaveUp(ctx); err != nil {
		return Captured{}, err
	}
	comparison, err := from.Compare(ctx, before.Pin)
	if err != nil {
		return Captured{}, err
	}
	if err := gaveUp(ctx); err != nil {
		return Captured{}, err
	}
	discussion, err := from.Threads(ctx, change)
	if err != nil {
		return Captured{}, err
	}
	if err := gaveUp(ctx); err != nil {
		return Captured{}, err
	}
	after, err := from.Inspect(ctx, change, actor)
	if err != nil {
		// The failure keeps its own reason: a change that is closed by now
		// is not open, and not just moved.
		return Captured{}, err
	}
	if after.Pin != before.Pin {
		return Captured{}, &forge.Refusal{Reason: forge.Moved}
	}
	// A caller that gave up gets nothing to go on with.
	if err := gaveUp(ctx); err != nil {
		return Captured{}, err
	}
	return Captured{Pin: before.Pin, Actor: actor, Verdict: after.Verdict, Meta: after.Meta, Comparison: comparison, Discussion: discussion}, nil
}

// gaveUp returns the refusal for a caller whose context has ended, and nil
// while it has not.
func gaveUp(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return &forge.Refusal{Reason: forge.Unavailable, Cause: err}
	}
	return nil
}
