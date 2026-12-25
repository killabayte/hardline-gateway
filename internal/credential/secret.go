// Package credential obtains and stores the owner's personal API token.
//
// A token is held in a Secret, which every way of printing shows as
// "[redacted]". The value itself leaves a Secret through Reveal alone.
package credential

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
)

// The supported length of a token, in characters.
const (
	minLength = 16
	maxLength = 2048
)

// A token is what RFC 6750 allows after "Bearer": letters, digits and
// - . _ ~ + / with padding only at the end. Nothing in it can end a quoted
// word of the keychain tool or a line of an HTTP header.
var shape = regexp.MustCompile(`\A[A-Za-z0-9._~+/-]+=*\z`)

// ErrMalformed reports text that is not a token. The text is not repeated:
// it may be a secret all the same.
var ErrMalformed = errors.New("not a well-formed token: a token is one line of 16 to 2048 characters from letters, digits and - . _ ~ + / with = only at the end")

// ErrNoInput reports that a token was asked for and nothing was given.
var ErrNoInput = errors.New("no token was given")

const redacted = "[redacted]"

// Secret holds a token.
//
// The token is behind a pointer. A Secret that sits in an unexported field of
// another value is printed by reflection, without its methods, and then
// shows an address and not the token.
type Secret struct{ value *string }

// Parse returns the token in text, which has to be exactly a token: nothing
// is trimmed.
func Parse(text string) (Secret, error) {
	if len(text) < minLength || len(text) > maxLength || !shape.MatchString(text) {
		return Secret{}, ErrMalformed
	}
	return Secret{value: &text}, nil
}

// Read reads a token from input that is not a terminal. The input is one
// token, ended by the end of the input, a line feed, or a carriage return
// and a line feed. No more than a token's worth is read.
func Read(r io.Reader) (Secret, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxLength+3))
	if err != nil {
		return Secret{}, errors.New("the token could not be read")
	}
	text := string(data)
	switch {
	case strings.HasSuffix(text, "\r\n"):
		text = text[:len(text)-2]
	case strings.HasSuffix(text, "\n"):
		text = text[:len(text)-1]
	}
	if text == "" {
		return Secret{}, ErrNoInput
	}
	return Parse(text)
}

// Reveal returns the token itself. It is for the two places that hand the
// token over: the request header and the keychain tool.
func (s Secret) Reveal() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// IsZero reports whether s holds no token.
func (s Secret) IsZero() bool { return s.value == nil }

// String, GoString and Format keep a Secret out of formatted text, whatever
// the verb.
func (s Secret) String() string   { return redacted }
func (s Secret) GoString() string { return redacted }
func (s Secret) Format(f fmt.State, _ rune) {
	io.WriteString(f, redacted)
}

// MarshalText and MarshalJSON keep it out of encoded data, and LogValue out
// of structured logs.
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }
func (s Secret) LogValue() slog.Value         { return slog.StringValue(redacted) }
