package review

import (
	"context"
	"errors"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/killabayte/hardline-gateway/internal/digest"
	"github.com/killabayte/hardline-gateway/internal/forge"
)

// The failures of a review that are no refusal of a provider. Their texts
// are written here and hold nothing that anybody sent.
var (
	// ErrFull: the process holds as many reviews as it may.
	ErrFull = errors.New("this process holds as many reviews as it may")
	// ErrContent: the review would take the content that the process holds
	// beyond what it may hold.
	ErrContent = errors.New("this process holds as much captured content as it may")
	// ErrManyFiles: the change has more files than one review takes.
	ErrManyFiles = errors.New("the change has more files than one review takes")
	// ErrLongTalk: the discussion has more pages than one review takes.
	ErrLongTalk = errors.New("the discussion has more pages than one review takes")
	// ErrWide: a part of the review that has to go in one answer does not
	// fit one.
	ErrWide = errors.New("a part of the review is larger than one answer may be")
	// ErrHandle: no handle could be made that is new.
	ErrHandle = errors.New("no new handle could be made")
	// ErrNoFile and ErrNoCursor: the handle is none that this review gave
	// for that place.
	ErrNoFile   = errors.New("no such file in this review")
	ErrNoCursor = errors.New("no such cursor in this place")
)

// Page is one page of the patch of a file.
type Page struct {
	Text string
	// Within: the page ends within a line, and the next page goes on with
	// that line.
	Within bool
}

// File is one changed file of a review. Its texts are those of the
// provider: data.
type File struct {
	// ID is the handle of the file in its review.
	ID      string
	Status  forge.Status
	OldPath string
	NewPath string
	Added   int
	Removed int
	Gaps    []forge.Gap

	pages []Page
	// next[i] is the cursor of the page after page i, empty after the last,
	// and at says which page a cursor leads to.
	next []string
	at   map[string]int
	// read[i]: page i was delivered. The lock of the review guards it.
	read []bool
}

// Pages is how many pages the patch of the file has. A file without a patch
// that can be handed out as text has none.
func (f *File) Pages() int { return len(f.pages) }

// Comment is one comment as a review hands it out. Its texts are those of
// other people: data.
type Comment struct {
	// ID is the handle of the comment, Thread that of the comment that
	// begins its thread, and Parent that of the comment that it answers.
	// Parent is empty where it answers none, or none that was captured.
	ID     string
	Thread string
	Parent string
	// Detached: the comment answers one that was not captured.
	Detached bool
	Author   forge.Account
	// NameCut and BodyCut: the name of the author or the text is longer
	// than a review keeps, and what is here is its beginning.
	NameCut bool
	Body    string
	BodyCut bool
	Created string
	Updated string
	Deleted bool
	Pending bool
	// Resolution is that of the thread.
	Resolution forge.Resolution
	Inline     *forge.Inline
}

// Review is one open review: what was captured of a change, cut into pages,
// and which of the pages were delivered. What was captured does not change.
type Review struct {
	// ID is the handle of the review in its process.
	ID  string
	Pin forge.Pin
	// What the change says of itself, each cut where it is longer than a
	// review keeps.
	Title          string
	TitleCut       bool
	Description    string
	DescriptionCut bool
	Author         forge.Account
	AuthorCut      bool
	// Actor is the identity of the account that the review is made as, and
	// Verdict what that account had said of the change when it was captured.
	Actor   string
	Verdict forge.Verdict
	// Files has every changed file, in the order of the provider.
	Files []*File

	files map[string]*File
	// talk has the pages of the discussion: at least one, which is empty
	// when there is no comment. The cursors are as those of a file.
	talk     [][]Comment
	talkNext []string
	talkAt   map[string]int
	// gaps says why the captured discussion is not all of it, as far as the
	// provider is the reason, and cut that a text of it is longer than is
	// kept.
	gaps []forge.DiscussionGap
	cut  bool
	// room is how many comments may be added before the provider does not
	// give the discussion whole any more. It is negative where there are too
	// many already.
	room int
	// size is how many bytes of content the review holds.
	size int

	mu       sync.Mutex
	talkRead []bool

	// terms are what the review was opened under. talkPrint is a digest of
	// the discussion as the provider gave it, uncut, and patchPrint one of
	// the comparison.
	terms      Terms
	talkPrint  [digest.Size]byte
	patchPrint [digest.Size]byte

	// desk guards what follows, see Begin.
	desk  sync.Mutex
	draft forge.Draft
	// current is the preview of the draft that may be submitted. Nil: none
	// was handed over since the draft was replaced.
	current *Preview
	// submission is what became of the review once it was submitted.
	submission *Submission
}

// Authorship says whether the account that a review is made as wrote the
// change.
type Authorship int

const (
	// AuthorUnknown: the provider did not say who wrote the change, by an
	// identity. It may be anybody.
	AuthorUnknown Authorship = iota
	AuthorOther
	AuthorSelf
)

// Authorship compares the identities. A name says nothing: anybody can show
// any name.
func (r *Review) Authorship() Authorship {
	switch {
	case r.Author.ID == "" || r.Actor == "":
		return AuthorUnknown
	case r.Author.ID == r.Actor:
		return AuthorSelf
	default:
		return AuthorOther
	}
}

// Discussion says what was captured of the discussion and how much of that
// was delivered.
type Discussion struct {
	// Gaps has the reasons of the provider why the captured discussion is
	// not all of it. Cut: a text of it is longer than a review keeps. Either
	// leaves the discussion captured in part.
	Gaps []forge.DiscussionGap
	Cut  bool
	// Pages is how many pages the captured discussion has, and Delivered
	// how many of them were delivered.
	Pages     int
	Delivered int
}

// Complete reports whether the discussion was captured whole.
func (d Discussion) Complete() bool { return len(d.Gaps) == 0 && !d.Cut }

// Coverage says what a review has captured and what of that it delivered.
// It is derived from the review each time and kept nowhere.
type Coverage struct {
	// Files is how many files the change has, and WithGaps how many of
	// them have a patch that is not complete evidence.
	Files    int
	WithGaps int
	// PatchesDelivered is how many files have pages that were all
	// delivered, and Unread names the files that have a page which was not.
	// A file without pages is in neither: its gaps say what is missing.
	PatchesDelivered int
	Unread           []string
	Discussion       Discussion
	// Complete: every file has a patch without a gap and every page of it
	// was delivered, and the discussion was captured whole and every page of
	// it was delivered. It says what was handed over. It does not say that
	// anybody read it.
	Complete bool
}

// PatchRead is one page of a patch as it is handed out.
type PatchRead struct {
	File *File
	// Page counts from one. It is zero for a file that has no page.
	Page   int
	Text   string
	Within bool
	// Next is the cursor of the next page, empty after the last.
	Next string
	// Coverage is that of the review once this page is delivered.
	Coverage Coverage
}

// ThreadsRead is one page of the discussion as it is handed out.
type ThreadsRead struct {
	Page     int
	Pages    int
	Comments []Comment
	Next     string
	Coverage Coverage
}

// Patch returns one page of the patch of a file: the first without a
// cursor, and with one the page that it leads to. A cursor that is not one
// of this file is refused, an empty one too.
//
// Nothing is recorded yet. The page counts as delivered once delivered is
// called, which the caller does when its answer has been handed over. The
// coverage of the result is the one after that, and it counts no page of
// another call that has not been delivered itself.
func (r *Review) Patch(file string, cursor *string) (read PatchRead, delivered func(), err error) {
	f, ok := r.files[file]
	if !ok {
		return PatchRead{}, nil, ErrNoFile
	}
	index := 0
	if cursor != nil {
		if index, ok = f.at[*cursor]; !ok {
			return PatchRead{}, nil, ErrNoCursor
		}
	}
	if len(f.pages) == 0 {
		// Nothing to hand out, and so nothing to deliver.
		return PatchRead{File: f, Coverage: r.coverage(nil, 0, -1)}, func() {}, nil
	}
	page := f.pages[index]
	read = PatchRead{File: f, Page: index + 1, Text: page.Text, Within: page.Within, Next: f.next[index], Coverage: r.coverage(f, index, -1)}
	return read, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		f.read[index] = true
	}, nil
}

// Threads returns one page of the discussion, by the rules of Patch. A
// discussion without a comment has one page, which is empty: it is delivered
// like any other, and until then the discussion was not.
func (r *Review) Threads(cursor *string) (read ThreadsRead, delivered func(), err error) {
	index := 0
	if cursor != nil {
		var ok bool
		if index, ok = r.talkAt[*cursor]; !ok {
			return ThreadsRead{}, nil, ErrNoCursor
		}
	}
	read = ThreadsRead{Page: index + 1, Pages: len(r.talk), Comments: r.talk[index], Next: r.talkNext[index], Coverage: r.coverage(nil, 0, index)}
	return read, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.talkRead[index] = true
	}, nil
}

// Coverage returns what the review has captured and delivered by now.
func (r *Review) Coverage() Coverage { return r.coverage(nil, 0, -1) }

// coverage derives the coverage, counting one more page as delivered: page
// of the file where file is not nil, and the page talk of the discussion
// where talk is not negative.
func (r *Review) coverage(file *File, page, talk int) Coverage {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := Coverage{Files: len(r.Files), Unread: []string{}}
	whole := true
	for _, f := range r.Files {
		if len(f.Gaps) > 0 {
			c.WithGaps++
		}
		if len(f.pages) == 0 {
			// No patch to hand out is no patch to go by.
			whole = false
			continue
		}
		unread := false
		for i, read := range f.read {
			if !read && !(f == file && i == page) {
				unread = true
			}
		}
		if unread {
			c.Unread = append(c.Unread, f.ID)
		} else {
			c.PatchesDelivered++
		}
	}
	c.Discussion = Discussion{Gaps: slices.Clone(r.gaps), Cut: r.cut, Pages: len(r.talk)}
	for i, read := range r.talkRead {
		if read || i == talk {
			c.Discussion.Delivered++
		}
	}
	c.Complete = whole && c.WithGaps == 0 && len(c.Unread) == 0 &&
		c.Discussion.Complete() && c.Discussion.Delivered == c.Discussion.Pages
	return c
}

// cutPatch cuts a patch into pages of at most limit bytes that an answer
// has room for. The pages one after the other are the patch, byte for byte.
//
// A page ends after the last line feed that it has room for. A line that is
// longer than a page is cut after the last whole character that fits, and
// the page says that it ends within a line.
//
// A long patch is many pages, and whether an answer has room for one is
// asked for each. The cutting stops before the next page when ctx ends.
func cutPatch(ctx context.Context, patch []byte, limit int, fits func(text string) bool) ([]Page, error) {
	var pages []Page
	for len(patch) > 0 {
		if err := gaveUp(ctx); err != nil {
			return nil, err
		}
		// The most that fits: as many bytes as a page takes, less where the
		// answer has no room for them, and no part of a character.
		end := whole(patch, min(len(patch), limit))
		if !fits(string(patch[:end])) {
			// Of two beginnings the shorter one fits where the longer one
			// does, so the longest that fits is found by halving.
			low, high := 0, end
			for high-low > 1 {
				if middle := low + (high-low)/2; fits(string(patch[:whole(patch, middle)])) {
					low = middle
				} else {
					high = middle
				}
			}
			end = whole(patch, low)
		}
		if end == 0 {
			return nil, ErrWide
		}
		within := false
		if end < len(patch) {
			if feed := lastFeed(patch[:end]); feed >= 0 {
				end = feed + 1
			} else {
				within = true
			}
		}
		pages = append(pages, Page{Text: string(patch[:end]), Within: within})
		patch = patch[end:]
	}
	return pages, nil
}

// whole returns the longest beginning of text of at most n bytes that ends
// with a whole character. The text is valid UTF-8.
func whole(text []byte, n int) int {
	for n > 0 && n < len(text) && !utf8.RuneStart(text[n]) {
		n--
	}
	return n
}

func lastFeed(text []byte) int {
	for i := len(text) - 1; i >= 0; i-- {
		if text[i] == '\n' {
			return i
		}
	}
	return -1
}

// beginning returns text where it is at most limit bytes long, and else its
// longest beginning of whole characters that is.
func beginning(text string, limit int) (kept string, cut bool) {
	if len(text) <= limit {
		return text, false
	}
	n := limit
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n], true
}
