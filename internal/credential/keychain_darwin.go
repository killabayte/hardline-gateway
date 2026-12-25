package credential

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// The keychain tool of macOS, by its absolute path: a program of the same
// name elsewhere on PATH is never run.
const securityTool = "/usr/bin/security"

// The tool reports a missing item with this exit status.
const statusNotFound = 44

const label = "Hardline: Bitbucket Cloud API token"

// What is stored is this word and then the token.
//
// The tool prints a stored value that holds anything but printable signs as
// plain hexadecimal digits, and such digits would pass for a token. They
// never begin with this word, which has letters that are no hexadecimal
// digits, so a value that was not stored by Hardline, or that the tool had to
// convert, is told apart and refused.
const stored = "hardline-token:"

type keychain struct {
	account string
	// Fixed in a release. Tests point them at a stand-in for the tool and at
	// a keychain file of their own; nothing outside this package can.
	tool  string
	file  string
	limit time.Duration
}

// Keychain returns the place in the macOS Keychain of the token that belongs
// to the configuration at location.
func Keychain(location string) (Vault, error) {
	if location == "" {
		return nil, errors.New("the configuration has no location")
	}
	return &keychain{account: slot(location), tool: securityTool, limit: 30 * time.Second}, nil
}

func (k *keychain) Load(ctx context.Context) (Secret, error) {
	args := []string{"find-generic-password", "-s", service, "-a", k.account, "-w"}
	if k.file != "" {
		args = append(args, k.file)
	}
	out, err := k.run(ctx, "", args...)
	switch {
	case err == nil:
	case err.status == statusNotFound:
		return Secret{}, ErrNotStored
	default:
		return Secret{}, &KeychainError{Problem: err.problem}
	}
	// The tool prints the value and a line feed.
	text, ok := strings.CutPrefix(strings.TrimSuffix(out, "\n"), stored)
	if !ok {
		return Secret{}, ErrStoredMalformed
	}
	token, perr := Parse(text)
	if perr != nil {
		return Secret{}, ErrStoredMalformed
	}
	return token, nil
}

func (k *keychain) Save(ctx context.Context, token Secret) error {
	if token.IsZero() {
		return &KeychainError{Storing: true, Problem: "there is no token to store"}
	}
	// The command goes to the tool on standard input, so the token is in no
	// argument list. The tool reads its input like a shell line, which is
	// safe for a token and for the fixed words: neither can hold a quote, a
	// backslash or a space.
	line := `add-generic-password -U -s ` + service + ` -a ` + k.account + ` -l "` + label + `" -w "` + stored + token.Reveal() + `"`
	if k.file != "" {
		line += ` "` + k.file + `"`
	}
	if _, err := k.run(ctx, line+"\n", "-i"); err != nil {
		return &KeychainError{Storing: true, Problem: err.problem, Uncertain: err.started}
	}
	return nil
}

type toolError struct {
	problem string
	status  int
	started bool // the tool ran, so it may have done part of its work
}

// run executes the keychain tool. Its error output is discarded and its
// standard output is kept only up to the size of a token, so nothing the
// tool says reaches a message.
func (k *keychain) run(ctx context.Context, input string, args ...string) (string, *toolError) {
	ctx, cancel := context.WithTimeout(ctx, k.limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, k.tool, args...)
	cmd.Env = childEnvironment()
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	out := &bounded{max: outputLimit}
	cmd.Stdout = out
	cmd.WaitDelay = 2 * time.Second

	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil && out.overflow:
		return "", &toolError{problem: "the Keychain tool printed more than a token", started: true}
	case err == nil:
		return out.String(), nil
	case ctx.Err() != nil:
		return "", &toolError{problem: "the Keychain did not answer in time or the command was interrupted", started: true}
	case errors.As(err, &exit):
		return "", &toolError{problem: "the Keychain tool failed with status " + strconv.Itoa(exit.ExitCode()), status: exit.ExitCode(), started: true}
	case cmd.Process != nil:
		return "", &toolError{problem: "the Keychain tool did not finish properly", started: true}
	default:
		return "", &toolError{problem: "the Keychain tool " + k.tool + " could not be started"}
	}
}

// outputLimit is what the tool prints for the longest token, and one byte
// more to notice a longer output.
const outputLimit = len(stored) + maxLength + 2

// childEnvironment is the environment of this process without the token
// that the "env" store reads. The keychain tool has no use for it.
//
// The result is never nil. To os/exec a nil environment means that the child
// inherits everything, so the token would come back when it is the only
// variable there is.
func childEnvironment() []string {
	env := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, Variable+"=") {
			env = append(env, entry)
		}
	}
	return env
}

// bounded keeps the first max bytes that are written to it and counts
// nothing else, so a tool that prints without end costs no memory.
type bounded struct {
	strings.Builder
	max      int
	overflow bool
}

func (b *bounded) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); len(p) > room {
		b.overflow = true
		b.Builder.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return b.Builder.Write(p)
}
