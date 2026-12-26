package review

import (
	"context"
	"encoding/hex"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Limits bound what one process holds and what one page carries. Sizes are
// in bytes of UTF-8, and a text is cut only between two characters.
type Limits struct {
	// Reviews is how many reviews are open at once, and Content how many
	// bytes of captured content all of them hold together.
	Reviews int
	Content int
	// Files is how many changed files one review takes.
	Files int
	// Talk is how many pages the discussion of one review takes.
	Talk int
	// Comments is how many comments a discussion has at most that the
	// provider gives whole. A review of a longer one is opened, in part. No
	// approval is submitted with comments that would make it longer.
	Comments int
	// PatchPage is how much patch text one page has, and ThreadPage how
	// much text the comments of one page have together.
	PatchPage  int
	ThreadPage int
	// What is kept of the text of one comment, of the title and of the
	// description of a change, and of a name that an account shows.
	Body        int
	Title       int
	Description int
	Name        int

	// PatchFits and ThreadsFit say whether one answer has room for a page
	// of that text, or of those comments. Whoever writes the answers knows
	// what its own form takes of the room. A longer page of the same
	// beginning never fits where a shorter one does not.
	PatchFits  func(text string) bool
	ThreadsFit func(comments []Comment) bool
}

// The kinds of handle. A handle is the kind and 128 random bits, and it
// means something only in the process that made it.
const (
	kindReview      = "review_"
	kindFile        = "file_"
	kindPatchPage   = "patchpage_"
	kindThreadsPage = "threadspage_"
	kindComment     = "comment_"

	// HandleWidth is the length of the longest handle.
	HandleWidth = len(kindThreadsPage) + 32
)

// Store holds the open reviews of one process. Nothing closes a review and
// none is dropped to make room: a handle that was given stays good until the
// process ends.
//
// The handle of a review is new among the open reviews, and the handles of
// one review differ from each other: both are checked. That a file, a page
// or a comment of one review has another handle than one of another review
// is not checked. It rests on the random source. Such a handle is looked up
// in the review that it is given with and nowhere else, so two that are
// equal lead each to its own review.
type Store struct {
	limits Limits
	random io.Reader
	// admit lets one capture in at a time, from before its first request
	// until the review is installed or given up.
	admit chan struct{}

	mu      sync.Mutex
	reviews map[string]*Review
	used    int
}

// NewStore returns an empty store. The handles are made from random, which
// is the system's source of randomness in a release.
func NewStore(limits Limits, random io.Reader) *Store {
	return &Store{limits: limits, random: random, admit: make(chan struct{}, 1), reviews: map[string]*Review{}}
}

// Held reports how many reviews are open, and how many bytes of content
// they hold together.
func (s *Store) Held() (reviews, content int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reviews), s.used
}

// Review returns the open review with the handle.
func (s *Store) Review(id string) (*Review, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reviews[id]
	return r, ok
}

// Candidate is a review that was captured and is not open yet. Its handles
// lead nowhere until it is installed. One of Install and Discard has to be
// called, and the first call decides.
type Candidate struct {
	Review *Review

	store *Store
	once  sync.Once
}

// Install opens the review: from now on the store gives it for its handle,
// and its content counts against the limit of the process.
func (c *Candidate) Install() {
	c.once.Do(func() {
		c.store.mu.Lock()
		c.store.reviews[c.Review.ID] = c.Review
		c.store.used += c.Review.size
		c.store.mu.Unlock()
		<-c.store.admit
	})
}

// Discard gives the review up. Nothing of it stays.
func (c *Candidate) Discard() { c.once.Do(func() { <-c.store.admit }) }

// Open captures a change and makes a review of it that is ready to install.
//
// One capture runs at a time: a second caller waits, and gives up when its
// context ends. Whether there is room for one more review is checked before
// capture is called, and whether there is room for its content before the
// candidate is returned. The reviews that are open stay readable meanwhile.
// A failure leaves nothing behind.
//
// A caller whose context has ended is not let in, capture is not called for
// it, and the making of the pages stops between two of them.
func (s *Store) Open(ctx context.Context, capture func(context.Context) (Captured, error)) (*Candidate, error) {
	select {
	case s.admit <- struct{}{}:
	case <-ctx.Done():
		return nil, gaveUp(ctx)
	}
	admitted := true
	defer func() {
		if admitted {
			<-s.admit
		}
	}()
	// Its turn and the end of its context may have come at once, and then
	// either was taken.
	if err := gaveUp(ctx); err != nil {
		return nil, err
	}

	s.mu.Lock()
	full := len(s.reviews) >= s.limits.Reviews
	s.mu.Unlock()
	if full {
		return nil, ErrFull
	}
	captured, err := capture(ctx)
	if err != nil {
		return nil, err
	}
	r, err := s.build(ctx, captured)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	_, taken := s.reviews[r.ID]
	room := s.limits.Content - s.used
	s.mu.Unlock()
	switch {
	case taken:
		return nil, ErrHandle
	case r.size > room:
		return nil, ErrContent
	}
	admitted = false
	return &Candidate{Review: r, store: s}, nil
}

// builder makes one review. It counts what the review keeps, and it gives
// no handle twice in that review.
type builder struct {
	limits Limits
	random io.Reader
	given  map[string]bool
	size   int
}

// handle makes a new handle of a kind.
func (b *builder) handle(kind string) (string, error) {
	var bits [16]byte
	if _, err := io.ReadFull(b.random, bits[:]); err != nil {
		return "", ErrHandle
	}
	handle := kind + hex.EncodeToString(bits[:])
	if b.given[handle] {
		return "", ErrHandle
	}
	b.given[handle] = true
	b.size += len(handle)
	return handle, nil
}

// keep returns a text as the review keeps it: in storage of its own, so
// that the answer of the provider that it came in is not held by it, and
// counted.
func (b *builder) keep(text string) string {
	b.size += len(text)
	return strings.Clone(text)
}

// cursors makes the cursors of a list of n pages: one for every page but
// the first, which is the page that no cursor asks for.
func (b *builder) cursors(kind string, n int) (next []string, at map[string]int, err error) {
	next, at = make([]string, n), map[string]int{}
	for i := 1; i < n; i++ {
		cursor, err := b.handle(kind)
		if err != nil {
			return nil, nil, err
		}
		next[i-1], at[cursor] = cursor, i
	}
	return next, at, nil
}

// build makes the review of a capture. What it keeps is its own: nothing
// of it is a part of what the capture holds. It stops when ctx ends.
func (s *Store) build(ctx context.Context, captured Captured) (*Review, error) {
	b := &builder{limits: s.limits, random: s.random, given: map[string]bool{}}
	if len(captured.Comparison.Files) > s.limits.Files {
		return nil, ErrManyFiles
	}
	id, err := b.handle(kindReview)
	if err != nil {
		return nil, err
	}
	r := &Review{ID: id, Pin: captured.Pin, files: map[string]*File{}}
	pin := &r.Pin
	for _, text := range []*string{&pin.Repo.Name, &pin.Repo.ID, &pin.Change, &pin.Source, &pin.Destination, &pin.SourceBranch, &pin.TargetBranch, &pin.Base} {
		*text = b.keep(*text)
	}
	r.Title, r.TitleCut = b.short(captured.Meta.Title, s.limits.Title)
	r.Description, r.DescriptionCut = b.short(captured.Meta.Description, s.limits.Description)
	r.Author.ID = b.keep(captured.Meta.Author.ID)
	r.Author.Name, r.AuthorCut = b.short(captured.Meta.Author.Name, s.limits.Name)

	r.Actor, r.Verdict = b.keep(captured.Actor), captured.Verdict
	r.terms, r.terms.Grants = captured.Terms, slices.Clone(captured.Terms.Grants)
	r.talkPrint, r.patchPrint = discussionPrint(captured.Discussion), comparisonPrint(captured.Comparison)
	r.draft.Decision = forge.Keep

	for _, change := range captured.Comparison.Files {
		f := &File{Status: change.Status, OldPath: b.keep(change.OldPath), NewPath: b.keep(change.NewPath), Added: change.Added, Removed: change.Removed, Gaps: append([]forge.Gap(nil), change.Gaps...)}
		if f.ID, err = b.handle(kindFile); err != nil {
			return nil, err
		}
		// A patch that is no text cannot be handed out as text. Its file
		// has no page, and the adapter has given it the gap that says why.
		if utf8.Valid(change.Patch) {
			if f.pages, err = cutPatch(ctx, change.Patch, s.limits.PatchPage, s.limits.PatchFits); err != nil {
				return nil, err
			}
			for _, page := range f.pages {
				b.size += len(page.Text)
			}
		}
		// Whatever else a file without a page is, it says that it has none.
		if len(f.pages) == 0 && len(f.Gaps) == 0 {
			f.Gaps = []forge.Gap{forge.NoPatch}
		}
		if f.next, f.at, err = b.cursors(kindPatchPage, len(f.pages)); err != nil {
			return nil, err
		}
		f.read = make([]bool, len(f.pages))
		r.Files = append(r.Files, f)
		r.files[f.ID] = f
	}
	if err := b.discuss(ctx, r, captured.Discussion); err != nil {
		return nil, err
	}
	if err := gaveUp(ctx); err != nil {
		return nil, err
	}
	r.size = b.size
	return r, nil
}

// own returns a number of its own for the one that n points to.
func own(n *int64) *int64 {
	if n == nil {
		return nil
	}
	value := *n
	return &value
}

// short keeps a text of at most limit bytes, and of a longer one its
// beginning.
func (b *builder) short(text string, limit int) (kept string, cut bool) {
	kept, cut = beginning(text, limit)
	return b.keep(kept), cut
}

// discuss puts the discussion into the review: its comments one thread
// after the other, cut into pages of whole comments.
func (b *builder) discuss(ctx context.Context, r *Review, set forge.ThreadSet) error {
	r.gaps = append([]forge.DiscussionGap(nil), set.Gaps...)
	r.room = b.limits.Comments
	for _, thread := range set.Threads {
		r.room -= len(thread.Comments)
	}
	var comments []Comment
	for _, thread := range set.Threads {
		// The handles first: a comment may answer one that comes after it.
		handles := map[string]string{}
		for _, comment := range thread.Comments {
			handle, err := b.handle(kindComment)
			if err != nil {
				return err
			}
			handles[comment.ID] = handle
		}
		for i, comment := range thread.Comments {
			c := Comment{
				ID: handles[comment.ID], Thread: handles[thread.Comments[0].ID], Parent: handles[comment.Parent],
				Detached: i == 0 && thread.Detached,
				Created:  b.keep(comment.Created), Updated: b.keep(comment.Updated),
				Deleted: comment.Deleted, Pending: comment.Pending, Resolution: thread.Resolution,
			}
			c.Author.ID = b.keep(comment.Author.ID)
			c.Author.Name, c.NameCut = b.short(comment.Author.Name, b.limits.Name)
			if c.Body, c.BodyCut = b.short(comment.Body, b.limits.Body); c.BodyCut {
				r.cut = true
			}
			if at := comment.Inline; at != nil {
				c.Inline = &forge.Inline{Path: b.keep(at.Path), From: own(at.From), To: own(at.To), StartFrom: own(at.StartFrom), StartTo: own(at.StartTo)}
			}
			comments = append(comments, c)
		}
	}

	// A page takes whole comments, as many as it has room for. A thread
	// goes on over the end of a page.
	var page []Comment
	texts := 0
	for _, c := range comments {
		if err := gaveUp(ctx); err != nil {
			return err
		}
		if len(page) > 0 && (texts+len(c.Body) > b.limits.ThreadPage || !b.limits.ThreadsFit(append(page[:len(page):len(page)], c))) {
			r.talk = append(r.talk, page)
			page, texts = nil, 0
		}
		if len(page) == 0 && !b.limits.ThreadsFit([]Comment{c}) {
			return ErrWide
		}
		page, texts = append(page, c), texts+len(c.Body)
	}
	// The last page. A discussion of no comment has it too, and it is
	// empty then.
	if len(page) == 0 && !b.limits.ThreadsFit(nil) {
		return ErrWide
	}
	r.talk = append(r.talk, page)
	if len(r.talk) > b.limits.Talk {
		return ErrLongTalk
	}

	var err error
	if r.talkNext, r.talkAt, err = b.cursors(kindThreadsPage, len(r.talk)); err != nil {
		return err
	}
	r.talkRead = make([]bool, len(r.talk))
	return nil
}
