//go:build darwin || linux

package main

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/term"
)

// shared is a buffer that the command writes and the test reads meanwhile.
type shared struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *shared) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *shared) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

const prompt = "Bitbucket API token (it is not shown): "

// typed runs hardline auth with a terminal as its standard input and types
// the keys at the prompt. The forge and the Keychain are the stand-ins of
// the bench, so no request leaves the test. It returns the exit status, the
// two outputs and what the terminal showed.
func (b *bench) typed(keys string) (code int, stdout, stderr, shown string) {
	t := b.t
	t.Helper()
	holder, input := terminal(t)
	fd := int(input.Fd())
	if !term.IsTerminal(fd) {
		t.Fatal("the pseudo-terminal is no terminal")
	}
	before, err := term.GetState(fd)
	if err != nil {
		t.Fatal(err)
	}

	// Whatever the terminal shows comes out on the side of its holder.
	var screen shared
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		io.Copy(&screen, holder)
	}()

	var out, errs shared
	p := &program{stdin: input, stdout: &out, stderr: &errs, network: b.forge.Network, keychain: b.vaults.open, journal: noJournal}
	done := make(chan int, 1)
	go func() { done <- p.run([]string{"auth", "--config", b.path}) }()

	// The keys are typed once the prompt is there. By then the terminal
	// hands over every key and shows none.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(errs.String(), prompt) {
		if time.Now().After(deadline) {
			t.Fatalf("no prompt appeared: %q", errs.String())
		}
		time.Sleep(time.Millisecond)
	}
	if during, err := term.GetState(fd); err != nil || reflect.DeepEqual(during, before) {
		t.Errorf("the terminal is as it was while the token is typed (%v)", err)
	}
	go holder.Write([]byte(keys))

	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		// The terminal is left open: the command still waits at it, and to
		// close it now would wait for the command in turn.
		t.Fatalf("the command did not end: the line of %d keys was not taken", len(keys))
	}
	if after, err := term.GetState(fd); err != nil || !reflect.DeepEqual(after, before) {
		t.Errorf("the terminal was not put back as it was (%v)", err)
	}
	input.Close()
	select {
	case <-drained:
	case <-time.After(time.Second):
		// Some systems keep the side of the holder open; what was shown is
		// complete by now all the same.
	}
	holder.Close()
	return code, out.String(), errs.String(), screen.String()
}

// The owner types or pastes the token at a prompt that shows nothing. A
// terminal that collects the line itself takes 1024 bytes of it on macOS, so
// the lengths around that and the longest token are typed here, through a
// real pseudo-terminal, and have to arrive at the forge complete.
func TestTheHiddenPromptTakesATokenOfEveryLength(t *testing.T) {
	longest := strings.Repeat("Aa0-._~+/", 227) + "abc=="
	for _, length := range []int{16, 1023, 1024, 1025, 1200, 2047, 2048} {
		token := longest[len(longest)-length:]
		t.Run(fmt.Sprintf("a token of %d characters", length), func(t *testing.T) {
			b := newBench(t, unboundTwo())
			b.forge.more = map[string]string{token: actorID}
			code, stdout, stderr, shown := b.typed(token + "\r")
			if code != exitOK || !strings.Contains(stdout, "The token is stored in the Keychain") {
				t.Fatalf("auth = %d, %q, %q", code, stdout, strings.ReplaceAll(stderr, token, "TOKEN"))
			}
			if stderr != prompt+"\n" {
				t.Errorf("standard error = %q, want the prompt and a new line", strings.ReplaceAll(stderr, token, "TOKEN"))
			}
			if shown != "" {
				t.Errorf("the terminal showed %d bytes while the token was typed", len(shown))
			}
			if b.kept() != token {
				t.Error("the stored token is not the one that was typed")
			}
			requests := b.forge.Requests()
			if len(requests) != 3 {
				t.Fatalf("%d requests arrived, want the account and two repositories", len(requests))
			}
			for _, r := range requests {
				if r.Authorization != "Bearer "+token {
					t.Error("a request carried something else than the typed token")
				}
			}
			b.forge.paths(t)
		})
	}

	refused := func(name, keys, want string) {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, unboundTwo())
			b.keep(earlier)
			b.forge.more = map[string]string{longest: actorID, longest + "a": actorID}
			code, stdout, stderr, shown := b.typed(keys)
			if code != exitFailure || stdout != "" || !strings.Contains(stderr, want) || !strings.Contains(stderr, "Nothing was changed.") {
				t.Errorf("auth = %d, %q, %q; want a refusal with %q", code, stdout, stderr, want)
			}
			if shown != "" || strings.Contains(stderr, longest[:16]) {
				t.Error("something of what was typed was shown")
			}
			if len(b.forge.Requests()) != 0 || b.kept() != earlier || b.vaults.saves != 0 || read(t, b.path) != unboundTwo() {
				t.Error("a request was made or something was changed")
			}
		})
	}
	// A line that is longer than a token is refused whole: no part of it is
	// taken for the token.
	refused("one character too many", longest+"a\r", "not a well-formed token")
	refused("twice the longest token", longest+longest+"\r", "not a well-formed token")
	refused("nothing but Enter", "\r", "no token was given")
	refused("given up with Ctrl-C", longest[:40]+"\x03", "the prompt was interrupted")
	refused("a space inside", longest[:40]+" "+longest[40:80]+"\r", "not a well-formed token")
}
