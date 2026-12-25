package credential

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// marker is a well-formed token that no other text of a test contains.
const marker = "ATATT3xHARDLINE-MARKER-kV7qZ2mN8pL4wX9c_Rt5.Yb~Hs+Jd/Ef=="

func TestParse(t *testing.T) {
	for name, text := range map[string]string{
		"an Atlassian token":       marker,
		"the shortest":             strings.Repeat("a", 16),
		"the longest":              strings.Repeat("a", 2048),
		"every permitted sign":     "ABCxyz0189-._~+/abcdefgh",
		"padding at the end":       strings.Repeat("a", 16) + "==",
		"padding makes the length": strings.Repeat("a", 15) + "=",
	} {
		token, err := Parse(text)
		if err != nil || token.Reveal() != text || token.IsZero() {
			t.Errorf("%s: Parse = %v", name, err)
		}
	}
	for name, text := range map[string]string{
		"nothing":                "",
		"too short":              strings.Repeat("a", 15),
		"too long":               strings.Repeat("a", 2049),
		"a space before":         " " + marker,
		"a space after":          marker + " ",
		"a space inside":         "aaaaaaaaaa aaaaaaaaaa",
		"a tab":                  "aaaaaaaaaa\taaaaaaaaaa",
		"a line feed after":      marker + "\n",
		"a carriage return":      marker + "\r",
		"a second line":          marker + "\n" + marker,
		"a quote":                `aaaaaaaaaa"aaaaaaaaaa`,
		"an apostrophe":          "aaaaaaaaaa'aaaaaaaaaa",
		"a backslash":            `aaaaaaaaaa\aaaaaaaaaa`,
		"a null byte":            "aaaaaaaaaa\x00aaaaaaaaaa",
		"an escape":              "aaaaaaaaaa\x1baaaaaaaaaa",
		"padding in the middle":  "aaaaaaaaaa=aaaaaaaaaa",
		"only padding":           strings.Repeat("=", 20),
		"a letter outside ASCII": "aaaaaaaaaaéaaaaaaaaaa",
		"a colon":                "user:aaaaaaaaaaaaaaaaaaaa",
		"a dollar":               "aaaaaaaaaa$aaaaaaaaaa",
		"a semicolon":            "aaaaaaaaaa;aaaaaaaaaa",
	} {
		token, err := Parse(text)
		if !errors.Is(err, ErrMalformed) || !token.IsZero() || token.Reveal() != "" {
			t.Errorf("%s: Parse = %v, want ErrMalformed", name, err)
		}
		if err != nil && len(text) > 20 && strings.Contains(err.Error(), text) {
			t.Errorf("%s: the refusal repeats the text", name)
		}
	}
}

// counting fails the test when more is read from it than a token's worth.
type counting struct {
	t    *testing.T
	r    io.Reader
	read int
}

func (c *counting) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	if c.read > maxLength+3 {
		c.t.Errorf("%d bytes were read, more than a token's worth", c.read)
	}
	return n, err
}

type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("the device said " + marker) }

func TestRead(t *testing.T) {
	longest := strings.Repeat("a", 2048)
	for name, input := range map[string]string{
		"the end of the input":             marker,
		"a line feed":                      marker + "\n",
		"a carriage return and line feed":  marker + "\r\n",
		"the longest, ended by two":        longest + "\r\n",
		"the longest, at the end of input": longest,
	} {
		token, err := Read(&counting{t: t, r: strings.NewReader(input)})
		if want := strings.TrimRight(input, "\r\n"); err != nil || token.Reveal() != want {
			t.Errorf("%s: Read = %v", name, err)
		}
	}
	for name, tc := range map[string]struct {
		input io.Reader
		want  error
	}{
		"nothing":                     {strings.NewReader(""), ErrNoInput},
		"an empty line":               {strings.NewReader("\n"), ErrNoInput},
		"an empty line, two signs":    {strings.NewReader("\r\n"), ErrNoInput},
		"a second line":               {strings.NewReader(marker + "\n" + marker + "\n"), ErrMalformed},
		"an empty second line":        {strings.NewReader(marker + "\n\n"), ErrMalformed},
		"an empty first line":         {strings.NewReader("\n" + marker + "\n"), ErrMalformed},
		"a space before":              {strings.NewReader(" " + marker + "\n"), ErrMalformed},
		"a space after":               {strings.NewReader(marker + " \n"), ErrMalformed},
		"a tab after":                 {strings.NewReader(marker + "\t"), ErrMalformed},
		"a carriage return alone":     {strings.NewReader(marker + "\r"), ErrMalformed},
		"two carriage returns":        {strings.NewReader(marker + "\r\r\n"), ErrMalformed},
		"a line feed, then a return":  {strings.NewReader(marker + "\n\r"), ErrMalformed},
		"a control sign":              {strings.NewReader("aaaaaaaaaa\x07aaaaaaaaaa\n"), ErrMalformed},
		"one sign too long":           {strings.NewReader(longest + "a\n"), ErrMalformed},
		"input without an end":        {endless{}, ErrMalformed},
		"a quoted token":              {strings.NewReader(`"` + marker + `"` + "\n"), ErrMalformed},
		"a name and a token together": {strings.NewReader("token=" + "a b c d e f g h i j\n"), ErrMalformed},
	} {
		token, err := Read(&counting{t: t, r: tc.input})
		if !errors.Is(err, tc.want) || !token.IsZero() {
			t.Errorf("%s: Read = %v, want %v", name, err, tc.want)
		}
	}
	if _, err := Read(broken{}); err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("Read from a failing input = %v, want a refusal that does not repeat the cause", err)
	}
}

// A token must not get into text by accident, whatever prints it.
func TestSecretNeverPrints(t *testing.T) {
	token, err := Parse(marker)
	if err != nil {
		t.Fatal(err)
	}
	type exported struct{ Token Secret }
	type hidden struct{ token Secret }
	type pointed struct{ Token *Secret }
	values := map[string]any{
		"the value":                 token,
		"a pointer":                 &token,
		"an exported field":         exported{token},
		"an unexported field":       hidden{token},
		"a pointer field":           pointed{&token},
		"a pointer to a struct":     &hidden{token},
		"a slice":                   []Secret{token},
		"a map":                     map[string]Secret{"token": token},
		"an interface in a slice":   []any{token, &token},
		"an error that carries one": fmt.Errorf("refused with %v and %s", token, token),
	}
	var out strings.Builder
	for name, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%c", "%U", "%e", "%b", "%o", "%10v", "%-80s", "%.3s"} {
			fmt.Fprintf(&out, name+" "+verb+": "+verb+"\n", v)
		}
		fmt.Fprintln(&out, name, v)
		fmt.Fprint(&out, v, "\n")
		for _, handler := range []slog.Handler{slog.NewTextHandler(&out, nil), slog.NewJSONHandler(&out, nil)} {
			slog.New(handler).Info("a message", "value", v, slog.Any("again", v))
		}
		if data, err := json.Marshal(v); err == nil {
			out.Write(data)
		}
		if data, err := jsonv2.Marshal(v); err == nil {
			out.Write(data)
		}
	}
	text, err := token.MarshalText()
	out.Write(text)
	out.WriteString(token.String() + token.GoString() + fmt.Sprint(err))

	printed := out.String()
	if strings.Contains(printed, marker) || strings.Contains(printed, marker[:12]) {
		t.Errorf("the token was printed:\n%s", printed[max(0, strings.Index(printed, marker[:12])-200):min(len(printed), strings.Index(printed, marker[:12])+200)])
	}
	// The same in bytes, as %x of the text would show it.
	if bytes.Contains([]byte(strings.ToLower(printed)), []byte(fmt.Sprintf("%x", marker[:8]))) {
		t.Error("the token was printed in hexadecimal")
	}
	if !strings.Contains(printed, "[redacted]") {
		t.Error("nothing was printed in its place")
	}
	if token.Reveal() != marker {
		t.Error("the token itself is lost")
	}
	var zero Secret
	if !zero.IsZero() || zero.Reveal() != "" || zero.String() != "[redacted]" {
		t.Error("the zero value does not behave")
	}
}

func TestFromEnvironment(t *testing.T) {
	t.Setenv(Variable, marker)
	if token, err := FromEnvironment(); err != nil || token.Reveal() != marker {
		t.Fatalf("FromEnvironment = %v", err)
	}
	for name, tc := range map[string]struct {
		value string
		want  error
	}{
		"empty":             {"", ErrNotStored},
		"too short":         {"short", ErrStoredMalformed},
		"with a line feed":  {marker + "\n", ErrStoredMalformed},
		"with spaces":       {"  " + marker + "  ", ErrStoredMalformed},
		"a quoted token":    {`"` + marker + `"`, ErrStoredMalformed},
		"a Bearer prefix":   {"Bearer " + marker, ErrStoredMalformed},
		"an email and more": {"someone@example.com:" + marker, ErrStoredMalformed},
	} {
		t.Setenv(Variable, tc.value)
		token, err := FromEnvironment()
		if !errors.Is(err, tc.want) || !token.IsZero() {
			t.Errorf("%s: FromEnvironment = %v, want %v", name, err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), Variable)) {
			t.Errorf("%s: the refusal %q repeats the value or does not name the variable", name, err)
		}
	}
	t.Run("unset", func(t *testing.T) {
		t.Setenv(Variable, "x")
		unsetenv(t, Variable)
		if _, err := FromEnvironment(); !errors.Is(err, ErrNotStored) {
			t.Errorf("FromEnvironment = %v, want ErrNotStored", err)
		}
	})
}

func TestSlot(t *testing.T) {
	a, b := slot("/home/one/config.json"), slot("/home/two/config.json")
	if a == b || a != slot("/home/one/config.json") {
		t.Errorf("slots %q and %q", a, b)
	}
	for _, s := range []string{a, b, slot(""), slot(`a "quoted" path with spaces\`)} {
		if !regexpSlot.MatchString(s) {
			t.Errorf("the slot %q is not of the fixed form", s)
		}
	}
}
