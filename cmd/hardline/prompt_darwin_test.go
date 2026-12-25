package main

import (
	"os"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/term"
)

// The released executable at a real terminal. Nothing that is typed here is
// a token, so the command ends before it could ask Bitbucket or the
// Keychain for anything. However it ends, the terminal is as it was before.
func TestThePromptOfTheExecutableGivesTheTerminalBack(t *testing.T) {
	isolate(t)
	path := configPath(t)
	if code, _, stderr := command("init", "--config", path, "--repo", "trial=workspace/disposable-repo"); code != exitOK {
		t.Fatalf("init = %d, %q", code, stderr)
	}
	created := read(t, path)
	for name, tc := range map[string]struct {
		act  func(cmd *exec.Cmd, holder *os.File) error
		want string
	}{
		"a signal to end":           {func(cmd *exec.Cmd, _ *os.File) error { return cmd.Process.Signal(syscall.SIGTERM) }, "the command was interrupted"},
		"an interrupt from outside": {func(cmd *exec.Cmd, _ *os.File) error { return cmd.Process.Signal(syscall.SIGINT) }, "the command was interrupted"},
		"a hangup":                  {func(cmd *exec.Cmd, _ *os.File) error { return cmd.Process.Signal(syscall.SIGHUP) }, "the command was interrupted"},
		"Ctrl-C at the prompt":      {func(_ *exec.Cmd, holder *os.File) error { _, err := holder.Write([]byte("typed\x03")); return err }, "the prompt was interrupted"},
		"Enter alone":               {func(_ *exec.Cmd, holder *os.File) error { _, err := holder.Write([]byte("\r")); return err }, "no token was given"},
		"text that is no token": {func(_ *exec.Cmd, holder *os.File) error {
			_, err := holder.Write([]byte("typed and never shown\r"))
			return err
		}, "not a well-formed token"},
	} {
		t.Run(name, func(t *testing.T) {
			holder, input := terminal(t)
			fd := int(input.Fd())
			before, err := term.GetState(fd)
			if err != nil {
				t.Fatal(err)
			}
			var screen shared
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := holder.Read(buf)
					screen.Write(buf[:n])
					if err != nil {
						return
					}
				}
			}()

			var out, errs shared
			cmd := exec.Command(binary, "auth", "--config", path)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = input, &out, &errs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(errs.String(), prompt) {
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					t.Fatalf("no prompt appeared: %q", errs.String())
				}
				time.Sleep(time.Millisecond)
			}
			if during, err := term.GetState(fd); err != nil || reflect.DeepEqual(during, before) {
				t.Errorf("the terminal is as it was while the token is typed (%v)", err)
			}
			if err := tc.act(cmd, holder); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				cmd.Process.Kill()
				t.Fatal("the command did not end")
			}
			if code := cmd.ProcessState.ExitCode(); code != exitFailure || out.String() != "" || !strings.Contains(errs.String(), tc.want) || !strings.Contains(errs.String(), "Nothing was changed.") {
				t.Errorf("auth = %d, %q, %q; want a refusal with %q", code, out.String(), errs.String(), tc.want)
			}
			if after, err := term.GetState(fd); err != nil || !reflect.DeepEqual(after, before) {
				t.Errorf("the terminal was not put back as it was (%v)", err)
			}
			if shown := screen.String(); shown != "" || strings.Contains(errs.String(), "typed") {
				t.Errorf("the terminal showed %q, or the command repeated what was typed", shown)
			}
			input.Close()
			holder.Close()
		})
	}
	if read(t, path) != created {
		t.Error("the configuration was changed")
	}
}
