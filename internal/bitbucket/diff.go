package bitbucket

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// section is the part of a raw diff that belongs to one file.
type section struct {
	header string // the "diff --git" line, without its line feed
	raw    []byte // every byte of the section, as it came

	created bool // "new file mode"
	deleted bool // "deleted file mode"
	// What the rename and the copy lines name, as far as they arrived.
	renameFrom, renameTo string
	copyFrom, copyTo     string
	// What the "---" and "+++" lines name, as far as they arrived.
	hasFrom, hasTo bool
	from, to       string

	hunks   int
	added   int
	removed int
	// content: what follows the lines before the content has begun: a
	// label, a note of content that is not text, a hunk, or a part of the
	// first of them at the end of the diff.
	content bool
	// anyOld, anyNew: a hunk says that the side has a line, changed or not:
	// one in its range, or the one that a range of no lines follows. Only
	// the range 0,0 says of a side that it has none.
	anyOld, anyNew bool

	// headed: every line before the content arrived. A section that was cut
	// short among those lines may lack what it would have said of its file.
	headed bool
	// settled: the lines say that there is no content to show: a rename or
	// a copy of the whole content, or a file without content that was
	// created or deleted.
	settled bool
	// noOld, noNew: the index line names no content, or that of a file
	// without content, on that side. Such a side has no line to lose or to
	// gain.
	noOld, noNew bool
	// gitlink: a mode says that the file is a commit of another repository.
	gitlink bool
	// binary: the section says that it does not show the content.
	binary bool
	// form: the section is in a form that git writes and this release does
	// not read.
	form bool
	// truncated: the section ends before it is whole.
	truncated bool
}

// quoted reports whether git wrote a path of the section in quotes, which
// it does for a name with a control character, a quote or a backslash, and
// as it is set up for a byte outside ASCII. No path that is written plainly
// holds a quote.
func (s *section) quoted() bool { return strings.Contains(s.header, `"`) }

// errGrammar says that the data is not a diff as git writes one.
var errGrammar = errors.New("not a diff")

// A path in quotes, as git writes it: no control character, and a quote or
// a backslash only in one of the escapes. quotedEscape is every beginning
// of an escape.
const (
	quotedUnit   = `(?:[^"\\\x00-\x1f\x7f]|\\[abtnvfr"\\]|\\[0-3][0-7]{2})`
	quotedPath   = quotedUnit + `+`
	quotedEscape = `\\(?:[0-3][0-7]?)?`
)

// quotedBegun is every beginning of a path in quotes on the side a or b,
// short of its closing quote.
func quotedBegun(side string) string {
	return `"(?:` + side + `(?:/` + quotedUnit + `*(?:` + quotedEscape + `)?)?)?`
}

// quotedWhole is a path in quotes on the side a or b.
func quotedWhole(side string) string { return `"` + side + `/` + quotedPath + `"` }

var (
	gitHeader    = []byte("diff --git ")
	binaryPatch  = []byte("GIT binary patch")
	noNewline    = []byte(`\ No newline at end of file`)
	fromLabel    = []byte("--- ")
	toLabel      = []byte("+++ ")
	hunkStart    = []byte("@@ -")
	binaryPrefix = []byte("Binary files ")

	modeLine   = regexp.MustCompile(`\A(old mode|new mode|deleted file mode|new file mode) ([0-7]{6})\z`)
	scoreLine  = regexp.MustCompile(`\A(similarity index|dissimilarity index) (0|[1-9][0-9]?|100)%\z`)
	nameLine   = regexp.MustCompile(`(?s)\A(rename from|rename to|copy from|copy to) (.+)\z`)
	indexLine  = regexp.MustCompile(`\Aindex ([0-9a-f]{4,64})\.\.([0-9a-f]{4,64})(?: ([0-7]{6}))?\z`)
	binaryLine = regexp.MustCompile(`(?s)\ABinary files .+ and .+ differ\z`)
	hunkLine   = regexp.MustCompile(`(?s)\A@@ -(0|[1-9][0-9]{0,8})(?:,(0|[1-9][0-9]{0,8}))? \+(0|[1-9][0-9]{0,8})(?:,(0|[1-9][0-9]{0,8}))? @@(?: .*)?\z`)
	// Every beginning of such a first line that has a quote in it.
	quotedTail = regexp.MustCompile(`(?s)\Adiff --git (?:` + quotedBegun("a") + `|` + quotedWhole("a") + `(?: (?:` + quotedBegun("b") + `|` + quotedWhole("b") + `|b(?:/[^"]*)?)?)?|a/[^"]+ (?:` + quotedBegun("b") + `|` + quotedWhole("b") + `))\z`)
	// The first line of a section with a path in quotes: both paths, or
	// either one beside a path that is written plainly and so has no quote.
	quotedHeader = regexp.MustCompile(`(?s)\Adiff --git (?:"a/` + quotedPath + `" "b/` + quotedPath + `"|"a/` + quotedPath + `" b/[^"]+|a/[^"]+ "b/` + quotedPath + `")\z`)

	// Every beginning of what follows the first words of a line: of a mode,
	// of a score, of the two names of an index line, of any text, of
	// nothing, and of the ranges of a hunk. Of the ranges, each number is
	// captured, and each comma and space that ends one.
	modePart  = regexp.MustCompile(`\A[0-7]{0,6}\z`)
	scorePart = regexp.MustCompile(`\A(?:(?:0|[1-9][0-9]?|100)%?)?\z`)
	indexPart = regexp.MustCompile(`\A(?:[0-9a-f]{0,64}|[0-9a-f]{4,64}\.|[0-9a-f]{4,64}\.\.[0-9a-f]{0,64}|[0-9a-f]{4,64}\.\.[0-9a-f]{4,64} [0-7]{0,6})\z`)
	anyPart   = regexp.MustCompile(`(?s)\A.*\z`)
	noPart    = regexp.MustCompile(`\A\z`)
	hunkPart  = regexp.MustCompile(`(?s)\A(?:(` + lineNumber + `)(?:(,)(` + lineNumber + `)?)?(?:( )(?:(\+)(?:(` + lineNumber + `)(?:(,)(` + lineNumber + `)?)?(?:( )(?:@(?:@(?: .*)?)?)?)?)?)?)?)?\z`)

	// The lines that a section may have before its content, by their first
	// words, and what begins the content, which has no kind.
	headerLines = []struct {
		kind string // as a preamble knows it
		word string
		rest *regexp.Regexp
	}{
		{"old mode", "old mode ", modePart}, {"new mode", "new mode ", modePart},
		{"deleted file mode", "deleted file mode ", modePart}, {"new file mode", "new file mode ", modePart},
		{"similarity index", "similarity index ", scorePart}, {"dissimilarity index", "dissimilarity index ", scorePart},
		{"rename from", "rename from ", anyPart}, {"rename to", "rename to ", anyPart},
		{"copy from", "copy from ", anyPart}, {"copy to", "copy to ", anyPart},
		{"index", "index ", indexPart},
		{"", "--- ", anyPart}, {"", "Binary files ", anyPart}, {"", "GIT binary patch", noPart},
	}
)

const (
	// A number of a line or of lines in the header of a hunk.
	lineNumber = `(?:0|[1-9][0-9]{0,8})`
	devNull    = "/dev/null"
	// The mode of a commit of another repository in the place of a file.
	gitlinkMode = "160000"
	// The names that git gives to the content of a file without content, by
	// its two ways of naming.
	emptySHA1   = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	emptySHA256 = "473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813"
)

// numeral is what the header of a hunk, or a part of one, gives of one of
// its four numbers.
type numeral struct {
	text string // its digits so far; none where the number has not begun
	open bool   // more digits may follow
}

// The greatest number that a header of a hunk can hold: nine digits.
const maxNumeral = 999999999

// within reports whether the number can be one from a to b: any number
// where it has not begun, itself where it is whole, and otherwise itself or
// a number that begins with its digits. A zero is whole: no other number
// begins with one.
func (n numeral) within(a, b int) bool {
	a, b = max(a, 0), min(b, maxNumeral)
	if a > b {
		return false
	}
	if n.text == "" {
		return true
	}
	more := len(strconv.Itoa(maxNumeral)) - len(n.text)
	if !n.open || n.text == "0" {
		more = 0
	}
	v := number([]byte(n.text))
	for scale := 1; more >= 0; more, scale = more-1, scale*10 {
		if v*scale <= b && v*scale+scale-1 >= a {
			return true
		}
	}
	return false
}

// lines walks the whole lines of the data. A last line without a line feed
// is not a line: it is what a cut left.
type lines struct {
	data []byte
	pos  int
}

// peek returns the next line without its line feed and where the line after
// it begins. ok is false when no whole line is left.
func (l *lines) peek() (line []byte, next int, ok bool) {
	i := bytes.IndexByte(l.data[l.pos:], '\n')
	if i < 0 {
		return nil, l.pos, false
	}
	return l.data[l.pos : l.pos+i], l.pos + i + 1, true
}

// parseDiff reads a raw diff into the sections of its files.
//
// It goes by counts and never by the look of a line. Inside a hunk exactly
// the lines that the hunk's header counts are taken, whatever they say, so
// that the content of a file cannot end a hunk or begin a section.
//
// What git writes and this release does not read (binary content, a copy)
// is marked on the section. A section that the end of the data or the next
// section cuts short is marked as truncated, and reading goes on. That holds
// for a cut anywhere: among the lines before the content, between the two
// labels, in a hunk. Anything else that is not the grammar of a diff is
// errGrammar.
//
// The data may end in a part of a line. Where some line that the last
// section may have next begins with that part, it belongs to that section,
// which is then cut short. A part that no such line begins with, by its form
// or by what the section said before, is not excused by the cut. Where it
// can only be the beginning of a further section, it is returned as tail.
// Any other part is errGrammar.
func parseDiff(data []byte) (sections []section, tail string, err error) {
	l := &lines{data: data}
	for {
		line, next, ok := l.peek()
		if !ok {
			break
		}
		if !bytes.HasPrefix(line, gitHeader) || bytes.IndexByte(line, '"') >= 0 && !quotedHeader.Match(line) {
			return nil, "", errGrammar
		}
		start := l.pos
		l.pos = next
		s := section{header: string(line)}
		if err := s.read(l); err != nil {
			return nil, "", err
		}
		s.raw = data[start:l.pos]
		sections = append(sections, s)
	}
	// What no section took as its own is the beginning of a further one:
	// of its first words, or of a first line, which with a quote in it has
	// to be the beginning of one with a path in quotes.
	if rest := data[l.pos:]; len(rest) > 0 {
		if !bytes.HasPrefix(rest, gitHeader) && !bytes.HasPrefix(gitHeader, rest) ||
			bytes.IndexByte(rest, '"') >= 0 && !quotedTail.Match(rest) {
			return nil, "", errGrammar
		}
		tail = string(rest)
	}
	return sections, tail, nil
}

// cut takes what the data ends in when no whole line is left: nothing, the
// beginning of a further section, which stays where it is, or a part of a
// line that the section may have next, which continues says. Such a part
// belongs to the section, which is then cut short. Any other part is no
// diff.
func (s *section) cut(l *lines, continues func(part []byte) bool) error {
	part := l.data[l.pos:]
	if len(part) == 0 || bytes.HasPrefix(part, gitHeader) {
		return nil
	}
	if continues != nil && continues(part) {
		s.truncated = true
		l.pos = len(l.data)
		return nil
	}
	if bytes.HasPrefix(gitHeader, part) {
		return nil
	}
	return errGrammar
}

// begins reports whether a line of the word, and of what may follow it,
// begins with the part.
func begins(part []byte, word string, rest *regexp.Regexp) bool {
	if len(part) <= len(word) {
		return strings.HasPrefix(word, string(part))
	}
	return bytes.HasPrefix(part, []byte(word)) && rest.Match(part[len(word):])
}

// preamble is what the lines of a section before its content said.
type preamble struct {
	seen map[string]bool
	last string // the kind of the last line
	// The percentage of a similarity or dissimilarity line, and the names
	// of the content before and after of an index line.
	score         string
	before, after string
}

// The lines that only come together.
var pairs = [...][2]string{{"old mode", "new mode"}, {"rename from", "rename to"}, {"copy from", "copy to"}}

// conflict reports whether the lines cannot all be of one section: a file
// is not new and gone at once, not renamed and copied at once, a score is
// one of the two, and a file that is new or gone has neither an old mode, a
// score, nor another name.
func (p *preamble) conflict() bool {
	seen := p.seen
	created, deleted := seen["new file mode"], seen["deleted file mode"]
	renamed := seen["rename from"] || seen["rename to"]
	copied := seen["copy from"] || seen["copy to"]
	similar, dissimilar := seen["similarity index"], seen["dissimilarity index"]
	return created && deleted || renamed && copied || similar && dissimilar ||
		(created || deleted) && (seen["old mode"] || seen["new mode"] || renamed || copied || similar || dissimilar)
}

// valid reports whether the lines can be all the lines before the content
// of a section. ends says that the section ends with them: no content
// follows.
//
// A section that ends right after the first line of a pair, or after a
// similarity, which is that of a rename or of a copy whose lines follow it,
// was cut short there. A first line whose second never comes before the
// content, and a second line alone, are no diff.
func (p *preamble) valid(ends bool) (cut, ok bool) {
	if p.conflict() {
		return false, false
	}
	for _, pair := range pairs {
		switch first, second := p.seen[pair[0]], p.seen[pair[1]]; {
		case first == second:
		case ends && first && p.last == pair[0]:
			cut = true
		default:
			return false, false
		}
	}
	if p.seen["similarity index"] && !p.seen["rename from"] && !p.seen["copy from"] {
		if !ends || p.last != "similarity index" {
			return false, false
		}
		cut = true
	}
	return cut, true
}

// admits reports whether a line of the kind may come next: one that the
// section does not have yet and that does not conflict with what it has.
// The kind of no name is the content, which may begin where the lines
// before it are whole.
func (p *preamble) admits(kind string) bool {
	if kind == "" {
		_, ok := p.valid(false)
		return ok
	}
	if p.seen[kind] {
		return false
	}
	p.seen[kind] = true
	conflict := p.conflict()
	delete(p.seen, kind)
	return !conflict
}

// read takes the lines of one section, after its first.
func (s *section) read(l *lines) error {
	p := &preamble{seen: map[string]bool{}}
	// A part of a line at the end is of this section where a line that may
	// come next begins with it.
	continues := func(part []byte) bool {
		for _, line := range headerLines {
			if begins(part, line.word, line.rest) && p.admits(line.kind) {
				// No line before the content begins as the content does.
				s.content = s.content || line.kind == ""
				return true
			}
		}
		return false
	}
	for {
		line, next, ok := l.peek()
		if !ok {
			if err := s.cut(l, continues); err != nil {
				return err
			}
			break
		}
		if bytes.HasPrefix(line, gitHeader) {
			break
		}
		if bytes.HasPrefix(line, fromLabel) {
			s.content = true
			if err := s.settle(p, false); err != nil {
				return err
			}
			return s.readPatch(l)
		}
		if bytes.Equal(line, binaryPatch) || bytes.HasPrefix(line, binaryPrefix) {
			s.content = true
			if err := s.settle(p, false); err != nil {
				return err
			}
			return s.readBinary(l)
		}
		var kind string
		if m := modeLine.FindSubmatch(line); m != nil {
			kind = string(m[1])
			s.gitlink = s.gitlink || string(m[2]) == gitlinkMode
		} else if m := scoreLine.FindSubmatch(line); m != nil {
			kind = string(m[1])
			p.score = string(m[2])
		} else if m := nameLine.FindSubmatch(line); m != nil {
			kind = string(m[1])
			switch name := string(m[2]); kind {
			case "rename from":
				s.renameFrom = name
			case "rename to":
				s.renameTo = name
			case "copy from":
				s.copyFrom = name
			case "copy to":
				s.copyTo = name
			}
		} else if m := indexLine.FindSubmatch(line); m != nil {
			kind = "index"
			p.before, p.after = string(m[1]), string(m[2])
			s.gitlink = s.gitlink || string(m[3]) == gitlinkMode
		} else {
			return errGrammar
		}
		if p.seen[kind] {
			return errGrammar
		}
		p.seen[kind] = true
		p.last = kind
		l.pos = next
	}
	return s.settle(p, true)
}

// settle takes from the lines before the content what the section says of
// its file. ends says that the section ends with them: no content follows.
func (s *section) settle(p *preamble, ends bool) error {
	seen := p.seen
	cut, ok := p.valid(ends)
	if !ok {
		return errGrammar
	}
	if cut {
		s.truncated = true
	}
	s.created, s.deleted = seen["new file mode"], seen["deleted file mode"]
	renamed, copied := seen["rename from"], seen["copy from"]
	similar := seen["similarity index"]
	scored := similar || seen["dissimilarity index"]
	if copied {
		s.form = true
	}
	// Where the lines say that there is no content to show, they say so
	// whatever follows them: a file without content that was created or
	// deleted, by the names of its content, and a rename or a copy of the
	// whole content. Git writes a similarity of 100% also for content that
	// differs, the same lines in another order, and then with an index
	// line. So a rename or a copy says it only where all of its lines
	// arrived: the section ends after them, or its content begins.
	indexed := seen["index"]
	s.noOld = indexed && (unborn(p.before) || empty(p.before))
	s.noNew = indexed && (unborn(p.after) || empty(p.after))
	switch {
	case s.created:
		s.settled = indexed && unborn(p.before) && empty(p.after)
	case s.deleted:
		s.settled = indexed && empty(p.before) && unborn(p.after)
	case renamed, copied:
		s.settled = similar && p.score == "100" && !indexed && (!s.truncated || s.content)
	}
	if !ends {
		s.headed = true
		return nil
	}

	// The section shows no content. That is all of it only where its lines
	// say that there is none to show, or where they are a mode alone.
	// Anywhere else the section was cut short before its content.
	whole := false
	switch {
	case s.truncated:
	case len(seen) == 0, copied:
		// A first line and nothing else says nothing about the file.
		s.form, whole = true, true
	case s.created, s.deleted, renamed:
		whole = s.settled
	default:
		whole = seen["old mode"] && !indexed && !scored
	}
	s.headed = whole
	if !whole {
		s.truncated = true
	}
	return nil
}

// empty reports whether an index line names the content of a file without
// content, in full or abbreviated.
func empty(name string) bool {
	return strings.HasPrefix(emptySHA1, name) || strings.HasPrefix(emptySHA256, name)
}

// unborn reports whether an index line names no content at all, as it does
// on the side where the file is not.
func unborn(name string) bool { return strings.Trim(name, "0") == "" }

// readBinary takes what a section says in place of content that a patch
// does not show.
func (s *section) readBinary(l *lines) error {
	line, next, _ := l.peek()
	s.binary = true
	l.pos = next
	if !bytes.Equal(line, binaryPatch) {
		// One line, and the section is over: whatever follows has to begin
		// the next one.
		if !binaryLine.Match(line) {
			return errGrammar
		}
		if _, _, ok := l.peek(); !ok {
			return s.cut(l, nil)
		}
		return nil
	}
	// An encoded patch. None of its lines can begin a section: they hold no
	// space.
	for {
		line, next, ok := l.peek()
		if !ok {
			// A part of a line is a part of the patch, unless it is the
			// whole beginning of a section.
			if part := l.data[l.pos:]; len(part) > 0 && !bytes.HasPrefix(part, gitHeader) {
				s.truncated = true
				l.pos = len(l.data)
			}
			return nil
		}
		if bytes.HasPrefix(line, gitHeader) {
			return nil
		}
		l.pos = next
	}
}

// readPatch takes the two labels and the hunks of a section.
func (s *section) readPatch(l *lines) error {
	line, next, _ := l.peek()
	s.from, s.hasFrom = string(line[len(fromLabel):]), true
	l.pos = next

	line, next, ok := l.peek()
	if !ok || bytes.HasPrefix(line, gitHeader) {
		s.truncated = true
		if !ok {
			return s.cut(l, func(part []byte) bool { return begins(part, string(toLabel), anyPart) })
		}
		return nil
	}
	if !bytes.HasPrefix(line, toLabel) {
		return errGrammar
	}
	s.to, s.hasTo = string(line[len(toLabel):]), true
	l.pos = next

	// Where the next hunk may begin on each side at the earliest, and by how
	// many lines the new side is ahead of the old one there.
	oldEnd, newEnd, ahead := 1, 1, 0
	// A side is over when its last line has no line feed.
	oldOver, newOver := false, false
	// more reports whether a further hunk may come. A hunk is apart from
	// the one before it by lines that both sides have. After the last line
	// of either side there are none. A file that is created or deleted has
	// one hunk, which is the whole of its one side.
	more := func() bool {
		return !oldOver && !newOver && !((s.created || s.deleted) && s.hunks > 0)
	}
	// fits reports whether a further hunk can have the four numbers. It is
	// the one rule for the header of a hunk, for a whole one and for a part
	// of one alike: a part is the beginning of a header where some numbers
	// that it leaves open fit.
	//
	// A range of no lines names the line that it follows, so that its first
	// line is one further, and not both ranges are of no lines. The ranges
	// are in order, without overlap, and as far apart on the two sides as
	// the hunks before moved them. A file that is created has no old line,
	// and one that is deleted no new line.
	//
	// oldBare and newBare ask for less: whether the hunk can have them with
	// a side that has no line at all, the range 0,0.
	fits := func(oldStart, oldCount, newStart, newCount numeral, oldBare, newBare bool) bool {
		if !more() {
			return false
		}
		for _, oldNone := range [...]bool{false, true} {
			for _, newNone := range [...]bool{false, true} {
				if oldNone && newNone || !oldCount.within(span(oldNone)) || !newCount.within(span(newNone)) || oldBare && !oldNone || newBare && !newNone {
					continue
				}
				// The starts that the ranges may have, the old one from a to
				// b and the new one from c to e.
				a, b := max(oldEnd, 1)-bit(oldNone), maxNumeral
				c, e := max(newEnd, 1)-bit(newNone), maxNumeral
				switch {
				case s.created:
					if !oldNone {
						continue
					}
					a, b, c, e = 0, 0, 1, 1
				case s.deleted:
					if !newNone {
						continue
					}
					a, b, c, e = 1, 1, 0, 0
				}
				if oldBare {
					b = min(b, 0)
				}
				if newBare {
					e = min(e, 0)
				}
				// The new start is the old one and d.
				d := bit(oldNone) + ahead - bit(newNone)
				if newStart.text == "" {
					if oldStart.within(max(a, c-d), min(b, e-d)) {
						return true
					}
					continue
				}
				// The new range has begun, so the old start is whole.
				if v := number([]byte(oldStart.text)); a <= v && v <= b && newStart.within(max(c, v+d), min(e, v+d)) {
					return true
				}
			}
		}
		return false
	}
	// begun takes the header of a further hunk, or a part of one, by its
	// four numbers, and reports whether a hunk can have them. A side has a
	// line where no hunk with these numbers leaves it without one.
	begun := func(oldStart, oldCount, newStart, newCount numeral) bool {
		if !fits(oldStart, oldCount, newStart, newCount, false, false) {
			return false
		}
		s.anyOld = s.anyOld || !fits(oldStart, oldCount, newStart, newCount, true, false)
		s.anyNew = s.anyNew || !fits(oldStart, oldCount, newStart, newCount, false, true)
		return true
	}
	// continues reports whether the header of a further hunk begins with
	// the part.
	continues := func(part []byte) bool {
		if len(part) <= len(hunkStart) {
			return bytes.HasPrefix(hunkStart, part) && begun(numeral{}, numeral{}, numeral{}, numeral{})
		}
		if !bytes.HasPrefix(part, hunkStart) {
			return false
		}
		m := hunkPart.FindSubmatch(part[len(hunkStart):])
		// A comma is followed by a number before its range ends.
		if m == nil || m[2] != nil && m[3] == nil && m[4] != nil || m[7] != nil && m[8] == nil && m[9] != nil {
			return false
		}
		return begun(numeral{string(m[1]), m[2] == nil && m[4] == nil}, partCount(m[2], m[3], m[4]),
			numeral{string(m[6]), m[7] == nil && m[9] == nil}, partCount(m[7], m[8], m[9]))
	}
	for {
		line, next, ok := l.peek()
		if !ok || bytes.HasPrefix(line, gitHeader) {
			if s.hunks == 0 {
				s.truncated = true
			}
			if ok {
				return nil
			}
			return s.cut(l, continues)
		}
		m := hunkLine.FindSubmatch(line)
		if m == nil || !begun(numeral{text: string(m[1])}, partCount(nil, m[2], line), numeral{text: string(m[3])}, partCount(nil, m[4], line)) {
			return errGrammar
		}
		oldCount, newCount := count(m[2]), count(m[4])
		oldFirst, newFirst := number(m[1]), number(m[3])
		if oldCount == 0 {
			oldFirst++
		}
		if newCount == 0 {
			newFirst++
		}
		l.pos = next
		s.hunks++

		oldLeft, newLeft := oldCount, newCount
		last := byte(0) // the sign of the line before
		// may reports whether a line with this sign may come next.
		may := func(sign byte) bool {
			switch sign {
			case ' ':
				return oldLeft > 0 && newLeft > 0 && !oldOver && !newOver
			case '-':
				return oldLeft > 0 && !oldOver
			case '+':
				return newLeft > 0 && !newOver
			default:
				return false
			}
		}
		// marker takes the line that says that the line before it is the
		// last of its file and has no line feed.
		marker := func() error {
			switch last {
			case '-':
				if oldOver || oldLeft != 0 {
					return errGrammar
				}
				oldOver = true
			case '+':
				if newOver || newLeft != 0 {
					return errGrammar
				}
				newOver = true
			case ' ':
				if oldOver || newOver || oldLeft != 0 || newLeft != 0 {
					return errGrammar
				}
				oldOver, newOver = true, true
			default:
				return errGrammar
			}
			last = '\\'
			return nil
		}
		// cutMarker reports whether the data ends in a part of a marker.
		cutMarker := func() bool {
			part := l.data[l.pos:]
			return len(part) > 0 && part[0] == '\\' && bytes.HasPrefix(noNewline, part)
		}
		for oldLeft > 0 || newLeft > 0 {
			line, next, ok := l.peek()
			if !ok || bytes.HasPrefix(line, gitHeader) {
				// No line of a hunk begins like a section: each has a sign
				// in front. The hunk is cut short.
				s.truncated = true
				if ok {
					return nil
				}
				// The data may end in a part of a line. It belongs to the
				// hunk where the hunk may have a line with that sign here.
				switch part := l.data[l.pos:]; {
				case len(part) == 0, bytes.HasPrefix(part, gitHeader):
				case may(part[0]), cutMarker() && marker() == nil:
					l.pos = len(l.data)
				case bytes.HasPrefix(gitHeader, part):
				default:
					return errGrammar
				}
				return nil
			}
			if len(line) == 0 {
				return errGrammar
			}
			switch sign := line[0]; {
			case sign == '\\':
				if !bytes.Equal(line, noNewline) {
					return errGrammar
				}
				if err := marker(); err != nil {
					return err
				}
			case !may(sign):
				return errGrammar
			default:
				if sign != '+' {
					oldLeft--
				}
				if sign != '-' {
					newLeft--
				}
				if sign == '-' {
					s.removed++
				}
				if sign == '+' {
					s.added++
				}
				last = sign
			}
			l.pos = next
		}
		// The last line of the hunk may have its marker still. Any other
		// line has to begin a hunk or a section: a line more than the hunk
		// counts is neither.
		if line, next, ok := l.peek(); ok && bytes.Equal(line, noNewline) {
			if err := marker(); err != nil {
				return err
			}
			l.pos = next
		} else if !ok && cutMarker() {
			if err := marker(); err != nil {
				return err
			}
			s.truncated = true
			l.pos = len(l.data)
			return nil
		}
		oldEnd, newEnd = oldFirst+oldCount, newFirst+newCount
		ahead += newCount - oldCount
	}
}

// span is the numbers that a count of lines may be: none, or one and more.
func span(none bool) (from, to int) {
	if none {
		return 0, 0
	}
	return 1, maxNumeral
}

func bit(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

// partCount is the count of a range as far as a header gives it: the digits
// after a comma, which may still go on where nothing ends the range, one
// line where the range ends without a count, and not begun otherwise.
func partCount(comma, digits, end []byte) numeral {
	switch {
	case digits != nil:
		return numeral{string(digits), end == nil}
	case comma == nil && end != nil:
		return numeral{text: "1"}
	default:
		return numeral{}
	}
}

func number(digits []byte) int {
	n, _ := strconv.Atoi(string(digits))
	return n
}

// count is the number of lines of a range. A range without one has one line.
func count(digits []byte) int {
	if digits == nil {
		return 1
	}
	return number(digits)
}
