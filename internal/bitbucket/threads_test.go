package bitbucket_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// said is one comment as the forge writes it, with its text and whatever
// else a test adds: members that begin with a comma.
func said(id int, more string) string {
	return `{"type": "pullrequest_comment", "id": ` + strconv.Itoa(id) + `, "content": {"raw": "text of ` + strconv.Itoa(id) + `", "markup": "markdown", "html": "<p>` + remote + `</p>"},
		"links": {"self": {"href": "https://elsewhere.example/` + remote + `"}}` + more + `}`
}

func answers(id int) string { return `, "parent": {"id": ` + strconv.Itoa(id) + `}` }

// shape writes the threads of a discussion in one line: each thread as the
// comment that begins it, how it is settled, and the comments that follow.
func shape(set forge.ThreadSet) string {
	var threads []string
	for _, thread := range set.Threads {
		var ids []string
		for _, comment := range thread.Comments {
			ids = append(ids, comment.ID)
		}
		mark := map[forge.Resolution]string{forge.ThreadResolved: "resolved", forge.ThreadUnresolved: "open", forge.ThreadUnknown: "unknown"}[thread.Resolution]
		if thread.Detached {
			mark += ", detached"
		}
		threads = append(threads, ids[0]+" ("+mark+") "+strings.Join(ids[1:], " "))
	}
	return strings.Join(threads, "; ")
}

// The comments of one page become threads: by what each comment answers,
// and not by where it stands.
func TestThreads(t *testing.T) {
	hundred := func(first int) []string {
		var comments []string
		for i := range 100 {
			comments = append(comments, said(first+i, ""))
		}
		return comments
	}
	var all []string
	for i := range 100 {
		all = append(all, strconv.Itoa(i+1)+" (open) ")
	}
	more, detached := forge.MoreComments, forge.DetachedReply
	for name, tc := range map[string]struct {
		body string
		want string
		gaps []forge.DiscussionGap
	}{
		"no comment": {commentsJSON(), "", nil},
		"no comment, and nothing said of the page": {`{"values": []}`, "", nil},
		"comments that answer none":                {commentsJSON(said(1, ""), said(2, "")), "1 (open) ; 2 (open) ", nil},
		"answers after their comment":              {commentsJSON(said(1, ""), said(2, answers(1)), said(3, answers(1))), "1 (open) 2 3", nil},
		"an answer to an answer":                   {commentsJSON(said(1, ""), said(2, answers(1)), said(3, answers(2)), said(4, answers(3))), "1 (open) 2 3 4", nil},
		"an answer before its comment":             {commentsJSON(said(2, answers(1)), said(1, "")), "1 (open) 2", nil},
		"threads in the order of their beginnings": {commentsJSON(said(5, answers(9)), said(3, ""), said(4, answers(3)), said(9, ""), said(6, answers(5)), said(7, answers(3))), "3 (open) 4 7; 9 (open) 5 6", nil},
		"a thread that is settled":                 {commentsJSON(said(1, `, "resolution": {"type": "comment_resolution", "user": {"uuid": "`+actor+`"}, "created_on": "2026-01-01T00:00:00+00:00"}`), said(2, answers(1)), said(3, "")), "1 (resolved) 2; 3 (open) ", nil},
		"a resolution that is null":                {commentsJSON(said(1, `, "resolution": null`)), "1 (open) ", nil},
		"only the beginning settles a thread":      {commentsJSON(said(1, ""), said(2, answers(1)+`, "resolution": {}`)), "1 (open) 2", nil},
		"members that are null":                    {`{"pagelen": null, "page": null, "size": null, "next": null, "previous": null, "values": [` + said(1, `, "parent": null, "inline": null, "user": null, "deleted": null, "pending": null, "created_on": null, "updated_on": null, "pullrequest": null`) + `]}`, "1 (open) ", nil},
		"a page of another size":                   {`{"pagelen": 50, "page": 1, "size": 2, "values": [` + said(1, "") + `,` + said(2, "") + `]}`, "1 (open) ; 2 (open) ", nil},
		"a page as long as its comments":           {`{"pagelen": 2, "values": [` + said(1, "") + `,` + said(2, "") + `]}`, "1 (open) ; 2 (open) ", nil},
		"a hundred comments and no more":           {commentsJSON(hundred(1)...), strings.Join(all, "; "), nil},
		"the pull request named":                   {commentsJSON(said(1, `, "pullrequest": {"type": "pullrequest", "id": 7, "title": "`+remote+`"}`), said(2, `, "pullrequest": {"type": "pullrequest"}`)), "1 (open) ; 2 (open) ", nil},

		// More than was read.
		"a next page":                     {`{"pagelen": 100, "values": [` + said(1, "") + `], "next": "https://elsewhere.example/` + remote + `"}`, "1 (open) ", []forge.DiscussionGap{more}},
		"a next page that is no link":     {`{"values": [` + said(1, "") + `], "next": ""}`, "1 (open) ", []forge.DiscussionGap{more}},
		"more comments than the page has": {`{"pagelen": 100, "page": 1, "size": 3, "values": [` + said(1, "") + `,` + said(2, answers(1)) + `]}`, "1 (open) 2", []forge.DiscussionGap{more}},
		"an empty page of a longer list":  {`{"pagelen": 100, "size": 250, "values": [], "next": "x"}`, "", []forge.DiscussionGap{more}},
		"a hundred comments of more":      {`{"pagelen": 100, "page": 1, "size": 101, "values": [` + strings.Join(hundred(1), ",") + `]}`, strings.Join(all, "; "), []forge.DiscussionGap{more}},

		// An answer to a comment that is not there.
		"an answer without its comment":                    {commentsJSON(said(2, answers(1))), "2 (unknown, detached) ", []forge.DiscussionGap{detached}},
		"an answer without its comment, and answers to it": {commentsJSON(said(1, ""), said(5, answers(4)), said(6, answers(5)), said(2, answers(1)), said(7, answers(6))), "1 (open) 2; 5 (unknown, detached) 6 7", []forge.DiscussionGap{detached}},
		"a settled answer without its comment":             {commentsJSON(said(2, answers(1)+`, "resolution": {}`)), "2 (unknown, detached) ", []forge.DiscussionGap{detached}},
		"two answers to one comment that is not there":     {commentsJSON(said(2, answers(1)), said(3, answers(1))), "2 (unknown, detached) ; 3 (unknown, detached) ", []forge.DiscussionGap{detached}},
		"both gaps": {`{"values": [` + said(2, answers(1)) + `], "next": "x"}`, "2 (unknown, detached) ", []forge.DiscussionGap{more, detached}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.comments("7"), ok(tc.body))
			set, err := s.client.Threads(context.Background(), s.change())
			if err != nil {
				t.Fatalf("Threads = %v", err)
			}
			if got := shape(set); got != tc.want || !slices.Equal(set.Gaps, tc.gaps) || set.Complete() != (tc.gaps == nil) {
				t.Errorf("Threads = %q with the gaps %v, want %q with %v", got, set.Gaps, tc.want, tc.gaps)
			}
			// One request, whatever the answer says of a next page.
			if got := s.targets(); !slices.Equal(got, []string{s.comments("7")}) {
				t.Errorf("the requests were %v", got)
			}
			onlyOrigin(t, s.fixture, 1)
		})
	}
}

// What is kept of a comment, member by member.
func TestThreadsKeepWhatACommentSays(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	long := strings.Repeat("p", 4096)
	stamp := strings.Repeat("9", 64)
	s := newScene(t, "complete")
	s.set(s.comments("7"), ok(commentsJSON(
		`{"type": "pullrequest_comment", "id": 11, "content": {"raw": "first\n\u202eline \u0007 <b>&amp;</b>"}, "user": {"type": "user", "uuid": "`+strings.ToUpper(actor)+`", "display_name": "A \"Name\""},
			"created_on": "2026-12-01T10:00:00.123456+00:00", "updated_on": "2026-12-02T10:00:00+00:00", "deleted": false, "pending": true,
			"inline": {"path": "dir/file.go", "from": null, "to": 12, "start_from": null, "start_to": 10}}`,
		`{"type": "pullrequest_comment", "id": 12, "parent": {"id": 11, "content": {"raw": "`+remote+`"}}, "content": {"raw": ""}, "user": {"display_name": "no identity"},
			"inline": {"from": 3, "start_from": 0, "to": -4, "path": "`+long+`"}}`,
		`{"type": "pullrequest_comment", "id": 13, "deleted": true, "content": {"raw": "what was deleted"}, "user": {"uuid": "`+other+`"}, "created_on": "`+stamp+`", "inline": {}}`,
		`{"type": "pullrequest_comment", "id": 14, "deleted": true}`,
		`{"type": "pullrequest_comment", "id": 9007199254740993, "content": {"raw": "a large number"}, "user": {}}`,
	)))
	set, err := s.client.Threads(context.Background(), s.change())
	if err != nil {
		t.Fatal(err)
	}
	want := forge.ThreadSet{Threads: []forge.Thread{
		{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{
			{ID: "11", Author: forge.Account{ID: actor, Name: `A "Name"`}, Body: "first\n\u202eline \a <b>&amp;</b>", Created: "2026-12-01T10:00:00.123456+00:00", Updated: "2026-12-02T10:00:00+00:00", Pending: true,
				Inline: &forge.Inline{Path: "dir/file.go", To: n(12), StartTo: n(10)}},
			{ID: "12", Parent: "11", Author: forge.Account{Name: "no identity"}, Inline: &forge.Inline{Path: long, From: n(3), StartFrom: n(0), To: n(-4)}},
		}},
		{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "13", Author: forge.Account{ID: other}, Created: stamp, Deleted: true, Inline: &forge.Inline{}}}},
		{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "14", Deleted: true}}},
		{Resolution: forge.ThreadUnresolved, Comments: []forge.Comment{{ID: "9007199254740993", Body: "a large number"}}},
	}}
	if !reflect.DeepEqual(set, want) {
		t.Errorf("Threads =\n%s\nwant\n%s", describe(set), describe(want))
	}
}

func describe(set forge.ThreadSet) string {
	var out strings.Builder
	for _, thread := range set.Threads {
		fmt.Fprintf(&out, "thread %s detached=%v\n", thread.Resolution, thread.Detached)
		for _, c := range thread.Comments {
			fmt.Fprintf(&out, "  %+v", c)
			if c.Inline != nil {
				fmt.Fprintf(&out, " inline %q", c.Inline.Path)
				for _, line := range []*int64{c.Inline.From, c.Inline.To, c.Inline.StartFrom, c.Inline.StartTo} {
					if line == nil {
						out.WriteString(" -")
					} else {
						fmt.Fprintf(&out, " %d", *line)
					}
				}
			}
			out.WriteString("\n")
		}
	}
	fmt.Fprintf(&out, "gaps %v", set.Gaps)
	return out.String()
}

// An answer that is not a first page of comments of this pull request is
// refused whole. Nothing of it is kept, also where it says that there is
// more.
func TestThreadsRefuseAnAnswerThatIsNone(t *testing.T) {
	var many []string
	for i := range 101 {
		many = append(many, said(i+1, ""))
	}
	page := func(members string, comments ...string) string {
		return `{` + members + `"values": [` + strings.Join(comments, ",") + `]}`
	}
	bare := func(members string) string { return `{"type": "pullrequest_comment", ` + members + `}` }
	for name, body := range map[string]string{
		// The page.
		"no values":                                     `{"pagelen": 100, "page": 1, "size": 0}`,
		"values that are null":                          `{"values": null}`,
		"values that are no list":                       `{"values": {}}`,
		"a list and no object":                          `[` + said(1, "") + `]`,
		"more comments than a page holds":               page("", many...),
		"a page before it":                              page(`"previous": "x", `, said(1, "")),
		"a page before it, and one after":               page(`"previous": "x", "next": "y", `, said(1, "")),
		"the second page":                               page(`"page": 2, `, said(1, "")),
		"the page zero":                                 page(`"page": 0, `, said(1, "")),
		"a page of no length":                           page(`"pagelen": 0, `),
		"a page longer than a page is":                  page(`"pagelen": 101, `, said(1, "")),
		"a page shorter than its comments":              page(`"pagelen": 1, `, said(1, ""), said(2, "")),
		"a list shorter than its page":                  page(`"size": 1, `, said(1, ""), said(2, "")),
		"a list shorter than its page, with a next one": page(`"size": 1, "next": "x", `, said(1, ""), said(2, "")),
		"a list of a negative length":                   page(`"size": -1, `),
		"a page number that is text":                    page(`"page": "1", `, said(1, "")),
		"a size that is no whole number":                page(`"size": 1.5, `, said(1, "")),
		"a next page that is a number":                  page(`"next": 2, `, said(1, "")),
		"a previous page that is false":                 page(`"previous": false, `, said(1, "")),
		"a member twice":                                page(`"size": 1, "size": 1, `, said(1, "")),
		// A comment.
		"a comment that is null":                         page("", "null"),
		"a comment that is text":                         page("", `"comment"`),
		"a comment of no type":                           page("", `{"id": 1, "content": {"raw": "x"}}`),
		"another type":                                   page("", `{"type": "issue_comment", "id": 1, "content": {"raw": "x"}}`),
		"no identifier":                                  page("", bare(`"content": {"raw": "x"}`)),
		"the identifier zero":                            page("", bare(`"id": 0, "content": {"raw": "x"}`)),
		"a negative identifier":                          page("", bare(`"id": -1, "content": {"raw": "x"}`)),
		"an identifier that is text":                     page("", bare(`"id": "1", "content": {"raw": "x"}`)),
		"an identifier with a fraction":                  page("", bare(`"id": 1.5, "content": {"raw": "x"}`)),
		"an identifier beyond 64 bits":                   page("", bare(`"id": 9223372036854775808, "content": {"raw": "x"}`)),
		"one identifier twice":                           page("", said(1, ""), said(2, ""), said(1, "")),
		"one identifier twice, once as an answer":        page("", said(1, ""), said(1, answers(2)), said(2, "")),
		"a parent without an identifier":                 page("", said(1, ""), said(2, `, "parent": {}`)),
		"a parent with the identifier zero":              page("", said(1, ""), said(2, `, "parent": {"id": 0}`)),
		"a parent that is a number":                      page("", said(1, ""), said(2, `, "parent": 1`)),
		"a parent with an identifier that is text":       page("", said(1, ""), said(2, `, "parent": {"id": "1"}`)),
		"a comment that answers itself":                  page("", said(1, answers(1))),
		"two comments that answer each other":            page("", said(1, answers(2)), said(2, answers(1))),
		"three comments in a circle":                     page("", said(1, answers(3)), said(2, answers(1)), said(3, answers(2)), said(4, "")),
		"a circle with an answer to it":                  page("", said(4, answers(3)), said(1, answers(2)), said(2, answers(1)), said(3, answers(1))),
		"a comment of another pull request":              page("", said(1, `, "pullrequest": {"id": 8}`)),
		"a pull request that is a number":                page("", said(1, `, "pullrequest": 7`)),
		"a pull request with an identifier that is text": page("", said(1, `, "pullrequest": {"id": "7"}`)),
		"no content":                                     page("", bare(`"id": 1`)),
		"content that is null":                           page("", bare(`"id": 1, "content": null`)),
		"content without the text":                       page("", bare(`"id": 1, "content": {"html": "<p>x</p>"}`)),
		"a text that is null":                            page("", bare(`"id": 1, "content": {"raw": null}`)),
		"a text that is a number":                        page("", bare(`"id": 1, "content": {"raw": 1}`)),
		"content that is text":                           page("", bare(`"id": 1, "content": "x"`)),
		"content of a deleted comment that is text":      page("", bare(`"id": 1, "deleted": true, "content": "x"`)),
		"a deletion that is text":                        page("", said(1, `, "deleted": "true"`)),
		"a deletion that is a number":                    page("", said(1, `, "deleted": 1`)),
		"a pending mark that is text":                    page("", said(1, `, "pending": "no"`)),
		"a user that is text":                            page("", said(1, `, "user": "someone"`)),
		"an identity that is none":                       page("", said(1, `, "user": {"uuid": "someone"}`)),
		"an identity without braces":                     page("", said(1, `, "user": {"uuid": "11111111-2222-3333-4444-555555555555"}`)),
		"an identity that is a number":                   page("", said(1, `, "user": {"uuid": 1}`)),
		"a name that is a number":                        page("", said(1, `, "user": {"display_name": 1}`)),
		"a time that is a number":                        page("", said(1, `, "created_on": 1767225600`)),
		"a time longer than a time is":                   page("", said(1, `, "updated_on": "`+strings.Repeat("9", 65)+`"`)),
		"a resolution that is true":                      page("", said(1, `, "resolution": true`)),
		"a resolution that is text":                      page("", said(1, `, "resolution": "resolved"`)),
		"a place that is text":                           page("", said(1, `, "inline": "file.go"`)),
		"a path that is a number":                        page("", said(1, `, "inline": {"path": 1}`)),
		"a path longer than a path is":                   page("", said(1, `, "inline": {"path": "`+strings.Repeat("p", 4097)+`"}`)),
		"a line that is text":                            page("", said(1, `, "inline": {"path": "a", "to": "12"}`)),
		"a line with a fraction":                         page("", said(1, `, "inline": {"path": "a", "from": 1.5}`)),
		"a line beyond 64 bits":                          page("", said(1, `, "inline": {"path": "a", "start_to": 9223372036854775808}`)),
		"a good comment after one that is none":          page("", said(1, ""), `{}`),
		"text that is not UTF-8":                         page("", bare(`"id": 1, "content": {"raw": "`+"\xff"+`"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.comments("7"), ok(body))
			set, err := s.client.Threads(context.Background(), s.change())
			if got := why(t, err); got != forge.Malformed || cause(err) != 0 {
				t.Errorf("Threads: reason %d, cause %d (%v); want an answer that is malformed", got, cause(err), err)
			}
			if set.Threads != nil || set.Gaps != nil {
				t.Errorf("a refused discussion gave %+v", set)
			}
			onlyOrigin(t, s.fixture, 1)
			// And a capture with such a discussion gives nothing, with the
			// patches read whole.
			captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
			if why(t, err) != forge.Malformed || captured.Pin != (forge.Pin{}) || captured.Comparison.Files != nil {
				t.Errorf("Capture = %+v, %v", captured.Pin, err)
			}
		})
	}
}

// A discussion that cannot be read ends the capture, with the reason of
// the request.
func TestThreadsThatCannotBeRead(t *testing.T) {
	fill := func(size int) string {
		page := commentsJSON(said(1, ""))
		return page + strings.Repeat(" ", size-len(page))
	}
	for name, tc := range map[string]struct {
		answer reply
		want   forge.Reason
		cause  bitbucket.Kind
	}{
		"not found":              {status(404), forge.Unavailable, bitbucket.NotFound},
		"denied":                 {status(403), forge.Unavailable, bitbucket.Forbidden},
		"the token refused":      {status(401), forge.Unavailable, bitbucket.Unauthorized},
		"too many requests":      {status(429), forge.Unavailable, bitbucket.RateLimited},
		"a failure":              {status(500), forge.Unavailable, bitbucket.Status},
		"a redirect":             {reply{status: 302, media: "application/json", header: map[string]string{"Location": "https://elsewhere.example/" + remote}}, forge.Unavailable, bitbucket.Redirected},
		"plain text":             {plain(commentsJSON()), forge.Malformed, 0},
		"no JSON":                {ok("<html>" + remote + "</html>"), forge.Malformed, 0},
		"an empty answer":        {ok(""), forge.Malformed, 0},
		"more than one megabyte": {ok(fill(bitbucket.BodyLimit + 1)), forge.TooLarge, bitbucket.TooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.comments("7"), tc.answer)
			set, err := s.client.Threads(context.Background(), s.change())
			if got := why(t, err); got != tc.want || cause(err) != tc.cause || set.Threads != nil || set.Gaps != nil {
				t.Errorf("Threads = %+v: reason %d, cause %d (%v); want the reason %d and the cause %d", set, got, cause(err), err, tc.want, tc.cause)
			}
			onlyOrigin(t, s.fixture, 1)
			// The capture ends there: the change is not inspected again.
			captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
			if got := why(t, err); got != tc.want || cause(err) != tc.cause || captured.Pin != (forge.Pin{}) || captured.Comparison.Files != nil {
				t.Errorf("Capture = %+v: reason %d, cause %d (%v)", captured.Pin, got, cause(err), err)
			}
			if got, want := s.targets()[1:], s.capture()[:7]; !slices.Equal(got, want) {
				t.Errorf("the requests of the capture were\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	// One megabyte itself is read.
	t.Run("one megabyte", func(t *testing.T) {
		s := newScene(t, "complete")
		s.set(s.comments("7"), ok(fill(bitbucket.BodyLimit)))
		set, err := s.client.Threads(context.Background(), s.change())
		if err != nil || shape(set) != "1 (open) " {
			t.Errorf("Threads = %q, %v", shape(set), err)
		}
	})
}

// The discussion is read for the repository of the client and for a change
// that has a number. For anything else nothing is sent.
func TestThreadsAskOnlyForTheirOwn(t *testing.T) {
	s := newScene(t, "complete")
	for name, change := range map[string]forge.ChangeRef{
		"another repository":   {Repo: forge.Repo{Name: "workspace/another-repo", ID: repoID}, Change: "7"},
		"another identity":     {Repo: forge.Repo{Name: name, ID: other}, Change: "7"},
		"no repository at all": {Change: "7"},
	} {
		set, err := s.client.Threads(context.Background(), change)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination || set.Threads != nil {
			t.Errorf("%s: Threads = %+v, %v", name, set, err)
		}
	}
	for _, id := range []string{"", "0", "07", "-7", "+7", " 7", "7 ", "7/comments", "7?pagelen=100", "seven", "12345678901", "7\n", "../7", "%37", "７"} {
		set, err := s.client.Threads(context.Background(), forge.ChangeRef{Repo: bound, Change: id})
		if why(t, err) != forge.InvalidChange || set.Threads != nil {
			t.Errorf("%q: Threads = %+v, %v", id, set, err)
		}
		if bitbucket.ValidChange(id) {
			t.Errorf("%q counts as the identifier of a change", id)
		}
	}
	// A client of no repository reads no discussion.
	unscoped := bitbucket.New(token(t), "test", s.fixture.Network)
	if set, err := unscoped.Threads(context.Background(), s.change()); why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination || set.Threads != nil {
		t.Errorf("a client of no repository: Threads = %+v, %v", set, err)
	}
	onlyOrigin(t, s.fixture, 0)
	for _, id := range []string{"1", "7", "9999999999"} {
		if !bitbucket.ValidChange(id) {
			t.Errorf("%q does not count as the identifier of a change", id)
		}
	}
}

// The request for the discussion, as it arrives.
func TestThreadsSendOneRequest(t *testing.T) {
	s := newScene(t, "complete")
	// Whatever the answer names as its next page, nothing more is asked
	// for: neither there nor at the origin.
	s.set(s.comments("7"), ok(`{"pagelen": 100, "page": 1, "size": 500, "values": [`+said(1, "")+`],
		"next": "https://api.bitbucket.org`+byIdentity+`pullrequests/7/comments?pagelen=100&page=2"}`))
	s.set(byIdentity+"pullrequests/7/comments?pagelen=100&page=2", ok(commentsJSON(said(2, ""))))
	set, err := s.client.Threads(context.Background(), s.change())
	if err != nil || shape(set) != "1 (open) " || !slices.Equal(set.Gaps, []forge.DiscussionGap{forge.MoreComments}) {
		t.Fatalf("Threads = %q with %v, %v", shape(set), set.Gaps, err)
	}
	requests := s.fixture.Requests()
	if len(requests) != 1 {
		t.Fatalf("%d requests arrived, want one", len(requests))
	}
	r := requests[0]
	if r.Method != "GET" || r.URI != byIdentity+"pullrequests/7/comments?pagelen=100" || r.Header.Get("Accept") != "application/json" || r.Authorization != "Bearer "+marker {
		t.Errorf("the request was %s %s with Accept %q", r.Method, r.URI, r.Header.Get("Accept"))
	}
	onlyOrigin(t, s.fixture, 1)
}

// What a pull request says of itself is read with its pin, and none of it
// is needed.
func TestInspectReadsWhatTheChangeSays(t *testing.T) {
	pull := func(members string) string {
		s := `{"type": "pullrequest", "id": 7, "state": "OPEN", "participants": [], ` + members
		return s + `"source": ` + side(repoID, sourceBranch, "a826c0c0b4a8") + `, "destination": ` + side(repoID, targetBranch, "8c9322eacdd7") + `}`
	}
	for name, tc := range map[string]struct {
		members string
		want    forge.Meta
	}{
		"nothing said":                       {``, forge.Meta{}},
		"everything null":                    {`"title": null, "description": null, "summary": null, "author": null, `, forge.Meta{}},
		"a title":                            {`"title": "A \"title\"\n<b>", `, forge.Meta{Title: "A \"title\"\n<b>"}},
		"a description":                      {`"description": "as it was typed", `, forge.Meta{Description: "as it was typed"}},
		"a summary":                          {`"summary": {"raw": "the raw text", "markup": "markdown", "html": "<p>rendered</p>"}, `, forge.Meta{Description: "the raw text"}},
		"a summary and a description":        {`"description": "the description", "summary": {"raw": "the raw text"}, `, forge.Meta{Description: "the raw text"}},
		"an empty summary and a description": {`"description": "the description", "summary": {"raw": ""}, `, forge.Meta{}},
		"a summary without its text":         {`"description": "the description", "summary": {"html": "<p>rendered</p>"}, `, forge.Meta{Description: "the description"}},
		"a summary whose text is null":       {`"description": "the description", "summary": {"raw": null}, `, forge.Meta{Description: "the description"}},
		"an author":                          {`"author": {"type": "user", "uuid": "` + strings.ToUpper(actor) + `", "display_name": "Someone"}, `, forge.Meta{Author: forge.Account{ID: actor, Name: "Someone"}}},
		"an author without an identity":      {`"author": {"display_name": "Someone"}, `, forge.Meta{Author: forge.Account{Name: "Someone"}}},
		"an author without a name":           {`"author": {"uuid": "` + other + `"}, `, forge.Meta{Author: forge.Account{ID: other}}},
		"an author of nothing":               {`"author": {}, `, forge.Meta{}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.pull("7"), ok(pull(tc.members)))
			state, err := s.client.Inspect(context.Background(), s.change(), actor)
			if err != nil || state.Meta != tc.want || state.Pin != s.pin() {
				t.Errorf("Inspect = %+v, %v; want %+v", state, err, tc.want)
			}
		})
	}
	for name, members := range map[string]string{
		"a title that is a number":                    `"title": 1, `,
		"a description that is a list":                `"description": [], `,
		"a summary that is text":                      `"summary": "text", `,
		"a summary whose text is a number":            `"summary": {"raw": 1}, `,
		"an author that is text":                      `"author": "someone", `,
		"an author with an identity that is none":     `"author": {"uuid": "someone"}, `,
		"an author with an identity that is a number": `"author": {"uuid": 1}, `,
		"an author with a name that is a number":      `"author": {"display_name": 1}, `,
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.pull("7"), ok(pull(members)))
			state, err := s.client.Inspect(context.Background(), s.change(), actor)
			if why(t, err) != forge.Malformed || state != (forge.State{}) {
				t.Errorf("Inspect = %+v, %v", state, err)
			}
			onlyOrigin(t, s.fixture, 1)
		})
	}
}

// The capture has what the pull request said at the end, and the pin does
// not move for it.
func TestCaptureTakesWhatTheChangeSaysAtTheEnd(t *testing.T) {
	s := newScene(t, "complete")
	pull := func(title string) reply {
		return ok(`{"type": "pullrequest", "id": 7, "state": "OPEN", "participants": [], "title": "` + title + `", "summary": {"raw": "about ` + title + `"}, "author": {"uuid": "` + actor + `", "display_name": "Someone"},
			"source": ` + side(repoID, sourceBranch, s.shortSource) + `, "destination": ` + side(repoID, targetBranch, s.short) + `}`)
	}
	s.each(s.pull("7"), then(pull("before"), pull("after")))
	s.set(s.comments("7"), ok(commentsJSON(said(1, ""), said(2, answers(1)))))
	captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
	if err != nil {
		t.Fatal(err)
	}
	want := forge.Meta{Title: "after", Description: "about after", Author: forge.Account{ID: actor, Name: "Someone"}}
	if captured.Meta != want || captured.Pin != s.pin() {
		t.Errorf("the capture says %+v of %+v, want %+v", captured.Meta, captured.Pin, want)
	}
	if got := shape(captured.Discussion); got != "1 (open) 2" || !captured.Discussion.Complete() {
		t.Errorf("the discussion is %q with %v", got, captured.Discussion.Gaps)
	}
	if got := s.targets(); !slices.Equal(got, s.capture()) {
		t.Errorf("the requests were\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(s.capture(), "\n"))
	}
}

// The verdict of the account that a pull request is inspected for is read
// from the list of its participants. The list has to be there and sound as a
// whole: what it leaves open is no verdict of "none".
func TestInspectReadsTheVerdictOfTheActor(t *testing.T) {
	pull := func(members string) string {
		return `{"type": "pullrequest", "id": 7, "state": "OPEN", ` + members + `"source": ` + side(repoID, sourceBranch, "a826c0c0b4a8") + `, "destination": ` + side(repoID, targetBranch, "8c9322eacdd7") + `}`
	}
	participants := func(entries ...string) string {
		return `"participants": [` + strings.Join(entries, ", ") + `], `
	}
	mine := func(approved bool, state string) string {
		return participantJSON(actor, "PARTICIPANT", approved, state)
	}
	third := "{99999999-8888-7777-6666-444444444444}"
	for name, tc := range map[string]struct {
		members string
		want    forge.Verdict
	}{
		"nobody has to do with it":        {participants(), forge.VerdictNone},
		"others alone":                    {participants(participantJSON(other, "REVIEWER", true, `"approved"`), participantJSON(third, "REVIEWER", false, `"changes_requested"`)), forge.VerdictNone},
		"the actor without a verdict":     {participants(mine(false, `null`)), forge.VerdictNone},
		"the actor has approved":          {participants(mine(true, `"approved"`)), forge.VerdictApproved},
		"the actor asks for changes":      {participants(mine(false, `"changes_requested"`)), forge.VerdictChangesRequested},
		"the actor as a reviewer":         {participants(participantJSON(actor, "REVIEWER", true, `"approved"`)), forge.VerdictApproved},
		"the actor in capitals":           {participants(participantJSON(strings.ToUpper(actor), "REVIEWER", true, `"approved"`)), forge.VerdictApproved},
		"the actor between others":        {participants(participantJSON(other, "REVIEWER", true, `"approved"`), mine(false, `"changes_requested"`), participantJSON(third, "REVIEWER", false, `null`)), forge.VerdictChangesRequested},
		"a state written with an escape":  {participants(mine(true, `"\u0061pproved"`)), forge.VerdictApproved},
		"no role and no name":             {participants(`{"user": {"uuid": "` + actor + `"}, "approved": true, "state": "approved"}`), forge.VerdictApproved},
		"members that Hardline knows not": {participants(`{"user": {"uuid": "` + actor + `", "kind": "x"}, "approved": false, "state": null, "more": [1]}`), forge.VerdictNone},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.pull("7"), ok(pull(tc.members)))
			state, err := s.client.Inspect(context.Background(), s.change(), actor)
			if err != nil || state.Verdict != tc.want || state.Pin != s.pin() {
				t.Errorf("Inspect = %+v, %v; want the verdict %q", state, err, tc.want)
			}
			// The configuration may write the identity in capitals.
			if state, err := s.client.Inspect(context.Background(), s.change(), strings.ToUpper(actor)); err != nil || state.Verdict != tc.want {
				t.Errorf("for the identity in capitals: Inspect = %+v, %v", state, err)
			}
		})
	}
	user := `"user": {"uuid": "` + actor + `"}`
	for name, members := range map[string]string{
		"no list":                           ``,
		"a list that is null":               `"participants": null, `,
		"a list that is an object":          `"participants": {}, `,
		"an entry that is null":             participants(`null`),
		"an entry that is text":             participants(`"` + actor + `"`),
		"an entry of nothing":               participants(`{}`),
		"no user":                           participants(`{"approved": false, "state": null}`),
		"a user that is null":               participants(`{"user": null, "approved": false, "state": null}`),
		"a user without an identity":        participants(`{"user": {"display_name": "Someone"}, "approved": false, "state": null}`),
		"an identity that is none":          participants(participantJSON("someone", "REVIEWER", false, `null`)),
		"no word on the approval":           participants(`{` + user + `, "state": "approved"}`),
		"an approval that is null":          participants(`{` + user + `, "approved": null, "state": null}`),
		"an approval that is text":          participants(`{` + user + `, "approved": "true", "state": "approved"}`),
		"no state":                          participants(`{` + user + `, "approved": false}`),
		"no state of an approval":           participants(`{` + user + `, "approved": true}`),
		"a state that is a number":          participants(mine(false, `0`)),
		"a state that is false":             participants(mine(false, `false`)),
		"an empty state":                    participants(mine(false, `""`)),
		"a state that Hardline knows not":   participants(mine(false, `"undecided"`)),
		"a state in capitals":               participants(mine(true, `"APPROVED"`)),
		"approved by the state alone":       participants(mine(false, `"approved"`)),
		"approved by the member alone":      participants(mine(true, `null`)),
		"approved and asking for changes":   participants(mine(true, `"changes_requested"`)),
		"the actor twice":                   participants(mine(false, `null`), mine(true, `"approved"`)),
		"the actor twice, once in capitals": participants(mine(true, `"approved"`), participantJSON(strings.ToUpper(actor), "REVIEWER", true, `"approved"`)),
		"another account twice":             participants(participantJSON(other, "REVIEWER", false, `null`), participantJSON(other, "REVIEWER", false, `null`)),
		"another account contradicts":       participants(mine(false, `null`), participantJSON(other, "REVIEWER", true, `null`)),
		"the state twice":                   participants(`{` + user + `, "approved": false, "state": "approved", "state": null}`),
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			s.set(s.pull("7"), ok(pull(members)))
			state, err := s.client.Inspect(context.Background(), s.change(), actor)
			if why(t, err) != forge.Malformed || state != (forge.State{}) {
				t.Errorf("Inspect = %+v, %v", state, err)
			}
			onlyOrigin(t, s.fixture, 1)
		})
	}
	// For no account there is no verdict, and nothing is asked.
	s := newScene(t, "complete")
	for _, nobody := range []string{"", "someone", strings.Trim(actor, "{}")} {
		if state, err := s.client.Inspect(context.Background(), s.change(), nobody); why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination || state != (forge.State{}) {
			t.Errorf("for %q: Inspect = %+v, %v", nobody, state, err)
		}
	}
	onlyOrigin(t, s.fixture, 0)
}
