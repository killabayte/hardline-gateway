package mcpserver

import (
	"context"
	stdjson "encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
	"github.com/killabayte/hardline-gateway/internal/review"
)

func textOfResult(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("the result has %d parts of content", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the content is %T", res.Content[0])
	}
	return text.Text
}

// The arguments of a call are one object of texts, with the members that
// the tool takes and no other.
func TestArguments(t *testing.T) {
	required, optional := []string{"review_id", "file_id"}, []string{"cursor"}
	for name, raw := range map[string]string{
		"the required ones":   `{"review_id": "r", "file_id": "f"}`,
		"all of them":         `{"cursor": "c", "file_id": "f", "review_id": "r"}`,
		"empty texts":         `{"review_id": "", "file_id": "", "cursor": ""}`,
		"a text with escapes": `{"review_id": "r\u0000\"\n", "file_id": "f"}`,
		"space around":        " \n{\"review_id\": \"r\", \"file_id\": \"f\"}\n ",
	} {
		args, ok := arguments([]byte(raw), required, optional)
		if !ok || len(args) < 2 {
			t.Errorf("%s: arguments = %v, %v", name, args, ok)
		}
		if _, given := args["cursor"]; given != strings.Contains(raw, "cursor") {
			t.Errorf("%s: a cursor is given: %v", name, given)
		}
	}
	for name, raw := range map[string]string{
		"nothing":                     ``,
		"null":                        `null`,
		"an empty object":             `{}`,
		"a list":                      `["r", "f"]`,
		"a text":                      `"r"`,
		"a required one missing":      `{"review_id": "r"}`,
		"only the optional one":       `{"cursor": "c"}`,
		"one more member":             `{"review_id": "r", "file_id": "f", "url": "https://elsewhere.example/"}`,
		"a member in another case":    `{"review_id": "r", "File_ID": "f"}`,
		"a cursor that is null":       `{"review_id": "r", "file_id": "f", "cursor": null}`,
		"a required one that is null": `{"review_id": null, "file_id": "f"}`,
		"a number":                    `{"review_id": "r", "file_id": 7}`,
		"a cursor that is a number":   `{"review_id": "r", "file_id": "f", "cursor": 2}`,
		"a list as a text":            `{"review_id": ["r"], "file_id": "f"}`,
		"an object as a text":         `{"review_id": {"id": "r"}, "file_id": "f"}`,
		"true":                        `{"review_id": "r", "file_id": true}`,
		"a member twice":              `{"review_id": "r", "file_id": "f", "file_id": "g"}`,
		"a cursor twice":              `{"review_id": "r", "file_id": "f", "cursor": "a", "cursor": "b"}`,
		"something after the object":  `{"review_id": "r", "file_id": "f"} {}`,
		"an object that does not end": `{"review_id": "r", "file_id": "f"`,
		"a text that is not UTF-8":    "{\"review_id\": \"r\xff\", \"file_id\": \"f\"}",
	} {
		if args, ok := arguments([]byte(raw), required, optional); ok || args != nil {
			t.Errorf("%s: arguments = %v, %v", name, args, ok)
		}
	}
}

// The result carries the value twice, as the same JSON, and its size is
// that of the result as the SDK writes it.
func TestResult(t *testing.T) {
	text := "a < b && c > d \"quoted\" \\ \x01 \u2028 я 😀\n"
	res, size, err := result(patchOut{FileID: "file", Text: &text, Gaps: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	structured, ok := res.StructuredContent.(stdjson.RawMessage)
	if !ok || textOfResult(t, res) != string(structured) || res.IsError {
		t.Fatalf("the result is %+v", res)
	}
	// Nothing of the text is rewritten: a client that reads the JSON has
	// every character as it was.
	var back patchOut
	if err := stdjson.Unmarshal(structured, &back); err != nil || *back.Text != text {
		t.Errorf("the text came back as %q, %v", *back.Text, err)
	}
	if strings.Contains(string(structured), `\u003c`) || !strings.Contains(string(structured), "a < b && c > d") {
		t.Errorf("the JSON of the result escapes what it need not: %s", structured)
	}
	written, err := stdjson.Marshal(res)
	if err != nil || size != len(written) {
		t.Errorf("the size is %d, and the result is written in %d bytes (%v)", size, len(written), err)
	}
	// As it is written, the result is longer than its two copies.
	if size <= 2*len(structured) {
		t.Errorf("the size %d does not count the escapes of two copies of %d bytes", size, len(structured))
	}
	// A value that cannot be written is a failure, and no result.
	bad := "\xff"
	if res, _, err := result(patchOut{Text: &bad}); err == nil || res != nil {
		t.Errorf("a text that is not UTF-8: result = %+v, %v", res, err)
	}
}

// What a tool says of a failure is written in this program, whatever the
// failure says of itself.
func TestTextOfAFailure(t *testing.T) {
	hostile := errors.New("REMOTE-TEXT https://elsewhere.example/")
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"words of this package":          {said(textNoFile), textNoFile},
		"words of this package, wrapped": {fmt.Errorf("REMOTE-TEXT: %w", said(textNoFile)), textNoFile},
		"a refusal":                      {&forge.Refusal{Reason: forge.NotOpen}, "the change is not open"},
		"a refusal with a cause that says of itself that it is fixed": {&forge.Refusal{Reason: forge.Unavailable, Cause: fixed("the fixed text of an adapter")}, "the forge could not be read: the fixed text of an adapter"},
		"a refusal with any other cause":                              {&forge.Refusal{Reason: forge.Unavailable, Cause: hostile}, "the forge could not be read"},
		"a refusal with a fixed cause inside another":                 {&forge.Refusal{Reason: forge.Unavailable, Cause: fmt.Errorf("REMOTE-TEXT: %w", fixed("the fixed text"))}, "the forge could not be read: the fixed text"},
		"a refusal of a call that was cancelled":                      {&forge.Refusal{Reason: forge.Unavailable, Cause: context.Canceled}, "the forge could not be read: the call was cancelled"},
		"a refusal of a call that ran out of time":                    {&forge.Refusal{Reason: forge.Unavailable, Cause: context.DeadlineExceeded}, "the forge could not be read: the time of the call ran out"},
		"a refusal, wrapped":                                          {fmt.Errorf("REMOTE-TEXT: %w", &forge.Refusal{Reason: forge.Moved}), "the change moved while it was captured"},
		"as many reviews as may be":                                   {review.ErrFull, textFull},
		"as much content as may be":                                   {review.ErrContent, textContent},
		"too many files":                                              {review.ErrManyFiles, textManyFiles},
		"a discussion that is too long":                               {review.ErrLongTalk, textLongTalk},
		"a part that fits no answer":                                  {review.ErrWide, textWide},
		"no handle":                                                   {review.ErrHandle, textInternal},
		"a journal in use":                                            {&journal.Problem{Name: "REMOTE", Kind: journal.ErrBusy, Detail: "REMOTE"}, textJournalBusy},
		"a journal without room":                                      {&journal.Problem{Name: "REMOTE", Kind: journal.ErrFull, Detail: "REMOTE"}, textJournalFull},
		"a damaged journal":                                           {&journal.Problem{Name: "REMOTE", Kind: journal.ErrDamaged, Detail: "REMOTE"}, textJournal},
		"a journal that cannot be used":                               {&journal.Problem{Name: "REMOTE", Kind: journal.ErrUnusable, Detail: "REMOTE"}, textJournal},
		"an open step":                                                {&review.UnresolvedError{Submission: "submission_x", Step: 3}, textUnresolved + "submission_x, step 3"},
		"any other failure":                                           {hostile, textInternal},
		"a fixed text that is no refusal":                             {fixed("the fixed text"), textInternal},
		"the cancelling of a context":                                 {context.Canceled, textInternal},
	} {
		if got := textOf(tc.err); got != tc.want || strings.Contains(got, "REMOTE") || strings.Contains(got, "elsewhere") {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

type fixed string

func (f fixed) Error() string { return string(f) }
func (fixed) FixedText()      {}

// A call is settled once, and as handed over only when its result is whole,
// within the limit, and wanted still.
func TestServeSettlesLast(t *testing.T) {
	type outcome struct {
		settled []bool
		res     *mcp.CallToolResult
	}
	run := func(ctx context.Context, value any, fail error) outcome {
		var o outcome
		o.res = serve(ctx, []byte(`{"review_id": "r"}`), []string{"review_id"}, nil, func(context.Context, map[string]string) (answer, error) {
			if fail != nil {
				return answer{}, fail
			}
			return answer{value: value, settle: func(handed bool) { o.settled = append(o.settled, handed) }}, nil
		})
		return o
	}
	text := func(n int) *string {
		s := strings.Repeat("x", n)
		return &s
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	bad := "\xff"

	good := run(context.Background(), patchOut{FileID: "f", Text: text(10)}, nil)
	if good.res.IsError || len(good.settled) != 1 || !good.settled[0] || good.res.StructuredContent == nil {
		t.Errorf("a good call: %+v, settled %v", good.res, good.settled)
	}
	for name, tc := range map[string]struct {
		o    outcome
		want string
	}{
		"a result over the limit":               {run(context.Background(), patchOut{Text: text(ownLimit / 2)}, nil), textResultWide},
		"a result that cannot be written":       {run(context.Background(), patchOut{Text: &bad}, nil), textInternal},
		"a caller that gave up":                 {run(cancelled, patchOut{FileID: "f", Text: text(10)}, nil), textCancelled},
		"a caller that gave up, over the limit": {run(cancelled, patchOut{Text: text(ownLimit)}, nil), textResultWide},
	} {
		if !tc.o.res.IsError || textOfResult(t, tc.o.res) != tc.want || tc.o.res.StructuredContent != nil || len(tc.o.settled) != 1 || tc.o.settled[0] {
			t.Errorf("%s: %+v, settled %v", name, tc.o.res, tc.o.settled)
		}
	}
	// A call that failed before it made an answer has nothing to settle.
	if o := run(context.Background(), nil, said(textNoReview)); !o.res.IsError || textOfResult(t, o.res) != textNoReview || o.settled != nil {
		t.Errorf("a call that failed: %+v, settled %v", o.res, o.settled)
	}
	// And one whose arguments are none does not run.
	ran := false
	res := serve(context.Background(), []byte(`{"review_id": 7, "note": "REMOTE-TEXT"}`), []string{"review_id"}, nil, func(context.Context, map[string]string) (answer, error) {
		ran = true
		return answer{}, nil
	})
	if ran || !res.IsError || textOfResult(t, res) != textArguments {
		t.Errorf("arguments that are none: %+v, ran %v", res, ran)
	}
	// A result of exactly the limit is handed over.
	low, high := 0, ownLimit
	for high-low > 1 {
		middle := (low + high) / 2
		if _, size, _ := result(patchOut{Text: text(middle)}); size <= ownLimit {
			low = middle
		} else {
			high = middle
		}
	}
	if _, size, _ := result(patchOut{Text: text(low)}); size != ownLimit {
		t.Fatalf("no text gives a result of exactly the limit: %d", size)
	}
	if o := run(context.Background(), patchOut{Text: text(low)}, nil); o.res.IsError || !o.settled[0] {
		t.Errorf("a result of exactly the limit: %+v", o.res)
	}
	if o := run(context.Background(), patchOut{Text: text(low + 1)}, nil); !o.res.IsError || o.settled[0] {
		t.Errorf("a result of one byte more than the limit: %+v", o.res)
	}
}

// The room for a page is what the limit leaves beside the widest of all
// that an answer carries with it. A page that has room fits its answer
// whatever the coverage says by then.
func TestTheRoomOfAPage(t *testing.T) {
	longest := func(of string) string {
		low, high := 0, ownLimit
		for high-low > 1 {
			if middle := (low + high) / 2; patchFits(strings.Repeat(of, middle)) {
				low = middle
			} else {
				high = middle
			}
		}
		return strings.Repeat(of, low)
	}
	for name, of := range map[string]string{
		"letters": "x", "quotes": `"`, "backslashes": `\`, "angle brackets": "<", "ampersands": "&", "line feeds": "\n", "tabs": "\t",
		"control signs": "\x01", "escapes of a terminal": "\x1b", "line separators": "\u2028", "letters of two bytes": "я", "signs of four bytes": "😀",
	} {
		text := longest(of)
		if len(text) == 0 {
			t.Errorf("%s: no room for one", name)
			continue
		}
		_, size, err := result(patchOut{FileID: widestHandle, Gaps: everyFileGap, Pages: math.MaxInt32, Page: math.MaxInt32, Text: &text, Within: true, Next: widestHandle, Coverage: widestCoverage})
		if err != nil || size > ownLimit || size < ownLimit-13*len(of) {
			t.Errorf("%s: the longest text that fits makes a result of %d bytes (%v)", name, size, err)
		}
		t.Logf("%-22s %6d bytes of text in a result of %d", name, len(text), size)
	}
	// A page of plain text of the full length has room, so the limit of a
	// page is what cuts it, and not the room.
	if !patchFits(strings.Repeat("x", patchPage)) || !patchFits(strings.Repeat("line of code();\n", patchPage/16)) {
		t.Error("a full page of plain text has no room")
	}
	// The widest answer without a page has room to spare.
	if !patchFits("") || !threadsFit(nil) {
		t.Error("an answer without a page has no room")
	}
	_, empty, _ := result(patchOut{FileID: widestHandle, Gaps: everyFileGap, Pages: math.MaxInt32, Page: math.MaxInt32, Within: true, Next: widestHandle, Coverage: widestCoverage})
	t.Logf("the widest answer without a text is %d bytes of %d", empty, ownLimit)
	if empty > ownLimit/2 {
		t.Errorf("an answer without a text takes %d bytes of %d", empty, ownLimit)
	}
}
