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
	// Inspect says what the change is now: its pin, with full revisions.
	Inspect(ctx context.Context, change forge.ChangeRef) (forge.State, error)
	// Compare returns the difference of a pin.
	Compare(ctx context.Context, pin forge.Pin) (forge.Comparison, error)
}

// Captured is the input of one review. It does not change afterwards.
type Captured struct {
	Pin        forge.Pin
	Comparison forge.Comparison
}

// Capture takes the change as it is now.
//
// The change is inspected before and after its difference is read, and each
// time its revisions are resolved anew. The capture stands only when the two
// pins are equal in everything: then what was read between them is the
// difference of that pin. A capture that failed or moved gives nothing, also
// when its difference was read whole.
func Capture(ctx context.Context, from Source, change forge.ChangeRef) (Captured, error) {
	before, err := from.Inspect(ctx, change)
	if err != nil {
		return Captured{}, err
	}
	comparison, err := from.Compare(ctx, before.Pin)
	if err != nil {
		return Captured{}, err
	}
	after, err := from.Inspect(ctx, change)
	if err != nil {
		// The failure keeps its own reason: a change that is closed by now
		// is not open, and not just moved.
		return Captured{}, err
	}
	if after.Pin != before.Pin {
		return Captured{}, &forge.Refusal{Reason: forge.Moved}
	}
	// A caller that gave up gets nothing to go on with.
	if err := ctx.Err(); err != nil {
		return Captured{}, &forge.Refusal{Reason: forge.Unavailable, Cause: err}
	}
	return Captured{Pin: before.Pin, Comparison: comparison}, nil
}
