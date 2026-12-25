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

// State is what the provider says of a change now.
type State struct {
	Pin Pin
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
)

// Refusal is the failure of a capture. Its text is one of a fixed set and
// holds nothing that the provider sent.
type Refusal struct {
	Reason Reason
	// Cause is the adapter's own failure, where there is one. An adapter
	// gives only a cause whose text is fixed as well.
	Cause error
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
		return "the comparison is larger than this release reads"
	case Malformed:
		return "an answer of the forge is not what its request expects"
	case Inconsistent:
		return "the patches and the list of changed files contradict each other"
	case Ambiguous:
		return "a patch fits more than one changed file"
	case Unavailable:
		return "the forge could not be read"
	default:
		return "the capture was refused"
	}
}
