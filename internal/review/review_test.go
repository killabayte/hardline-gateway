package review_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// counting gives the bits of the handles in a test: a number that grows by
// one with each handle.
type counting struct {
	mu sync.Mutex
	n  uint64
}

func (c *counting) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	clear(p)
	binary.BigEndian.PutUint64(p[len(p)-8:], c.n)
	return len(p), nil
}

// small are limits that a test reaches with a few bytes. Every page fits
// its answer.
func small() review.Limits {
	return review.Limits{
		Reviews: 3, Content: 1 << 20, Files: 4, Talk: 5, Comments: 50, PatchPage: 16, ThreadPage: 40, Body: 20, Title: 8, Description: 12, Name: 6,
		PatchFits: func(string) bool { return true }, ThreadsFit: func([]review.Comment) bool { return true },
	}
}

func file(path, patch string, gaps ...forge.Gap) forge.FileChange {
	f := forge.FileChange{Status: forge.Modified, OldPath: path, NewPath: path, Added: 1, Removed: 1, Gaps: gaps}
	if patch != "" {
		f.Patch = []byte(patch)
	}
	return f
}

func of(files ...forge.FileChange) review.Captured {
	return review.Captured{Pin: pin, Comparison: forge.Comparison{Files: files}}
}

func giving(captured review.Captured) func(context.Context) (review.Captured, error) {
	return func(context.Context) (review.Captured, error) { return captured, nil }
}

// opened opens a review of what was captured and installs it.
func opened(t *testing.T, store *review.Store, captured review.Captured) *review.Review {
	t.Helper()
	candidate, err := store.Open(context.Background(), giving(captured))
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	candidate.Install()
	return candidate.Review
}

func one(t *testing.T, limits review.Limits, captured review.Captured) *review.Review {
	t.Helper()
	return opened(t, review.NewStore(limits, &counting{}), captured)
}

// pages reads every page of the patch of a file, in order, and delivers
// none of them.
func pages(t *testing.T, r *review.Review, f *review.File) []review.PatchRead {
	t.Helper()
	var out []review.PatchRead
	var cursor *string
	for {
		read, _, err := r.Patch(f.ID, cursor)
		if err != nil {
			t.Fatalf("Patch = %v", err)
		}
		if read.Page == 0 {
			return out
		}
		out = append(out, read)
		if read.Page != len(out) || read.File != f {
			t.Fatalf("page %d of the file calls itself page %d", len(out), read.Page)
		}
		if read.Next == "" {
			return out
		}
		next := read.Next
		cursor = &next
	}
}

func texts(reads []review.PatchRead) []string {
	var out []string
	for _, read := range reads {
		text := read.Text
		if read.Within {
			text += "…"
		}
		out = append(out, text)
	}
	return out
}

// A patch is cut into pages that are the patch again, one after the other.
// A page ends after a line feed where one fits.
func TestPagesOfAPatch(t *testing.T) {
	for name, tc := range map[string]struct {
		patch string
		want  []string
	}{
		"one short line":                             {"one\n", []string{"one\n"}},
		"as long as a page":                          {"0123456789abcde\n", []string{"0123456789abcde\n"}},
		"as long as a page, no line feed":            {"0123456789abcdef", []string{"0123456789abcdef"}},
		"one byte more than a page":                  {"0123456789abcdef\n", []string{"0123456789abcdef…", "\n"}},
		"lines that fill a page":                     {"0123456\n89abcde\nsecond\n", []string{"0123456\n89abcde\n", "second\n"}},
		"a line that does not fit the rest":          {"01234\n0123456789abc\nz\n", []string{"01234\n", "0123456789abc\nz\n"}},
		"the last line feed that fits":               {"a\nb\nc\nd\ne\nf\ng\nh\n0123456789\n", []string{"a\nb\nc\nd\ne\nf\ng\nh\n", "0123456789\n"}},
		"a line longer than a page":                  {"0123456789abcdefghijklmnopqrstuvwxyz0123\nend\n", []string{"0123456789abcdef…", "ghijklmnopqrstuv…", "wxyz0123\nend\n"}},
		"a long line after a short one":              {"x\n0123456789abcdefghij\n", []string{"x\n", "0123456789abcdef…", "ghij\n"}},
		"no line feed at the end":                    {"first\nlast", []string{"first\nlast"}},
		"no line feed at the end of a second page":   {"0123456789abcde\nlast", []string{"0123456789abcde\n", "last"}},
		"a long line without a line feed at the end": {"0123456789abcdefghij", []string{"0123456789abcdef…", "ghij"}},
		"only line feeds":                            {strings.Repeat("\n", 20), []string{strings.Repeat("\n", 16), strings.Repeat("\n", 4)}},
		"a carriage return before each line feed":    {"01234567\r\n89abcd\r\nz\r\n", []string{"01234567\r\n", "89abcd\r\nz\r\n"}},
		"a page that ends between the two":           {"0123456789abcde\r\nz\n", []string{"0123456789abcde\r…", "\nz\n"}},
		"a character of two bytes at the end":        {"0123456789abcdeя\n", []string{"0123456789abcde…", "я\n"}},
		"a character of three bytes at the end":      {"0123456789abcd€\n", []string{"0123456789abcd…", "€\n"}},
		"a character of four bytes at the end":       {"0123456789abcd😀\n", []string{"0123456789abcd…", "😀\n"}},
		"a character that ends with the page":        {"0123456789abcdя\n", []string{"0123456789abcdя…", "\n"}},
		"characters of several bytes only":           {"яяяяяяяяя", []string{"яяяяяяяя…", "я"}},
		"signs that a terminal would obey":           {"\x1b[31m\x07\x00\t\u202e\n", []string{"\x1b[31m\x07\x00\t\u202e\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := one(t, small(), of(file("a", tc.patch)))
			reads := pages(t, r, r.Files[0])
			if got := texts(reads); !slices.Equal(got, tc.want) {
				t.Errorf("the pages are %q, want %q", got, tc.want)
			}
			joined := ""
			for _, read := range reads {
				joined += read.Text
				if len(read.Text) == 0 || len(read.Text) > 16 || !utf8.ValidString(read.Text) {
					t.Errorf("a page is %q", read.Text)
				}
			}
			if joined != tc.patch || r.Files[0].Pages() != len(tc.want) {
				t.Errorf("the pages together are %q, of a file that says it has %d", joined, r.Files[0].Pages())
			}
		})
	}
}

// A page is shorter where its answer has no room for all of it. Then it is
// the longest beginning that fits, and it ends after a line feed where one
// fits.
func TestPagesThatTheAnswerHasNoRoomFor(t *testing.T) {
	// A sign in quotes takes six times the room of a letter.
	weight := func(text string) int { return len(text) + 5*strings.Count(text, `"`) }
	room := func(n int) func(string) bool { return func(text string) bool { return weight(text) <= n } }
	for name, tc := range map[string]struct {
		patch string
		room  int
		want  []string
	}{
		"room for all of it":                               {`ab"cd` + "\n", 16, []string{`ab"cd` + "\n"}},
		"room for a part":                                  {`""""` + "\n", 16, []string{`""…`, `""` + "\n"}},
		"the line feed before the part":                    {"ab\n" + `""""` + "\n", 16, []string{"ab\n", `""…`, `""` + "\n"}},
		"exactly the room":                                 {`""` + "abc\n", 16, []string{`""` + "abc\n"}},
		"one byte over the room":                           {`""` + "abcd\n", 16, []string{`""abcd…`, "\n"}},
		"a character of several bytes where the room ends": {`"` + "abcdefgh€\n", 16, []string{`"abcdefgh…`, "€\n"}},
		"room for one sign a page":                         {`"""`, 6, []string{`"…`, `"…`, `"`}},
	} {
		t.Run(name, func(t *testing.T) {
			limits := small()
			limits.PatchFits = room(tc.room)
			r := one(t, limits, of(file("a", tc.patch)))
			reads := pages(t, r, r.Files[0])
			if got := texts(reads); !slices.Equal(got, tc.want) {
				t.Errorf("the pages are %q, want %q", got, tc.want)
			}
			for _, read := range reads {
				if weight(read.Text) > tc.room {
					t.Errorf("the page %q takes more room than there is", read.Text)
				}
			}
		})
	}
	// No room for even one character: there is no such review.
	for name, fits := range map[string]func(string) bool{
		"room for nothing":                       func(string) bool { return false },
		"room for no character":                  func(text string) bool { return text == "" },
		"room for less than the first character": func(text string) bool { return len(text) < 3 },
	} {
		limits := small()
		limits.PatchFits = fits
		store := review.NewStore(limits, &counting{})
		candidate, err := store.Open(context.Background(), giving(of(file("a", "€uro\n"))))
		if !errors.Is(err, review.ErrWide) || candidate != nil || review.Used(store) != 0 {
			t.Errorf("%s: Open = %v, %v", name, candidate, err)
		}
	}
}

// Whatever the patch and the limits, the pages are the patch, each fits,
// and none could have been longer.
func TestPagesAreThePatch(t *testing.T) {
	parts := []string{"a", "\n", `"`, "я", "€", "😀", "\r\n", "\\", "<", "\x00", "long line without an end ", "\n\n"}
	for seed := range 400 {
		var patch strings.Builder
		for i, n := 0, seed%37+1; i < n; i++ {
			patch.WriteString(parts[(seed*7+i*i*3+i)%len(parts)])
		}
		limit, room := seed%13+4, seed%29+6
		weight := func(text string) int {
			return len(text) + 5*strings.Count(text, `"`) + 12*strings.Count(text, "\x00") + 11*strings.Count(text, "<")
		}
		limits := small()
		limits.PatchPage = limit
		limits.PatchFits = func(text string) bool { return weight(text) <= room }
		store := review.NewStore(limits, &counting{})
		candidate, err := store.Open(context.Background(), giving(of(file("a", patch.String()))))
		if errors.Is(err, review.ErrWide) {
			// A character that takes more room than there is.
			if room >= 13 {
				t.Errorf("seed %d: no room in %d for a character of %q", seed, room, patch.String())
			}
			continue
		}
		if err != nil {
			t.Fatalf("seed %d: Open = %v", seed, err)
		}
		candidate.Install()
		r := candidate.Review
		rest := patch.String()
		for _, read := range pages(t, r, r.Files[0]) {
			if !strings.HasPrefix(rest, read.Text) || read.Text == "" || len(read.Text) > limit || weight(read.Text) > room || !utf8.ValidString(read.Text) {
				t.Fatalf("seed %d: the page %q of the rest %q, with the limit %d and the room %d", seed, read.Text, rest, limit, room)
			}
			rest = rest[len(read.Text):]
			feed := strings.HasSuffix(read.Text, "\n")
			switch {
			case rest == "":
				if read.Within {
					t.Fatalf("seed %d: the last page %q ends within a line", seed, read.Text)
				}
			case read.Within == feed:
				t.Fatalf("seed %d: the page %q says within=%v", seed, read.Text, read.Within)
			case read.Within:
				// No line feed in the page, and one character more would
				// not fit.
				_, width := utf8.DecodeRuneInString(rest)
				if longer := read.Text + rest[:width]; strings.Contains(read.Text, "\n") || len(longer) <= limit && weight(longer) <= room {
					t.Fatalf("seed %d: the page %q could be longer by %q", seed, read.Text, rest[:width])
				}
			default:
				// It ends after the last line feed that fits: up to the
				// next one, or the end, is too much.
				end := strings.Index(rest, "\n") + 1
				if end == 0 {
					end = len(rest)
				}
				if longer := read.Text + rest[:end]; len(longer) <= limit && weight(longer) <= room {
					t.Fatalf("seed %d: the page %q could go on with %q", seed, read.Text, rest[:end])
				}
			}
		}
		if rest != "" {
			t.Fatalf("seed %d: the pages end before %q", seed, rest)
		}
	}
}

// A file whose patch is no text has no page, and neither has a file without
// a patch. Its gaps stay, and it is asked for like any other.
func TestAFileWithoutPages(t *testing.T) {
	r := one(t, small(), of(
		file("latin", "caf\xe9\n", forge.UnsupportedEncoding),
		file("none", "", forge.NoPatch),
		file("cut", "@@ -1 +1 @@\n-a\n", forge.Truncated),
		file("whole", "@@ -1 +1 @@\n-a\n+b\n"),
	))
	for i, want := range []int{0, 0, 1, 2} {
		if got := r.Files[i].Pages(); got != want {
			t.Errorf("%s has %d pages, want %d", r.Files[i].NewPath, got, want)
		}
	}
	for _, f := range r.Files[:2] {
		read, delivered, err := r.Patch(f.ID, nil)
		if err != nil || read.File != f || read.Page != 0 || read.Text != "" || read.Next != "" || read.Within {
			t.Errorf("%s: Patch = %+v, %v", f.NewPath, read, err)
		}
		delivered()
		// It is in neither count: its gap says what is missing.
		if c := r.Coverage(); c.PatchesDelivered != 0 || len(c.Unread) != 2 || c.WithGaps != 3 || c.Files != 4 {
			t.Errorf("%s: the coverage is %+v", f.NewPath, c)
		}
		for _, cursor := range []string{"", "x", f.ID, r.ID} {
			if _, _, err := r.Patch(f.ID, &cursor); !errors.Is(err, review.ErrNoCursor) {
				t.Errorf("%s with the cursor %q: Patch = %v", f.NewPath, cursor, err)
			}
		}
	}
	// A patch with a gap that is text has its pages, and reading them
	// leaves the gap.
	cut := r.Files[2]
	read, delivered, err := r.Patch(cut.ID, nil)
	if err != nil || read.Text != "@@ -1 +1 @@\n-a\n" || !slices.Equal(read.File.Gaps, []forge.Gap{forge.Truncated}) {
		t.Errorf("Patch = %+v, %v", read, err)
	}
	delivered()
	if c := r.Coverage(); c.PatchesDelivered != 1 || c.WithGaps != 3 || c.Complete {
		t.Errorf("the coverage is %+v", c)
	}
}

// A page counts as delivered when the caller says so, and not when it is
// read. The coverage that comes with a page counts that page, and no page
// of another call that was not delivered.
func TestDelivery(t *testing.T) {
	r := one(t, small(), of(file("a", "0123456789abcde\nsecond\n"), file("b", "one\n")))
	a, b := r.Files[0], r.Files[1]
	if c := r.Coverage(); c.Files != 2 || c.WithGaps != 0 || c.PatchesDelivered != 0 || !slices.Equal(c.Unread, []string{a.ID, b.ID}) || c.Complete {
		t.Errorf("before anything is read: %+v", c)
	}
	first, deliverFirst, err := r.Patch(a.ID, nil)
	if err != nil || first.Next == "" || !slices.Equal(first.Coverage.Unread, []string{a.ID, b.ID}) {
		t.Fatalf("Patch = %+v, %v", first, err)
	}
	second, deliverSecond, _ := r.Patch(a.ID, &first.Next)
	// Each call sees its own page as delivered, and not the other's.
	if !slices.Equal(second.Coverage.Unread, []string{a.ID, b.ID}) || second.Coverage.PatchesDelivered != 0 || second.Next != "" {
		t.Errorf("the second page says %+v", second.Coverage)
	}
	whole, deliverWhole, _ := r.Patch(b.ID, nil)
	if !slices.Equal(whole.Coverage.Unread, []string{a.ID}) || whole.Coverage.PatchesDelivered != 1 {
		t.Errorf("the page of the other file says %+v", whole.Coverage)
	}
	// Nothing was delivered by reading.
	if c := r.Coverage(); c.PatchesDelivered != 0 || len(c.Unread) != 2 {
		t.Errorf("after three reads without a delivery: %+v", c)
	}
	deliverSecond()
	if c := r.Coverage(); c.PatchesDelivered != 0 || !slices.Equal(c.Unread, []string{a.ID, b.ID}) {
		t.Errorf("after the second page of two: %+v", c)
	}
	// Delivered once or many times is delivered.
	deliverFirst()
	deliverFirst()
	deliverSecond()
	if c := r.Coverage(); c.PatchesDelivered != 1 || !slices.Equal(c.Unread, []string{b.ID}) || c.Complete {
		t.Errorf("after both pages of the first file: %+v", c)
	}
	// Reading a page again gives the same page and the same cursor.
	again, _, _ := r.Patch(a.ID, nil)
	if again.Text != first.Text || again.Next != first.Next || again.Page != 1 {
		t.Errorf("the first page read again is %+v, was %+v", again, first)
	}
	deliverWhole()
	if c := r.Coverage(); c.PatchesDelivered != 2 || len(c.Unread) != 0 || c.Unread == nil || c.Complete {
		t.Errorf("after every patch, with the discussion unread: %+v", c)
	}
	talk, deliverTalk, err := r.Threads(nil)
	if err != nil || !talk.Coverage.Complete || talk.Page != 1 || talk.Pages != 1 || len(talk.Comments) != 0 || talk.Next != "" {
		t.Errorf("Threads = %+v, %v", talk, err)
	}
	if r.Coverage().Complete {
		t.Error("the coverage is complete before the page of the discussion was delivered")
	}
	deliverTalk()
	if c := r.Coverage(); !c.Complete || c.Discussion.Delivered != 1 || c.Discussion.Pages != 1 {
		t.Errorf("after everything: %+v", c)
	}
}

// Many calls at once lose no page.
func TestDeliveryOfManyAtOnce(t *testing.T) {
	limits := small()
	limits.Files = 40
	var files []forge.FileChange
	for i := range 40 {
		files = append(files, file(fmt.Sprint("f", i), strings.Repeat("line\n", 20)))
	}
	r := one(t, limits, of(files...))
	var wait sync.WaitGroup
	for _, f := range r.Files {
		for range 3 {
			wait.Go(func() {
				var cursor *string
				for {
					read, delivered, err := r.Patch(f.ID, cursor)
					if err != nil {
						t.Error(err)
						return
					}
					delivered()
					if read.Next == "" {
						return
					}
					cursor = &read.Next
				}
			})
		}
	}
	wait.Go(func() {
		_, delivered, _ := r.Threads(nil)
		delivered()
	})
	wait.Wait()
	if c := r.Coverage(); !c.Complete || c.PatchesDelivered != 40 || len(c.Unread) != 0 {
		t.Errorf("after every page was delivered at once: %+v", c)
	}
}

// What the coverage says, case by case.
func TestCoverage(t *testing.T) {
	whole := file("a", "one\n")
	holed := file("b", "one\n", forge.Truncated)
	unreadable := file("c", "", forge.NoPatch)
	bare := forge.FileChange{Status: forge.Modified, OldPath: "d", NewPath: "d"}
	part := forge.ThreadSet{Gaps: []forge.DiscussionGap{forge.MoreComments}}
	detached := forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{{ID: "2", Parent: "1", Body: "x"}}, Detached: true, Resolution: forge.ThreadUnknown}}, Gaps: []forge.DiscussionGap{forge.DetachedReply}}
	long := forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{{ID: "1", Body: strings.Repeat("x", 21)}}, Resolution: forge.ThreadUnresolved}}}
	for name, tc := range map[string]struct {
		files      []forge.FileChange
		discussion forge.ThreadSet
		patches    bool // every page of every patch is delivered
		talk       bool // every page of the discussion is delivered
		want       bool
	}{
		"complete, nothing read":                         {[]forge.FileChange{whole}, forge.ThreadSet{}, false, false, false},
		"complete, the patches read":                     {[]forge.FileChange{whole}, forge.ThreadSet{}, true, false, false},
		"complete, the discussion read":                  {[]forge.FileChange{whole}, forge.ThreadSet{}, false, true, false},
		"complete, everything read":                      {[]forge.FileChange{whole}, forge.ThreadSet{}, true, true, true},
		"a file with a gap, everything read":             {[]forge.FileChange{whole, holed}, forge.ThreadSet{}, true, true, false},
		"a file without a patch, everything read":        {[]forge.FileChange{whole, unreadable}, forge.ThreadSet{}, true, true, false},
		"a file without a patch and without a gap":       {[]forge.FileChange{whole, bare}, forge.ThreadSet{}, true, true, false},
		"more comments at the provider, everything read": {[]forge.FileChange{whole}, part, true, true, false},
		"a reply without its parent, everything read":    {[]forge.FileChange{whole}, detached, true, true, false},
		"a comment that was cut, everything read":        {[]forge.FileChange{whole}, long, true, true, false},
		"no file, the discussion read":                   {nil, forge.ThreadSet{}, true, true, true},
		"no file, nothing read":                          {nil, forge.ThreadSet{}, true, false, false},
		"no file, a part of the discussion":              {nil, part, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			captured := of(tc.files...)
			captured.Discussion = tc.discussion
			r := one(t, small(), captured)
			if r.Coverage().Complete {
				t.Error("the coverage is complete before anything was delivered")
			}
			if tc.patches {
				for _, f := range r.Files {
					var cursor *string
					for {
						read, delivered, err := r.Patch(f.ID, cursor)
						if err != nil {
							t.Fatal(err)
						}
						delivered()
						if read.Next == "" {
							break
						}
						cursor = &read.Next
					}
				}
			}
			if tc.talk {
				var cursor *string
				for {
					read, delivered, err := r.Threads(cursor)
					if err != nil {
						t.Fatal(err)
					}
					delivered()
					if read.Next == "" {
						break
					}
					cursor = &read.Next
				}
			}
			c := r.Coverage()
			if c.Complete != tc.want {
				t.Errorf("the coverage is %+v, want complete=%v", c, tc.want)
			}
			if c.Discussion.Complete() != (len(tc.discussion.Gaps) == 0 && !c.Discussion.Cut) || !slices.Equal(c.Discussion.Gaps, tc.discussion.Gaps) {
				t.Errorf("the discussion is %+v", c.Discussion)
			}
		})
	}
}

// A handle is good in the place that it was given for, and nowhere else.
func TestHandlesOfAnotherPlace(t *testing.T) {
	store := review.NewStore(small(), &counting{})
	long := "0123456789abcde\nsecond page\nthird\n"
	talk := forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{{ID: "1", Body: strings.Repeat("a", 20)}, {ID: "2", Parent: "1", Body: strings.Repeat("b", 20)}, {ID: "3", Parent: "1", Body: strings.Repeat("c", 20)}}, Resolution: forge.ThreadUnresolved}}}
	captured := of(file("a", long), file("b", long))
	captured.Discussion = talk
	r, other := opened(t, store, captured), opened(t, store, captured)
	a, b := r.Files[0], r.Files[1]
	first, _, _ := r.Patch(a.ID, nil)
	ofB, _, _ := r.Patch(b.ID, nil)
	ofOther, _, _ := other.Patch(other.Files[0].ID, nil)
	page, _, _ := r.Threads(nil)
	ofOtherTalk, _, _ := other.Threads(nil)
	if first.Next == "" || ofB.Next == "" || ofOther.Next == "" || page.Next == "" || ofOtherTalk.Next == "" {
		t.Fatal("a list has one page only")
	}

	for name, id := range map[string]string{
		"no handle": "", "an invented one": "file_00000000000000000000000000000000", "the review": r.ID, "a cursor": first.Next,
		"a file of another review": other.Files[0].ID, "a comment": page.Comments[0].ID, "the path": "a", "the file with a space": a.ID + " ",
	} {
		if _, _, err := r.Patch(id, nil); !errors.Is(err, review.ErrNoFile) {
			t.Errorf("%s as a file: Patch = %v", name, err)
		}
	}
	for name, cursor := range map[string]string{
		"an empty cursor": "", "an invented one": "patchpage_00000000000000000000000000000000", "the cursor of another file": ofB.Next,
		"the cursor of another review": ofOther.Next, "a cursor of the discussion": page.Next, "the file": a.ID, "the review": r.ID,
		"the cursor in upper case": strings.ToUpper(first.Next), "the cursor with a space": first.Next + " ", "a number": "2",
	} {
		if _, _, err := r.Patch(a.ID, &cursor); !errors.Is(err, review.ErrNoCursor) {
			t.Errorf("%s: Patch = %v", name, err)
		}
	}
	for name, cursor := range map[string]string{
		"an empty cursor": "", "an invented one": "threadspage_00000000000000000000000000000000", "the cursor of a file": first.Next,
		"the cursor of another review": ofOtherTalk.Next, "a comment": page.Comments[0].ID, "the review": r.ID, "a number": "2",
	} {
		if _, _, err := r.Threads(&cursor); !errors.Is(err, review.ErrNoCursor) {
			t.Errorf("%s: Threads = %v", name, err)
		}
	}
	// And each leads to its own page in its own place.
	if second, _, err := r.Patch(a.ID, &first.Next); err != nil || second.Page != 2 || second.Text != "second page\n" || second.Next == "" {
		t.Errorf("the second page is %+v, %v", second, err)
	}
	if second, _, err := r.Threads(&page.Next); err != nil || second.Page != 2 || len(second.Comments) != 1 {
		t.Errorf("the second page of the discussion is %+v, %v", second, err)
	}
	// Nothing of this was a delivery.
	if c := r.Coverage(); c.PatchesDelivered != 0 || c.Discussion.Delivered != 0 {
		t.Errorf("the coverage is %+v", c)
	}
}

func comment(id, parent, body string) forge.Comment {
	return forge.Comment{ID: id, Parent: parent, Body: body, Author: forge.Account{ID: "{" + id + "}", Name: "N" + id}}
}

// talkPages reads every page of the discussion and delivers none.
func talkPages(t *testing.T, r *review.Review) [][]review.Comment {
	t.Helper()
	var out [][]review.Comment
	var cursor *string
	for {
		read, _, err := r.Threads(cursor)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, read.Comments)
		if read.Page != len(out) {
			t.Fatalf("page %d calls itself page %d", len(out), read.Page)
		}
		if read.Next == "" {
			if read.Pages != len(out) {
				t.Fatalf("%d pages of a discussion that says it has %d", len(out), read.Pages)
			}
			return out
		}
		next := read.Next
		cursor = &next
	}
}

// The discussion is handed out comment by comment, thread after thread, in
// pages of whole comments.
func TestPagesOfADiscussion(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	set := forge.ThreadSet{
		Threads: []forge.Thread{
			{Resolution: forge.ThreadResolved, Comments: []forge.Comment{comment("10", "", "0123456789"), comment("11", "10", "0123456789"), comment("12", "11", "0123456789012345678901234")}},
			{Resolution: forge.ThreadUnknown, Detached: true, Comments: []forge.Comment{comment("21", "20", "x"), comment("22", "21", "")}},
			{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{
				{ID: "30", Deleted: true, Pending: true, Created: "then", Updated: "later", Author: forge.Account{Name: "A name that is long"},
					Inline: &forge.Inline{Path: "dir/file", To: n(4), StartTo: n(2)}},
			}},
		},
		Gaps: []forge.DiscussionGap{forge.DetachedReply},
	}
	captured := of(file("a", "one\n"))
	captured.Discussion = set
	r := one(t, small(), captured)
	got := talkPages(t, r)
	// 40 bytes of text a page: two comments of ten with the one that was
	// cut to twenty, then the rest.
	if len(got) != 2 || len(got[0]) != 3 || len(got[1]) != 3 {
		t.Fatalf("the pages have %d and %d comments", len(got[0]), len(got[len(got)-1]))
	}
	all := slices.Concat(got...)
	first, second, third, detached, reply, deleted := all[0], all[1], all[2], all[3], all[4], all[5]
	handles := map[string]bool{}
	for _, c := range all {
		if !strings.HasPrefix(c.ID, "comment_") || len(c.ID) != len("comment_")+32 || handles[c.ID] {
			t.Errorf("the handle %q", c.ID)
		}
		handles[c.ID] = true
	}
	for i, want := range []review.Comment{
		{ID: first.ID, Thread: first.ID, Author: forge.Account{ID: "{10}", Name: "N10"}, Body: "0123456789", Resolution: forge.ThreadResolved},
		{ID: second.ID, Thread: first.ID, Parent: first.ID, Author: forge.Account{ID: "{11}", Name: "N11"}, Body: "0123456789", Resolution: forge.ThreadResolved},
		{ID: third.ID, Thread: first.ID, Parent: second.ID, Author: forge.Account{ID: "{12}", Name: "N12"}, Body: "01234567890123456789", BodyCut: true, Resolution: forge.ThreadResolved},
		{ID: detached.ID, Thread: detached.ID, Detached: true, Author: forge.Account{ID: "{21}", Name: "N21"}, Body: "x", Resolution: forge.ThreadUnknown},
		{ID: reply.ID, Thread: detached.ID, Parent: detached.ID, Author: forge.Account{ID: "{22}", Name: "N22"}, Resolution: forge.ThreadUnknown},
		{ID: deleted.ID, Thread: deleted.ID, Author: forge.Account{Name: "A name"}, NameCut: true, Created: "then", Updated: "later", Deleted: true, Pending: true, Resolution: forge.ThreadUnresolved},
	} {
		c := all[i]
		place := c.Inline
		c.Inline = nil
		if c != want {
			t.Errorf("comment %d is\n%+v, want\n%+v", i, c, want)
		}
		if (place != nil) != (i == 5) {
			t.Errorf("comment %d has the place %+v", i, place)
		}
	}
	if place := deleted.Inline; place == nil || place.Path != "dir/file" || place.From != nil || *place.To != 4 || place.StartFrom != nil || *place.StartTo != 2 {
		t.Errorf("the place is %+v", place)
	}
	// The provider's own reason and the cut are two reasons.
	if d := r.Coverage().Discussion; !slices.Equal(d.Gaps, []forge.DiscussionGap{forge.DetachedReply}) || !d.Cut || d.Complete() || d.Pages != 2 {
		t.Errorf("the discussion is %+v", d)
	}
}

// How the comments fill their pages.
func TestCommentsFillTheirPages(t *testing.T) {
	sizes := func(pages [][]review.Comment) string {
		var out []string
		for _, page := range pages {
			var lens []string
			for _, c := range page {
				lens = append(lens, fmt.Sprint(len(c.Body)))
			}
			out = append(out, strings.Join(lens, "+"))
		}
		return strings.Join(out, " | ")
	}
	thread := func(bodies ...int) forge.ThreadSet {
		var comments []forge.Comment
		for i, n := range bodies {
			parent := ""
			if i > 0 {
				parent = "1"
			}
			comments = append(comments, forge.Comment{ID: fmt.Sprint(i + 1), Parent: parent, Body: strings.Repeat("x", n)})
		}
		return forge.ThreadSet{Threads: []forge.Thread{{Comments: comments, Resolution: forge.ThreadUnresolved}}}
	}
	atMost := func(n int) func([]review.Comment) bool {
		return func(page []review.Comment) bool { return len(page) <= n }
	}
	for name, tc := range map[string]struct {
		set  forge.ThreadSet
		fits func([]review.Comment) bool
		want string
	}{
		"no comment":                {forge.ThreadSet{}, nil, ""},
		"one comment":               {thread(5), nil, "5"},
		"exactly a page of text":    {thread(20, 20), nil, "20+20"},
		"one byte more than a page": {thread(20, 20, 1), nil, "20+20 | 1"},
		"comments without a text":   {thread(0, 0, 0, 0, 0), nil, "0+0+0+0+0"},
		"a comment that was cut":    {thread(19, 300, 2), nil, "19+20 | 2"},
		"room for two comments":     {thread(1, 1, 1, 1, 1), atMost(2), "1+1 | 1+1 | 1"},
		"room for one comment":      {thread(0, 0, 0), atMost(1), "0 | 0 | 0"},
		"text and room":             {thread(20, 20, 1, 1, 1, 1), atMost(3), "20+20 | 1+1+1 | 1"},
	} {
		t.Run(name, func(t *testing.T) {
			limits := small()
			if tc.fits != nil {
				limits.ThreadsFit = tc.fits
			}
			captured := of()
			captured.Discussion = tc.set
			r := one(t, limits, captured)
			if got := sizes(talkPages(t, r)); got != tc.want {
				t.Errorf("the pages are %q, want %q", got, tc.want)
			}
		})
	}
	// A comment that no answer has room for, or a discussion whose empty
	// page has none: there is no such review.
	for name, tc := range map[string]struct {
		set  forge.ThreadSet
		fits func([]review.Comment) bool
	}{
		"no room for one comment": {thread(1, 1), atMost(0)},
		"no room for the second comment": {thread(1, 5), func(page []review.Comment) bool {
			return !slices.ContainsFunc(page, func(c review.Comment) bool { return len(c.Body) >= 5 })
		}},
		"no room for the empty page": {forge.ThreadSet{}, func([]review.Comment) bool { return false }},
	} {
		limits := small()
		limits.ThreadsFit = tc.fits
		captured := of(file("a", "one\n"))
		captured.Discussion = tc.set
		store := review.NewStore(limits, &counting{})
		if candidate, err := store.Open(context.Background(), giving(captured)); !errors.Is(err, review.ErrWide) || candidate != nil {
			t.Errorf("%s: Open = %v, %v", name, candidate, err)
		}
	}
}

// What a change says of itself is kept up to a length, and the review says
// where it cut.
func TestWhatIsKeptOfTheWordsOfAChange(t *testing.T) {
	captured := of(file("a", "one\n"))
	captured.Meta = forge.Meta{Title: "12345678", Description: "123456789012", Author: forge.Account{ID: "{author}", Name: "123456"}}
	r := one(t, small(), captured)
	if r.Title != "12345678" || r.TitleCut || r.Description != "123456789012" || r.DescriptionCut || r.Author != captured.Meta.Author || r.AuthorCut || r.Pin != pin {
		t.Errorf("at the limits: %+v", r)
	}
	captured.Meta = forge.Meta{Title: "1234567€", Description: "123456789012x", Author: forge.Account{ID: "{author}", Name: "12345я"}}
	r = one(t, small(), captured)
	if r.Title != "1234567" || !r.TitleCut || r.Description != "123456789012" || !r.DescriptionCut || r.Author.Name != "12345" || !r.AuthorCut || r.Author.ID != "{author}" {
		t.Errorf("over the limits: %q %v, %q %v, %+v %v", r.Title, r.TitleCut, r.Description, r.DescriptionCut, r.Author, r.AuthorCut)
	}
	// It is no evidence, and its cut is no gap.
	_, patch, _ := r.Patch(r.Files[0].ID, nil)
	_, talk, _ := r.Threads(nil)
	patch()
	talk()
	if !r.Coverage().Complete {
		t.Errorf("the coverage is %+v", r.Coverage())
	}
}

// failing gives no bits, and repeating the same bits each time.
type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type repeating struct{ after, n int }

func (r *repeating) Read(p []byte) (int, error) {
	r.n++
	clear(p)
	if r.n <= r.after {
		p[0] = byte(r.n)
	}
	return len(p), nil
}

// The limits of one process, each at its edge.
func TestLimitsOfAStore(t *testing.T) {
	t.Run("reviews", func(t *testing.T) {
		store := review.NewStore(small(), &counting{})
		for range 3 {
			opened(t, store, of(file("a", "one\n")))
		}
		asked := false
		candidate, err := store.Open(context.Background(), func(context.Context) (review.Captured, error) {
			asked = true
			return of(), nil
		})
		if !errors.Is(err, review.ErrFull) || candidate != nil || asked {
			t.Errorf("a fourth review: Open = %v, %v, after a capture: %v", candidate, err, asked)
		}
	})
	t.Run("files", func(t *testing.T) {
		store := review.NewStore(small(), &counting{})
		four := []forge.FileChange{file("a", "1\n"), file("b", "1\n"), file("c", "1\n"), file("d", "1\n")}
		if r := opened(t, store, of(four...)); len(r.Files) != 4 {
			t.Errorf("%d files", len(r.Files))
		}
		candidate, err := store.Open(context.Background(), giving(of(append(four, file("e", "1\n"))...)))
		if !errors.Is(err, review.ErrManyFiles) || candidate != nil {
			t.Errorf("a fifth file: Open = %v, %v", candidate, err)
		}
	})
	t.Run("a file without a page", func(t *testing.T) {
		// The provider gave neither a patch nor a reason.
		r := opened(t, review.NewStore(small(), &counting{}), of(file("a", ""), file("b", "1\n")))
		if gaps := r.Files[0].Gaps; !slices.Equal(gaps, []forge.Gap{forge.NoPatch}) || len(r.Files[1].Gaps) != 0 || r.Coverage().WithGaps != 1 {
			t.Errorf("its gaps are %v, and those of a file with a page %v", gaps, r.Files[1].Gaps)
		}
	})
	t.Run("a long discussion", func(t *testing.T) {
		// Two comments of 20 bytes fill a page.
		long := func(comments int) review.Captured {
			captured := of()
			for i := range comments {
				captured.Discussion.Threads = append(captured.Discussion.Threads, forge.Thread{Comments: []forge.Comment{{ID: strconv.Itoa(i + 1), Body: strings.Repeat("x", 20)}}})
			}
			return captured
		}
		store := review.NewStore(small(), &counting{})
		if r := opened(t, store, long(10)); r.Coverage().Discussion.Pages != 5 {
			t.Errorf("%d pages", r.Coverage().Discussion.Pages)
		}
		used := review.Used(store)
		if candidate, err := store.Open(context.Background(), giving(long(11))); !errors.Is(err, review.ErrLongTalk) || candidate != nil || review.Used(store) != used {
			t.Errorf("a sixth page: Open = %v, %v", candidate, err)
		}
	})
	t.Run("content", func(t *testing.T) {
		captured := of(file("path", "0123456789abcde\nsecond\n"))
		captured.Meta = forge.Meta{Title: "title", Description: "about", Author: forge.Account{ID: "{id}", Name: "name"}}
		captured.Discussion = forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{
			{ID: "1", Body: "body", Created: "then", Updated: "later", Author: forge.Account{ID: "{c}", Name: "who"}, Inline: &forge.Inline{Path: "where"}},
		}}}}
		size := review.Size(one(t, small(), captured))
		// What a review holds: its handles, the pin, the words of the
		// change, the paths, the pages and the comments.
		handles := len("review_") + len("file_") + len("patchpage_") + len("comment_") + 4*32
		texts := len("workspace/repo"+"{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"+"7"+"1111111111111111111111111111111111111111"+"2222222222222222222222222222222222222222"+"feature"+"main") +
			len("title"+"about"+"{id}"+"name") + 2*len("path") + len("0123456789abcde\nsecond\n") + len("body"+"then"+"later"+"{c}"+"who"+"where")
		if size != handles+texts {
			t.Errorf("the review counts %d bytes, want %d of handles and %d of texts", size, handles, texts)
		}
		limits := small()
		limits.Content = 2*size + 1
		store := review.NewStore(limits, &counting{})
		opened(t, store, captured)
		opened(t, store, captured)
		if candidate, err := store.Open(context.Background(), giving(captured)); !errors.Is(err, review.ErrContent) || candidate != nil || review.Used(store) != 2*size {
			t.Errorf("one byte short of room: Open = %v, %v, with %d bytes used", candidate, err, review.Used(store))
		}
		limits.Content = 2 * size
		store = review.NewStore(limits, &counting{})
		opened(t, store, captured)
		opened(t, store, captured)
		if review.Used(store) != 2*size {
			t.Errorf("%d bytes used, want %d", review.Used(store), 2*size)
		}
	})
}

// An open that fails, or that is given up, leaves nothing: no review, no
// content, and room for as many reviews as before.
func TestAnOpenThatComesToNothing(t *testing.T) {
	store := review.NewStore(small(), &counting{})
	closed := &forge.Refusal{Reason: forge.NotOpen}
	for name, capture := range map[string]func(context.Context) (review.Captured, error){
		"a capture that is refused": func(context.Context) (review.Captured, error) { return review.Captured{}, closed },
		"too many files":            giving(of(file("a", "1\n"), file("b", "1\n"), file("c", "1\n"), file("d", "1\n"), file("e", "1\n"))),
	} {
		candidate, err := store.Open(context.Background(), capture)
		if err == nil || candidate != nil || review.Used(store) != 0 {
			t.Errorf("%s: Open = %v, %v", name, candidate, err)
		}
	}
	if _, err := store.Open(context.Background(), func(context.Context) (review.Captured, error) { return review.Captured{}, closed }); err != closed {
		t.Errorf("the failure of the capture came back as %v", err)
	}
	// A candidate is no review until it is installed, and none at all once
	// it is given up.
	for range 5 {
		candidate, err := store.Open(context.Background(), giving(of(file("a", "one\n"))))
		if err != nil {
			t.Fatal(err)
		}
		if _, open := store.Review(candidate.Review.ID); open {
			t.Error("a candidate is open before it is installed")
		}
		candidate.Discard()
		candidate.Install()
		if _, open := store.Review(candidate.Review.ID); open || review.Used(store) != 0 {
			t.Error("a candidate that was given up is open")
		}
	}
	// The three places are still free.
	for range 3 {
		candidate, err := store.Open(context.Background(), giving(of(file("a", "one\n"))))
		if err != nil {
			t.Fatal(err)
		}
		candidate.Install()
		candidate.Discard()
		candidate.Install()
		if got, open := store.Review(candidate.Review.ID); !open || got != candidate.Review {
			t.Error("an installed review is not open")
		}
	}
	if size := review.Size(one(t, small(), of(file("a", "one\n")))); review.Used(store) != 3*size {
		t.Errorf("%d bytes used after three reviews of %d", review.Used(store), size)
	}
}

// A handle is never given twice within one review, the handle of a review
// is new among the open ones, and a review whose handles cannot be made is
// none. Between two reviews the handles of files, pages and comments are
// not compared: that they differ rests on the random source.
func TestHandlesThatCannotBeMade(t *testing.T) {
	captured := of(file("a", "0123456789abcde\nsecond\n"), file("b", "one\n"))
	captured.Discussion = forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{comment("1", "", strings.Repeat("x", 20)), comment("2", "1", strings.Repeat("x", 20)), comment("3", "1", "x")}}}}
	// The review, two files, a cursor, three comments and a cursor of the
	// discussion: eight handles.
	if candidate, err := review.NewStore(small(), &repeating{after: 8}).Open(context.Background(), giving(captured)); err != nil {
		t.Fatalf("with eight different handles: Open = %v", err)
	} else {
		candidate.Discard()
	}
	// With the same bits again, a handle is one that was given where its
	// kind was given with those bits before. The last two handles are the
	// third comment and the cursor of the discussion, which are of two
	// kinds: only from the sixth handle on does nothing repeat.
	for after := range 8 {
		store := review.NewStore(small(), &repeating{after: after})
		candidate, err := store.Open(context.Background(), giving(captured))
		if after >= 6 {
			if err != nil {
				t.Errorf("after %d different handles: Open = %v", after, err)
			} else {
				candidate.Discard()
			}
			continue
		}
		if !errors.Is(err, review.ErrHandle) || candidate != nil || review.Used(store) != 0 {
			t.Errorf("after %d different handles: Open = %v, %v", after, candidate, err)
		}
	}
	if candidate, err := review.NewStore(small(), failing{}).Open(context.Background(), giving(captured)); !errors.Is(err, review.ErrHandle) || candidate != nil {
		t.Errorf("without a source of bits: Open = %v, %v", candidate, err)
	}
	// A review whose handle another review has is not installed over it.
	store := review.NewStore(small(), &repeating{})
	first := opened(t, store, of())
	if candidate, err := store.Open(context.Background(), giving(of())); !errors.Is(err, review.ErrHandle) || candidate != nil {
		t.Errorf("a second review with the handle of the first: Open = %v, %v", candidate, err)
	}
	if got, _ := store.Review(first.ID); got != first {
		t.Error("the first review is not the one that is open")
	}
}

// One capture at a time. A second one waits, the reviews that are open stay
// readable meanwhile, and a caller that gives up while waiting gets nothing.
func TestOneCaptureAtATime(t *testing.T) {
	store := review.NewStore(small(), &counting{})
	before := opened(t, store, of(file("a", "one\n")))

	entered, release := make(chan struct{}), make(chan struct{})
	first := make(chan *review.Candidate)
	go func() {
		candidate, err := store.Open(context.Background(), func(context.Context) (review.Captured, error) {
			close(entered)
			<-release
			return of(file("b", "two\n")), nil
		})
		if err != nil {
			t.Error(err)
		}
		first <- candidate
	}()
	<-entered
	// While the first capture waits for its provider: an open review reads.
	if read, delivered, err := before.Patch(before.Files[0].ID, nil); err != nil || read.Text != "one\n" {
		t.Errorf("Patch = %+v, %v", read, err)
	} else {
		delivered()
	}
	if got, open := store.Review(before.ID); !open || got != before {
		t.Error("the open review cannot be found")
	}
	// A second capture does not begin, and its caller may give up.
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan error)
	go func() {
		_, err := store.Open(ctx, func(context.Context) (review.Captured, error) {
			t.Error("a second capture began while the first one ran")
			return review.Captured{}, nil
		})
		second <- err
	}()
	cancel()
	var gone error
	select {
	case gone = <-second:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the caller that gave up still waits for its turn")
	}
	var refusal *forge.Refusal
	if err := gone; !errors.As(err, &refusal) || refusal.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) {
		t.Errorf("the caller that gave up got %v", err)
	}
	// Nor does one begin while the first candidate is neither installed
	// nor given up.
	close(release)
	candidate := <-first
	third := make(chan *review.Candidate)
	began := make(chan struct{})
	go func() {
		c, err := store.Open(context.Background(), func(context.Context) (review.Captured, error) {
			close(began)
			return of(file("c", "three\n")), nil
		})
		if err != nil {
			t.Error(err)
		}
		third <- c
	}()
	select {
	case <-began:
		t.Fatal("a capture began before the candidate before it was settled")
	default:
	}
	if _, open := store.Review(candidate.Review.ID); open {
		t.Error("the candidate is open")
	}
	candidate.Install()
	<-began
	(<-third).Install()
	if _, open := store.Review(candidate.Review.ID); !open {
		t.Error("the installed review is not open")
	}
}

// Two reviews of one capture share nothing: neither a handle nor what was
// delivered. And a review keeps what it captured, whatever becomes of the
// capture.
func TestReviewsShareNothing(t *testing.T) {
	store := review.NewStore(small(), &counting{})
	patch := []byte("0123456789abcde\nsecond\n")
	placed := comment("1", "", "body")
	lines := []int64{3, 6, 2, 5}
	placed.Inline = &forge.Inline{Path: "a", From: &lines[0], To: &lines[1], StartFrom: &lines[2], StartTo: &lines[3]}
	captured := review.Captured{Pin: pin, Comparison: forge.Comparison{Files: []forge.FileChange{{Status: forge.Modified, OldPath: "a", NewPath: "a", Patch: patch, Gaps: []forge.Gap{forge.Truncated}}}},
		Discussion: forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{placed}, Resolution: forge.ThreadUnresolved}}, Gaps: []forge.DiscussionGap{forge.MoreComments}}}
	a, b := opened(t, store, captured), opened(t, store, captured)
	readA, deliverA, _ := a.Patch(a.Files[0].ID, nil)
	readB, _, _ := b.Patch(b.Files[0].ID, nil)
	talkA, deliverTalk, _ := a.Threads(nil)
	talkB, _, _ := b.Threads(nil)
	for _, pair := range [][2]string{{a.ID, b.ID}, {a.Files[0].ID, b.Files[0].ID}, {readA.Next, readB.Next}, {talkA.Comments[0].ID, talkB.Comments[0].ID}} {
		if pair[0] == pair[1] || pair[0] == "" {
			t.Errorf("the two reviews have the handles %q and %q", pair[0], pair[1])
		}
	}
	deliverA()
	deliverTalk()
	second, deliverSecond, _ := a.Patch(a.Files[0].ID, &readA.Next)
	deliverSecond()
	if c := b.Coverage(); c.PatchesDelivered != 0 || c.Discussion.Delivered != 0 || len(c.Unread) != 1 {
		t.Errorf("the other review says %+v", c)
	}
	if c := a.Coverage(); c.PatchesDelivered != 1 || c.Discussion.Delivered != 1 {
		t.Errorf("the review says %+v", c)
	}
	// The capture changes afterwards. The reviews do not.
	copy(patch, "XXXXXXXXXXXXXXXXXXXXXXX")
	captured.Comparison.Files[0].Gaps[0] = forge.Binary
	captured.Discussion.Gaps[0] = forge.DetachedReply
	captured.Discussion.Threads[0].Comments[0].Body = "another"
	for i := range lines {
		lines[i] = 99
	}
	captured.Discussion.Threads[0].Comments[0].Inline.Path = "another"
	again, _, _ := b.Patch(b.Files[0].ID, nil)
	talk, _, _ := b.Threads(nil)
	if again.Text != "0123456789abcde\n" || second.Text != "second\n" || again.File.Gaps[0] != forge.Truncated || talk.Comments[0].Body != "body" || talk.Coverage.Discussion.Gaps[0] != forge.MoreComments {
		t.Errorf("after the capture changed: %q, %q, %v, %q, %v", again.Text, second.Text, again.File.Gaps, talk.Comments[0].Body, talk.Coverage.Discussion.Gaps)
	}
	// The place of an inline comment is the review's own too, in each of
	// the two reviews, and neither has the numbers of the other.
	other, _, _ := a.Threads(nil)
	for name, at := range map[string]*forge.Inline{"one review": talk.Comments[0].Inline, "the other": other.Comments[0].Inline} {
		if at == nil || at.Path != "a" || at.From == nil || *at.From != 3 || at.To == nil || *at.To != 6 || at.StartFrom == nil || *at.StartFrom != 2 || at.StartTo == nil || *at.StartTo != 5 {
			t.Errorf("after the capture changed, %s has the place %+v", name, at)
		}
	}
	if x, y := talk.Comments[0].Inline, other.Comments[0].Inline; x == y || x.From == y.From || x.To == y.To || x.StartFrom == y.StartFrom || x.StartTo == y.StartTo {
		t.Error("the two reviews share the place of a comment")
	}
	// A place without a number stays without it.
	bare := comment("1", "", "body")
	bare.Inline = &forge.Inline{Path: "a", To: &lines[1]}
	only := opened(t, store, review.Captured{Pin: pin, Discussion: forge.ThreadSet{Threads: []forge.Thread{{Comments: []forge.Comment{bare}}}}})
	if read, _, _ := only.Threads(nil); read.Comments[0].Inline.From != nil || read.Comments[0].Inline.StartFrom != nil || read.Comments[0].Inline.StartTo != nil || *read.Comments[0].Inline.To != 99 {
		t.Errorf("a place with one number is %+v", read.Comments[0].Inline)
	}
}

// A caller that gave up is not let in, also when no capture is under way:
// its turn and the end of its context are there at once, and whichever is
// taken, nothing is captured for it.
func TestACallerThatGaveUpIsNotLetIn(t *testing.T) {
	store := review.NewStore(small(), &counting{})
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	for range 2000 {
		candidate, err := store.Open(gone, func(context.Context) (review.Captured, error) {
			calls++
			return of(file("a", "one\n")), nil
		})
		var refused *forge.Refusal
		if !errors.As(err, &refused) || refused.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || candidate != nil {
			t.Fatalf("Open = %v, %v", candidate, err)
		}
	}
	if reviews, content := store.Held(); calls != 0 || reviews != 0 || content != 0 {
		t.Errorf("%d captures began, and the store holds %d reviews of %d bytes", calls, reviews, content)
	}
	// The turn is free for a caller that waits for its review.
	opened(t, store, of(file("a", "one\n")))
}

// asking is a context that says when it is first asked for its end.
type asking struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (a *asking) Done() <-chan struct{} {
	a.once.Do(func() { close(a.asked) })
	return a.Context.Done()
}

// When the life that the callers share ends, the capture under way comes
// to nothing, also where the forge still answered it, and the one that
// waited for its turn does not begin.
func TestTheEndOfALifeEndsACaptureAndThoseThatWait(t *testing.T) {
	limits := small()
	var fits atomic.Int32
	limits.PatchFits = func(string) bool {
		fits.Add(1)
		return true
	}
	store := review.NewStore(limits, &counting{})
	life, end := context.WithCancel(context.Background())
	defer end()
	entered, release := make(chan struct{}), make(chan struct{})
	// The forge answers on every way out of the test.
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	defer letGo()
	// What takes no time is waited for this long, and no longer.
	soon := func(what string, happened <-chan struct{}) {
		t.Helper()
		select {
		case <-happened:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: not within ten seconds", what)
		}
	}
	captured := of(file("a", strings.Repeat("a line of a patch\n", 50)))

	type outcome struct {
		candidate *review.Candidate
		err       error
	}
	first, second := make(chan outcome, 1), make(chan outcome, 1)
	var began atomic.Int32
	go func() {
		candidate, err := store.Open(life, func(context.Context) (review.Captured, error) {
			close(entered)
			// The forge answers, whatever became of the caller.
			<-release
			return captured, nil
		})
		first <- outcome{candidate, err}
	}()
	soon("the first capture begins", entered)
	// The second caller says when it asks whether its context has ended,
	// which it does where it begins to wait for its turn. The turn is
	// taken: from then on it waits.
	waiting := &asking{Context: life, asked: make(chan struct{})}
	go func() {
		candidate, err := store.Open(waiting, func(context.Context) (review.Captured, error) {
			began.Add(1)
			return captured, nil
		})
		second <- outcome{candidate, err}
	}()
	soon("the second caller waits for its turn", waiting.asked)
	end()
	// The one that waited is told at once, while the first is still held.
	var got, held outcome
	select {
	case got = <-second:
	case <-time.After(10 * time.Second):
		t.Fatal("the capture that waited was not told that its life ended")
	}
	letGo()
	select {
	case held = <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("the capture under way did not end")
	}
	for name, o := range map[string]outcome{"the capture under way": held, "the capture that waited": got} {
		var refused *forge.Refusal
		if !errors.As(o.err, &refused) || refused.Reason != forge.Unavailable || !errors.Is(o.err, context.Canceled) || o.candidate != nil {
			t.Errorf("%s: Open = %v, %v", name, o.candidate, o.err)
		}
	}
	if reviews, content := store.Held(); began.Load() != 0 || fits.Load() != 0 || reviews != 0 || content != 0 {
		t.Errorf("%d further captures began, %d pages were cut, and the store holds %d reviews of %d bytes", began.Load(), fits.Load(), reviews, content)
	}
	// Nothing holds the turn.
	opened(t, store, captured)
}

// The making of the pages stops between two of them when the caller gives
// up, for a patch and for a discussion.
func TestTheCuttingOfPagesStopsForACallerThatGaveUp(t *testing.T) {
	long := of(file("a", strings.Repeat("a line of a patch\n", 200)))
	t.Run("a patch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		limits, asked := small(), 0
		limits.PatchFits = func(string) bool {
			if asked++; asked == 3 {
				cancel()
			}
			return true
		}
		store := review.NewStore(limits, &counting{})
		candidate, err := store.Open(ctx, giving(long))
		var refused *forge.Refusal
		if !errors.As(err, &refused) || refused.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || candidate != nil {
			t.Errorf("Open = %v, %v", candidate, err)
		}
		// The page that was being cut is the last one.
		if reviews, _ := store.Held(); asked != 3 || reviews != 0 {
			t.Errorf("%d pages were asked about, and the store holds %d reviews", asked, reviews)
		}
		opened(t, store, of(file("a", "one\n")))
	})
	t.Run("a discussion", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		limits, asked := small(), 0
		limits.ThreadsFit = func([]review.Comment) bool {
			if asked++; asked == 3 {
				cancel()
			}
			return true
		}
		var thread forge.Thread
		for i := range 200 {
			thread.Comments = append(thread.Comments, comment(strconv.Itoa(i+1), "", "a text"))
		}
		store := review.NewStore(limits, &counting{})
		candidate, err := store.Open(ctx, giving(review.Captured{Pin: pin, Discussion: forge.ThreadSet{Threads: []forge.Thread{thread}}}))
		var refused *forge.Refusal
		if !errors.As(err, &refused) || refused.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || candidate != nil {
			t.Errorf("Open = %v, %v", candidate, err)
		}
		// The comment that was being placed is the last one: it is asked
		// about twice at the most.
		if reviews, _ := store.Held(); asked > 4 || reviews != 0 {
			t.Errorf("%d pages were asked about, and the store holds %d reviews", asked, reviews)
		}
	})
	// A caller that gave up while the forge answered gets no page at all.
	t.Run("before the first page", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		limits, asked := small(), 0
		limits.PatchFits = func(string) bool {
			asked++
			return true
		}
		store := review.NewStore(limits, &counting{})
		candidate, err := store.Open(ctx, func(context.Context) (review.Captured, error) {
			cancel()
			return long, nil
		})
		if !errors.Is(err, context.Canceled) || candidate != nil || asked != 0 {
			t.Errorf("Open = %v, %v, after %d pages", candidate, err, asked)
		}
		// Also where there is nothing to cut.
		ctx, cancel = context.WithCancel(context.Background())
		candidate, err = store.Open(ctx, func(context.Context) (review.Captured, error) {
			cancel()
			return review.Captured{Pin: pin}, nil
		})
		if reviews, _ := store.Held(); !errors.Is(err, context.Canceled) || candidate != nil || reviews != 0 {
			t.Errorf("a change of no file: Open = %v, %v", candidate, err)
		}
	})
}
