//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/config"
)

// at runs one command for the configuration at path, against the forge and
// the Keychain of the bench.
func (b *bench) at(path, stdin string, args ...string) (code int, stdout, stderr string) {
	b.t.Helper()
	var out, errs bytes.Buffer
	p := &program{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errs, network: b.forge.Network, keychain: b.vaults.open, journal: noJournal}
	code = p.run(append(args, "--config", path))
	stdout, stderr = out.String(), errs.String()
	for _, secret := range secrets {
		if strings.Contains(stdout+stderr, secret) {
			b.t.Errorf("%v shows %q:\n%s%s", args, secret, stdout, stderr)
		}
	}
	return code, stdout, stderr
}

// The token is stored for a place. When the path of the configuration leads
// to another place by the time the token would be stored, nothing is stored
// and nothing is written, although the configuration there says the same.
func TestAuthRefusesAPathThatLeadsElsewhere(t *testing.T) {
	for _, command := range []string{"auth", "init --repo"} {
		t.Run(command, func(t *testing.T) {
			content, args := unboundTwo(), []string{"auth"}
			if command != "auth" {
				content, args = boundTrial("dry-run"), []string{"init", "--repo", "second=workspace/other"}
			}
			root := t.TempDir()
			first, second, link := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "current")
			for _, dir := range []string{first, second} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(first, link); err != nil {
				t.Fatal(err)
			}
			b := &bench{t: t, path: filepath.Join(link, "config.json"), vaults: &vaults{tokens: map[string]string{}}}
			b.forge = startForge(t, map[string]string{"workspace/disposable-repo": trialID, "workspace/other": otherID})
			// Each place has a token of its own, as after an earlier auth.
			// For auth it is another one than the token that is entered.
			kept := earlier
			if command != "auth" {
				kept = marker
			}
			for _, dir := range []string{first, second} {
				location, err := config.Location(filepath.Join(dir, "config.json"))
				if err != nil {
					t.Fatal(err)
				}
				b.vaults.tokens[location] = kept
			}
			stored := fmt.Sprint(b.vaults.tokens)
			// While the forge answers, the link is turned to the other place.
			b.forge.before = func(path string) {
				if path != "/2.0/user" {
					return
				}
				if err := os.Remove(link); err != nil {
					t.Error(err)
				}
				if err := os.Symlink(second, link); err != nil {
					t.Error(err)
				}
			}

			code, stdout, stderr := b.at(b.path, marker+"\n", args...)
			if code != exitFailure || stdout != "" || !strings.Contains(stderr, "the path leads to another place now") || !strings.Contains(stderr, "Nothing was changed. Run the command again.") {
				t.Fatalf("%s = %d, %q, %q", command, code, stdout, stderr)
			}
			for _, dir := range []string{first, second} {
				if read(t, filepath.Join(dir, "config.json")) != content {
					t.Errorf("the configuration in %s was changed", filepath.Base(dir))
				}
				if entries, _ := os.ReadDir(dir); len(entries) != 1 {
					t.Errorf("%s holds %d files", filepath.Base(dir), len(entries))
				}
			}
			if b.vaults.saves != 0 || fmt.Sprint(b.vaults.tokens) != stored {
				t.Error("a token was stored")
			}
		})
	}
}

// One file is one configuration with one token, however its name is
// spelled, and two files are two. Whether "CONFIG.JSON" is another spelling
// of "config.json" or another file is for the volume to say.
func TestTheTokenBelongsToTheFileHoweverItIsSpelled(t *testing.T) {
	b := newBench(t, unboundTwo())
	dir := filepath.Dir(b.path)
	capitals := filepath.Join(filepath.Dir(dir), "HARDLINE", "CONFIG.JSON")
	sameFile := func() bool {
		a, err1 := os.Stat(b.path)
		c, err2 := os.Stat(capitals)
		return err1 == nil && err2 == nil && os.SameFile(a, c)
	}

	if !sameFile() {
		// Two spellings are two files here. The second gets a token of its
		// own and never the one of the first.
		capitals = filepath.Join(dir, "CONFIG.JSON")
		if err := os.WriteFile(capitals, []byte(unboundTwo()), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := b.at(b.path, marker+"\n", "auth"); code != exitOK {
			t.Fatalf("auth = %d, %q", code, stderr)
		}
		before := len(b.forge.paths(t))
		code, stdout, _ := b.at(capitals, "", "doctor")
		if code != exitFailure || !strings.Contains(stdout, "FAIL  credential: no token is stored for this configuration") {
			t.Errorf("doctor of the other file = %d, %q", code, stdout)
		}
		if len(b.forge.paths(t)) != before || len(b.vaults.tokens) != 1 {
			t.Error("the other file used the token of the first, or a request was made")
		}
		if read(t, capitals) != unboundTwo() {
			t.Error("the other file was changed")
		}
		return
	}

	// The same file under another spelling: one token, found either way.
	if code, _, stderr := b.at(capitals, marker+"\n", "auth"); code != exitOK {
		t.Fatalf("auth through the other spelling = %d, %q", code, stderr)
	}
	if len(b.vaults.tokens) != 1 || b.kept() != marker {
		t.Fatalf("the Keychain holds %d tokens, and the one of the file is there: %v", len(b.vaults.tokens), b.kept() == marker)
	}
	for _, path := range []string{b.path, capitals, filepath.Join(dir, "Config.Json")} {
		code, stdout, stderr := b.at(path, "", "doctor")
		if code != exitOK || !strings.Contains(stdout, "Every check passed.") {
			t.Errorf("doctor through %s = %d, %q, %q", filepath.Base(path), code, stdout, stderr)
		}
	}
	if code, _, stderr := b.at(capitals, "", "init", "--repo", "third=workspace/third"); code != exitFailure || !strings.Contains(stderr, "status 404") {
		t.Errorf("init --repo through the other spelling = %d, %q", code, stderr)
	}
	b.forge.repositories["workspace/third"] = "{cccccccc-dddd-eeee-ffff-000000000000}"
	if code, _, stderr := b.at(capitals, "", "init", "--repo", "third=workspace/third"); code != exitOK {
		t.Errorf("init --repo through the other spelling = %d, %q", code, stderr)
	}
	// The file kept its name through every write, and so its token.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		t.Errorf("the directory holds %d entries, the first is %q", len(entries), entries[0].Name())
	}
	if len(b.vaults.tokens) != 1 || len(b.load().Repositories()) != 3 {
		t.Errorf("after the writes there are %d tokens and %d repositories", len(b.vaults.tokens), len(b.load().Repositories()))
	}
}

// A configuration that was written and could not be read back was changed
// all the same, and no command says that nothing was.
func TestAWrittenConfigurationIsNeverReportedAsUnchanged(t *testing.T) {
	unverified := fmt.Errorf("%w: configuration PATH: is not owned by the current user", config.ErrUnverified)
	for name, tc := range map[string]struct {
		report func(*program) int
		want   []string
	}{
		"auth with the Keychain": {func(p *program) int { return p.notBound(unverified, true, true) },
			[]string{"was written, but it could not be read back", "The token is stored in the Keychain and the identities are written to the configuration.", "hardline doctor"}},
		"auth with the environment store": {func(p *program) int { return p.notBound(unverified, false, false) },
			[]string{"was written, but it could not be read back", "The identities are written to the configuration.", "hardline doctor"}},
		"init --repo": {func(p *program) int { return p.refused(unverified) },
			[]string{"was written, but it could not be read back", "The configuration was changed. Check it with: hardline doctor"}},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errs bytes.Buffer
			code := tc.report(&program{stdout: &out, stderr: &errs})
			said := errs.String()
			if code != exitFailure || out.Len() != 0 {
				t.Errorf("the report = %d, %q, %q", code, out.String(), said)
			}
			for _, want := range tc.want {
				if !strings.Contains(said, want) {
					t.Errorf("the report lacks %q:\n%s", want, said)
				}
			}
			for _, wrong := range []string{"Nothing was changed", "was not changed", "was not updated", "Keychain may hold"} {
				if strings.Contains(said, wrong) {
					t.Errorf("the report says %q:\n%s", wrong, said)
				}
			}
		})
	}
	// The other outcomes keep their own words.
	var errs bytes.Buffer
	p := &program{stderr: &errs}
	p.notBound(errors.New("cannot write in the configuration directory"), true, true)
	if said := errs.String(); !strings.Contains(said, "the token is stored in the Keychain, but the configuration was not updated") {
		t.Errorf("a failure before the write = %q", said)
	}
	errs.Reset()
	p.notBound(fmt.Errorf("configuration PATH: %w", config.ErrChanged), false, false)
	if said := errs.String(); !strings.Contains(said, "Nothing was changed. Run the command again.") {
		t.Errorf("a refusal = %q", said)
	}
}
