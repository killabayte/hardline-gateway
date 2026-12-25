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

	// headed: every line before the content arrived. A section that was cut
	// short among those lines may lack what it would have said of its file.
	headed bool
	// settled: the lines say that there is no content to show: a rename of
	// the whole content, or a file without content that was created or
	// deleted.
	settled bool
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
// a backslash only in one of the escapes.
const quotedPath = `(?:[^"\\\x00-\x1f\x7f]|\\[abtnvfr"\\]|\\[0-3][0-7]{2})+`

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
	// The first line of a section with a path in quotes: both paths, or
	// either one beside a path that is written plainly and so has no quote.
	quotedHeader = regexp.MustCompile(`(?s)\Adiff --git (?:"a/` + quotedPath + `" "b/` + quotedPath + `"|"a/` + quotedPath + `" b/[^"]+|a/[^"]+ "b/` + quotedPath + `")\z`)

	// The beginnings of the lines that a section may have before its
	// content, and of the content itself.
	headerStarts = [][]byte{
		[]byte("old mode "), []byte("new mode "), []byte("deleted file mode "), []byte("new file mode "),
		[]byte("similarity index "), []byte("dissimilarity index "),
		[]byte("rename from "), []byte("rename to "), []byte("copy from "), []byte("copy to "),
		[]byte("index "), fromLabel, binaryPrefix, binaryPatch,
	}
)

const (
	devNull = "/dev/null"
	// The mode of a commit of another repository in the place of a file.
	gitlinkMode = "160000"
	// The names that git gives to the content of a file without content, by
	// its two ways of naming.
	emptySHA1   = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	emptySHA256 = "473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813"
)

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
// The data may end in a part of a line. Where that part can be the beginning
// of a line that the last section may have next, it belongs to that section,
// which is then cut short. Where it can only be the beginning of a further
// section, it is returned as tail. Any other part is errGrammar.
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
	// What no section took as its own is the beginning of a further one.
	if rest := data[l.pos:]; len(rest) > 0 {
		if !bytes.HasPrefix(rest, gitHeader) && !bytes.HasPrefix(gitHeader, rest) {
			return nil, "", errGrammar
		}
		tail = string(rest)
	}
	return sections, tail, nil
}

// cut takes what the data ends in when no whole line is left: nothing, the
// beginning of a further section, which stays where it is, or the beginning
// of one of the lines that the section may have next. Such a part belongs to
// the section, which is then cut short. Any other part is no diff.
func (s *section) cut(l *lines, starts ...[]byte) error {
	part := l.data[l.pos:]
	if len(part) == 0 || bytes.HasPrefix(part, gitHeader) {
		return nil
	}
	for _, start := range starts {
		if bytes.HasPrefix(part, start) || bytes.HasPrefix(start, part) {
			s.truncated = true
			l.pos = len(l.data)
			return nil
		}
	}
	if bytes.HasPrefix(gitHeader, part) {
		return nil
	}
	return errGrammar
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

// read takes the lines of one section, after its first.
func (s *section) read(l *lines) error {
	p := &preamble{seen: map[string]bool{}}
	for {
		line, next, ok := l.peek()
		if !ok {
			if err := s.cut(l, headerStarts...); err != nil {
				return err
			}
			break
		}
		if bytes.HasPrefix(line, gitHeader) {
			break
		}
		if bytes.HasPrefix(line, fromLabel) {
			if err := s.settle(p, false); err != nil {
				return err
			}
			return s.readPatch(l)
		}
		if bytes.Equal(line, binaryPatch) || bytes.HasPrefix(line, binaryPrefix) {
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
//
// Two lines that only come together are a pair. A section that ends right
// after the first of a pair was cut short there. A first line that anything
// else follows, and a second line alone, are no diff.
func (s *section) settle(p *preamble, ends bool) error {
	seen := p.seen
	for _, pair := range [...][2]string{{"old mode", "new mode"}, {"rename from", "rename to"}, {"copy from", "copy to"}} {
		switch first, second := seen[pair[0]], seen[pair[1]]; {
		case first == second:
		case ends && first && p.last == pair[0]:
			s.truncated = true
		default:
			return errGrammar
		}
	}
	s.created, s.deleted = seen["new file mode"], seen["deleted file mode"]
	renamed, copied := seen["rename from"], seen["copy from"]
	similar := seen["similarity index"]
	scored := similar || seen["dissimilarity index"]
	if s.created && s.deleted || renamed && copied || similar && seen["dissimilarity index"] ||
		(s.created || s.deleted) && (seen["old mode"] || renamed || copied || scored) {
		return errGrammar
	}
	// A similarity is that of a rename or of a copy, whose lines follow it.
	if similar && !renamed && !copied {
		if !ends || p.last != "similarity index" {
			return errGrammar
		}
		s.truncated = true
	}
	if copied {
		s.form = true
	}
	if !ends {
		s.headed = true
		return nil
	}

	// The section shows no content. That is all of it only where its lines
	// say that there is none to show: a rename of the whole content, a file
	// without content that was created or deleted, or a mode alone. Anywhere
	// else the section was cut short before its content.
	indexed := seen["index"]
	whole := false
	switch {
	case s.truncated:
	case len(seen) == 0, copied:
		// A first line and nothing else says nothing about the file.
		s.form, whole = true, true
	case s.created:
		s.settled = indexed && unborn(p.before) && empty(p.after)
		whole = s.settled
	case s.deleted:
		s.settled = indexed && empty(p.before) && unborn(p.after)
		whole = s.settled
	case renamed:
		s.settled = similar && p.score == "100" && !indexed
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
			return s.cut(l)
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
			return s.cut(l, toLabel)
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
	for {
		line, next, ok := l.peek()
		if !ok || bytes.HasPrefix(line, gitHeader) {
			if s.hunks == 0 {
				s.truncated = true
			}
			switch {
			case ok:
				return nil
			case oldOver || newOver:
				return s.cut(l)
			default:
				return s.cut(l, hunkStart)
			}
		}
		m := hunkLine.FindSubmatch(line)
		// A hunk is apart from the one before it by lines that both sides
		// have. After the last line of either side there are none, and so
		// no further hunk.
		if m == nil || oldOver || newOver {
			return errGrammar
		}
		oldStart, oldCount := number(m[1]), count(m[2])
		newStart, newCount := number(m[3]), count(m[4])
		// A file that is created has no old line, and one that is deleted
		// no new line: one hunk, which is the whole of the other side.
		if s.created && (s.hunks > 0 || oldStart != 0 || oldCount != 0 || newStart != 1) ||
			s.deleted && (s.hunks > 0 || newStart != 0 || newCount != 0 || oldStart != 1) {
			return errGrammar
		}
		// A range of no lines names the line that it follows.
		oldFirst, newFirst := oldStart, newStart
		if oldCount == 0 {
			oldFirst++
		}
		if newCount == 0 {
			newFirst++
		}
		if oldCount == 0 && newCount == 0 || oldFirst < 1 || newFirst < 1 {
			return errGrammar
		}
		// In order, without overlap, and as far apart on the two sides as
		// the hunks before it moved them.
		if oldFirst < oldEnd || newFirst < newEnd || newFirst-oldFirst != ahead {
			return errGrammar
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
