package bitbucket

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// testdata reads a file that testdata/make.sh made.
func testdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// listedIn reads the files of a list of changed files of testdata.
func listedIn(t *testing.T, name string) []entry {
	t.Helper()
	var page inventory
	if err := json.Unmarshal(testdata(t, name), &page); err != nil {
		t.Fatal(err)
	}
	entries, err := page.entries()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// The diff that git wrote for every form that this release reads: each
// section is found, none is cut, and the lines counted in it are the lines
// that git itself counted.
func TestParseDiffReadsWhatGitWrites(t *testing.T) {
	data := testdata(t, "complete.diff")
	sections, tail, err := parseDiff(data)
	if err != nil || tail != "" {
		t.Fatalf("parseDiff: tail %q, %v", tail, err)
	}
	entries := listedIn(t, "complete.diffstat.json")
	if len(sections) != len(entries) || len(sections) != 18 {
		t.Fatalf("%d sections for %d listed files, want 18 of each", len(sections), len(entries))
	}
	var joined []byte
	for i, s := range sections {
		e := entries[i]
		if s.header != e.expected() {
			t.Errorf("section %d begins %q, the list expects %q", i, s.header, e.expected())
		}
		if s.truncated || s.binary || s.form || s.quoted() {
			t.Errorf("%s: truncated %v, binary %v, form %v, quoted %v; want none", s.header, s.truncated, s.binary, s.form, s.quoted())
		}
		if s.added != e.added || s.removed != e.removed {
			t.Errorf("%s: %d added and %d removed, git counts %d and %d", s.header, s.added, s.removed, e.added, e.removed)
		}
		if s.created != (e.status == forge.Added) || s.deleted != (e.status == forge.Removed) || (s.renameFrom != "") != (e.status == forge.Renamed) || !s.headed {
			t.Errorf("%s: created %v, deleted %v, renamed from %q, headed %v for a file that is %s", s.header, s.created, s.deleted, s.renameFrom, s.headed, e.status)
		}
		joined = append(joined, s.raw...)
	}
	// Nothing is lost and nothing is moved between the sections.
	if !bytes.Equal(joined, data) {
		t.Error("the sections together are not the diff")
	}

	by := map[string]section{}
	for _, s := range sections {
		by[s.header] = s
	}
	for header, want := range map[string]struct{ hunks, added, removed int }{
		"diff --git a/modified.txt b/modified.txt":       {2, 3, 2},
		"diff --git a/looks.txt b/looks.txt":             {1, 4, 0},
		"diff --git a/mode.sh b/mode.sh":                 {0, 0, 0},
		"diff --git a/moved-old.txt b/moved-new.txt":     {0, 0, 0},
		"diff --git a/empty-added.txt b/empty-added.txt": {0, 0, 0},
		"diff --git a/x b/y b/x b/y":                     {1, 1, 0},
		"diff --git a/trailing  b/trailing ":             {1, 1, 0},
	} {
		s, ok := by[header]
		if !ok || s.hunks != want.hunks || s.added != want.added || s.removed != want.removed {
			t.Errorf("%s: found %v with %d hunks, %d added, %d removed; want %+v", header, ok, s.hunks, s.added, s.removed, want)
		}
	}
	// The lines of a file that look like the lines of a diff stayed content.
	if looks := by["diff --git a/looks.txt b/looks.txt"]; !bytes.Contains(looks.raw, []byte("+diff --git a/evil b/evil\n")) || !bytes.Contains(looks.raw, []byte("+@@ -1,3 +1,9 @@\n")) {
		t.Error("the content of looks.txt is not in its section")
	}
	if _, ok := by["diff --git a/evil b/evil"]; ok {
		t.Error("a line of content began a section")
	}
}

const (
	first  = "diff --git a/one b/one\nindex 1111111..2222222 100644\n--- a/one\n+++ b/one\n"
	second = "diff --git a/two b/two\nindex 3333333..4444444 100644\n--- a/two\n+++ b/two\n@@ -1 +1 @@\n-old\n+new\n"
)

func TestParseDiffGrammar(t *testing.T) {
	type want struct {
		sections  int
		truncated []int  // the sections that are cut short
		tail      string // the beginning of a further section that the diff ends in
		grammar   bool
	}
	whole := func(n int) want { return want{sections: n} }
	refused := want{grammar: true}
	for name, tc := range map[string]struct {
		diff string
		want want
	}{
		// What git writes.
		"nothing":                              {"", whole(0)},
		"one hunk":                             {second, whole(1)},
		"counts of one left out":               {first + "@@ -3 +3 @@\n-a\n+b\n", whole(1)},
		"a new file":                           {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/n\n@@ -0,0 +1,2 @@\n+a\n+b\n", whole(1)},
		"a deleted file":                       {"diff --git a/n b/n\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/n\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n", whole(1)},
		"an empty new file":                    {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000..e69de29\n", whole(1)},
		"an empty deleted file":                {"diff --git a/n b/n\ndeleted file mode 100644\nindex e69de29..0000000\n", whole(1)},
		"an empty new file, named in full":     {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000000000000000000000000000000000000..e69de29bb2d1d6434b8b29ae775ad8c2e48c5391\n", whole(1)},
		"an empty new file, named the new way": {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000..473a0f4\n", whole(1)},
		"a mode and a rename alone":            {"diff --git a/o b/n\nold mode 100644\nnew mode 100755\nsimilarity index 100%\nrename from o\nrename to n\n", whole(1)},
		"a mode alone":                         {"diff --git a/n b/n\nold mode 100644\nnew mode 100755\n", whole(1)},
		"a rename alone":                       {"diff --git a/o b/n\nsimilarity index 100%\nrename from o\nrename to n\n", whole(1)},
		"a rename with a change":               {"diff --git a/o b/n\nsimilarity index 90%\nrename from o\nrename to n\nindex 1111111..2222222 100644\n--- a/o\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", whole(1)},
		"lines put in after a line":            {first + "@@ -3,0 +4,2 @@\n+a\n+b\n", whole(1)},
		"lines taken out":                      {first + "@@ -4,2 +3,0 @@\n-a\n-b\n", whole(1)},
		"two hunks that follow each other":     {first + "@@ -1,2 +1,3 @@\n a\n+b\n c\n@@ -10,2 +11 @@ func x()\n d\n-e\n", whole(1)},
		"two hunks that touch":                 {first + "@@ -1 +1 @@\n-a\n+b\n@@ -2 +2 @@\n-c\n+d\n", whole(1)},
		"text after the hunk header":           {first + "@@ -1 +1 @@ diff --git a/x b/x\n-a\n+b\n", whole(1)},
		"no line feed at the end of the old":   {first + "@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n", whole(1)},
		"no line feed at the end of the new":   {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n", whole(1)},
		"no line feed at the end of both":      {first + "@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n\\ No newline at end of file\n", whole(1)},
		"no line feed at the end of a kept":    {first + "@@ -1 +1,2 @@\n+a\n b\n\\ No newline at end of file\n", whole(1)},
		"a marker and then the next section":   {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n" + second, whole(2)},
		"content that looks like a diff":       {first + "@@ -1,6 +1,6 @@\n--- a/one\n+++ b/one\n @@ -1 +1 @@\n-diff --git a/x b/x\n+diff --git a/y b/y\n-@@ -9 +9 @@\n+\\ No newline at end of file\n index 1111111..2222222\n Binary files a/x and b/x differ\n" + second, whole(2)},
		"content with other bytes":             {first + "@@ -1,4 +1,4 @@\n-\x00\x01\x7f\n+\xff\xfe\n \t\r\n a\rb\n-\r\n+ \n" + second, whole(2)},
		"one long line":                        {first + "@@ -1 +1 @@\n-a\n+" + strings.Repeat("x", 1<<20) + "\n", whole(1)},
		"binary content":                       {"diff --git a/b b/b\nindex 1111111..2222222 100644\nBinary files a/b and b/b differ\n" + second, whole(2)},
		"a new binary file":                    {"diff --git a/b b/b\nnew file mode 100644\nindex 0000000..2222222\nBinary files /dev/null and b/b differ\n", whole(1)},
		"an encoded binary patch":              {"diff --git a/b b/b\nindex 1111111..2222222 100644\nGIT binary patch\nliteral 4\nLc${NkWMp7$\n\nliteral 3\nKc${NkWMBjW\n\n" + second, whole(2)},
		"a copy":                               {"diff --git a/o b/n\nsimilarity index 100%\ncopy from o\ncopy to n\n", whole(1)},
		"a first line alone":                   {"diff --git a/n b/n\n" + second, whole(2)},
		"a path in quotes":                     {"diff --git \"a/q\\\"x\" \"b/q\\\"x\"\nindex 1111111..2222222 100644\n--- \"a/q\\\"x\"\n+++ \"b/q\\\"x\"\n@@ -1 +1 @@\n-a\n+b\n", whole(1)},
		"an index of long names":               {"diff --git a/n b/n\nindex " + strings.Repeat("a", 64) + ".." + strings.Repeat("b", 64) + " 100644\n--- a/n\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", whole(1)},

		// What is cut short is a gap, and reading goes on.
		"a new file without its content":             {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n", want{sections: 1, truncated: []int{0}}},
		"a new file cut by the next section":         {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n" + second, want{sections: 2, truncated: []int{0}}},
		"a new file that only looks empty":           {"diff --git a/n b/n\nnew file mode 100644\nindex 0000000..e69de30\n", want{sections: 1, truncated: []int{0}}},
		"a new file from some content":               {"diff --git a/n b/n\nnew file mode 100644\nindex 1111111..e69de29\n", want{sections: 1, truncated: []int{0}}},
		"a deleted file without its content":         {"diff --git a/n b/n\ndeleted file mode 100644\nindex 1111111..0000000\n", want{sections: 1, truncated: []int{0}}},
		"a deleted file indexed as a new one":        {"diff --git a/n b/n\ndeleted file mode 100644\nindex 0000000..e69de29\n", want{sections: 1, truncated: []int{0}}},
		"a changed file with its index alone":        {"diff --git a/n b/n\nindex 1111111..2222222 100644\n", want{sections: 1, truncated: []int{0}}},
		"an index of two empty contents":             {"diff --git a/n b/n\nindex e69de29..e69de29 100644\n", want{sections: 1, truncated: []int{0}}},
		"a mode and an index alone":                  {"diff --git a/n b/n\nold mode 100644\nnew mode 100755\nindex 1111111..2222222\n", want{sections: 1, truncated: []int{0}}},
		"a rename with a change, names alone":        {"diff --git a/o b/n\nsimilarity index 90%\nrename from o\nrename to n\n", want{sections: 1, truncated: []int{0}}},
		"a rename with a change, index alone":        {"diff --git a/o b/n\nsimilarity index 100%\nrename from o\nrename to n\nindex 1111111..2222222 100644\n", want{sections: 1, truncated: []int{0}}},
		"a hunk cut at the end":                      {first + "@@ -1,3 +1,3 @@\n a\n-b\n", want{sections: 1, truncated: []int{0}}},
		"a hunk cut by the next section":             {first + "@@ -1,3 +1,3 @@\n a\n-b\n" + second, want{sections: 2, truncated: []int{0}}},
		"the labels and nothing":                     {first, want{sections: 1, truncated: []int{0}}},
		"the labels and the next section":            {first + second, want{sections: 2, truncated: []int{0}}},
		"one label and nothing":                      {"diff --git a/one b/one\n--- a/one\n", want{sections: 1, truncated: []int{0}}},
		"one label and the next section":             {"diff --git a/one b/one\n--- a/one\n" + second, want{sections: 2, truncated: []int{0}}},
		"a hunk header and nothing":                  {first + "@@ -1 +1 @@\n", want{sections: 1, truncated: []int{0}}},
		"the end in the middle of a line":            {first + "@@ -1,2 +1,2 @@\n a\n-b\n+c", want{sections: 1, truncated: []int{0}}},
		"the end in the middle of the last":          {first + "@@ -1 +1 @@\n-a\n+b", want{sections: 1, truncated: []int{0}}},
		"the end in a hunk header":                   {second + "@@ -5 +5", want{sections: 1, truncated: []int{0}}},
		"the end in the ranges of a hunk":            {second + "@@ -5,2 +5,", want{sections: 1, truncated: []int{0}}},
		"the end at a count of no new lines":         {second + "@@ -5 +4,0", want{sections: 1, truncated: []int{0}}},
		"the end in a start that may go on":          {second + "@@ -1", want{sections: 1, truncated: []int{0}}},
		"the end at a comma":                         {second + "@@ -5,", want{sections: 1, truncated: []int{0}}},
		"the end at the sign of the new side":        {second + "@@ -5,2 +", want{sections: 1, truncated: []int{0}}},
		"the end at a zero in the first hunk":        {first + "@@ -0", want{sections: 1, truncated: []int{0}}},
		"the end after the ranges of a hunk":         {second + "@@ -5,2 +5,3 @@ func", want{sections: 1, truncated: []int{0}}},
		"the end in a mode":                          {"diff --git a/n b/n\nold mode 1006", want{sections: 1, truncated: []int{0}}},
		"the end in a similarity":                    {"diff --git a/o b/n\nsimilarity index 9", want{sections: 1, truncated: []int{0}}},
		"the end in the word of a line":              {"diff --git a/n b/n\nnew fi", want{sections: 1, truncated: []int{0}}},
		"the end in a marker":                        {second + "\\ No newl", want{sections: 1, truncated: []int{0}}},
		"the end in the lines before a hunk":         {"diff --git a/one b/one\nindex 1111111..22", want{sections: 1, truncated: []int{0}}},
		"the end in the next first line":             {second + "diff --git a/three b/th", want{sections: 1, tail: "diff --git a/three b/th"}},
		"the end in the word of a first line":        {second + "diff -", want{sections: 1, tail: "diff -"}},
		"the end in a first line in quotes":          {second + "diff --git \"a/q\\\"x\" \"b/q\\", want{sections: 1, tail: "diff --git \"a/q\\\"x\" \"b/q\\"}},
		"the end in an escape of a first line":       {second + "diff --git \"a/\\32", want{sections: 1, tail: "diff --git \"a/\\32"}},
		"the end after a plain path, at a quote":     {second + "diff --git a/o \"b/q\\\"x\"", want{sections: 1, tail: "diff --git a/o \"b/q\\\"x\""}},
		"the end after a path in quotes, at a plain": {second + "diff --git \"a/q\\\"x\" b/n", want{sections: 1, tail: "diff --git \"a/q\\\"x\" b/n"}},
		"the end in the only first line":             {"diff --git a/one b/one", want{tail: "diff --git a/one b/one"}},
		"the end after a few signs":                  {"dif", want{tail: "dif"}},
		"only a part of some other line":             {"index 1111111", refused},
		"a part of a line that is no section":        {"\x00", refused},

		// What is not the grammar of a diff refuses the whole.
		"text before the first section":                 {"From 1111111 Mon Sep 17 00:00:00 2001\n" + second, refused},
		"an empty line before the first":                {"\n" + second, refused},
		"text after the last section":                   {second + "-- \n2.40.0\n", refused},
		"an empty line after the last":                  {second + "\n", refused},
		"more lines than the hunk counts":               {first + "@@ -1 +1 @@\n-a\n+b\n+c\n", refused},
		"more kept lines than the hunk counts":          {first + "@@ -1 +1 @@\n a\n b\n", refused},
		"a removed line the hunk has not":               {first + "@@ -0,0 +1,2 @@\n+a\n-b\n", refused},
		"an added line the hunk has not":                {first + "@@ -1,2 +0,0 @@\n-a\n+b\n", refused},
		"a kept line on one side only":                  {first + "@@ -1,2 +1 @@\n-a\n+b\n c\n", refused},
		"an empty line in a hunk":                       {first + "@@ -1,3 +1,3 @@\n a\n\n c\n", refused},
		"another sign in a hunk":                        {first + "@@ -1,2 +1,2 @@\n a\n=b\n", refused},
		"a hunk of no lines":                            {first + "@@ -1,0 +1,0 @@\n", refused},
		"a range from line nought":                      {first + "@@ -0,2 +1,2 @@\n a\n b\n", refused},
		"a new range from line nought":                  {first + "@@ -1,2 +0,2 @@\n a\n b\n", refused},
		"a range of ten digits":                         {first + "@@ -1234567890 +1 @@\n-a\n+b\n", refused},
		"a count of ten digits":                         {first + "@@ -1,1234567890 +1 @@\n-a\n+b\n", refused},
		"a range with a nought in front":                {first + "@@ -01 +1 @@\n-a\n+b\n", refused},
		"a negative range":                              {first + "@@ --1 +1 @@\n-a\n+b\n", refused},
		"a hunk header without its end":                 {first + "@@ -1 +1\n-a\n+b\n", refused},
		"a hunk header with text too soon":              {first + "@@ -1 +1 @@x\n-a\n+b\n", refused},
		"a hunk header of one side":                     {first + "@@ -1 @@\n-a\n", refused},
		"a hunk header of three sides":                  {first + "@@@ -1 -1 +1 @@@\n-a\n+b\n", refused},
		"a second hunk before the first":                {first + "@@ -10 +10 @@\n-a\n+b\n@@ -2 +2 @@\n-c\n+d\n", refused},
		"a second hunk inside the first":                {first + "@@ -1,4 +1,4 @@\n a\n-b\n+c\n d\n e\n@@ -3 +3 @@\n-f\n+g\n", refused},
		"a second hunk on the same line":                {first + "@@ -1 +1 @@\n-a\n+b\n@@ -1 +1 @@\n-c\n+d\n", refused},
		"sides that drift apart":                        {first + "@@ -1 +1,2 @@\n-a\n+b\n+c\n@@ -5 +5 @@\n-d\n+e\n", refused},
		"a first hunk whose sides differ":               {first + "@@ -1 +2 @@\n-a\n+b\n", refused},
		"a marker after the hunk header":                {first + "@@ -1 +1 @@\n\\ No newline at end of file\n-a\n+b\n", refused},
		"two markers":                                   {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n\\ No newline at end of file\n", refused},
		"a marker before the last old line":             {first + "@@ -1,2 +1 @@\n-a\n\\ No newline at end of file\n-b\n+c\n", refused},
		"a marker before the last new line":             {first + "@@ -1 +1,2 @@\n-a\n+b\n\\ No newline at end of file\n+c\n", refused},
		"a marker before the last kept line":            {first + "@@ -1,2 +1,2 @@\n a\n\\ No newline at end of file\n b\n", refused},
		"a kept line after the old side ended":          {first + "@@ -1,2 +1,2 @@\n-a\n\\ No newline at end of file\n+b\n c\n", refused},
		"a hunk after both sides ended":                 {first + "@@ -1 +1 @@\n a\n\\ No newline at end of file\n@@ -5 +5 @@\n-b\n+c\n", refused},
		"a marker in other words inside a hunk":         {first + "@@ -1 +1 @@\n-a\n\\ No newline\n+b\n", refused},
		"a marker before the last line, then a section": {first + "@@ -1,2 +1 @@\n-a\n\\ No newline at end of file\n" + second, refused},
		"a removed line after the old side ended":       {first + "@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n@@ -3 +2,0 @@\n-c\n", refused},
		"an added line after the new side ended":        {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n@@ -2,0 +3 @@\n+c\n", refused},
		"a marker in other words":                       {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline\n", refused},
		"a marker between two sections":                 {second + "\\ No newline at end of file\n\\ No newline at end of file\n" + second, refused},
		"a line that is no line of a section":           {"diff --git a/n b/n\nindex 1111111..2222222 100644\nsomething else\n", refused},
		"a mode that is none":                           {"diff --git a/n b/n\nold mode 1006444\nnew mode 100755\n", refused},
		"an index that is none":                         {"diff --git a/n b/n\nindex 1111111\n", refused},
		"the same line twice":                           {"diff --git a/n b/n\nindex 1111111..2222222 100644\nindex 1111111..2222222 100644\n", refused},
		"an old mode without a new one":                 {"diff --git a/n b/n\nold mode 100644\n", want{sections: 1, truncated: []int{0}}},
		"a rename from without a rename to":             {"diff --git a/o b/n\nsimilarity index 100%\nrename from o\n", want{sections: 1, truncated: []int{0}}},
		// A section that ends before it says what there is to show is cut
		// short. A file is without content, or a rename of the whole
		// content, only where the section says so.
		"a new file and no word of its content":     {"diff --git a/n b/n\nnew file mode 100644\n", want{sections: 1, truncated: []int{0}}},
		"a deleted file and no word of its content": {"diff --git a/n b/n\ndeleted file mode 100644\n", want{sections: 1, truncated: []int{0}}},
		"a rename without its similarity":           {"diff --git a/o b/n\nrename from o\nrename to n\n", want{sections: 1, truncated: []int{0}}},
		"a rewrite and none of its content":         {"diff --git a/n b/n\ndissimilarity index 100%\n", want{sections: 1, truncated: []int{0}}},
		"a similarity and the end":                  {"diff --git a/o b/n\nsimilarity index 100%\n", want{sections: 1, truncated: []int{0}}},
		"a rename from and then the next section":   {"diff --git a/o b/n\nsimilarity index 100%\nrename from o\n" + second, want{sections: 2, truncated: []int{0}}},
		"a rename from and a part of a line":        {"diff --git a/o b/n\nsimilarity index 100%\nrename from o\nrename t", want{sections: 1, truncated: []int{0}}},
		// What a cut does not explain stays no diff.
		"an old mode that another line follows":  {"diff --git a/n b/n\nold mode 100644\nindex 1111111..2222222\n", refused},
		"a rename from that the content follows": {"diff --git a/o b/n\nrename from o\n--- a/o\n+++ b/n\n@@ -1 +1 @@\n-a\n+b\n", refused},
		"a rename to without a rename from":      {"diff --git a/o b/n\nsimilarity index 100%\nrename to n\n", refused},
		"a similarity of more than the whole":    {"diff --git a/o b/n\nsimilarity index 101%\nrename from o\nrename to n\n", refused},
		"a similarity with a zero in front":      {"diff --git a/o b/n\nsimilarity index 099%\nrename from o\nrename to n\n", refused},
		"a similarity and a dissimilarity":       {"diff --git a/o b/n\nsimilarity index 100%\ndissimilarity index 0%\nrename from o\nrename to n\n", refused},
		// A hunk cannot read a line of a file that is not there, nor go on
		// past the last line of a side.
		"a line of a file that was not there":        {"diff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -1 +1,2 @@\n existing\n+new\n", refused},
		"a line kept of a file that is gone":         {"diff --git a/n b/n\ndeleted file mode 100644\n--- a/n\n+++ /dev/null\n@@ -1,2 +1 @@\n keep\n-gone\n", refused},
		"two hunks of a new file":                    {"diff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+a\n@@ -0,0 +3 @@\n+b\n", refused},
		"a hunk after the last line of the old side": {first + "@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n@@ -5,0 +6 @@\n+c\n", refused},
		"a hunk after the last line of the new side": {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n@@ -6 +5,0 @@\n-c\n", refused},
		// What the data ends in has to be the beginning of a line that may
		// come there.
		"something else after a hunk, and the end":      {second + "garbage", refused},
		"a line more than the hunk counts, and the end": {second + "+extra", refused},
		// A part of a line that no line of its place begins with, by its
		// form or by what the section said before.
		"a hunk header that is none, and the end":                {second + "@@ -garbage", refused},
		"a hunk header out of order, and the end":                {second + "@@ -1 +1 @@", refused},
		"a hunk header too far ahead, and the end":               {second + "@@ -5 +6 ", refused},
		"a new start that no count makes fit, and the end":       {second + "@@ -5 +6,", refused},
		"a new start that begins otherwise, and the end":         {second + "@@ -5 +6", refused},
		"an old start of zero after a hunk, and the end":         {second + "@@ -0", refused},
		"a comma and no count, and the end":                      {second + "@@ -5, +", refused},
		"two ranges of no lines, and the end":                    {second + "@@ -5,0 +5,0 ", refused},
		"a number of ten digits, and the end":                    {second + "@@ -1234567890", refused},
		"a header with text right behind it, and the end":        {second + "@@ -5 +5 @@x", refused},
		"a second hunk of a new file, and the end":               {"diff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+a\n@@ -", refused},
		"a hunk header after the last line, and the end":         {first + "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n@@ -5", refused},
		"a mode that is none, and the end":                       {"diff --git a/n b/n\nold mode 10x", refused},
		"an index that is none, and the end":                     {"diff --git a/n b/n\nindex zz", refused},
		"a score that is none, and the end":                      {"diff --git a/o b/n\nsimilarity index 1000", refused},
		"the same line once more, and the end":                   {"diff --git a/n b/n\nindex 1111111..2222222 100644\nindex 11", refused},
		"a new file that is gone, and the end":                   {"diff --git a/n b/n\nnew file mode 100644\ndeleted file mode 1", refused},
		"the content after a rename from, and the end":           {"diff --git a/o b/n\nsimilarity index 100%\nrename from o\n--- a/o", refused},
		"a first line with an escape that is none, and the end":  {second + "diff --git \"a/q\\x", refused},
		"a first line with a quote in a plain path, and the end": {second + "diff --git a/q\"x b/", refused},
		"a first line with a quote and no side, and the end":     {second + "diff --git \"q", refused},
		"a first line with a quote and no path":                  {"diff --git \"\n", refused},
		"a first line with a quote that does not close":          {"diff --git \"a/q b/q\nindex 1111111..2222222 100644\n", refused},
		"a first line with an escape that is none":               {"diff --git \"a/q\\x\" \"b/q\\x\"\n", refused},
		"a first line with a quote in a plain path":              {"diff --git \"a/q\\\"x\" b/q\"x\n", refused},
		"a rename to nothing":                                    {"diff --git a/o b/n\nrename from o\nrename to \n", refused},
		"new and deleted at once":                                {"diff --git a/n b/n\nnew file mode 100644\ndeleted file mode 100644\n", refused},
		"new and renamed at once":                                {"diff --git a/o b/n\nnew file mode 100644\nrename from o\nrename to n\n", refused},
		"a hunk without the labels":                              {"diff --git a/n b/n\nindex 1111111..2222222 100644\n@@ -1 +1 @@\n-a\n+b\n", refused},
		"the first label without the second":                     {"diff --git a/n b/n\n--- a/n\n@@ -1 +1 @@\n-a\n+b\n", refused},
		"the second label first":                                 {"diff --git a/n b/n\n+++ b/n\n--- a/n\n@@ -1 +1 @@\n-a\n+b\n", refused},
		"the labels twice":                                       {first + "--- a/one\n+++ b/one\n@@ -1 +1 @@\n-a\n+b\n", refused},
		"a line after the hunks":                                 {second + "index 1111111..2222222 100644\n", refused},
		"a line after binary content":                            {"diff --git a/b b/b\nBinary files a/b and b/b differ\n@@ -1 +1 @@\n-a\n+b\n", refused},
		"binary content said otherwise":                          {"diff --git a/b b/b\nBinary files differ\n", refused},
		"a combined diff":                                        {"diff --cc one\nindex 1111111,2222222..3333333\n--- a/one\n+++ b/one\n@@@ -1,1 -1,1 +1,1 @@@\n--a\n +b\n", refused},
		"line ends of another system":                            {strings.ReplaceAll(second, "\n", "\r\n"), refused},
	} {
		t.Run(name, func(t *testing.T) {
			sections, tail, err := parseDiff([]byte(tc.diff))
			if tc.want.grammar {
				if !errors.Is(err, errGrammar) || sections != nil {
					t.Fatalf("parseDiff = %d sections, %v; want the refusal of the grammar", len(sections), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDiff: %v", err)
			}
			var truncated []int
			var joined []byte
			for i, s := range sections {
				if s.truncated {
					truncated = append(truncated, i)
				}
				joined = append(joined, s.raw...)
			}
			if len(sections) != tc.want.sections || tail != tc.want.tail || !slices.Equal(truncated, tc.want.truncated) {
				t.Errorf("parseDiff = %d sections, truncated %v, tail %q; want %d, %v, %q", len(sections), truncated, tail, tc.want.sections, tc.want.truncated, tc.want.tail)
			}
			// The sections are the diff, up to the part of a line that a cut
			// left.
			if !strings.HasPrefix(tc.diff, string(joined)) || strings.Contains(tc.diff[len(joined):], "\n") {
				t.Errorf("the sections hold %d bytes of %d and are not the whole lines of the diff", len(joined), len(tc.diff))
			}
		})
	}
}

// A hunk that the next section cuts short does not take the first line of
// that section with it.
func TestParseDiffGoesOnAfterACut(t *testing.T) {
	sections, _, err := parseDiff([]byte(first + "@@ -1,9 +1,9 @@\n a\n-b\n" + second + first + "@@ -1 +1 @@\n-a\n+b\n"))
	if err != nil || len(sections) != 3 {
		t.Fatalf("parseDiff = %d sections, %v; want 3", len(sections), err)
	}
	if !sections[0].truncated || sections[1].truncated || sections[2].truncated {
		t.Errorf("truncated: %v, %v, %v; want the first alone", sections[0].truncated, sections[1].truncated, sections[2].truncated)
	}
	if string(sections[1].raw) != second || sections[1].added != 1 || sections[1].removed != 1 {
		t.Errorf("the section after the cut is %q", sections[1].raw)
	}
	if sections[0].removed != 1 || sections[0].added != 0 {
		t.Errorf("the cut section counts %d added and %d removed, want what it shows: 0 and 1", sections[0].added, sections[0].removed)
	}
}

// What a section says of its file, apart from the lines.
func TestParseDiffMarksWhatItDoesNotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		diff         string
		binary, form bool
	}{
		"binary content":          {"diff --git a/b b/b\nindex 1111111..2222222 100644\nBinary files a/b and b/b differ\n", true, false},
		"an encoded binary patch": {"diff --git a/b b/b\nindex 1111111..2222222 100644\nGIT binary patch\nliteral 4\nLc${NkWMp7$\n\n", true, false},
		"a copy":                  {"diff --git a/o b/n\nsimilarity index 100%\ncopy from o\ncopy to n\n", false, true},
		"a first line alone":      {"diff --git a/n b/n\n", false, true},
		"a plain change":          {second, false, false},
	} {
		sections, _, err := parseDiff([]byte(tc.diff))
		if err != nil || len(sections) != 1 || sections[0].binary != tc.binary || sections[0].form != tc.form {
			t.Errorf("%s: %d sections, %v, binary %v, form %v; want binary %v, form %v", name, len(sections), err, sections[0].binary, sections[0].form, tc.binary, tc.form)
		}
	}
}

// A part of the header of a hunk at the end of a diff is a cut exactly where
// some whole header begins with it. Nothing here knows the rule: every
// header of a range of numbers is given to the reader as a whole line, and
// every beginning of a header of a smaller range as the end of the diff.
//
// The wider range holds each continuation that could decide: a start that
// goes on by one digit, the new start that an old one asks for, and a count
// of no lines, of some, and of two digits.
func TestAPartOfAHunkHeaderIsACutWhereAHeaderBeginsWithIt(t *testing.T) {
	header := func(oldStart int, oldCount string, newStart int, newCount string) string {
		return "@@ -" + strconv.Itoa(oldStart) + oldCount + " +" + strconv.Itoa(newStart) + newCount + " @@"
	}
	wide, narrow := []string{"", ",0", ",1", ",2", ",20"}, []string{"", ",0", ",2"}
	for name, before := range map[string]string{
		"no hunk yet":                     first,
		"after a hunk":                    second,
		"after a hunk that adds lines":    first + "@@ -3 +3,3 @@\n a\n+b\n+c\n",
		"after a hunk that removes lines": first + "@@ -2,3 +2 @@\n a\n-b\n-c\n",
		"a new file":                      "diff --git a/n b/n\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/n\n",
		"a deleted file":                  "diff --git a/n b/n\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/n\n+++ /dev/null\n",
	} {
		t.Run(name, func(t *testing.T) {
			begun := map[string]bool{}
			for oldStart := 0; oldStart < 60; oldStart++ {
				for _, oldCount := range wide {
					for newStart := 0; newStart < 66; newStart++ {
						for _, newCount := range wide {
							whole := header(oldStart, oldCount, newStart, newCount)
							if _, _, err := parseDiff([]byte(before + whole + "\n")); err != nil {
								continue
							}
							for end := 1; end <= len(whole); end++ {
								begun[whole[:end]] = true
							}
						}
					}
				}
			}
			tried, wrong := map[string]bool{}, 0
			for oldStart := 0; oldStart <= 12; oldStart++ {
				for _, oldCount := range narrow {
					for newStart := 0; newStart <= 16; newStart++ {
						for _, newCount := range narrow {
							whole := header(oldStart, oldCount, newStart, newCount)
							for end := 1; end <= len(whole); end++ {
								part := whole[:end]
								if tried[part] {
									continue
								}
								tried[part] = true
								sections, tail, err := parseDiff([]byte(before + part))
								cut := err == nil && tail == "" && len(sections) == 1 && sections[0].truncated
								if cut != begun[part] {
									if wrong++; wrong <= 10 {
										t.Errorf("%q is taken as a cut: %v (%v); a header begins with it: %v", part, cut, err, begun[part])
									}
								}
							}
						}
					}
				}
			}
			if len(tried) < 2000 || len(begun) == 0 {
				t.Fatalf("%d parts tried against %d beginnings of headers", len(tried), len(begun))
			}
			t.Logf("%d parts, %d of them beginnings of a header", len(tried), func() (n int) {
				for part := range tried {
					if begun[part] {
						n++
					}
				}
				return n
			}())
		})
	}
}
