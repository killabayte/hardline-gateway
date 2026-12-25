package bitbucket

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"unicode/utf8"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Compare captures the difference of a pin: the list of the changed files
// and the raw diff, both for the two full revisions of the pin, and each
// checked against the other.
//
// Both are asked for by the identity of the repository, since neither
// answer says which repository it is of.
func (c *Client) Compare(ctx context.Context, pin forge.Pin) (forge.Comparison, error) {
	if c.repo == nil || *c.repo != pin.Repo || pin.Semantics != forge.Topic ||
		!fullRevision.MatchString(pin.Source) || !fullRevision.MatchString(pin.Destination) {
		return forge.Comparison{}, unsendable()
	}
	// The revision with the changes comes first: the opposite of git.
	spec := pin.Source + ".." + pin.Destination

	var page inventory
	if err := c.get(ctx, byID(*c.repo)+"diffstat/"+spec, "topic=true", &page); err != nil {
		return forge.Comparison{}, refused(err)
	}
	entries, err := page.entries()
	if err != nil {
		return forge.Comparison{}, err
	}
	raw, err := c.text(ctx, byID(*c.repo)+"diff/"+spec, "topic=true")
	if err != nil {
		return forge.Comparison{}, refused(err)
	}
	sections, tail, err := parseDiff(raw)
	if err != nil {
		return forge.Comparison{}, &forge.Refusal{Reason: forge.Malformed}
	}
	// Two equal revisions differ in nothing.
	if pin.Source == pin.Destination && (len(entries) > 0 || len(sections) > 0 || tail != "") {
		return forge.Comparison{}, &forge.Refusal{Reason: forge.Inconsistent}
	}
	return reconcile(entries, sections, tail)
}

// inventory is one page of the list of changed files.
type inventory struct {
	Values   *[]listed `json:"values"`
	Next     *string   `json:"next"`
	Previous *string   `json:"previous"`
	Page     *int64    `json:"page"`
	Size     *int64    `json:"size"`
	PageLen  *int64    `json:"pagelen"`
}

type listed struct {
	Type    *string     `json:"type"`
	Status  *string     `json:"status"`
	Added   *int64      `json:"lines_added"`
	Removed *int64      `json:"lines_removed"`
	Old     *listedFile `json:"old"`
	New     *listedFile `json:"new"`
}

type listedFile struct {
	Type       *string        `json:"type"`
	Path       *string        `json:"path"`
	Attributes jsontext.Value `json:"attributes"`
}

// entry is one changed file as the forge lists it, checked.
type entry struct {
	status  forge.Status
	oldPath string
	newPath string
	added   int
	removed int
	// kind: an attribute says that a patch does not show the content.
	binary bool
	kind   bool
}

// The most lines that one file is taken to gain or lose, and the longest
// path.
const (
	maxLines = 1 << 31
	maxPath  = 4096
)

// entries checks the page and returns its files.
//
// The list is the measure for the patches, so nothing of it is guessed: a
// list that is not whole, not the first and only page, or not in the
// documented form refuses the capture.
func (p *inventory) entries() ([]entry, error) {
	malformed := &forge.Refusal{Reason: forge.Malformed}
	if p.Values == nil {
		return nil, malformed
	}
	// A next page is never asked for, whatever its link says.
	if p.Next != nil {
		return nil, &forge.Refusal{Reason: forge.ManyPages}
	}
	if !onlyPage(p.Previous, p.Page, p.Size, p.PageLen, len(*p.Values)) {
		return nil, malformed
	}
	entries := make([]entry, 0, len(*p.Values))
	olds, news := map[string]bool{}, map[string]bool{}
	for _, v := range *p.Values {
		if v.Type == nil || *v.Type != "diffstat" || v.Status == nil ||
			v.Added == nil || v.Removed == nil || *v.Added < 0 || *v.Removed < 0 || *v.Added >= maxLines || *v.Removed >= maxLines {
			return nil, malformed
		}
		e := entry{status: forge.Status(*v.Status), added: int(*v.Added), removed: int(*v.Removed)}
		// Each status has the sides that it needs and no other.
		wantOld, wantNew := true, true
		switch e.status {
		case forge.Added:
			wantOld = false
		case forge.Removed:
			wantNew = false
		case forge.Modified, forge.Renamed:
		default:
			return nil, malformed
		}
		if (v.Old != nil) != wantOld || (v.New != nil) != wantNew {
			return nil, malformed
		}
		// A file that was not there loses no line, and one that is gone
		// gains none.
		if e.status == forge.Added && e.removed > 0 || e.status == forge.Removed && e.added > 0 {
			return nil, malformed
		}
		for _, side := range []struct {
			file *listedFile
			path *string
			seen map[string]bool
		}{{v.Old, &e.oldPath, olds}, {v.New, &e.newPath, news}} {
			if side.file == nil {
				continue
			}
			if side.file.Type == nil || *side.file.Type != "commit_file" || side.file.Path == nil || !validPath(*side.file.Path) || side.seen[*side.file.Path] {
				return nil, malformed
			}
			side.seen[*side.file.Path] = true
			*side.path = *side.file.Path
			attributes, ok := attributesOf(side.file.Attributes)
			if !ok {
				return nil, malformed
			}
			for _, attribute := range attributes {
				switch attribute {
				case "link", "executable":
				case "binary":
					e.binary = true
				default:
					// A stored large file, another repository, or a kind
					// that this release does not know.
					e.kind = true
				}
			}
		}
		if e.status == forge.Modified && e.oldPath != e.newPath || e.status == forge.Renamed && e.oldPath == e.newPath {
			return nil, malformed
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// onlyPage reports whether a page of a list, which names no next page, says
// nothing against being the whole list: no page before it, the first by its
// number, as many values as the list has in all, and no more of them than a
// page holds.
func onlyPage(previous *string, page, size, pageLen *int64, values int) bool {
	n := int64(values)
	return previous == nil && (page == nil || *page == 1) && (size == nil || *size == n) && (pageLen == nil || *pageLen >= 1 && *pageLen >= n)
}

// validPath reports whether the text can be the path of a file in a
// repository. It is not opened anywhere: the check keeps what is plainly
// not a path out of the result.
func validPath(path string) bool {
	if path == "" || len(path) > maxPath || strings.ContainsRune(path, 0) || !utf8.ValidString(path) {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// attributesOf reads the attributes of a file, which the forge gives as one
// word, as a list of words, or not at all.
func attributesOf(value jsontext.Value) ([]string, bool) {
	switch value.Kind() {
	case 0, 'n': // absent, or null
		return nil, true
	case '"':
		var one string
		if json.Unmarshal(value, &one) != nil {
			return nil, false
		}
		return []string{one}, true
	case '[':
		// Each element has to be a word: a null among them would be read as
		// a word of no letters.
		var elements []jsontext.Value
		if json.Unmarshal(value, &elements) != nil {
			return nil, false
		}
		many := make([]string, len(elements))
		for i, element := range elements {
			if element.Kind() != '"' || json.Unmarshal(element, &many[i]) != nil {
				return nil, false
			}
		}
		return many, true
	default:
		return nil, false
	}
}

// inQuotes reports whether git writes the path in quotes in a diff whatever
// its settings are: one with a control character, a quote or a backslash.
func inQuotes(path string) bool {
	for i := 0; i < len(path); i++ {
		if b := path[i]; b < 0x20 || b == 0x7f || b == '"' || b == '\\' {
			return true
		}
	}
	return false
}

// outsideASCII reports whether the path has a byte outside ASCII. Git writes
// such a path in quotes or plainly, as it is set up, and which of the two
// the forge does is not known.
func outsideASCII(path string) bool {
	for i := 0; i < len(path); i++ {
		if path[i] >= 0x80 {
			return true
		}
	}
	return false
}

// hidden: the section of the file cannot be told by its first line.
func (e entry) hidden() bool { return inQuotes(e.oldPath) || inQuotes(e.newPath) }

// unsure: the section of the file can be told by its first line only when
// the forge wrote its path plainly.
func (e entry) unsure() bool {
	return !e.hidden() && (outsideASCII(e.oldPath) || outsideASCII(e.newPath))
}

// expected is the first line of the section of a listed file.
func (e entry) expected() string {
	from, to := e.oldPath, e.newPath
	if from == "" {
		from = to
	}
	if to == "" {
		to = from
	}
	return "diff --git a/" + from + " b/" + to
}

// begins reports whether the first line of the section of the file can begin
// with the text, which is what a diff that was cut short ends in.
//
// quoted asks for the line with a path in quotes. What stands in quotes is
// not read, so such a line is told by what stands before its first quote.
func (e entry) begins(part string, quoted bool) bool {
	if !quoted {
		return !e.hidden() && strings.HasPrefix(e.expected(), part)
	}
	from, to := e.oldPath, e.newPath
	if from == "" {
		from = to
	}
	if to == "" {
		to = from
	}
	var starts []string
	if inQuotes(from) || outsideASCII(from) {
		starts = append(starts, `diff --git "a/`)
	}
	if !inQuotes(from) && (inQuotes(to) || outsideASCII(to)) {
		starts = append(starts, "diff --git a/"+from+` "b/`)
	}
	for _, start := range starts {
		if strings.HasPrefix(start, part) || strings.HasPrefix(part, start) {
			return true
		}
	}
	return false
}

// onSide writes a path as the first line of a section has it on its side a or
// b: plainly, or in quotes with the side inside them. A path that begins
// with a quote is one in quotes: a plain path has none.
func onSide(name, path string) string {
	if strings.HasPrefix(path, `"`) {
		return `"` + name + "/" + path[1:]
	}
	return name + "/" + path
}

// contradicts reports whether a section says of its file what its own
// content takes back. It says that there is no content to show, or none on
// either side, and content begins all the same: whatever goes on from a
// label, a note of content that is not text or the first sign of a hunk is
// content, and a hunk has a line on one side at the least. Or it says that
// a side has no content, and a hunk says that the side has a line: a
// changed one, one that both sides have, or one that a change follows.
func (s *section) contradicts() bool {
	return (s.settled || s.noOld && s.noNew) && s.content || s.noOld && s.anyOld || s.noNew && s.anyNew
}

// made returns the file that a section with a path in quotes made, as its
// first line writes it with its side: plainly, or in quotes, which are not
// read. Only a quote tells the two paths of a first line apart: a path in
// quotes ends with the first quote that no backslash stands before, and a
// plain path has no quote. Two plain paths are not told apart by their
// text: a name may hold the sign of a side itself.
func (s *section) made() string {
	rest := strings.TrimPrefix(s.header, "diff --git ")
	if !strings.HasPrefix(rest, `"`) {
		// The first path is plain: the second begins with the first quote.
		return rest[max(strings.IndexByte(rest, '"'), 0):]
	}
	for i := 1; i < len(rest); i++ {
		switch rest[i] {
		case '\\':
			i++
		case '"':
			return strings.TrimPrefix(rest[i+1:], " ")
		}
	}
	return rest
}

// made returns the file that a section of a listed file made, written as
// made writes it for a section. A file that is gone has its old name on
// both sides of its first line.
func (e entry) made() string {
	if e.newPath == "" {
		return "b/" + e.oldPath
	}
	return "b/" + e.newPath
}

// copied returns the path that a section with copy lines made. plainly is
// false where that path is in quotes, which is not read. ok is false where
// the first line and the copy lines do not name the same two files, each
// written as the other writes it.
func (s *section) copied() (to string, plainly, ok bool) {
	rest, cut := strings.CutPrefix(s.header, "diff --git "+onSide("a", s.copyFrom)+" ")
	if !cut || s.copyTo != "" && rest != onSide("b", s.copyTo) {
		return "", false, false
	}
	to, plainly = strings.CutPrefix(rest, "b/")
	return to, plainly, plainly || strings.HasPrefix(rest, `"b/`)
}

// reconcile ties each section of the diff to the listed file that it
// belongs to, and reports per file what is missing.
//
// A section belongs to a file by the whole of its first line, which is
// built from the paths of the list. No line of the diff is split to find a
// name in it, so a name with a space, or with " b/" in it, changes nothing.
//
// What is missing or not read is a gap of its file, and the capture stands.
// What contradicts the list, or fits more than one file of it, refuses the
// capture: then the two answers are not about one comparison. A section that
// was cut short excuses what it lacks, and nothing of what it shows.
//
// tail is what the diff ends in when that can only begin a further section.
func reconcile(entries []entry, sections []section, tail string) (forge.Comparison, error) {
	inconsistent := &forge.Refusal{Reason: forge.Inconsistent}

	// The files whose sections can be told by their first line, and those
	// among them that are new, by their paths.
	plain, created := map[string]int{}, map[string]int{}
	for i, e := range entries {
		if e.hidden() {
			continue
		}
		if _, twice := plain[e.expected()]; twice {
			return forge.Comparison{}, &forge.Refusal{Reason: forge.Ambiguous}
		}
		plain[e.expected()] = i
		if e.status == forge.Added {
			created[e.newPath] = i
		}
	}
	found := map[int]*section{}
	made := map[string]bool{}
	unread, copies := 0, 0 // the sections that are not read, and the copies among them
	for i := range sections {
		s := &sections[i]
		// What a section says against itself, and what two sections say
		// against one another, needs no owner. It holds for a section with
		// a path in quotes too, and however a section is tied to a file.
		if s.contradicts() {
			return forge.Comparison{}, inconsistent
		}
		of, listed, read := 0, false, true
		switch {
		case s.copyFrom != "":
			// A copy is told before all else, also where a path of its
			// first line is in quotes. What it made is a new file of the
			// list and nothing else: a file that the list has as renamed
			// was not copied, whatever its first line fits.
			to, plainly, ok := s.copied()
			if !ok {
				return forge.Comparison{}, inconsistent
			}
			if plainly {
				of, listed = created[to]
				break
			}
			// What it made is in quotes, and is not read: it is one of the
			// new files whose path git writes so.
			read = false
			copies++
		case s.quoted():
			// What stands in quotes is not read.
			read = false
		default:
			of, listed = plain[s.header]
		}
		// What the section made: the listed file that it is tied to, or,
		// where it is not read, the second path of its first line as
		// written. The text of a plain first line is not asked: the list
		// says which file it is of.
		var to string
		switch _, twice := found[of]; {
		case !read:
			unread++
			to = s.made()
		case !listed || twice:
			// A changed file that the list does not have, or two patches
			// for one.
			return forge.Comparison{}, inconsistent
		default:
			found[of] = s
			to = entries[of].made()
		}
		// Two sections that make one file are two patches for it, however
		// each is tied to a file: two with one first line, two copies to
		// one path, a copy and a rename to it.
		if made[to] {
			return forge.Comparison{}, inconsistent
		}
		made[to] = true
	}
	// A section in quotes can only be of a file whose path git writes so and
	// that has no section yet. There are no more of them than of those
	// files, and no more copies among them than new files among those.
	room, fresh := -unread, -copies
	for i, e := range entries {
		if e.hidden() || e.unsure() && found[i] == nil {
			room++
			if e.status == forge.Added {
				fresh++
			}
		}
	}
	if room < 0 || fresh < 0 {
		return forge.Comparison{}, inconsistent
	}
	// The diff ends in the beginning of a further section. It has to be that
	// of a listed file that has no section yet, whatever else is missing.
	if tail != "" {
		owned := false
		for i, e := range entries {
			// A file whose section may be in quotes is without a section
			// only while there are more such files than sections in quotes,
			// and a new one only while there are more new ones among them
			// than copies among those sections: a copy took a new file.
			free := found[i] == nil
			if e.hidden() || e.unsure() {
				free = free && room > 0 && (e.status != forge.Added || fresh > 0)
			}
			if free && (e.begins(tail, false) || e.begins(tail, true)) {
				owned = true
				break
			}
		}
		if !owned {
			return forge.Comparison{}, inconsistent
		}
	}

	comparison := forge.Comparison{Files: make([]forge.FileChange, 0, len(entries))}
	for i, e := range entries {
		file := forge.FileChange{Status: e.status, OldPath: e.oldPath, NewPath: e.newPath, Added: e.added, Removed: e.removed}
		gap := func(g forge.Gap) { file.Gaps = append(file.Gaps, g) }
		if e.binary {
			gap(forge.Binary)
		}
		if e.kind {
			gap(forge.UnsupportedKind)
		}
		s := found[i]
		switch {
		case e.hidden(), e.unsure() && s == nil:
			// Its section, if there is one, is among those in quotes.
			gap(forge.UnsupportedPath)
		case s == nil:
			gap(forge.NoPatch)
		default:
			file.Patch = s.raw
			if !e.agrees(s) {
				return forge.Comparison{}, inconsistent
			}
			if s.binary && !e.binary {
				gap(forge.Binary)
			}
			if s.gitlink && !e.kind {
				// A commit of another repository in the place of a file.
				gap(forge.UnsupportedKind)
			}
			if s.form {
				gap(forge.UnsupportedForm)
			}
			if !utf8.Valid(s.raw) {
				gap(forge.UnsupportedEncoding)
			}
			switch {
			case s.binary || s.form:
			case s.added > e.added || s.removed > e.removed:
				// More lines than the list counts. Nothing that a cut took
				// away takes a line back.
				return forge.Comparison{}, inconsistent
			case s.settled && (e.added > 0 || e.removed > 0), s.noNew && e.added > 0, s.noOld && e.removed > 0:
				// The section says that there is no content to show, or
				// none on a side, and the list counts lines of it.
				return forge.Comparison{}, inconsistent
			case s.truncated:
				gap(forge.Truncated)
			case s.hunks == 0 && (e.added > 0 || e.removed > 0):
				// The list counts lines and the section shows none: it may
				// have been cut short before them.
				gap(forge.Truncated)
			case s.added != e.added || s.removed != e.removed:
				// A whole patch that counts otherwise than the list.
				return forge.Comparison{}, inconsistent
			}
		}
		comparison.Files = append(comparison.Files, file)
	}
	return comparison, nil
}

// agrees reports whether what the section says of its file is what the list
// says: whether it is new, gone or renamed, and under which names.
//
// What the section says is held against the list wherever it was cut. What
// it does not say counts only where every line before its content arrived.
func (e entry) agrees(s *section) bool {
	if s.form {
		return true
	}
	added, removed, renamed := e.status == forge.Added, e.status == forge.Removed, e.status == forge.Renamed
	if s.created && !added || s.deleted && !removed ||
		s.renameFrom != "" && !(renamed && s.renameFrom == e.oldPath) ||
		s.renameTo != "" && !(renamed && s.renameTo == e.newPath) {
		return false
	}
	if s.headed && (s.created != added || s.deleted != removed || (s.renameFrom != "") != renamed) {
		return false
	}
	from, to := "a/"+e.oldPath, "b/"+e.newPath
	if added {
		from = devNull
	}
	if removed {
		to = devNull
	}
	return (!s.hasFrom || labelled(s.from, from)) && (!s.hasTo || labelled(s.to, to))
}

// labelled reports whether a "---" or "+++" line names the path. Git ends
// such a line with a tabulator when the path has a space in it.
func labelled(got, want string) bool {
	return got == want || strings.Contains(want, " ") && got == want+"\t"
}
