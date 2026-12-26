package review

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/killabayte/hardline-gateway/internal/digest"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
)

// Publisher is what a publication asks of an adapter.
type Publisher interface {
	// Send does one step on the change of the pin, once. It never repeats a
	// request, whatever comes back.
	//
	// The receipt says that the step took effect, or that it definitely did
	// not. An adapter that cannot tell returns an error, and then the step
	// may have taken effect. The context has a time limit and does not end
	// with the call that the step belongs to.
	Send(ctx context.Context, pin forge.Pin, step forge.Step) (forge.Receipt, error)
}

// sendLimit is how long one step may take that was sent.
const sendLimit = 30 * time.Second

// publish sends the steps of a plan, each once, in their order. The change
// has been checked for the plan as a whole.
//
// For every step the discussion is checked where the step is an approval,
// and then the change; the intent is recorded; the step is sent; the outcome
// is recorded. What does not hold, a step that is not confirmed and a
// journal that fails end the submission, and nothing more is sent. The first
// intent is recorded together with the submission itself, so an error that
// is returned means that nothing was sent and the review can be submitted
// still.
//
// A caller that gives up stops what was not sent. A step that was sent is
// waited for, and its outcome is recorded.
func (r *Review) publish(ctx context.Context, change *journal.Change, header journal.Header, from Source, to Publisher) (journal.Submission, error) {
	var own []published
	var seen sight
	stop := journal.StopCompleted
	for i, step := range header.Plan.Steps {
		now, err := r.recheck(ctx, from, step, own)
		if err == nil {
			err = gaveUp(ctx)
		}
		if err != nil && i == 0 {
			return journal.Submission{}, err
		}
		if err != nil {
			seen, stop = now, stopOf(ctx, err)
			break
		}

		if i == 0 {
			if err := change.Begin(header); err != nil {
				return journal.Submission{}, err
			}
		} else if change.Intent() != nil {
			return change.Submission(), nil
		}
		// Recording takes its time. Whoever gave up meanwhile sends nothing,
		// and only this process knows that nothing was sent.
		if ctx.Err() != nil {
			if change.Outcome(journal.Step{Outcome: journal.NotAttempted, Reason: journal.Cancelled}) != nil {
				return change.Submission(), nil
			}
			stop = journal.StopCancelled
			break
		}

		known := send(ctx, to, r.Pin, step, change.History().Published)
		if change.Outcome(known) != nil {
			return change.Submission(), nil
		}
		if known.Outcome != journal.Confirmed {
			stop = map[journal.Outcome]journal.Stop{journal.Rejected: journal.StopRejected, journal.Unknown: journal.StopUncertain}[known.Outcome]
			break
		}
		if known.RemoteID != "" {
			own = append(own, published{id: known.RemoteID, body: step.Body})
		}
	}

	verification := r.verify(ctx, from, change.Submission(), own, seen)
	if change.End(stop, verification) != nil {
		// The steps are recorded, and only the end is not.
		done := change.Submission()
		done.Verification = &verification
		return done, nil
	}
	return change.Submission(), nil
}

// send does one step and returns what is known of it. Nothing but a receipt
// that says what it has to for that step settles it.
func send(ctx context.Context, to Publisher, pin forge.Pin, step forge.Step, taken func(id string) bool) journal.Step {
	under, end := context.WithTimeout(context.WithoutCancel(ctx), sendLimit)
	defer end()
	receipt, err := to.Send(under, pin, step)
	comment := step.Kind != forge.StepApprove
	switch {
	case err != nil:
		return journal.Step{Outcome: journal.Unknown, Reason: journal.NoAnswer}
	case receipt == forge.Receipt{Effect: forge.Refused}:
		return journal.Step{Outcome: journal.Rejected}
	case !comment && receipt == forge.Receipt{Effect: forge.TookEffect}:
		return journal.Step{Outcome: journal.Confirmed}
	case comment && receipt.Effect == forge.TookEffect && journal.ValidRemoteID(receipt.ID) && !taken(receipt.ID):
		return journal.Step{Outcome: journal.Confirmed, RemoteID: strings.Clone(receipt.ID)}
	default:
		return journal.Step{Outcome: journal.Unknown, Reason: journal.InvalidReceipt}
	}
}

// stopOf returns why a submission stops that failed a check between two of
// its steps.
func stopOf(ctx context.Context, err error) journal.Stop {
	var refusal *forge.Refusal
	errors.As(err, &refusal)
	switch {
	case errors.Is(err, ErrPinMoved):
		return journal.StopMoved
	case errors.Is(err, ErrAuthorMoved):
		return journal.StopAuthor
	case errors.Is(err, ErrVerdictMoved):
		return journal.StopVerdict
	case errors.Is(err, errDiscussionPart):
		return journal.StopUnreadable
	case errors.Is(err, ErrDiscussionMoved):
		return journal.StopDiscussion
	case refusal != nil && refusal.Reason == forge.NotOpen:
		return journal.StopClosed
	case refusal != nil && elsewhere(refusal.Reason):
		return journal.StopMoved
	case ctx.Err() != nil:
		return journal.StopCancelled
	default:
		return journal.StopUnreadable
	}
}

// elsewhere reports whether a refusal says that the change is about another
// repository by now.
func elsewhere(reason forge.Reason) bool {
	return reason == forge.WrongRepository || reason == forge.ForeignSource
}

// sight is what was seen of the change to be otherwise than it has to be,
// and the state in which it was seen, where there was one.
type sight struct {
	differs []journal.Subject
	state   *forge.State
}

// shown returns the state where it is what shows that the revisions or the
// verdict are otherwise.
func (s sight) shown() *forge.State {
	if slices.Contains(s.differs, journal.Revisions) || slices.Contains(s.differs, journal.Verdict) {
		return s.state
	}
	return nil
}

// look asks what the change is now, and compares that with what was
// captured. The account has to have given one of the verdicts. The error is
// nil when the change is as it has to be.
func (r *Review) look(ctx context.Context, from Source, verdicts ...forge.Verdict) (sight, error) {
	if err := gaveUp(ctx); err != nil {
		return sight{}, err
	}
	state, err := from.Inspect(ctx, r.on(), r.Actor)
	if err != nil {
		var refusal *forge.Refusal
		switch {
		case errors.As(err, &refusal) && refusal.Reason == forge.NotOpen:
			return sight{differs: []journal.Subject{journal.State}}, err
		case refusal != nil && elsewhere(refusal.Reason):
			return sight{differs: []journal.Subject{journal.Revisions}}, err
		}
		return sight{}, err
	}
	seen := sight{state: &state}
	differs := func(subject journal.Subject, reason error) {
		seen.differs = append(seen.differs, subject)
		if err == nil {
			err = reason
		}
	}
	if state.Pin != r.Pin {
		differs(journal.Revisions, ErrPinMoved)
	}
	if state.Meta.Author.ID != r.Author.ID {
		differs(journal.Author, ErrAuthorMoved)
	}
	if !slices.Contains(verdicts, state.Verdict) {
		differs(journal.Verdict, ErrVerdictMoved)
	}
	return seen, err
}

// recheck makes the checks that stand immediately before one step: for an
// approval that the discussion is the captured one, apart from the comments
// that this submission has published, and always, as the last thing, that
// the change is as it was captured.
func (r *Review) recheck(ctx context.Context, from Source, step forge.Step, own []published) (sight, error) {
	if step.Kind == forge.StepApprove {
		if seen, err := r.undisturbed(ctx, from, own); err != nil {
			return seen, err
		}
	}
	return r.look(ctx, from, r.Verdict)
}

// published is one comment that a submission was confirmed to have made,
// with the text that it was given.
type published struct{ id, body string }

// lookFor says how the discussion has a comment that was published: there
// once, as it was published, by the account and on the change as a whole;
// there and otherwise; or not there.
func (p published) lookFor(set forge.ThreadSet, actor string) (there, same bool) {
	times := 0
	for _, thread := range set.Threads {
		for i, c := range thread.Comments {
			if c.ID != p.id {
				continue
			}
			times++
			same = i == 0 && !thread.Detached && c.Parent == "" && c.Inline == nil && c.Author.ID == actor &&
				!c.Deleted && !c.Pending && c.Body == p.body
		}
	}
	return times > 0, times == 1 && same
}

// undisturbed asks for the discussion, and refuses one that says anything
// else than the captured one did, apart from the comments of this
// submission. Those have to be there as they were published. They alone are
// left out: an answer to one of them is something new.
func (r *Review) undisturbed(ctx context.Context, from Source, own []published) (sight, error) {
	if err := gaveUp(ctx); err != nil {
		return sight{}, err
	}
	now, err := from.Threads(ctx, r.on())
	if err != nil {
		return sight{}, err
	}
	var seen sight
	for _, comment := range own {
		if there, same := comment.lookFor(now, r.Actor); there && !same || !there && now.Complete() {
			seen.differs = []journal.Subject{journal.Comments}
		}
	}
	if now.Complete() && !r.saysTheSame(now, own, "") {
		seen.differs = append(seen.differs, journal.Discussion)
	}
	switch {
	case len(seen.differs) > 0:
		return seen, ErrDiscussionMoved
	case !now.Complete():
		return seen, errDiscussionPart
	default:
		return seen, nil
	}
}

// errDiscussionPart: the discussion was not read whole, and what was read
// of it shows nothing that is otherwise.
var errDiscussionPart = fmt.Errorf("%w: a part of it", ErrDiscussionMoved)

// saysTheSame reports whether a discussion that was read whole says what
// the captured one did, apart from the comments of this submission. open is
// the text of a comment whose outcome is not known, or empty: one comment of
// the account that can be it may be there.
func (r *Review) saysTheSame(now forge.ThreadSet, own []published, open string) bool {
	without := func(more string) bool {
		var others forge.ThreadSet
		for _, thread := range now.Threads {
			thread.Comments = slices.DeleteFunc(slices.Clone(thread.Comments), func(c forge.Comment) bool {
				return c.ID == more || slices.ContainsFunc(own, func(p published) bool { return p.id == c.ID })
			})
			others.Threads = append(others.Threads, thread)
		}
		return discussionPrint(others) == r.talkPrint
	}
	if without("") {
		return true
	}
	if open == "" {
		return false
	}
	for _, thread := range now.Threads {
		for _, c := range thread.Comments {
			maybe := published{id: c.ID, body: open}
			if _, same := maybe.lookFor(now, r.Actor); same && without(c.ID) {
				return true
			}
		}
	}
	return false
}

// verify looks at the change once more when nothing is sent any more, and
// says whether it is what was reviewed, with what the submission is known to
// have done to it. It changes nothing that is known of a step, and nothing
// is sent for what it finds. earlier is what made the submission stop.
//
// For a caller that gave up nothing more is asked.
func (r *Review) verify(ctx context.Context, from Source, s journal.Submission, own []published, earlier sight) journal.Verification {
	differs, missing := earlier.differs, []journal.Subject{}
	verdicts, open := []forge.Verdict{r.Verdict}, ""
	for i, step := range s.Steps {
		switch {
		case s.Plan.Steps[i].Kind != forge.StepApprove:
			if step.Unresolved() {
				open = s.Plan.Steps[i].Body
			}
		case step.Outcome == journal.Confirmed:
			verdicts = []forge.Verdict{forge.VerdictApproved}
		case step.Unresolved():
			// Either may be, and neither settles it.
			verdicts = append(verdicts, forge.VerdictApproved)
		}
	}
	if _, unresolved := s.Unresolved(); unresolved {
		missing = append(missing, journal.Outcomes)
	}

	seen, err := r.look(ctx, from, verdicts...)
	differs = append(slices.Clone(differs), seen.differs...)
	if err != nil && seen.state == nil {
		missing = append(missing, journal.State, journal.Revisions, journal.Author, journal.Verdict)
	}
	// The same revisions do not have to give the same comparison again.
	compared := false
	if seen.state != nil && seen.state.Pin == r.Pin && ctx.Err() == nil {
		if now, err := from.Compare(ctx, r.Pin); err == nil {
			compared = true
			if comparisonPrint(now) != r.patchPrint {
				differs = append(differs, journal.Comparison)
			}
		}
	}
	if !compared {
		missing = append(missing, journal.Comparison)
	}
	if approves := s.Plan.Approves(); approves || len(own) > 0 {
		var now forge.ThreadSet
		err := gaveUp(ctx)
		if err == nil {
			now, err = from.Threads(ctx, r.on())
		}
		for _, comment := range own {
			there, same := comment.lookFor(now, r.Actor)
			switch {
			case err != nil || !there && !now.Complete():
				missing = append(missing, journal.Comments)
			case !same:
				differs = append(differs, journal.Comments)
			}
		}
		switch {
		case !approves:
		case err != nil || !now.Complete():
			missing = append(missing, journal.Discussion)
		case !r.saysTheSame(now, own, open):
			differs = append(differs, journal.Discussion)
		}
	}
	return journal.Seen(differs, missing, earlier.shown(), seen.shown())
}

// discussionPrint is a digest of what a discussion says: of each comment
// its identity, the comment that it answers, who wrote it, the text,
// whether it is deleted or pending, its place, and whether its thread is
// settled.
//
// It has no name that an account shows, no time and no order: a comment
// that says the same as before is the same comment.
func discussionPrint(set forge.ThreadSet) [digest.Size]byte {
	type settled struct {
		forge.Comment
		resolution forge.Resolution
	}
	var comments []settled
	for _, thread := range set.Threads {
		for _, comment := range thread.Comments {
			comments = append(comments, settled{comment, thread.Resolution})
		}
	}
	slices.SortFunc(comments, func(a, b settled) int { return strings.Compare(a.ID, b.ID) })

	d := digest.New()
	line := func(n *int64) {
		if d.Flag(n != nil); n != nil {
			d.Number(*n)
		}
	}
	d.Number(int64(len(comments)))
	for _, c := range comments {
		d.Text(c.ID, c.Parent, c.Author.ID, c.Body, string(c.resolution))
		d.Flag(c.Deleted)
		d.Flag(c.Pending)
		if d.Flag(c.Inline != nil); c.Inline != nil {
			d.Text(c.Inline.Path)
			line(c.Inline.From)
			line(c.Inline.To)
			line(c.Inline.StartFrom)
			line(c.Inline.StartTo)
		}
	}
	return d.Bytes()
}

// comparisonPrint is a digest of a comparison: of each file its status, its
// paths, the numbers of its lines, the patch and what is missing of it. The
// order of the files says nothing.
func comparisonPrint(c forge.Comparison) [digest.Size]byte {
	var files [][digest.Size]byte
	for _, file := range c.Files {
		d := digest.New()
		d.Text(string(file.Status), file.OldPath, file.NewPath)
		d.Number(int64(file.Added))
		d.Number(int64(file.Removed))
		d.Flag(file.Patch != nil)
		d.Number(int64(len(file.Patch)))
		d.Write(file.Patch)
		d.Number(int64(len(file.Gaps)))
		for _, gap := range file.Gaps {
			d.Number(int64(gap))
		}
		files = append(files, d.Bytes())
	}
	slices.SortFunc(files, func(a, b [digest.Size]byte) int { return slices.Compare(a[:], b[:]) })
	d := digest.New()
	d.Number(int64(len(files)))
	for _, file := range files {
		d.Write(file[:])
	}
	return d.Bytes()
}
