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
	sections, cut, err := parseDiff(raw)
	if err != nil {
		return forge.Comparison{}, &forge.Refusal{Reason: forge.Malformed}
	}
	// Two equal revisions differ in nothing.
	if pin.Source == pin.Destination && (len(entries) > 0 || len(sections) > 0 || cut) {
		return forge.Comparison{}, &forge.Refusal{Reason: forge.Inconsistent}
	}
	return reconcile(entries, sections, cut)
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
	n := int64(len(*p.Values))
	if p.Previous != nil || p.Page != nil && *p.Page != 1 || p.Size != nil && *p.Size != n || p.PageLen != nil && (*p.PageLen < 1 || *p.PageLen < n) {
		return nil, malformed
	}
	entries := make([]entry, 0, n)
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
		var many []string
		if json.Unmarshal(value, &many) != nil {
			return nil, false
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

// reconcile ties each section of the diff to the listed file that it
// belongs to, and reports per file what is missing.
//
// A section belongs to a file by the whole of its first line, which is
// built from the paths of the list. No line of the diff is split to find a
// name in it, so a name with a space, or with " b/" in it, changes nothing.
//
// What is missing or not read is a gap of its file, and the capture stands.
// What contradicts the list, or fits more than one file of it, refuses the
// capture: then the two answers are not about one comparison.
func reconcile(entries []entry, sections []section, cut bool) (forge.Comparison, error) {
	inconsistent := &forge.Refusal{Reason: forge.Inconsistent}

	// The files whose sections can be told by their first line.
	plain := map[string]int{}
	for i, e := range entries {
		if e.hidden() {
			continue
		}
		if _, twice := plain[e.expected()]; twice {
			return forge.Comparison{}, &forge.Refusal{Reason: forge.Ambiguous}
		}
		plain[e.expected()] = i
	}
	found := map[int]*section{}
	quoted := 0
	for i := range sections {
		s := &sections[i]
		if s.quoted() {
			quoted++
			continue
		}
		of, listed := plain[s.header]
		if _, twice := found[of]; !listed || twice {
			// A changed file that the list does not have, or two patches
			// for one.
			return forge.Comparison{}, inconsistent
		}
		found[of] = s
	}
	// A section in quotes can only be of a file whose path git writes so and
	// that has no section yet. There are no more of them than of those files.
	for i, e := range entries {
		if e.hidden() || e.unsure() && found[i] == nil {
			quoted--
		}
	}
	if quoted > 0 {
		return forge.Comparison{}, inconsistent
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
			if s.form {
				gap(forge.UnsupportedForm)
			}
			if !utf8.Valid(s.raw) {
				gap(forge.UnsupportedEncoding)
			}
			switch {
			case s.binary || s.form:
			case s.truncated:
				gap(forge.Truncated)
			case s.hunks == 0 && (e.added > 0 || e.removed > 0):
				// The list counts lines and the section shows none.
				gap(forge.Truncated)
			case s.added != e.added || s.removed != e.removed:
				// A whole patch that counts otherwise than the list.
				return forge.Comparison{}, inconsistent
			}
		}
		comparison.Files = append(comparison.Files, file)
	}
	// The diff ends in a part of a line. Where that left a gap, the gap says
	// so. Where every listed file has its whole patch all the same, the part
	// is the beginning of a section for a file that the list does not have.
	if cut && comparison.Complete() {
		return forge.Comparison{}, inconsistent
	}
	return comparison, nil
}

// agrees reports whether what the section says of its file is what the list
// says: whether it is new, gone or renamed, and under which names.
func (e entry) agrees(s *section) bool {
	if s.form {
		return true
	}
	if s.created != (e.status == forge.Added) || s.deleted != (e.status == forge.Removed) || s.renamed != (e.status == forge.Renamed) {
		return false
	}
	if s.renamed && (s.renameFrom != e.oldPath || s.renameTo != e.newPath) {
		return false
	}
	if !s.labelled {
		return true
	}
	from, to := "a/"+e.oldPath, "b/"+e.newPath
	if e.status == forge.Added {
		from = "/dev/null"
	}
	if e.status == forge.Removed {
		to = "/dev/null"
	}
	return labelled(s.from, from) && labelled(s.to, to)
}

// labelled reports whether a "---" or "+++" line names the path. Git ends
// such a line with a tabulator when the path has a space in it.
func labelled(got, want string) bool {
	return got == want || strings.Contains(want, " ") && got == want+"\t"
}
