// Package forge holds what the review core and the adapter of a provider say
// to each other: the change that is reviewed, what was captured of it, and
// why a capture was refused. It knows no provider and sends nothing.
package forge

// Repo is one configured repository: the name the owner gave and the
// identity that the forge has for it. The identity governs: a name that
// leads to another repository is refused.
type Repo struct {
	Name string // as the provider addresses it, WORKSPACE/NAME on Bitbucket
	ID   string // the provider's stable identity, as it was bound
}

// ChangeRef names one proposed change.
type ChangeRef struct {
	Repo   Repo
	Change string // the provider's own identifier of the change
}

// Semantics says what a comparison compares.
type Semantics string

// Topic is the source revision against its merge base with the destination
// revision: what the source adds, whatever the destination got meanwhile.
const Topic Semantics = "topic"

// Pin is what a review is about. Two pins are equal when every field is.
type Pin struct {
	Repo   Repo
	Change string

	// Source and Destination are full revision identities, never
	// abbreviations.
	Source      string
	Destination string

	// The names of the two branches, exactly as the provider gives them.
	// They are data: nothing is addressed by them.
	SourceBranch string
	TargetBranch string

	Semantics Semantics

	// Base is the revision that the source was compared with, where the
	// provider says which it used. Empty when it is not known. Asking for
	// the comparison of a pin again does not have to select the same base.
	Base string
}

// Account is one account as an answer of the provider names it. A part that
// is empty is not known: nothing is made up for it.
type Account struct {
	ID   string // the provider's stable identity of the account
	Name string // the name that the account shows, which is its owner's text
}

// Meta is what a change says of itself. It is the text of its author: data,
// and no part of the pin.
type Meta struct {
	Title       string
	Description string
	Author      Account
}

// Verdict is what one account has said of a change: nothing, that it
// approves, or that it asks for changes.
type Verdict string

const (
	VerdictNone             Verdict = "none"
	VerdictApproved         Verdict = "approved"
	VerdictChangesRequested Verdict = "changes_requested"
)

// State is what the provider says of a change now.
type State struct {
	Pin  Pin
	Meta Meta
	// Verdict is that of the account that the change was inspected for. What
	// other accounts have said stays in the adapter.
	Verdict Verdict
}

// Status is what happened to one file.
type Status string

const (
	Added    Status = "added"
	Removed  Status = "removed"
	Modified Status = "modified"
	Renamed  Status = "renamed"
)

// Gap is one reason why the patch of a file is not complete evidence. A
// file with a gap can be read and commented on. It cannot be approved.
type Gap int

const (
	_ Gap = iota
	// NoPatch: the provider lists the file and gave no patch for it.
	NoPatch
	// Truncated: the patch ends before its own counts are met.
	Truncated
	// Binary: the content is not text that a patch shows.
	Binary
	// UnsupportedPath: the name of the file cannot be found in the patches
	// without unquoting it, which this release does not do.
	UnsupportedPath
	// UnsupportedEncoding: the patch is not valid UTF-8.
	UnsupportedEncoding
	// UnsupportedKind: the file is of a kind whose patch does not show its
	// content, such as a stored large file or another repository.
	UnsupportedKind
	// UnsupportedForm: the patch has a form that this release does not read.
	UnsupportedForm
)

func (g Gap) String() string {
	switch g {
	case NoPatch:
		return "no patch"
	case Truncated:
		return "truncated patch"
	case Binary:
		return "binary content"
	case UnsupportedPath:
		return "unsupported path"
	case UnsupportedEncoding:
		return "unsupported encoding"
	case UnsupportedKind:
		return "unsupported kind of file"
	case UnsupportedForm:
		return "unsupported form of patch"
	default:
		return "unknown gap"
	}
}

// FileChange is one changed file of a comparison.
type FileChange struct {
	Status Status
	// OldPath is empty for an added file, NewPath for a removed one. Paths
	// are the provider's text: data, never a place on this machine.
	OldPath string
	NewPath string
	// The numbers of lines that the provider counts.
	Added   int
	Removed int
	// Patch is the part of the raw comparison that belongs to the file,
	// byte for byte. Nil when there is none.
	Patch []byte
	Gaps  []Gap
}

// Comparison is the captured difference of a pin: every changed file that
// the provider lists, in its order, with the patch that was obtained.
type Comparison struct {
	Files []FileChange
}

// Complete reports whether every listed file has its whole patch.
func (c Comparison) Complete() bool {
	for _, file := range c.Files {
		if len(file.Gaps) > 0 {
			return false
		}
	}
	return true
}

// Comment is one comment of the discussion of a change. Its texts are those
// of other people: data.
type Comment struct {
	// ID is the provider's own identifier of the comment, and Parent that
	// of the comment that it answers. Parent is empty for a comment that
	// answers none.
	ID     string
	Parent string
	Author Account
	// Body is the text as it was typed. A deleted comment has none.
	Body string
	// The times as the provider writes them. Empty: not known.
	Created string
	Updated string
	Deleted bool
	// Pending: the comment is part of a review that is not published yet.
	Pending bool
	// Inline is the place in the difference that the comment is about, as
	// the provider gives it. Nil for a comment on the change as a whole.
	Inline *Inline
}

// Inline is the place of a comment as the provider gives it. It is data:
// nothing here says that the place exists in the captured difference.
type Inline struct {
	Path string
	// The line in the old and in the new version of the file, and where a
	// comment on several lines begins in each. Nil: not given.
	From      *int64
	To        *int64
	StartFrom *int64
	StartTo   *int64
}

// Resolution says whether a thread is settled.
type Resolution string

const (
	ThreadResolved   Resolution = "resolved"
	ThreadUnresolved Resolution = "unresolved"
	// ThreadUnknown: the comment that carries the resolution of the thread
	// was not captured.
	ThreadUnknown Resolution = "unknown"
)

// Thread is one comment that answers none, and every comment that answers
// it or one of its answers.
type Thread struct {
	// Comments has the first comment of the thread first, and the others in
	// the order of the provider.
	Comments []Comment
	// Detached: the first comment answers a comment that was not captured,
	// so the thread is a part of one whose beginning is missing.
	Detached   bool
	Resolution Resolution
}

// DiscussionGap is one reason why the captured discussion is not all of it.
// A discussion with a gap can be read and answered. The change cannot be
// approved on it.
type DiscussionGap int

const (
	_ DiscussionGap = iota
	// MoreComments: the provider has more comments than were read.
	MoreComments
	// DetachedReply: a comment answers one that was not captured.
	DetachedReply
)

func (g DiscussionGap) String() string {
	switch g {
	case MoreComments:
		return "more comments at the provider"
	case DetachedReply:
		return "a reply without its parent"
	default:
		return "unknown gap"
	}
}

// ThreadSet is the captured discussion of a change, in the order of the
// provider. It is what was there when it was read: no revision pins it.
type ThreadSet struct {
	Threads []Thread
	// Gaps has each reason once, in the order of their declaration.
	Gaps []DiscussionGap
}

// Complete reports whether the discussion was captured whole, as far as the
// provider says.
func (t ThreadSet) Complete() bool { return len(t.Gaps) == 0 }

// Decision is what a draft wants the owner's verdict to become.
type Decision string

const (
	// Keep leaves the verdict as it is.
	Keep    Decision = "keep"
	Approve Decision = "approve"
)

// Draft is what a review wants to publish on a change. Its texts are the
// ones that are published, word for word.
type Draft struct {
	// Comments are comments on the change as a whole.
	Comments []string
	// Summary is the comment that explains the decision. Empty: none.
	Summary  string
	Decision Decision
}

// StepKind says what one step of a publication does.
type StepKind string

const (
	StepComment StepKind = "comment"
	// StepSummary publishes the summary. A provider may have nothing but a
	// comment for it.
	StepSummary StepKind = "summary"
	StepApprove StepKind = "approve"
)

// Step is one operation of a publication. Two steps are equal when they do
// the same in the same place.
type Step struct {
	Kind StepKind
	// On is the change that the step is about.
	On ChangeRef
	// Body is the text that is published. A step that publishes none has
	// none.
	Body string
}

// Effect is what the answer of a provider to one step establishes.
type Effect int

const (
	// Nothing is established by an answer that does not say one of these.
	_ Effect = iota
	// TookEffect: the provider did exactly what the step asked for.
	TookEffect
	// Refused: the provider definitely did not do it, and will not.
	Refused
)

// Receipt is the answer of a provider to one step, as its adapter
// understood it. The adapter has checked that the answer is about that step.
type Receipt struct {
	Effect Effect
	// ID is the provider's identity of the comment that was made. A step
	// that makes none has none, and neither has one that was refused.
	ID string
}

// Reason is why a capture was refused.
type Reason int

const (
	_ Reason = iota
	// InvalidChange: the identifier is not one that the provider gives a
	// change. Nothing was sent.
	InvalidChange
	NotOpen
	// ForeignSource: the source is in another repository.
	ForeignSource
	// WrongRepository: the configured name leads to another repository
	// than the one that was bound.
	WrongRepository
	// Unresolved: a revision could not be tied to one full identity.
	Unresolved
	// Moved: the change was not the same at the end of the capture.
	Moved
	// ManyPages: the list of changed files does not fit one page.
	ManyPages
	TooLarge
	// Malformed: an answer is not what its request expects.
	Malformed
	// Inconsistent: the patches contradict the list of changed files.
	Inconsistent
	// Ambiguous: a patch fits more than one listed file.
	Ambiguous
	// Unavailable: the provider could not be read. The cause says why.
	Unavailable
	// Unsupported: a draft asks for something that the provider, or this
	// release of its adapter, does not do.
	Unsupported
)

// Refusal is the failure of a capture. Its text is one of a fixed set and
// holds nothing that the provider sent.
type Refusal struct {
	Reason Reason
	// Cause is the adapter's own failure, where there is one. An adapter
	// gives only a cause whose text is fixed as well.
	Cause error
}

// Fixed is an error whose text is one of a fixed set that is written in
// this program: it holds nothing that a provider sent and nothing of a
// request. An error says so of itself by this method, and whoever hands the
// text of a failure to an agent asks for it.
type Fixed interface {
	error
	FixedText()
}

func (r *Refusal) Error() string {
	text := r.Reason.text()
	if r.Cause != nil {
		text += ": " + r.Cause.Error()
	}
	return text
}

// Unwrap gives the cause, so that an interrupted capture still answers
// errors.Is for the errors of its context.
func (r *Refusal) Unwrap() error { return r.Cause }

func (r Reason) text() string {
	switch r {
	case InvalidChange:
		return "the identifier of the change is not valid"
	case NotOpen:
		return "the change is not open"
	case ForeignSource:
		return "the source of the change is in another repository, which this release does not review"
	case WrongRepository:
		return "the configured name leads to another repository than the one that was bound"
	case Unresolved:
		return "a revision of the change could not be tied to one full identity"
	case Moved:
		return "the change moved while it was captured"
	case ManyPages:
		return "the list of changed files has more than one page, which this release does not read"
	case TooLarge:
		return "an answer of the forge is larger than this release reads"
	case Malformed:
		return "an answer of the forge is not what its request expects"
	case Inconsistent:
		return "the patches and the list of changed files contradict each other"
	case Ambiguous:
		return "a patch fits more than one changed file"
	case Unavailable:
		return "the forge could not be read"
	case Unsupported:
		return "the draft asks for something that this release does not do at the forge"
	default:
		return "the capture was refused"
	}
}
