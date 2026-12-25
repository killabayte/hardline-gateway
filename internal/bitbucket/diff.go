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
	renamed bool // "rename from" and "rename to"
	// What the two rename lines name, when renamed.
	renameFrom, renameTo string
	// What the "---" and "+++" lines name, when labelled.
	labelled bool
	from, to string

	hunks   int
	added   int
	removed int

	// binary: the section says that it does not show the content.
	binary bool
	// form: the section is in a form that git writes and this release does
	// not read.
	form bool
	// truncated: the section ends before its own counts are met.
	truncated bool
}

// quoted reports whether git wrote a path of the section in quotes, which
// it does for a name with a control character, a quote, a backslash or a
// byte outside ASCII. No path that is written plainly holds a quote.
func (s *section) quoted() bool { return strings.Contains(s.header, `"`) }

// errGrammar says that the data is not a diff as git writes one.
var errGrammar = errors.New("not a diff")

var (
	gitHeader    = []byte("diff --git ")
	binaryPatch  = []byte("GIT binary patch")
	noNewline    = []byte(`\ No newline at end of file`)
	modeLine     = regexp.MustCompile(`\A(old mode|new mode|deleted file mode|new file mode) [0-7]{6}\z`)
	scoreLine    = regexp.MustCompile(`\A(similarity index|dissimilarity index) ([0-9]{1,3})%\z`)
	nameLine     = regexp.MustCompile(`\A(rename from|rename to|copy from|copy to) .`)
	indexLine    = regexp.MustCompile(`\Aindex ([0-9a-f]{4,64})\.\.([0-9a-f]{4,64})(?: [0-7]{6})?\z`)
	binaryLine   = regexp.MustCompile(`\ABinary files .+ and .+ differ\z`)
	hunkLine     = regexp.MustCompile(`\A@@ -(0|[1-9][0-9]{0,8})(?:,(0|[1-9][0-9]{0,8}))? \+(0|[1-9][0-9]{0,8})(?:,(0|[1-9][0-9]{0,8}))? @@(?: .*)?\z`)
	fromLabel    = []byte("--- ")
	toLabel      = []byte("+++ ")
	binaryPrefix = []byte("Binary files ")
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
// section cuts short is marked as truncated, and reading goes on. Anything
// else that is not the grammar of a diff is errGrammar.
//
// cut reports that the data ends in a part of a line.
func parseDiff(data []byte) (sections []section, cut bool, err error) {
	l := &lines{data: data}
	for {
		line, next, ok := l.peek()
		if !ok {
			break
		}
		if !bytes.HasPrefix(line, gitHeader) {
			return nil, false, errGrammar
		}
		start := l.pos
		l.pos = next
		s := section{header: string(line)}
		if err := s.read(l); err != nil {
			return nil, false, err
		}
		s.raw = data[start:l.pos]
		sections = append(sections, s)
	}
	if rest := data[l.pos:]; len(rest) > 0 {
		// A part of a line is left. Where it is the beginning of a section,
		// the section before it is whole. Anywhere else it belongs to that
		// section, and nothing says how much of the section is missing.
		begins := bytes.HasPrefix(rest, gitHeader) || bytes.HasPrefix(gitHeader, rest)
		switch {
		case begins:
		case len(sections) > 0:
			sections[len(sections)-1].truncated = true
		default:
			return nil, false, errGrammar
		}
		cut = true
	}
	return sections, cut, nil
}

// read takes the lines of one section, after its first.
func (s *section) read(l *lines) error {
	seen := map[string]bool{}
	// What the lines say of the content: whether it changed, and the names
	// of the content before and after.
	var changed, indexed bool
	var before, after string
	once := func(kind string) error {
		if seen[kind] {
			return errGrammar
		}
		seen[kind] = true
		return nil
	}
	for {
		line, next, ok := l.peek()
		if !ok || bytes.HasPrefix(line, gitHeader) {
			break
		}
		if bytes.HasPrefix(line, fromLabel) {
			if err := s.pairs(seen); err != nil {
				return err
			}
			return s.readPatch(l)
		}
		if bytes.Equal(line, binaryPatch) || bytes.HasPrefix(line, binaryPrefix) {
			if err := s.pairs(seen); err != nil {
				return err
			}
			return s.readBinary(l)
		}
		var kind string
		if m := modeLine.FindSubmatch(line); m != nil {
			kind = string(m[1])
		} else if m := scoreLine.FindSubmatch(line); m != nil {
			kind = string(m[1])
			changed = changed || string(m[2]) != "100"
		} else if m := nameLine.FindSubmatch(line); m != nil {
			kind = string(m[1])
			name := string(line[len(kind)+1:])
			switch kind {
			case "rename from":
				s.renameFrom = name
			case "rename to":
				s.renameTo = name
			}
		} else if m := indexLine.FindSubmatch(line); m != nil {
			kind = "index"
			indexed, before, after = true, string(m[1]), string(m[2])
		} else {
			return errGrammar
		}
		if err := once(kind); err != nil {
			return err
		}
		l.pos = next
	}
	if err := s.pairs(seen); err != nil {
		return err
	}
	if len(seen) == 0 {
		// A first line and nothing else says nothing about the file.
		s.form = true
	}
	// The section shows no content. That is all of it only where there is
	// none to show: a mode or a name alone, or a file without content that
	// was created or deleted. Anywhere else the section was cut short before
	// its content.
	if indexed {
		switch {
		case s.created:
			changed = changed || !unborn(before) || !empty(after)
		case s.deleted:
			changed = changed || !empty(before) || !unborn(after)
		default:
			changed = true
		}
	}
	if changed {
		s.truncated = true
	}
	return nil
}

// The names that git gives to the content of a file without content, by its
// two ways of naming.
const (
	emptySHA1   = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	emptySHA256 = "473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813"
)

// empty reports whether an index line names the content of a file without
// content, in full or abbreviated.
func empty(name string) bool {
	return strings.HasPrefix(emptySHA1, name) || strings.HasPrefix(emptySHA256, name)
}

// unborn reports whether an index line names no content at all, as it does
// on the side where the file is not.
func unborn(name string) bool { return strings.Trim(name, "0") == "" }

// pairs checks the lines of a section that only come together, and takes
// from them what the section says of its file.
func (s *section) pairs(seen map[string]bool) error {
	if seen["old mode"] != seen["new mode"] || seen["rename from"] != seen["rename to"] || seen["copy from"] != seen["copy to"] {
		return errGrammar
	}
	s.created, s.deleted = seen["new file mode"], seen["deleted file mode"]
	s.renamed = seen["rename from"]
	if s.created && s.deleted || s.renamed && seen["copy from"] || (s.created || s.deleted) && (seen["old mode"] || s.renamed || seen["copy from"]) {
		return errGrammar
	}
	if seen["copy from"] {
		s.form = true
	}
	return nil
}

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
		return nil
	}
	// An encoded patch. None of its lines can begin a section: they hold no
	// space.
	for {
		line, next, ok := l.peek()
		if !ok || bytes.HasPrefix(line, gitHeader) {
			return nil
		}
		l.pos = next
	}
}

// readPatch takes the two labels and the hunks of a section.
func (s *section) readPatch(l *lines) error {
	line, next, _ := l.peek()
	s.from = string(line[len(fromLabel):])
	l.pos = next

	line, next, ok := l.peek()
	if !ok || bytes.HasPrefix(line, gitHeader) {
		s.truncated = true
		return nil
	}
	if !bytes.HasPrefix(line, toLabel) {
		return errGrammar
	}
	s.to = string(line[len(toLabel):])
	s.labelled = true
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
			return nil
		}
		m := hunkLine.FindSubmatch(line)
		if m == nil {
			return errGrammar
		}
		oldStart, oldCount := number(m[1]), count(m[2])
		newStart, newCount := number(m[3]), count(m[4])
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
		for oldLeft > 0 || newLeft > 0 {
			line, next, ok := l.peek()
			if !ok || bytes.HasPrefix(line, gitHeader) {
				// No line of a hunk begins like a section: each has a sign
				// in front. The hunk is cut short.
				s.truncated = true
				return nil
			}
			if len(line) == 0 {
				return errGrammar
			}
			switch line[0] {
			case ' ':
				if oldLeft == 0 || newLeft == 0 || oldOver || newOver {
					return errGrammar
				}
				oldLeft--
				newLeft--
				last = ' '
			case '-':
				if oldLeft == 0 || oldOver {
					return errGrammar
				}
				oldLeft--
				s.removed++
				last = '-'
			case '+':
				if newLeft == 0 || newOver {
					return errGrammar
				}
				newLeft--
				s.added++
				last = '+'
			case '\\':
				if !bytes.Equal(line, noNewline) {
					return errGrammar
				}
				if err := marker(); err != nil {
					return err
				}
			default:
				return errGrammar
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
