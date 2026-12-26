package journal

import (
	stdjson "encoding/json"
	json "encoding/json/v2"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxComments is how many comments a plan has at most, the summary
	// among them, and MaxSteps how many steps, with a verdict.
	MaxComments = 10
	MaxSteps    = MaxComments + 1
	// MaxText is how many bytes of UTF-8 one text has at most, before the
	// footer.
	MaxText = 4 << 10
	// Footer says in every published text who wrote it, where the owner has
	// not switched that off.
	Footer = "Reviewed with an AI agent on behalf of the account owner."

	// MaxFiles is how many changed files a review takes.
	MaxFiles = 200
	// MaxWidth is how wide a plan may be, so that an answer has room for its
	// preview beside the widest of everything else.
	MaxWidth = 43474

	// The grants that a plan of this release needs.
	GrantComment = "comment"
	GrantApprove = "approve"
)

// shows reports whether a reader sees the character: a letter, a digit, a
// sign or a symbol. Space, control and formatting characters show nothing,
// and neither do marks without what they stand on, nor the letters and the
// one symbol that Unicode has for an empty place.
func shows(r rune) bool {
	const brailleBlank = '\u2800'
	return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) && r != brailleBlank
}

// ValidText reports whether a text can be published: text without a NUL, no
// longer than one may be, with a character that shows.
func ValidText(text string) bool {
	return len(text) <= MaxText && utf8.ValidString(text) && !strings.ContainsRune(text, 0) && strings.ContainsFunc(text, shows)
}

// Published returns the text as it is published: with the footer under it,
// or word for word as it was given. What a text says itself makes no
// difference.
func Published(text string, disclosure bool) string {
	if !disclosure {
		return text
	}
	return text + "\n\n" + Footer
}

// published reports whether Published returns the text for some valid one.
func published(text string, disclosure bool) bool {
	if disclosure {
		own, ok := strings.CutSuffix(text, Published("", true))
		return ok && ValidText(own)
	}
	return ValidText(text)
}

// Fits reports whether an answer has room for the preview of the plan. The
// draft is taken by this, and the journal is read by it.
func (h Header) Fits() bool { return h.Width() <= MaxWidth }

// Width is how many bytes the plan takes in the answer that shows its
// preview, up to a number that is the same for every plan.
//
// An answer has the preview in JSON and the same JSON once more as a text.
// So everything of the plan that a preview shows counts twice, the second
// time with the escapes of the first escaped again.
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
	once, err := json.Marshal(shown)
	if err != nil {
		// A name that is no text is in no answer.
		return math.MaxInt
	}
	// As the SDK writes them, which escapes the signs of HTML in both.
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
