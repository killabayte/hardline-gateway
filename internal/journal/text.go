package journal

import (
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
