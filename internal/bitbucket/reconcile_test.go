package bitbucket

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// reason returns why a capture was refused, and 0 when it was not.
func reason(t *testing.T, err error) forge.Reason {
	t.Helper()
	if err == nil {
		return 0
	}
	var refusal *forge.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("the error is %#v, want a *forge.Refusal", err)
	}
	return refusal.Reason
}

// compared reads a diff and ties it to a list, as Compare does with the two
// answers.
func compared(t *testing.T, entries []entry, diff string) (forge.Comparison, error) {
	t.Helper()
	sections, tail, err := parseDiff([]byte(diff))
	if err != nil {
		t.Fatalf("parseDiff: %v", err)
	}
	return reconcile(entries, sections, tail)
}

func gapsOf(c forge.Comparison) map[string][]forge.Gap {
	gaps := map[string][]forge.Gap{}
	for _, file := range c.Files {
		name := file.NewPath
		if name == "" {
			name = file.OldPath
		}
		gaps[name] = file.Gaps
	}
	return gaps
}

// Every form that this release reads, as git wrote it: each listed file has
// its whole patch, and the patches together are the diff.
func TestReconcileACompleteComparison(t *testing.T) {
	data := testdata(t, "complete.diff")
	comparison, err := compared(t, listedIn(t, "complete.diffstat.json"), string(data))
	if err != nil {
		t.Fatal(err)
	}
	if !comparison.Complete() || len(comparison.Files) != 18 {
		t.Fatalf("%d files, complete %v: %v", len(comparison.Files), comparison.Complete(), gapsOf(comparison))
	}
	var joined []byte
	for _, file := range comparison.Files {
		joined = append(joined, file.Patch...)
	}
	if !bytes.Equal(joined, data) {
		t.Error("the patches together are not the diff")
	}
	want := map[string]forge.FileChange{
		"added.txt":       {Status: forge.Added, NewPath: "added.txt", Added: 2},
		"removed.txt":     {Status: forge.Removed, OldPath: "removed.txt", Removed: 2},
		"renamed-new.txt": {Status: forge.Renamed, OldPath: "renamed-old.txt", NewPath: "renamed-new.txt", Added: 1, Removed: 1},
		"moved-new.txt":   {Status: forge.Renamed, OldPath: "moved-old.txt", NewPath: "moved-new.txt"},
		"mode.sh":         {Status: forge.Modified, OldPath: "mode.sh", NewPath: "mode.sh"},
		"x b/y":           {Status: forge.Modified, OldPath: "x b/y", NewPath: "x b/y", Added: 1},
		"trailing ":       {Status: forge.Modified, OldPath: "trailing ", NewPath: "trailing ", Added: 1},
		" leading":        {Status: forge.Modified, OldPath: " leading", NewPath: " leading", Added: 1},
	}
	for _, file := range comparison.Files {
		name := file.NewPath
		if name == "" {
			name = file.OldPath
		}
		w, ok := want[name]
		if !ok {
			continue
		}
		delete(want, name)
		if file.Status != w.Status || file.OldPath != w.OldPath || file.NewPath != w.NewPath || file.Added != w.Added || file.Removed != w.Removed || len(file.Patch) == 0 {
			t.Errorf("%q = %+v with a patch of %d bytes, want %+v", name, file, len(file.Patch), w)
		}
	}
	if len(want) != 0 {
		t.Errorf("not in the comparison: %v", want)
	}
}

// What this release does not read is said per file, and the rest stands.
func TestReconcileReportsGaps(t *testing.T) {
	comparison, err := compared(t, listedIn(t, "gaps.diffstat.json"), string(testdata(t, "gaps.diff")))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]forge.Gap{
		`back\slash.txt`:    {forge.UnsupportedPath},
		"empty-removed.txt": nil,
		"image.bin":         {forge.Binary},
		"latin1.txt":        {forge.UnsupportedEncoding},
		"plain.txt":         nil,
		`quo"te.txt`:        {forge.UnsupportedPath},
		"tab\tname.txt":     {forge.UnsupportedPath},
		"файл.txt":          {forge.UnsupportedPath},
	}
	got := gapsOf(comparison)
	if len(got) != len(want) || comparison.Complete() {
		t.Fatalf("%d files, complete %v; want %d and not complete", len(got), comparison.Complete(), len(want))
	}
	for name, gaps := range want {
		if !slices.Equal(got[name], gaps) {
			t.Errorf("%q has the gaps %v, want %v", name, got[name], gaps)
		}
	}
	for _, file := range comparison.Files {
		// A path in quotes is not looked for, so its patch is not given.
		if quoted := slices.Contains(file.Gaps, forge.UnsupportedPath); quoted != (file.Patch == nil) {
			t.Errorf("%q: a patch of %d bytes with the gaps %v", file.NewPath, len(file.Patch), file.Gaps)
		}
	}
}

func modified(path string, added, removed int) entry {
	return entry{status: forge.Modified, oldPath: path, newPath: path, added: added, removed: removed}
}

// patch is the section of a modified file with one hunk.
func patch(path string, lines ...string) string {
	var old, new int
	for _, line := range lines {
		switch line[0] {
		case ' ':
			old++
			new++
		case '-':
			old++
		case '+':
			new++
		}
	}
	return "diff --git a/" + path + " b/" + path + "\nindex 1111111..2222222 100644\n--- a/" + path + "\n+++ b/" + path + "\n" +
		"@@ -1," + itoa(old) + " +1," + itoa(new) + " @@\n" + strings.Join(lines, "\n") + "\n"
}

func itoa(n int) string { return string(rune('0' + n)) }

func TestReconcile(t *testing.T) {
	one, two := patch("one", "-a", "+b"), patch("two", " a", "+b")
	binary := "diff --git a/pic b/pic\nindex 1111111..2222222 100644\nBinary files a/pic and b/pic differ\n"
	created := "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+a\n"
	deleted := "diff --git a/n b/n\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/n\n+++ /dev/null\n@@ -1 +0,0 @@\n-a\n"
	renamed := "diff --git a/o b/n\nsimilarity index 100%\nrename from o\nrename to n\n"
	copied := "diff --git a/o b/n\nsimilarity index 100%\ncopy from o\ncopy to n\n"
	empty := "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..e69de29\n"
	emptied := "diff --git a/n b/n\nindex 1111111..e69de29 100644\n--- a/n\n+++ b/n\n"
	copiedFromQuotes := "diff --git \"a/o\\told\" b/n\nsimilarity index 100%\ncopy from \"o\\told\"\ncopy to n\n"
	bothEmpty := "diff --git a/n b/n\nindex e69de29..e69de29 100644\n"
	renamedInQuotes := "diff --git \"a/o\\told\" \"b/n\\tnew\"\nsimilarity index 100%\nrename from \"o\\told\"\nrename to \"n\\tnew\"\n"
	hiddenRename := entry{status: forge.Renamed, oldPath: "o\told", newPath: "n\tnew"}
	// Two renames whose names hold the sign of a side: the first line of
	// the second reads as one path twice, the path that the first made.
	sided := []entry{{status: forge.Renamed, oldPath: "z", newPath: "x b/y"}, {status: forge.Renamed, oldPath: "x", newPath: "y b/x b/y"}}
	sidedFirst := "diff --git a/z b/x b/y\nsimilarity index 100%\nrename from z\nrename to x b/y\n"
	sidedSecond := "diff --git a/x b/y b/x b/y\nsimilarity index 100%\n"
	copiedToQuotes := "diff --git a/o \"b/n\\\"x\"\nsimilarity index 100%\ncopy from o\ncopy to \"n\\\"x\"\n"
	added := entry{status: forge.Added, newPath: "n", added: 1}
	removed := entry{status: forge.Removed, oldPath: "n", removed: 1}
	moved := entry{status: forge.Renamed, oldPath: "o", newPath: "n"}
	nonASCIIPatch := "diff --git \"a/\\321\\204\\320\\260\\320\\271\\320\\273\" \"b/\\321\\204\\320\\260\\320\\271\\320\\273\"\nindex 1111111..2222222 100644\n--- \"a/\\321\\204\\320\\260\\320\\271\\320\\273\"\n+++ \"b/\\321\\204\\320\\260\\320\\271\\320\\273\"\n@@ -1 +1 @@\n-a\n+b\n"
	quotedPatch := "diff --git \"a/q\\\"x\" \"b/q\\\"x\"\nindex 1111111..2222222 100644\n--- \"a/q\\\"x\"\n+++ \"b/q\\\"x\"\n@@ -1 +1 @@\n-a\n+b\n"

	for name, tc := range map[string]struct {
		entries []entry
		diff    string
		refused forge.Reason
		gaps    map[string][]forge.Gap
	}{
		// Complete.
		"nothing changed":           {nil, "", 0, map[string][]forge.Gap{}},
		"two files":                 {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, one + two, 0, map[string][]forge.Gap{"one": nil, "two": nil}},
		"the diff in another order": {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, two + one, 0, map[string][]forge.Gap{"one": nil, "two": nil}},
		"a new file":                {[]entry{added}, created, 0, map[string][]forge.Gap{"n": nil}},
		"a deleted file":            {[]entry{removed}, deleted, 0, map[string][]forge.Gap{"n": nil}},
		"a rename alone":            {[]entry{moved}, renamed, 0, map[string][]forge.Gap{"n": nil}},
		"a mode alone":              {[]entry{modified("s", 0, 0)}, "diff --git a/s b/s\nold mode 100644\nnew mode 100755\n", 0, map[string][]forge.Gap{"s": nil}},
		"an empty new file":         {[]entry{{status: forge.Added, newPath: "n"}}, "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..e69de29\n", 0, map[string][]forge.Gap{"n": nil}},
		"a file and one in its place": {[]entry{{status: forge.Renamed, oldPath: "a", newPath: "b"}, {status: forge.Added, newPath: "a", added: 1}},
			"diff --git a/a b/a\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/a\n@@ -0,0 +1 @@\n+x\ndiff --git a/a b/b\nsimilarity index 100%\nrename from a\nrename to b\n", 0, map[string][]forge.Gap{"b": nil, "a": nil}},
		"a name with a space and its tabulator": {[]entry{modified("a b", 1, 1)}, "diff --git a/a b b/a b\n--- a/a b\t\n+++ b/a b\t\n@@ -1 +1 @@\n-a\n+b\n", 0, map[string][]forge.Gap{"a b": nil}},
		"a name with a space and no tabulator":  {[]entry{modified("a b", 1, 1)}, "diff --git a/a b b/a b\n--- a/a b\n+++ b/a b\n@@ -1 +1 @@\n-a\n+b\n", 0, map[string][]forge.Gap{"a b": nil}},

		// Missing or not read: a gap of the file.
		"no patch for one file":                                           {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, one, 0, map[string][]forge.Gap{"one": nil, "two": {forge.NoPatch}}},
		"no diff at all":                                                  {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, "", 0, map[string][]forge.Gap{"one": {forge.NoPatch}, "two": {forge.NoPatch}}},
		"binary content":                                                  {[]entry{modified("pic", 0, 0)}, binary, 0, map[string][]forge.Gap{"pic": {forge.Binary}}},
		"binary by its attribute":                                         {[]entry{{status: forge.Modified, oldPath: "pic", newPath: "pic", binary: true}}, binary, 0, map[string][]forge.Gap{"pic": {forge.Binary}}},
		"binary by its attribute only":                                    {[]entry{{status: forge.Modified, oldPath: "one", newPath: "one", added: 1, removed: 1, binary: true}}, one, 0, map[string][]forge.Gap{"one": {forge.Binary}}},
		"a stored large file":                                             {[]entry{{status: forge.Modified, oldPath: "one", newPath: "one", added: 1, removed: 1, kind: true}}, one, 0, map[string][]forge.Gap{"one": {forge.UnsupportedKind}}},
		"a hunk cut at the end":                                           {[]entry{modified("one", 3, 3)}, "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1,3 +1,3 @@\n-a\n", 0, map[string][]forge.Gap{"one": {forge.Truncated}}},
		"a hunk cut by the next file":                                     {[]entry{modified("one", 3, 3), modified("two", 1, 0)}, "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1,3 +1,3 @@\n-a\n" + two, 0, map[string][]forge.Gap{"one": {forge.Truncated}, "two": nil}},
		"a cut hunk whose count would differ":                             {[]entry{modified("one", 9, 9)}, "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1,3 +1,3 @@\n-a\n", 0, map[string][]forge.Gap{"one": {forge.Truncated}}},
		"the end in the middle of a line":                                 {[]entry{modified("one", 1, 1)}, strings.TrimSuffix(one, "\n"), 0, map[string][]forge.Gap{"one": {forge.Truncated}}},
		"the end in the next first line":                                  {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, one + "diff --git a/two b", 0, map[string][]forge.Gap{"one": nil, "two": {forge.NoPatch}}},
		"the end in a first line in quotes":                               {[]entry{modified("one", 1, 1), modified(`q"x`, 1, 0)}, one + "diff --git \"a/q\\\"", 0, map[string][]forge.Gap{"one": nil, `q"x`: {forge.UnsupportedPath}}},
		"two files outside ASCII, one section in quotes, and a beginning": {[]entry{modified("файл", 1, 1), modified("фото", 1, 0)}, nonASCIIPatch + "diff --git a/ф", 0, map[string][]forge.Gap{"файл": {forge.UnsupportedPath}, "фото": {forge.UnsupportedPath}}},
		"an empty new file with a label and no line listed":               {[]entry{{status: forge.Added, newPath: "n"}}, empty + "--- /dev/null\n", forge.Inconsistent, nil},
		"a rename of the whole content cut in its next line, where the list counts lines": {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n", added: 1, removed: 1}}, renamed + "index 11", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"a rename from and the end, where the list counts lines":                          {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n", added: 1, removed: 1}}, "diff --git a/o b/n\nsimilarity index 100%\nrename from o\n", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"the same lines in another order under a new name":                                {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n", added: 1, removed: 1}}, renamed + "index 1111111..2222222 100644\n--- a/o\n+++ b/n\n@@ -1,2 +1,2 @@\n-a\n b\n+a\n", 0, map[string][]forge.Gap{"n": nil}},
		"a file left without content":                                                     {[]entry{modified("n", 0, 1)}, "diff --git a/n b/n\nindex 1111111..e69de29 100644\n--- a/n\n+++ b/n\n@@ -1 +0,0 @@\n-a\n", 0, map[string][]forge.Gap{"n": nil}},
		"a file that had no content":                                                      {[]entry{modified("n", 1, 0)}, "diff --git a/n b/n\nindex e69de29..1111111 100644\n--- a/n\n+++ b/n\n@@ -0,0 +1 @@\n+a\n", 0, map[string][]forge.Gap{"n": nil}},
		"a part of a hunk that may still count no line on a side without content":         {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +0,", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"a part of a hunk that has not come to the side without content":                  {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"all lines of a file removed, and a side without content":                         {[]entry{modified("n", 0, 2)}, emptied + "@@ -1,2 +0,0 @@\n-a\n-b\n", 0, map[string][]forge.Gap{"n": nil}},
		"lines added to a file without content":                                           {[]entry{modified("n", 2, 0)}, "diff --git a/n b/n\nindex e69de29..1111111 100644\n--- a/n\n+++ b/n\n@@ -0,0 +1,2 @@\n+a\n+b\n", 0, map[string][]forge.Gap{"n": nil}},
		"a copy from a path in quotes to a new file":                                      {[]entry{{status: forge.Added, newPath: "n"}}, copiedFromQuotes, 0, map[string][]forge.Gap{"n": {forge.UnsupportedForm}}},
		"a copy to a path in quotes, a new file":                                          {[]entry{{status: forge.Added, newPath: `n"x`}}, copiedToQuotes, 0, map[string][]forge.Gap{`n"x`: {forge.UnsupportedPath}}},
		"a beginning in quotes after a copy, a second new file":                           {[]entry{{status: forge.Added, newPath: `n"x`}, {status: forge.Added, newPath: `m"x`}}, copiedToQuotes + `diff --git "a/`, 0, map[string][]forge.Gap{`n"x`: {forge.UnsupportedPath}, `m"x`: {forge.UnsupportedPath}}},
		"a beginning in quotes after a copy, a rename from a path in quotes":              {[]entry{{status: forge.Added, newPath: `n"x`}, {status: forge.Renamed, oldPath: `r"y`, newPath: "m"}}, copiedToQuotes + `diff --git "a/`, 0, map[string][]forge.Gap{`n"x`: {forge.UnsupportedPath}, "m": {forge.UnsupportedPath}}},
		"a plain beginning after a copy, a rename to a path in quotes":                    {[]entry{{status: forge.Added, newPath: `n"x`}, {status: forge.Renamed, oldPath: "r", newPath: `m"x`}}, copiedToQuotes + `diff --git a/r "b/`, 0, map[string][]forge.Gap{`n"x`: {forge.UnsupportedPath}, `m"x`: {forge.UnsupportedPath}}},
		// The file that a plain section made is the listed file that its
		// whole first line names, whatever its text reads as.
		"two renames with the sign of a side in their names, the second cut":     {sided, sidedFirst + sidedSecond, 0, map[string][]forge.Gap{"x b/y": nil, "y b/x b/y": {forge.Truncated}}},
		"two renames with the sign of a side in their names":                     {sided, sidedFirst + sidedSecond + "rename from x\nrename to y b/x b/y\n", 0, map[string][]forge.Gap{"x b/y": nil, "y b/x b/y": nil}},
		"a rename from a path in quotes beside one whose first line reads as it": {[]entry{{status: forge.Renamed, oldPath: `q"x`, newPath: "x b/y"}, sided[1]}, "diff --git \"a/q\\\"x\" b/x b/y\nsimilarity index 100%\nrename from \"q\\\"x\"\nrename to x b/y\n" + sidedSecond, 0, map[string][]forge.Gap{"x b/y": {forge.UnsupportedPath}, "y b/x b/y": {forge.Truncated}}},
		"two files that are gone":                                                {[]entry{{status: forge.Removed, oldPath: "n", removed: 1}, {status: forge.Removed, oldPath: "m", removed: 1}}, "diff --git a/n b/n\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/n\n+++ /dev/null\n@@ -1 +0,0 @@\n-a\ndiff --git a/m b/m\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/m\n+++ /dev/null\n@@ -1 +0,0 @@\n-a\n", 0, map[string][]forge.Gap{"n": nil, "m": nil}},
		"a rename of the whole content and a part of an index line":              {[]entry{moved}, renamed + "ind", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"lines that the patch does not show":                                     {[]entry{modified("s", 2, 0)}, "diff --git a/s b/s\nindex 1111111..2222222 100644\n", 0, map[string][]forge.Gap{"s": {forge.Truncated}}},
		// A binary file whose section was cut before it said so looks like
		// an empty one, and is not taken for one.
		"a new file cut before its content":   {[]entry{{status: forge.Added, newPath: "n"}, modified("one", 1, 1)}, "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n" + one, 0, map[string][]forge.Gap{"n": {forge.Truncated}, "one": nil}},
		"a changed file with its index alone": {[]entry{modified("s", 0, 0), modified("one", 1, 1)}, "diff --git a/s b/s\nindex 1111111..2222222 100644\n" + one, 0, map[string][]forge.Gap{"s": {forge.Truncated}, "one": nil}},
		"a rename cut before its change":      {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n"}}, "diff --git a/o b/n\nsimilarity index 90%\nrename from o\nrename to n\n", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		// A section that shows no content is whole as it stands. Where the
		// list counts lines for its file, the content is what is missing.
		"a mode alone where the list counts lines": {[]entry{modified("s", 2, 1)}, "diff --git a/s b/s\nold mode 100644\nnew mode 100755\n", 0, map[string][]forge.Gap{"s": {forge.Truncated}}},
		"a patch that is not UTF-8":                {[]entry{modified("one", 1, 1)}, patch("one", "-\xff", "+b"), 0, map[string][]forge.Gap{"one": {forge.UnsupportedEncoding}}},
		// A copy names where it is from in its first line. The list has what
		// it made as a new file.
		"a copy":                  {[]entry{{status: forge.Added, newPath: "n"}}, copied, 0, map[string][]forge.Gap{"n": {forge.UnsupportedForm}}},
		"a copy and its change":   {[]entry{{status: forge.Added, newPath: "n", added: 9}}, "diff --git a/o b/n\nsimilarity index 80%\ncopy from o\ncopy to n\nindex 1111111..2222222 100644\n--- a/o\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", 0, map[string][]forge.Gap{"n": {forge.UnsupportedForm}}},
		"a copy from and the end": {[]entry{{status: forge.Added, newPath: "n"}}, "diff --git a/o b/n\nsimilarity index 100%\ncopy from o\n", 0, map[string][]forge.Gap{"n": {forge.UnsupportedForm}}},
		// A section that ends before it says what there is to show.
		"a new file and no word of its content":       {[]entry{{status: forge.Added, newPath: "n"}}, "diff --git a/n b/n\nnew file mode 100644\n", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"a deleted file and no word of its content":   {[]entry{{status: forge.Removed, oldPath: "n"}}, "diff --git a/n b/n\ndeleted file mode 100644\n", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"a rename without its similarity":             {[]entry{moved}, "diff --git a/o b/n\nrename from o\nrename to n\n", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"a rename from and the end":                   {[]entry{moved, modified("one", 1, 1)}, "diff --git a/o b/n\nsimilarity index 100%\nrename from o\n" + one, 0, map[string][]forge.Gap{"n": {forge.Truncated}, "one": nil}},
		"a new file by its first lines, then the end": {[]entry{added}, "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n", 0, map[string][]forge.Gap{"n": {forge.Truncated}}},
		"fewer lines than the list counts, cut short": {[]entry{modified("one", 3, 0)}, "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1 +1,3 @@\n a\n+b\n+c\n@@ -9 +11,2 @@\n d\n", 0, map[string][]forge.Gap{"one": {forge.Truncated}}},
		// A commit of another repository in the place of a file, which the
		// list does not mark.
		"a nested repository that is new":            {[]entry{added}, "diff --git a/n b/n\nnew file mode 160000\nindex 0000000..1111111\n--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+Subproject commit 1111111111111111111111111111111111111111\n", 0, map[string][]forge.Gap{"n": {forge.UnsupportedKind}}},
		"a nested repository that moved":             {[]entry{modified("n", 1, 1)}, "diff --git a/n b/n\nindex 1111111..2222222 160000\n--- a/n\n+++ b/n\n@@ -1 +1 @@\n-Subproject commit 1111111111111111111111111111111111111111\n+Subproject commit 2222222222222222222222222222222222222222\n", 0, map[string][]forge.Gap{"n": {forge.UnsupportedKind}}},
		"a file in the place of a nested repository": {[]entry{modified("n", 1, 1)}, "diff --git a/n b/n\nold mode 160000\nnew mode 100644\nindex 1111111..2222222\n--- a/n\n+++ b/n\n@@ -1 +1 @@\n-Subproject commit 1111111111111111111111111111111111111111\n+a\n", 0, map[string][]forge.Gap{"n": {forge.UnsupportedKind}}},
		"a first line alone":                         {[]entry{modified("n", 0, 0)}, "diff --git a/n b/n\n", 0, map[string][]forge.Gap{"n": {forge.UnsupportedForm}}},
		"a path in quotes":                           {[]entry{modified(`q"x`, 1, 1)}, quotedPatch, 0, map[string][]forge.Gap{`q"x`: {forge.UnsupportedPath}}},
		"a path in quotes without its patch":         {[]entry{modified(`q"x`, 1, 1), modified("one", 1, 1)}, one, 0, map[string][]forge.Gap{`q"x`: {forge.UnsupportedPath}, "one": nil}},
		// A name outside ASCII is written in quotes or plainly, as git is set
		// up. Written plainly it is read like any other.
		"a name outside ASCII, written plainly":   {[]entry{modified("файл", 1, 1), modified("one", 1, 1)}, patch("файл", "-a", "+b") + one, 0, map[string][]forge.Gap{"файл": nil, "one": nil}},
		"a name outside ASCII, written in quotes": {[]entry{modified("файл", 1, 1), modified("one", 1, 1)}, nonASCIIPatch + one, 0, map[string][]forge.Gap{"файл": {forge.UnsupportedPath}, "one": nil}},
		"a name outside ASCII without its patch":  {[]entry{modified("файл", 1, 1), modified("one", 1, 1)}, one, 0, map[string][]forge.Gap{"файл": {forge.UnsupportedPath}, "one": nil}},
		"one such name each way":                  {[]entry{modified("файл", 1, 1), modified("папка/имя", 1, 1)}, nonASCIIPatch + patch("папка/имя", "-a", "+b"), 0, map[string][]forge.Gap{"файл": {forge.UnsupportedPath}, "папка/имя": nil}},
		"several things missing at once": {
			[]entry{modified("one", 1, 1), modified("gone", 4, 0), modified("pic", 0, 0), modified(`q"x`, 1, 1), modified("cut", 5, 5), modified("two", 1, 0)},
			binary + one + "diff --git a/cut b/cut\n--- a/cut\n+++ b/cut\n@@ -1,5 +1,5 @@\n a\n" + two, 0,
			map[string][]forge.Gap{"one": nil, "gone": {forge.NoPatch}, "pic": {forge.Binary}, `q"x`: {forge.UnsupportedPath}, "cut": {forge.Truncated}, "two": nil},
		},

		// Contradiction: the two answers are not about one comparison.
		"a patch for a file that is not listed":    {[]entry{modified("one", 1, 1)}, one + two, forge.Inconsistent, nil},
		"a patch and no list":                      {nil, one, forge.Inconsistent, nil},
		"a cut first line after every listed file": {[]entry{modified("one", 1, 1)}, one + "diff --git a/tw", forge.Inconsistent, nil},
		"a cut word after every listed file":       {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, one + two + "dif", forge.Inconsistent, nil},
		"a cut first line and no list":             {nil, "diff --git a/one b", forge.Inconsistent, nil},
		"two patches for one file":                 {[]entry{modified("one", 1, 1)}, one + one, forge.Inconsistent, nil},
		"more added lines than listed":             {[]entry{modified("one", 2, 1)}, one, forge.Inconsistent, nil},
		"fewer removed lines than listed":          {[]entry{modified("one", 1, 0)}, one, forge.Inconsistent, nil},
		"lines for a file that lists none":         {[]entry{modified("one", 0, 0)}, one, forge.Inconsistent, nil},
		"listed as new, patched as changed":        {[]entry{{status: forge.Added, newPath: "one", added: 1}}, one, forge.Inconsistent, nil},
		"listed as changed, patched as new":        {[]entry{modified("n", 1, 0)}, created, forge.Inconsistent, nil},
		"listed as changed, patched as gone":       {[]entry{modified("n", 0, 1)}, deleted, forge.Inconsistent, nil},
		"listed as gone, patched as new":           {[]entry{{status: forge.Removed, oldPath: "n", removed: 1}}, created, forge.Inconsistent, nil},
		"listed as renamed, patched as changed":    {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n", added: 1, removed: 1}}, "diff --git a/o b/n\n--- a/o\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", forge.Inconsistent, nil},
		"renamed from another name":                {[]entry{moved}, "diff --git a/o b/n\nsimilarity index 100%\nrename from other\nrename to n\n", forge.Inconsistent, nil},
		"renamed to another name":                  {[]entry{moved}, "diff --git a/o b/n\nsimilarity index 100%\nrename from o\nrename to other\n", forge.Inconsistent, nil},
		"labelled with another old name":           {[]entry{modified("one", 1, 1)}, strings.Replace(one, "--- a/one", "--- a/other", 1), forge.Inconsistent, nil},
		"labelled with another new name":           {[]entry{modified("one", 1, 1)}, strings.Replace(one, "+++ b/one", "+++ b/other", 1), forge.Inconsistent, nil},
		"labelled as new":                          {[]entry{modified("one", 1, 1)}, strings.Replace(one, "--- a/one", "--- /dev/null", 1), forge.Inconsistent, nil},
		"labelled with a tabulator too many":       {[]entry{modified("one", 1, 1)}, strings.Replace(one, "--- a/one", "--- a/one\t", 1), forge.Inconsistent, nil},
		"binary and listed as new":                 {[]entry{{status: forge.Added, newPath: "pic"}}, binary, forge.Inconsistent, nil},
		"a cut patch of another status":            {[]entry{modified("n", 5, 0)}, "diff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -0,0 +1,5 @@\n+a\n", forge.Inconsistent, nil},
		// A section that was cut short excuses what it lacks, and nothing of
		// what it shows.
		"more lines than the list counts, cut short": {[]entry{modified("one", 1, 0)}, "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1 +1,3 @@\n a\n+b\n+c\n@@ -9 +11,2 @@\n d\n", forge.Inconsistent, nil},
		"the first label of another file, cut short": {[]entry{modified("one", 1, 1)}, "diff --git a/one b/one\nindex 1111111..2222222 100644\n--- a/other\n", forge.Inconsistent, nil},
		"a rename from another name, cut short":      {[]entry{moved}, "diff --git a/o b/n\nsimilarity index 100%\nrename from other\n", forge.Inconsistent, nil},
		// A section that says that there is no content to show is not cut
		// short: lines that the list counts for its file contradict it.
		"a rename alone where the list counts lines":    {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n", removed: 3}}, renamed, forge.Inconsistent, nil},
		"an empty new file where the list counts lines": {[]entry{{status: forge.Added, newPath: "n", added: 2}}, "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..e69de29\n", forge.Inconsistent, nil},
		// What the lines before the content say of it holds whatever follows
		// them.
		"an empty new file with a label, where the list counts lines":  {[]entry{{status: forge.Added, newPath: "n", added: 2}}, empty + "--- /dev/null\n", forge.Inconsistent, nil},
		"an empty new file that shows the lines of the list":           {[]entry{{status: forge.Added, newPath: "n", added: 2}}, empty + "--- /dev/null\n+++ b/n\n@@ -0,0 +1,2 @@\n+a\n+b\n", forge.Inconsistent, nil},
		"an empty new file that shows a line, none listed":             {[]entry{{status: forge.Added, newPath: "n"}}, empty + "--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+a\n", forge.Inconsistent, nil},
		"an empty file that is gone and shows its line":                {[]entry{removed}, "diff --git a/n b/n\ndeleted file mode 100644\nindex e69de29..0000000\n--- a/n\n+++ /dev/null\n@@ -1 +0,0 @@\n-a\n", forge.Inconsistent, nil},
		"a rename of the whole content that shows a change":            {[]entry{{status: forge.Renamed, oldPath: "o", newPath: "n", added: 1, removed: 1}}, renamed + "--- a/o\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", forge.Inconsistent, nil},
		"a rename of the whole content that shows a hunk":              {[]entry{moved}, renamed + "--- a/o\n+++ b/n\n@@ -1 +1 @@\n a\n", forge.Inconsistent, nil},
		"a file left without content, where the list counts new lines": {[]entry{modified("n", 2, 1)}, "diff --git a/n b/n\nindex 1111111..e69de29 100644\n--- a/n\n", forge.Inconsistent, nil},
		"a file left without content that shows a new line":            {[]entry{modified("n", 1, 1)}, "diff --git a/n b/n\nindex 1111111..e69de29 100644\n--- a/n\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", forge.Inconsistent, nil},
		"a file that had no content, where the list counts lost lines": {[]entry{modified("n", 1, 1)}, "diff --git a/n b/n\nindex e69de29..1111111 100644\n--- a/n\n+++ b/n\n@@ -0,0 +1 @@\n+a\n", forge.Inconsistent, nil},
		// A line that both sides have is a line of each, also of a side that
		// the section says has no content.
		"a line kept on a side that has no content":                 {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +1 @@\n keep\n-gone\n", forge.Inconsistent, nil},
		"a line kept from a side that had no content":               {[]entry{modified("n", 1, 0)}, "diff --git a/n b/n\nindex e69de29..1111111 100644\n--- a/n\n+++ b/n\n@@ -1 +1,2 @@\n keep\n+new\n", forge.Inconsistent, nil},
		"a line kept on a side that has no content, then the end":   {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +1 @@\n keep\n", forge.Inconsistent, nil},
		"a hunk for a side that has no content, then the end":       {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +1 @@\n", forge.Inconsistent, nil},
		"a part of a hunk for a side that has no content":           {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +1 ", forge.Inconsistent, nil},
		"a part of a hunk with a begun count for such a side":       {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +1,3", forge.Inconsistent, nil},
		"a part of a hunk whose start is a line of such a side":     {[]entry{modified("n", 0, 1)}, emptied + "@@ -1,2 +1", forge.Inconsistent, nil},
		"lines added after a line of a side that had no content":    {[]entry{modified("n", 2, 0)}, "diff --git a/n b/n\nindex e69de29..1111111 100644\n--- a/n\n+++ b/n\n@@ -3,0 +4,2 @@\n+a\n+b\n", forge.Inconsistent, nil},
		"lines removed before a line of a side that has no content": {[]entry{modified("n", 0, 2)}, emptied + "@@ -2,2 +1,0 @@\n-a\n-b\n", forge.Inconsistent, nil},
		"a part of a hunk in a new file without content":            {[]entry{{status: forge.Added, newPath: "n"}}, empty + "--- /dev/null\n+++ b/n\n@", forge.Inconsistent, nil},
		// Content that begins where the section says that there is none,
		// whatever would go on from it.
		"a rename of the whole content and the first sign of a hunk": {[]entry{moved}, renamed + "--- a/o\n+++ b/n\n@", forge.Inconsistent, nil},
		"two sides without content and the first sign of a hunk":     {[]entry{modified("n", 0, 0)}, bothEmpty + "--- a/n\n+++ b/n\n@", forge.Inconsistent, nil},
		"a rename of the whole content and its labels":               {[]entry{moved}, renamed + "--- a/o\n+++ b/n\n", forge.Inconsistent, nil},
		"a rename of the whole content and one label":                {[]entry{moved}, renamed + "--- a/o\n", forge.Inconsistent, nil},
		"a rename of the whole content and a part of a label":        {[]entry{moved}, renamed + "--", forge.Inconsistent, nil},
		"a rename of the whole content and content that is not text": {[]entry{moved}, renamed + "Binary files a/o and b/n differ\n", forge.Inconsistent, nil},
		"a rename of the whole content and a part of such a note":    {[]entry{moved}, renamed + "Bin", forge.Inconsistent, nil},
		"two sides without content and one label":                    {[]entry{modified("n", 0, 0)}, bothEmpty + "--- a/n\n", forge.Inconsistent, nil},
		"two sides without content and content that is not text":     {[]entry{modified("n", 0, 0)}, bothEmpty + "Binary files a/n and b/n differ\n", forge.Inconsistent, nil},
		"an empty new file and a part of a label":                    {[]entry{{status: forge.Added, newPath: "n"}}, empty + "-", forge.Inconsistent, nil},
		// What a section says against itself needs no owner.
		"a rename in quotes of the whole content that shows a hunk":  {[]entry{hiddenRename}, renamedInQuotes + "--- \"a/o\\told\"\n+++ \"b/n\\tnew\"\n@@ -1 +1 @@\n-a\n+b\n", forge.Inconsistent, nil},
		"a rename in quotes of the whole content and the first sign": {[]entry{hiddenRename}, renamedInQuotes + "--- \"a/o\\told\"\n+++ \"b/n\\tnew\"\n@", forge.Inconsistent, nil},
		"a file in quotes with a line on a side that has no content": {[]entry{modified(`q"x`, 0, 1)}, "diff --git \"a/q\\\"x\" \"b/q\\\"x\"\nindex 1111111..e69de29 100644\n--- \"a/q\\\"x\"\n+++ \"b/q\\\"x\"\n@@ -1,2 +1 @@\n keep\n-gone\n", forge.Inconsistent, nil},
		"a copy with a line on a side that has no content":           {[]entry{{status: forge.Added, newPath: "n"}}, "diff --git a/o b/n\nsimilarity index 50%\ncopy from o\ncopy to n\nindex 1111111..e69de29 100644\n--- a/o\n+++ b/n\n@@ -1,2 +1 @@\n keep\n-gone\n", forge.Inconsistent, nil},
		"a copy of the whole content that shows a hunk":              {[]entry{{status: forge.Added, newPath: "n", added: 1}}, copied + "--- a/o\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", forge.Inconsistent, nil},
		"a copy of the whole content and the first sign of a hunk":   {[]entry{{status: forge.Added, newPath: "n", added: 1}}, copied + "--- a/o\n+++ b/n\n@", forge.Inconsistent, nil},
		// Two sections that make one file, by its name as written.
		"one first line in quotes twice, a copy and a rename":                 {[]entry{{status: forge.Added, newPath: "n"}, modified(`q"x`, 1, 1)}, copiedFromQuotes + strings.ReplaceAll(copiedFromQuotes, "copy ", "rename "), forge.Inconsistent, nil},
		"a copy and a rename from two paths in quotes to one file":            {[]entry{{status: forge.Added, newPath: "n"}, modified(`q"x`, 1, 1)}, copiedFromQuotes + strings.NewReplacer("copy ", "rename ", "told", "tend").Replace(copiedFromQuotes), forge.Inconsistent, nil},
		"two copies from two files to one path in quotes":                     {[]entry{{status: forge.Added, newPath: `n"x`}, {status: forge.Added, newPath: `m"x`}}, copiedToQuotes + strings.NewReplacer("a/o ", "a/p ", "copy from o", "copy from p").Replace(copiedToQuotes), forge.Inconsistent, nil},
		"two renames from two files to one path in quotes":                    {[]entry{{status: forge.Renamed, oldPath: "o", newPath: `n"x`}, {status: forge.Renamed, oldPath: "p", newPath: `m"x`}}, strings.ReplaceAll(copiedToQuotes, "copy ", "rename ") + strings.NewReplacer("copy ", "rename ", "a/o ", "a/p ", "from o", "from p").Replace(copiedToQuotes), forge.Inconsistent, nil},
		"a copy and a rename that make one file":                              {[]entry{{status: forge.Added, newPath: "n"}, {status: forge.Renamed, oldPath: "p", newPath: "n"}}, copied + strings.NewReplacer("a/o ", "a/p ", "from o", "from p").Replace(renamed), forge.Inconsistent, nil},
		"a rename from a path in quotes to the file that a plain rename made": {[]entry{sided[1], modified(`q"x`, 1, 1)}, sidedSecond + "rename from x\nrename to y b/x b/y\n" + "diff --git \"a/q\\\"x\" b/y b/x b/y\nsimilarity index 100%\nrename from \"q\\\"x\"\nrename to y b/x b/y\n", forge.Inconsistent, nil},
		// A beginning in quotes needs a file that no section took.
		"a beginning in quotes after a copy took the only new file": {[]entry{{status: forge.Added, newPath: `n"x`}, {status: forge.Renamed, oldPath: "r", newPath: `m"x`}}, copiedToQuotes + `diff --git "a/`, forge.Inconsistent, nil},
		// A copy belongs to a new file of the list, also where a path of
		// its first line is in quotes.
		"a copy from a path in quotes, listed as a rename":   {[]entry{{status: forge.Renamed, oldPath: "o\told", newPath: "n"}}, copiedFromQuotes, forge.Inconsistent, nil},
		"a copy to a path in quotes, listed as a rename":     {[]entry{{status: forge.Renamed, oldPath: "o", newPath: `n"x`}}, copiedToQuotes, forge.Inconsistent, nil},
		"a copy in quotes that names another file below":     {[]entry{{status: forge.Added, newPath: "n"}}, strings.Replace(copiedFromQuotes, `copy from "o\told"`, `copy from "x\told"`, 1), forge.Inconsistent, nil},
		"a copy in quotes that names another new file below": {[]entry{{status: forge.Added, newPath: `n"x`}}, strings.Replace(copiedToQuotes, `copy to "n\"x"`, `copy to "m\"x"`, 1), forge.Inconsistent, nil},
		"a copy to a path in quotes twice":                   {[]entry{{status: forge.Added, newPath: `n"x`}, {status: forge.Added, newPath: `m"x`}}, copiedToQuotes + copiedToQuotes, forge.Inconsistent, nil},
		// One listed file is not the owner of a whole section and of the
		// beginning of another.
		"one file outside ASCII, its section in quotes, and a beginning": {[]entry{modified("файл", 1, 1)}, nonASCIIPatch + "diff --git a/ф", forge.Inconsistent, nil},
		// A file that the list has as renamed was not copied.
		"listed as renamed, patched as a copy": {[]entry{moved}, copied, forge.Inconsistent, nil},
		// The beginning of a further section, which no listed file can own.
		"a cut first line of no listed file, beside a gap": {[]entry{modified("one", 1, 1), modified("pic", 0, 0)}, one + binary + "diff --git a/extra b/extra", forge.Inconsistent, nil},
		"a cut first line of a file that has its section":  {[]entry{modified("one", 1, 1), modified("pic", 0, 0)}, one + binary + "diff --git a/one b/o", forge.Inconsistent, nil},
		"a few signs of a first line and no file left":     {[]entry{modified("one", 1, 1), modified("pic", 0, 0)}, one + binary + "dif", forge.Inconsistent, nil},
		"a cut first line in quotes and no file for it":    {[]entry{modified("one", 1, 1), modified("two", 1, 0)}, one + "diff --git \"a/tw", forge.Inconsistent, nil},
		// Two sections with one first line in quotes.
		"a path in quotes twice": {[]entry{modified(`q"x`, 1, 1), modified(`q\x`, 1, 1)}, quotedPatch + quotedPatch, forge.Inconsistent, nil},
		// A copy that the list does not bear out.
		"a copy of a file that is not listed":          {[]entry{{status: forge.Added, newPath: "m"}}, copied, forge.Inconsistent, nil},
		"a copy to a file that is not new":             {[]entry{modified("n", 0, 0)}, copied, forge.Inconsistent, nil},
		"a copy that names another file":               {[]entry{{status: forge.Added, newPath: "n"}}, strings.Replace(copied, "copy to n", "copy to m", 1), forge.Inconsistent, nil},
		"a copy from another file than its first line": {[]entry{{status: forge.Added, newPath: "n"}}, strings.Replace(copied, "copy from o", "copy from p", 1), forge.Inconsistent, nil},
		"a copy twice": {[]entry{{status: forge.Added, newPath: "n"}}, copied + copied, forge.Inconsistent, nil},
		"a copy under the first line of a change": {[]entry{modified("n", 0, 0)}, "diff --git a/n b/n\nsimilarity index 100%\ncopy from o\ncopy to n\n", forge.Inconsistent, nil},
		"more patches in quotes than paths":       {[]entry{modified("one", 1, 1)}, one + quotedPatch, forge.Inconsistent, nil},
		"two patches in quotes for one path":      {[]entry{modified(`q"x`, 1, 1)}, quotedPatch + quotedPatch, forge.Inconsistent, nil},
		"a name outside ASCII written both ways":  {[]entry{modified("файл", 1, 1)}, nonASCIIPatch + patch("файл", "-a", "+b"), forge.Inconsistent, nil},
		"such a name twice plainly":               {[]entry{modified("файл", 1, 1)}, patch("файл", "-a", "+b") + patch("файл", "-a", "+b"), forge.Inconsistent, nil},
		"such a name plainly, counted otherwise":  {[]entry{modified("файл", 2, 1)}, patch("файл", "-a", "+b"), forge.Inconsistent, nil},

		// Two listed files that the same patch would fit.
		"two files that expect one first line": {
			[]entry{modified("x b/y", 1, 0), {status: forge.Renamed, oldPath: "x", newPath: "y b/x b/y", added: 1}},
			"diff --git a/x b/y b/x b/y\n--- a/x b/y\t\n+++ b/x b/y\t\n@@ -1 +1,2 @@\n a\n+b\n", forge.Ambiguous, nil,
		},
		"two such files and no patch": {
			[]entry{modified("x b/y", 1, 0), {status: forge.Renamed, oldPath: "x", newPath: "y b/x b/y", added: 1}}, "", forge.Ambiguous, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			comparison, err := compared(t, tc.entries, tc.diff)
			if got := reason(t, err); got != tc.refused {
				t.Fatalf("refused for the reason %d (%v), want %d", got, err, tc.refused)
			}
			if tc.refused != 0 {
				if len(comparison.Files) != 0 {
					t.Errorf("a refused comparison has %d files", len(comparison.Files))
				}
				return
			}
			got := gapsOf(comparison)
			if len(got) != len(tc.gaps) || len(comparison.Files) != len(tc.entries) {
				t.Fatalf("%d files with the gaps %v, want %v", len(comparison.Files), got, tc.gaps)
			}
			for name, gaps := range tc.gaps {
				if !slices.Equal(got[name], gaps) {
					t.Errorf("%q has the gaps %v, want %v", name, got[name], gaps)
				}
			}
			complete := true
			for _, gaps := range tc.gaps {
				complete = complete && len(gaps) == 0
			}
			if comparison.Complete() != complete {
				t.Errorf("Complete() = %v, want %v", comparison.Complete(), complete)
			}
			// The files come in the order of the list.
			for i, file := range comparison.Files {
				if file.OldPath != tc.entries[i].oldPath || file.NewPath != tc.entries[i].newPath {
					t.Errorf("file %d is %q, %q", i, file.OldPath, file.NewPath)
				}
			}
		})
	}
}

func page(values string, more ...string) string {
	return `{"pagelen": 500, "values": [` + values + `]` + strings.Join(more, "") + `}`
}

func listedJSON(status, added, removed, old, new string) string {
	return `{"type": "diffstat", "status": ` + status + `, "lines_added": ` + added + `, "lines_removed": ` + removed + `, "old": ` + old + `, "new": ` + new + `}`
}

func fileJSON(path string, more ...string) string {
	quoted, _ := json.Marshal(path)
	return `{"type": "commit_file", "path": ` + string(quoted) + strings.Join(more, "") + `}`
}

// The list of changed files is the measure of the patches. One that is not
// in the documented form, or not the first and only page, is refused whole.
func TestInventory(t *testing.T) {
	a, b := fileJSON("a"), fileJSON("b")
	change := func(path string) string { return listedJSON(`"modified"`, "1", "0", fileJSON(path), fileJSON(path)) }
	for name, tc := range map[string]struct {
		body string
		want forge.Reason
		n    int
	}{
		"no file":                      {page(""), 0, 0},
		"one of each status":           {page(listedJSON(`"added"`, "2", "0", "null", a) + "," + listedJSON(`"removed"`, "0", "3", b, "null") + "," + change("c") + "," + listedJSON(`"renamed"`, "0", "0", fileJSON("d"), fileJSON("e"))), 0, 4},
		"a missing side left out":      {page(`{"type": "diffstat", "status": "added", "lines_added": 1, "lines_removed": 0, "new": ` + a + `}`), 0, 1},
		"a file and one in its place":  {page(listedJSON(`"renamed"`, "0", "0", a, b) + "," + listedJSON(`"added"`, "1", "0", "null", a)), 0, 2},
		"the counts of the page":       {page(change("a")+","+change("b"), `, "page": 1, "size": 2`), 0, 2},
		"a page that is exactly full":  {`{"pagelen": 2, "values": [` + change("a") + "," + change("b") + `]}`, 0, 2},
		"no word of the page":          {`{"values": [` + change("a") + `]}`, 0, 1},
		"links that are null":          {page(change("a"), `, "next": null, "previous": null`), 0, 1},
		"attributes of every form":     {page(listedJSON(`"modified"`, "1", "0", fileJSON("a", `, "attributes": null`), fileJSON("a", `, "attributes": ["executable", "link"]`)) + "," + listedJSON(`"modified"`, "1", "0", fileJSON("b", `, "attributes": "executable"`), fileJSON("b", `, "attributes": []`))), 0, 2},
		"more fields than are read":    {page(`{"type": "diffstat", "status": "modified", "lines_added": 1, "lines_removed": 0, "old": ` + a + `, "new": ` + a + `, "links": {"self": {"href": "https://elsewhere.example/"}}, "merge_result": 7}`), 0, 1},
		"a path of the longest length": {page(change(strings.Repeat("a", maxPath))), 0, 1},

		// Never a second page, whatever the link says.
		"a next page":                  {page(change("a"), `, "next": "https://api.bitbucket.org/2.0/repositories/workspace/disposable-repo/diffstat/x?page=2"`), forge.ManyPages, 0},
		"a next page elsewhere":        {page(change("a"), `, "next": "https://elsewhere.example/"`), forge.ManyPages, 0},
		"a next page of no address":    {page(change("a"), `, "next": ""`), forge.ManyPages, 0},
		"a next page and no file":      {page("", `, "next": "x"`), forge.ManyPages, 0},
		"a next page that is a number": {page(change("a"), `, "next": 2`), forge.Malformed, 0},

		// Not the first and only page.
		"a page before this one":        {page(change("a"), `, "previous": "https://api.bitbucket.org/x?page=1"`), forge.Malformed, 0},
		"the second page":               {page(change("a"), `, "page": 2`), forge.Malformed, 0},
		"page nought":                   {page(change("a"), `, "page": 0`), forge.Malformed, 0},
		"more files than the page has":  {page(change("a"), `, "size": 2`), forge.Malformed, 0},
		"fewer files than the page has": {page(change("a")+","+change("b"), `, "size": 1`), forge.Malformed, 0},
		"a page shorter than its files": {`{"pagelen": 1, "values": [` + change("a") + "," + change("b") + `]}`, forge.Malformed, 0},
		"a page of no length":           {`{"pagelen": 0, "values": []}`, forge.Malformed, 0},
		"a page number in quotes":       {page(change("a"), `, "page": "1"`), forge.Malformed, 0},
		"a size with a fraction":        {page(change("a"), `, "size": 1.5`), forge.Malformed, 0},

		// Not a list.
		"no values":              {`{"pagelen": 500}`, forge.Malformed, 0},
		"values that are null":   {`{"pagelen": 500, "values": null}`, forge.Malformed, 0},
		"values that are a text": {`{"pagelen": 500, "values": "none"}`, forge.Malformed, 0},
		"values twice":           {`{"values": [], "values": [` + change("a") + `]}`, forge.Malformed, 0},
		"a value that is null":   {page("null"), forge.Malformed, 0},
		"a value that is a text": {page(`"a"`), forge.Malformed, 0},

		// Not a changed file.
		"another type":                       {page(strings.Replace(change("a"), `"diffstat"`, `"commit"`, 1)), forge.Malformed, 0},
		"no type":                            {page(`{"status": "modified", "lines_added": 1, "lines_removed": 0, "old": ` + a + `, "new": ` + a + `}`), forge.Malformed, 0},
		"no status":                          {page(`{"type": "diffstat", "lines_added": 1, "lines_removed": 0, "old": ` + a + `, "new": ` + a + `}`), forge.Malformed, 0},
		"a status that is null":              {page(listedJSON("null", "1", "0", a, a)), forge.Malformed, 0},
		"lines removed from a new file":      {page(listedJSON(`"added"`, "1", "1", "null", a)), forge.Malformed, 0},
		"lines added to a file that is gone": {page(listedJSON(`"removed"`, "1", "1", a, "null")), forge.Malformed, 0},
		"a status of a merge":                {page(listedJSON(`"merge conflict"`, "1", "0", a, a)), forge.Malformed, 0},
		"a status in capitals":               {page(listedJSON(`"Modified"`, "1", "0", a, a)), forge.Malformed, 0},
		"a status that is a number":          {page(listedJSON("1", "1", "0", a, a)), forge.Malformed, 0},
		"no count of added lines":            {page(`{"type": "diffstat", "status": "modified", "lines_removed": 0, "old": ` + a + `, "new": ` + a + `}`), forge.Malformed, 0},
		"a count that is null":               {page(listedJSON(`"modified"`, "1", "null", a, a)), forge.Malformed, 0},
		"a negative count":                   {page(listedJSON(`"modified"`, "-1", "0", a, a)), forge.Malformed, 0},
		"a count with a fraction":            {page(listedJSON(`"modified"`, "1.5", "0", a, a)), forge.Malformed, 0},
		"a count with an exponent":           {page(listedJSON(`"modified"`, "1e3", "0", a, a)), forge.Malformed, 0},
		"a count in quotes":                  {page(listedJSON(`"modified"`, `"1"`, "0", a, a)), forge.Malformed, 0},
		"a count too large to count":         {page(listedJSON(`"modified"`, "2147483648", "0", a, a)), forge.Malformed, 0},
		"a count too large to hold":          {page(listedJSON(`"modified"`, "99999999999999999999", "0", a, a)), forge.Malformed, 0},
		"a file that is a text":              {page(listedJSON(`"modified"`, "1", "0", `"a"`, a)), forge.Malformed, 0},
		"a file of another type":             {page(listedJSON(`"modified"`, "1", "0", `{"type": "commit_directory", "path": "a"}`, a)), forge.Malformed, 0},
		"a file without a type":              {page(listedJSON(`"modified"`, "1", "0", `{"path": "a"}`, a)), forge.Malformed, 0},
		"a file without a path":              {page(listedJSON(`"modified"`, "1", "0", `{"type": "commit_file"}`, a)), forge.Malformed, 0},
		"a path that is null":                {page(listedJSON(`"modified"`, "1", "0", `{"type": "commit_file", "path": null}`, a)), forge.Malformed, 0},
		"a path twice in one file":           {page(listedJSON(`"modified"`, "1", "0", `{"type": "commit_file", "path": "a", "path": "b"}`, a)), forge.Malformed, 0},
		"attributes that are a number":       {page(listedJSON(`"modified"`, "1", "0", fileJSON("a", `, "attributes": 1`), a)), forge.Malformed, 0},
		"attributes that are an object":      {page(listedJSON(`"modified"`, "1", "0", fileJSON("a", `, "attributes": {}`), a)), forge.Malformed, 0},
		"a list of attributes with a number": {page(listedJSON(`"modified"`, "1", "0", fileJSON("a", `, "attributes": ["link", 1]`), a)), forge.Malformed, 0},

		// The sides that a status has.
		"added with an old side":       {page(listedJSON(`"added"`, "1", "0", a, a)), forge.Malformed, 0},
		"added without a new side":     {page(listedJSON(`"added"`, "1", "0", "null", "null")), forge.Malformed, 0},
		"removed with a new side":      {page(listedJSON(`"removed"`, "0", "1", a, a)), forge.Malformed, 0},
		"removed without an old side":  {page(listedJSON(`"removed"`, "0", "1", "null", "null")), forge.Malformed, 0},
		"modified without an old side": {page(listedJSON(`"modified"`, "1", "0", "null", a)), forge.Malformed, 0},
		"modified without a new side":  {page(listedJSON(`"modified"`, "1", "0", a, "null")), forge.Malformed, 0},
		"modified under two names":     {page(listedJSON(`"modified"`, "1", "0", a, b)), forge.Malformed, 0},
		"renamed to its own name":      {page(listedJSON(`"renamed"`, "0", "0", a, a)), forge.Malformed, 0},
		"renamed without an old side":  {page(listedJSON(`"renamed"`, "0", "0", "null", b)), forge.Malformed, 0},

		// One file, one place in the list.
		"the same new path twice": {page(change("a") + "," + listedJSON(`"added"`, "1", "0", "null", a)), forge.Malformed, 0},
		"the same old path twice": {page(change("a") + "," + listedJSON(`"removed"`, "0", "1", a, "null")), forge.Malformed, 0},
		"two renames of one file": {page(listedJSON(`"renamed"`, "0", "0", a, b) + "," + listedJSON(`"renamed"`, "0", "0", a, fileJSON("c"))), forge.Malformed, 0},
		"two renames to one name": {page(listedJSON(`"renamed"`, "0", "0", a, fileJSON("c")) + "," + listedJSON(`"renamed"`, "0", "0", b, fileJSON("c"))), forge.Malformed, 0},

		// What is plainly no path of a file.
		"an empty path":             {page(change("")), forge.Malformed, 0},
		"a path from the root":      {page(change("/etc/passwd")), forge.Malformed, 0},
		"a path that ends a folder": {page(change("a/")), forge.Malformed, 0},
		"an empty part":             {page(change("a//b")), forge.Malformed, 0},
		"a part of one dot":         {page(change("a/./b")), forge.Malformed, 0},
		"a part of two dots":        {page(change("a/../b")), forge.Malformed, 0},
		"two dots alone":            {page(change("..")), forge.Malformed, 0},
		"a NUL":                     {page(change("a\x00b")), forge.Malformed, 0},
		"a path too long":           {page(change(strings.Repeat("a", maxPath+1))), forge.Malformed, 0},
		"a path that is not UTF-8":  {page(strings.Replace(change("PLACE"), "PLACE", "a\xffb", 2)), forge.Malformed, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var p inventory
			var entries []entry
			err := json.Unmarshal([]byte(tc.body), &p)
			if err != nil {
				// What cannot be decoded never reaches the check: the
				// request answers with a malformed answer.
				err = &forge.Refusal{Reason: forge.Malformed}
			} else {
				entries, err = p.entries()
			}
			if got := reason(t, err); got != tc.want || len(entries) != tc.n {
				t.Errorf("%d files, refused for the reason %d (%v); want %d files and the reason %d", len(entries), got, err, tc.n, tc.want)
			}
		})
	}
}

// What the attributes of a file say about its patch.
func TestInventoryAttributes(t *testing.T) {
	for attributes, want := range map[string]struct{ binary, kind bool }{
		`null`:                     {false, false},
		`[]`:                       {false, false},
		`"executable"`:             {false, false},
		`"link"`:                   {false, false},
		`["link", "executable"]`:   {false, false},
		`"binary"`:                 {true, false},
		`["executable", "binary"]`: {true, false},
		`"lfs"`:                    {false, true},
		`"subrepository"`:          {false, true},
		`["binary", "lfs"]`:        {true, true},
		`"something new"`:          {false, true},
		`""`:                       {false, true},
	} {
		for _, side := range []string{"old", "new"} {
			plain, marked := fileJSON("a"), fileJSON("a", `, "attributes": `+attributes)
			body := page(listedJSON(`"modified"`, "1", "0", marked, plain))
			if side == "new" {
				body = page(listedJSON(`"modified"`, "1", "0", plain, marked))
			}
			var p inventory
			if err := json.Unmarshal([]byte(body), &p); err != nil {
				t.Fatalf("%s: %v", attributes, err)
			}
			entries, err := p.entries()
			if err != nil || len(entries) != 1 || entries[0].binary != want.binary || entries[0].kind != want.kind {
				t.Errorf("%s on the %s side: %+v, %v; want binary %v, kind %v", attributes, side, entries, err, want.binary, want.kind)
			}
		}
	}
}

// An attribute is a word. What is none among them is no documented form, and
// is not read as a word of no letters.
func TestInventoryAttributesThatAreNone(t *testing.T) {
	for _, attributes := range []string{`["link", null]`, `[null]`, `["link", 1]`, `["link", ["binary"]]`, `1`, `true`, `{"binary": true}`} {
		var p inventory
		body := page(listedJSON(`"modified"`, "1", "0", fileJSON("a", `, "attributes": `+attributes), fileJSON("a")))
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("%s: %v", attributes, err)
		}
		if entries, err := p.entries(); reason(t, err) != forge.Malformed || entries != nil {
			t.Errorf("%s: %+v, %v; want the refusal of a malformed answer", attributes, entries, err)
		}
	}
}

// The diff that git wrote for names in quotes, with the section of one of
// them in the place of that of another: as many sections in quotes as the
// list has such files, and one of them twice.
func TestReconcileRefusesASectionInQuotesTwice(t *testing.T) {
	data := testdata(t, "gaps.diff")
	sections, _, err := parseDiff(data)
	if err != nil {
		t.Fatal(err)
	}
	var quote, backslash []byte
	for _, s := range sections {
		if strings.Contains(s.header, `quo\"te.txt`) {
			quote = s.raw
		}
		if strings.Contains(s.header, `back\\slash.txt`) {
			backslash = s.raw
		}
	}
	if quote == nil || backslash == nil {
		t.Fatal("the fixture lacks the two sections")
	}
	entries := listedIn(t, "gaps.diffstat.json")
	if _, err := compared(t, entries, string(data)); err != nil {
		t.Fatalf("the fixture as it is: %v", err)
	}
	twice := bytes.Replace(data, quote, backslash, 1)
	if comparison, err := compared(t, entries, string(twice)); reason(t, err) != forge.Inconsistent || comparison.Files != nil {
		t.Errorf("one section in quotes twice: %v, want the refusal of a contradiction", err)
	}
}

// A path that git writes in quotes is known as one, and so is a path that
// git writes either way.
func TestPathsInQuotes(t *testing.T) {
	const plainly, always, perhaps = 0, 1, 2
	for path, want := range map[string]int{
		"plain/name.txt": plainly, "with space": plainly, " leading": plainly, "trailing ": plainly, "x b/y": plainly,
		"a'b": plainly, "a*b?c[d]": plainly, "~$%&()+,;=@{}": plainly,
		`quo"te`: always, `back\slash`: always, "tab\tname": always, "line\nfeed": always, "carriage\rreturn": always,
		"bell\a": always, "del\x7f": always, "файл\tс табуляцией": always,
		"файл": perhaps, "caf\xe9": perhaps, "e\u0301": perhaps,
	} {
		e := entry{status: forge.Modified, oldPath: path, newPath: path}
		renamed := entry{status: forge.Renamed, oldPath: "plain", newPath: path}
		for _, e := range []entry{e, renamed, {status: forge.Renamed, oldPath: path, newPath: "plain"}} {
			if e.hidden() != (want == always) || e.unsure() != (want == perhaps) {
				t.Errorf("%q: hidden %v, unsure %v; want the kind %d", path, e.hidden(), e.unsure(), want)
			}
		}
	}
}
