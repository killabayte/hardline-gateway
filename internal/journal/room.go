package journal

import (
	stdjson "encoding/json"
	json "encoding/json/v2"
	"math"
	"slices"
	"strings"
)

// The limits of a review that a plan can be of. The server takes them from
// here, so that what it opens and shows is what the journal is read by.
const (
	// MaxFiles is how many changed files a review takes, and MaxTalk how
	// many pages of its discussion.
	MaxFiles = 200
	MaxTalk  = 1000
	// MaxAnswer is how many bytes a tool may fill of one answer.
	MaxAnswer = 63 << 10
	// MaxWidth is how wide a plan may be, so that an answer has room for its
	// preview beside the widest of everything else. It can grow and never
	// shrink: the journals that there are were written by it.
	MaxWidth = 43474
)

// Fits reports whether an answer has room for the preview of the plan. The
// draft is taken by this, and the journal is read by it.
func (h Header) Fits() bool { return h.Width() <= MaxWidth }

// Width is how many bytes the plan takes in the answer that shows its
// preview, up to a number that is the same for every plan.
func (h Header) Width() int {
	type effect struct {
		Step int    `json:"step"`
		Kind string `json:"kind"`
		Body string `json:"body,omitzero"`
	}
	p := h.Plan
	shown := struct {
		Words   []string `json:"words"`
		Base    string   `json:"base,omitzero"`
		Effects []effect `json:"effects"`
	}{Base: p.Pin.Base, Words: []string{
		h.Alias, p.Pin.Repo.Name, p.Pin.Repo.ID, p.Pin.Change, p.Pin.Source, p.Pin.Destination, p.Pin.SourceBranch, p.Pin.TargetBranch, string(p.Pin.Semantics),
		p.Actor, string(p.Verdict), p.Mode,
	}}
	for i, step := range p.Steps {
		shown.Effects = append(shown.Effects, effect{i + 1, string(step.Kind), step.Body})
	}
	return answered(shown)
}

// withoutPages is how many files have no page of a patch. Each of them has a
// gap that says why.
func (c Coverage) withoutPages() int { return c.Files - c.PatchesDelivered - c.UnreadFiles }

// Opening is how many bytes the answer has at least that opened a review
// with this coverage. All of its files are in that one answer, and those
// with a patch once more as unread. What the journal does not know counts as
// little as it can: a path is one byte, and a title is empty.
func (h Header) Opening() int {
	type file struct {
		ID      string   `json:"file_id"`
		Status  string   `json:"status"`
		Path    string   `json:"new_path"`
		Added   int      `json:"lines_added"`
		Removed int      `json:"lines_removed"`
		Gaps    []string `json:"gaps"`
		Pages   int      `json:"pages"`
	}
	type revisions struct {
		Source       string `json:"source"`
		Destination  string `json:"destination"`
		SourceBranch string `json:"source_branch"`
		TargetBranch string `json:"target_branch"`
		Comparison   string `json:"comparison"`
		Base         string `json:"base,omitzero"`
	}
	type discussion struct {
		Captured  string   `json:"captured"`
		Gaps      []string `json:"gaps"`
		Pages     int      `json:"pages"`
		Delivered int      `json:"pages_delivered"`
	}
	type coverage struct {
		Files      int        `json:"files"`
		WithGaps   int        `json:"files_with_gaps"`
		Delivered  int        `json:"patches_delivered"`
		Unread     []string   `json:"unread_files"`
		Discussion discussion `json:"discussion"`
		Complete   bool       `json:"coverage_complete"`
	}
	const bits = 32
	p, c := h.Plan, h.Coverage
	out := struct {
		ReviewID     string    `json:"review_id"`
		Repo         string    `json:"repo"`
		Repository   string    `json:"repository"`
		RepositoryID string    `json:"repository_id"`
		Change       string    `json:"change"`
		Revisions    revisions `json:"revisions"`
		Title        string    `json:"title"`
		Description  string    `json:"description"`
		ActorID      string    `json:"actor_id"`
		ActorVerdict string    `json:"actor_verdict"`
		OwnChange    bool      `json:"own_change"`
		Mode         string    `json:"mode"`
		Allowed      []string  `json:"allowed"`
		Files        []file    `json:"files"`
		Coverage     coverage  `json:"coverage"`
	}{
		ReviewID: "review_" + strings.Repeat("0", bits), Repo: h.Alias, Repository: p.Pin.Repo.Name, RepositoryID: p.Pin.Repo.ID, Change: p.Pin.Change,
		Revisions: revisions{p.Pin.Source, p.Pin.Destination, p.Pin.SourceBranch, p.Pin.TargetBranch, string(p.Pin.Semantics), p.Pin.Base},
		ActorID:   p.Actor, ActorVerdict: string(p.Verdict), Mode: p.Mode, Allowed: p.Grants,
		Coverage: coverage{Files: c.Files, WithGaps: c.FilesWithGaps, Discussion: discussion{Captured: "complete", Pages: c.Pages}},
	}
	one := file{ID: "file_" + strings.Repeat("0", bits), Status: "added", Path: "x"}
	out.Files = slices.Repeat([]file{one}, c.Files)
	// A file without a page says that it has no patch. One with a page can
	// have any other gap.
	for i := range c.FilesWithGaps {
		out.Files[i].Gaps = []string{"no_patch"}
		if i >= c.withoutPages() {
			out.Files[i].Gaps = []string{"binary_content"}
		}
	}
	out.Coverage.Unread = slices.Repeat([]string{one.ID}, c.Files-c.withoutPages())
	if !c.DiscussionCaptured {
		out.Coverage.Discussion.Captured, out.Coverage.Discussion.Gaps = "partial", []string{"comment_text_cut"}
	}
	// What an answer has around the two.
	const around = `{"content":[{"type":"text","text":}],"structuredContent":}`
	return answered(out) + len(around)
}

// answered is how many bytes a value takes in an answer: in JSON, and the
// same JSON once more as a text, with the escapes of the first escaped
// again. Both are as the SDK writes them, which escapes the signs of HTML.
func answered(value any) int {
	once, err := json.Marshal(value)
	if err != nil {
		// A name that is no text is in no answer.
		return math.MaxInt
	}
	content, err := stdjson.Marshal(stdjson.RawMessage(once))
	if err != nil {
		return math.MaxInt
	}
	text, err := stdjson.Marshal(string(once))
	if err != nil {
		return math.MaxInt
	}
	return len(content) + len(text)
}
