package forge_test

import (
	"context"
	"errors"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/forge"
)

// Every reason has a text of its own, and the text of a refusal is that
// text, with the text of its cause where it has one.
func TestRefusalTexts(t *testing.T) {
	reasons := []forge.Reason{
		forge.InvalidChange, forge.NotOpen, forge.ForeignSource, forge.WrongRepository, forge.Unresolved, forge.Moved,
		forge.ManyPages, forge.TooLarge, forge.Malformed, forge.Inconsistent, forge.Ambiguous, forge.Unavailable, forge.Unsupported,
	}
	unknown := (&forge.Refusal{}).Error()
	seen := map[string]forge.Reason{}
	for _, reason := range reasons {
		text := (&forge.Refusal{Reason: reason}).Error()
		if text == "" || text == unknown {
			t.Errorf("the reason %d has no text of its own", reason)
		}
		if other, twice := seen[text]; twice {
			t.Errorf("the reasons %d and %d share the text %q", other, reason, text)
		}
		seen[text] = reason
		if got := (&forge.Refusal{Reason: reason, Cause: errors.New("why")}).Error(); got != text+": why" {
			t.Errorf("with a cause: %q", got)
		}
	}
	if len(seen) != 13 {
		t.Errorf("%d reasons with a text, want 13", len(seen))
	}
}

func TestRefusalGivesItsCause(t *testing.T) {
	var err error = &forge.Refusal{Reason: forge.Unavailable, Cause: context.DeadlineExceeded}
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Errorf("errors.Is does not find the cause of %v", err)
	}
	if errors.Unwrap(&forge.Refusal{Reason: forge.Moved}) != nil {
		t.Error("a refusal without a cause gives one")
	}
}

func TestGapTexts(t *testing.T) {
	gaps := []forge.Gap{forge.NoPatch, forge.Truncated, forge.Binary, forge.UnsupportedPath, forge.UnsupportedEncoding, forge.UnsupportedKind, forge.UnsupportedForm}
	seen := map[string]bool{}
	for _, gap := range gaps {
		if text := gap.String(); text == "" || text == forge.Gap(0).String() || seen[text] {
			t.Errorf("the gap %d has the text %q", gap, text)
		} else {
			seen[text] = true
		}
	}
}

// A comparison is complete when no file has a gap. One of no file is.
func TestComplete(t *testing.T) {
	whole := forge.FileChange{Status: forge.Modified, OldPath: "a", NewPath: "a", Patch: []byte("x")}
	holed := forge.FileChange{Status: forge.Modified, OldPath: "b", NewPath: "b", Gaps: []forge.Gap{forge.Binary}}
	for name, tc := range map[string]struct {
		files []forge.FileChange
		want  bool
	}{
		"no file": {nil, true}, "whole files": {[]forge.FileChange{whole, whole}, true},
		"a gap in the last": {[]forge.FileChange{whole, holed}, false}, "a gap in the first": {[]forge.FileChange{holed, whole}, false},
	} {
		if got := (forge.Comparison{Files: tc.files}).Complete(); got != tc.want {
			t.Errorf("%s: Complete() = %v", name, got)
		}
	}
}

// Each gap of a discussion has a text of its own, and a discussion is
// complete when it has none. One of no comment is.
func TestDiscussionGaps(t *testing.T) {
	seen := map[string]bool{}
	for _, gap := range []forge.DiscussionGap{forge.MoreComments, forge.DetachedReply} {
		if text := gap.String(); text == "" || text == forge.DiscussionGap(0).String() || seen[text] {
			t.Errorf("the gap %d has the text %q", gap, text)
		} else {
			seen[text] = true
		}
	}
	if !(forge.ThreadSet{}).Complete() || !(forge.ThreadSet{Threads: []forge.Thread{{}}}).Complete() {
		t.Error("a discussion without a gap is not complete")
	}
	if (forge.ThreadSet{Gaps: []forge.DiscussionGap{forge.MoreComments}}).Complete() || (forge.ThreadSet{Threads: []forge.Thread{{}}, Gaps: []forge.DiscussionGap{forge.DetachedReply}}).Complete() {
		t.Error("a discussion with a gap is complete")
	}
}
