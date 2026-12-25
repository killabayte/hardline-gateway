//go:build darwin || linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/credential"
)

// snapshotOf records everything doctor must leave alone: the directory, the
// file and the Keychain.
func snapshotOf(b *bench) string {
	b.t.Helper()
	info, err := os.Lstat(b.path)
	if err != nil {
		b.t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Dir(b.path))
	return read(b.t, b.path) + info.Mode().String() + info.ModTime().String() + b.kept() + strings.Repeat("+", b.vaults.saves) + strings.Repeat("e", len(entries))
}

func TestDoctor(t *testing.T) {
	content := document("keychain", actorID, map[string]entry{
		"other": {Repository: "workspace/other", RepositoryID: strings.ToUpper(otherID), Mode: "live", Allow: []string{"comment"}},
		"trial": {Repository: "Workspace/Disposable-Repo", RepositoryID: trialID},
	})
	b := newBench(t, content)
	b.keep(marker)
	t.Setenv(credential.Variable, stranger) // of the other store, and ignored
	before := snapshotOf(b)

	code, stdout, stderr := b.run("", "doctor")
	if code != exitOK || stderr != "" {
		t.Fatalf("doctor = %d, %q, %q", code, stdout, stderr)
	}
	want := "ok    configuration: " + b.path + "\n" +
		"ok    credential: a token is in the Keychain\n" +
		"ok    account: Bitbucket accepts the token for " + actorID + "\n" +
		"ok    repository other: workspace/other is readable and is " + strings.ToUpper(otherID) + " (live)\n" +
		"ok    repository trial: Workspace/Disposable-Repo is readable and is " + trialID + " (dry-run)\n" +
		"Every check passed. Nothing was changed.\n"
	if stdout != want {
		t.Errorf("doctor printed\n%s\nwant\n%s", stdout, want)
	}
	if got, want := b.forge.paths(t), []string{"/2.0/user", "/2.0/repositories/workspace/other", "/2.0/repositories/Workspace/Disposable-Repo"}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	for _, r := range b.forge.Requests() {
		if r.Authorization != "Bearer "+marker {
			t.Error("a request carried another token than the stored one")
		}
	}
	if snapshotOf(b) != before {
		t.Error("doctor changed the configuration or the Keychain")
	}
}

// A check that fails ends the checks that need it, and nothing is asked of
// the forge that could not change the result.
func TestDoctorStopsAtAFailedPrerequisite(t *testing.T) {
	bound := boundTrial("dry-run")
	for name, tc := range map[string]struct {
		content  string
		kept     string
		forge    func(*forge)
		want     string
		requests []string
	}{
		"a configuration that is not valid": {`{"account": {}}`, marker, nil, "FAIL  configuration: ", nil},
		"no token":                          {bound, "", nil, "FAIL  credential: no token is stored for this configuration in the Keychain. Run: hardline auth", nil},
		"an account that is not bound": {document("keychain", "", map[string]entry{"trial": {Repository: "workspace/disposable-repo"}}), marker, nil,
			"FAIL  account: it is not bound to its identity. Run: hardline auth", nil},
		"the token of another account": {bound, stranger, nil, "FAIL  account: the token belongs to another account", []string{"/2.0/user"}},
		"a token that is refused":      {bound, revoked, nil, "FAIL  account: Bitbucket did not accept the token (status 401)", []string{"/2.0/user"}},
		"a forge that fails":           {bound, marker, func(f *forge) { f.status["/2.0/user"] = 500 }, "FAIL  account: Bitbucket answered with an unexpected status (status 500)", []string{"/2.0/user"}},
		"a forge that redirects":       {bound, marker, func(f *forge) { f.status["/2.0/user"] = 307 }, "FAIL  account: Bitbucket answered with a redirect (status 307)", []string{"/2.0/user"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, tc.content)
			if tc.kept != "" {
				b.keep(tc.kept)
			}
			if tc.forge != nil {
				tc.forge(b.forge)
			}
			before := snapshotOf(b)
			code, stdout, stderr := b.run("", "doctor")
			if code != exitFailure || stderr != "" || !strings.Contains(stdout, tc.want) || !strings.Contains(stdout, "The checks after this one were not made") || strings.Contains(stdout, "repository trial") {
				t.Errorf("doctor = %d, %q, %q; want %q", code, stdout, stderr, tc.want)
			}
			if got := b.forge.paths(t); !slices.Equal(got, tc.requests) {
				t.Errorf("requests = %v, want %v", got, tc.requests)
			}
			if snapshotOf(b) != before {
				t.Error("doctor changed the configuration or the Keychain")
			}
		})
	}
}

// Each repository is checked on its own. One that is not bound is not asked
// for, and one whose name now leads to another repository fails even though
// the forge answers for that name.
func TestDoctorChecksEachRepository(t *testing.T) {
	b := newBench(t, document("keychain", actorID, map[string]entry{
		"a-moved":   {Repository: "workspace/moved", RepositoryID: trialID},
		"b-unbound": {Repository: "workspace/unbound"},
		"c-gone":    {Repository: "workspace/gone", RepositoryID: "{cccccccc-cccc-cccc-cccc-cccccccccccc}"},
		"d-denied":  {Repository: "workspace/denied", RepositoryID: "{dddddddd-dddd-dddd-dddd-dddddddddddd}"},
		"e-fine":    {Repository: "workspace/other", RepositoryID: otherID},
	}))
	b.keep(marker)
	b.forge.repositories["workspace/moved"] = strangerID // the name is taken by another repository now
	b.forge.repositories["workspace/unbound"] = trialID
	b.forge.status["/2.0/repositories/workspace/denied"] = 403
	before := snapshotOf(b)

	code, stdout, stderr := b.run("", "doctor")
	if code != exitFailure || stderr != "" {
		t.Fatalf("doctor = %d, %q, %q", code, stdout, stderr)
	}
	for _, want := range []string{
		"ok    account: ",
		"FAIL  repository a-moved: workspace/moved is another repository now than the one this configuration is bound to",
		"FAIL  repository b-unbound: workspace/unbound is not bound to its identity. Run: hardline auth",
		"FAIL  repository c-gone: workspace/gone: Bitbucket found nothing there (status 404)",
		"FAIL  repository d-denied: workspace/denied: Bitbucket denied the access (status 403)",
		"ok    repository e-fine: workspace/other is readable and is " + otherID + " (dry-run)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "Every check passed") || strings.Contains(stdout, "were not made") {
		t.Errorf("the summary is wrong:\n%s", stdout)
	}
	want := []string{"/2.0/user", "/2.0/repositories/workspace/moved", "/2.0/repositories/workspace/gone", "/2.0/repositories/workspace/denied", "/2.0/repositories/workspace/other"}
	if got := b.forge.paths(t); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if snapshotOf(b) != before {
		t.Error("doctor changed the configuration or the Keychain")
	}
}

func TestDoctorWithoutRepositories(t *testing.T) {
	b := newBench(t, document("env", actorID, nil))
	t.Setenv(credential.Variable, marker)
	b.keep(stranger) // of the other store, and ignored
	code, stdout, stderr := b.run("", "doctor")
	if code != exitOK || stderr != "" || !strings.Contains(stdout, "ok    credential: a token is in the environment variable HARDLINE_BITBUCKET_TOKEN") ||
		!strings.Contains(stdout, "ok    repositories: none is configured, so every access is denied") {
		t.Errorf("doctor = %d, %q, %q", code, stdout, stderr)
	}
	if len(b.vaults.opened) != 0 {
		t.Error("the Keychain was opened although the configuration selects the environment")
	}
	t.Setenv(credential.Variable, "")
	if code, stdout, _ := b.run("", "doctor"); code != exitFailure || !strings.Contains(stdout, "FAIL  credential: the environment variable HARDLINE_BITBUCKET_TOKEN is not set") {
		t.Errorf("doctor without the variable = %d, %q", code, stdout)
	}
	if got := b.forge.paths(t); !slices.Equal(got, []string{"/2.0/user"}) {
		t.Errorf("requests = %v, want one for the first run and none for the second", got)
	}
}

// With a bound account a repository is added with its identity, or not at
// all.
func TestInitBindsARepositoryWhenTheAccountIsBound(t *testing.T) {
	t.Run("added and bound", func(t *testing.T) {
		b := newBench(t, boundTrial("live"))
		b.keep(marker)
		code, stdout, stderr := b.run("", "init", "--repo", "second=Workspace/Other", "--allow", "comment")
		if code != exitOK || stderr != "" || !strings.Contains(stdout, "identity    "+otherID) || !strings.Contains(stdout, "mode        dry-run") || strings.Contains(stdout, "hardline auth") {
			t.Fatalf("init --repo = %d, %q, %q", code, stdout, stderr)
		}
		cfg := b.load()
		repositories := cfg.Repositories()
		if len(repositories) != 2 || repositories[0].Alias() != "second" || repositories[0].ID() != otherID || repositories[0].Mode() != "dry-run" || repositories[0].Name() != "Workspace/Other" {
			t.Errorf("repositories = %+v", repositories)
		}
		if repositories[1].Mode() != "live" || repositories[1].ID() != trialID {
			t.Errorf("the repository that was there = %+v", repositories[1])
		}
		if got, want := b.forge.paths(t), []string{"/2.0/user", "/2.0/repositories/Workspace/Other"}; !slices.Equal(got, want) {
			t.Errorf("requests = %v, want %v", got, want)
		}
		if b.vaults.saves != 0 {
			t.Error("init stored a token")
		}
	})
	sameIdentity := func(b *bench) { b.forge.repositories["workspace/alias-of-trial"] = trialID }
	for name, tc := range map[string]struct {
		kept     string
		prepare  func(*bench)
		repo     string
		want     string
		requests []string
	}{
		"no token":                     {"", nil, "second=workspace/other", "no token is stored for this configuration in the Keychain. Run: hardline auth", nil},
		"the token of another account": {stranger, nil, "second=workspace/other", "belongs to another account", []string{"/2.0/user"}},
		"a token that is refused":      {revoked, nil, "second=workspace/other", "the account was not verified: Bitbucket did not accept the token", []string{"/2.0/user"}},
		"a repository that is not there": {marker, nil, "second=workspace/missing", "the repository workspace/missing was not verified: Bitbucket found nothing there (status 404)",
			[]string{"/2.0/user", "/2.0/repositories/workspace/missing"}},
		"a forge that redirects": {marker, func(b *bench) { b.forge.status["/2.0/repositories/workspace/other"] = 301 }, "second=workspace/other", "does not follow",
			[]string{"/2.0/user", "/2.0/repositories/workspace/other"}},
		"an alias that is taken":     {marker, nil, "trial=workspace/other", "already configured", nil},
		"a repository that is there": {marker, nil, "second=Workspace/Disposable-Repo", `already configured as "trial"`, nil},
		"another name for one that is there": {marker, sameIdentity, "second=workspace/alias-of-trial", `by the identity of the one already configured as "trial"`,
			[]string{"/2.0/user", "/2.0/repositories/workspace/alias-of-trial"}},
	} {
		t.Run(name, func(t *testing.T) {
			content := boundTrial("live")
			b := newBench(t, content)
			if tc.kept != "" {
				b.keep(tc.kept)
			}
			if tc.prepare != nil {
				tc.prepare(b)
			}
			code, stdout, stderr := b.run("", "init", "--repo", tc.repo)
			if code != exitFailure || stdout != "" || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "Nothing was changed.") {
				t.Errorf("init --repo = %d, %q, %q; want a refusal with %q", code, stdout, stderr, tc.want)
			}
			if read(t, b.path) != content {
				t.Error("the configuration was changed")
			}
			if got := b.forge.paths(t); !slices.Equal(got, tc.requests) {
				t.Errorf("requests = %v, want %v", got, tc.requests)
			}
		})
	}
	t.Run("the configuration changed meanwhile", func(t *testing.T) {
		for _, during := range []string{"/2.0/user", "/2.0/repositories/workspace/other"} {
			b := newBench(t, boundTrial("dry-run"))
			b.keep(marker)
			edited := document("keychain", actorID, map[string]entry{"trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID, Allow: []string{"decline"}, Disclosure: true}})
			b.forge.before = func(path string) {
				if path == during {
					b.write(edited)
				}
			}
			code, stdout, stderr := b.run("", "init", "--repo", "second=workspace/other")
			if code != exitFailure || stdout != "" || !strings.Contains(stderr, "changed while the command was working") || !strings.Contains(stderr, "Run the command again.") {
				t.Errorf("init --repo = %d, %q, %q", code, stdout, stderr)
			}
			if read(t, b.path) != edited {
				t.Error("the edited configuration was changed")
			}
		}
	})
	t.Run("the account is not bound: no request, no Keychain", func(t *testing.T) {
		b := newBench(t, document("keychain", "", nil))
		b.keep(marker)
		code, stdout, stderr := b.run("", "init", "--repo", "trial=workspace/disposable-repo")
		if code != exitOK || stderr != "" || !strings.Contains(stdout, "identity    not bound yet") || !strings.Contains(stdout, "Run: hardline auth") {
			t.Fatalf("init --repo = %d, %q, %q", code, stdout, stderr)
		}
		if len(b.forge.paths(t)) != 0 || len(b.vaults.opened) != 0 {
			t.Error("the forge or the Keychain was asked")
		}
		if _, repositories := b.identities(); repositories["trial"] != "" {
			t.Errorf("repositories = %v", repositories)
		}
	})
}

// dashed is a token that begins with a dash, which the rule for tokens
// permits.
const dashed = "-" + marker

// The commands of the released executable, where no stand-in can be put in:
// what they do before the first request.
func TestAuthAndDoctorOfTheExecutable(t *testing.T) {
	if _, err := credential.Parse(dashed); err != nil {
		t.Fatalf("the dashed token is not a token: %v", err)
	}
	isolate(t)
	path := configPath(t)
	if code, _, stderr := command("init", "--config", path, "--repo", "trial=workspace/disposable-repo"); code != exitOK {
		t.Fatalf("init = %d, %q", code, stderr)
	}
	created := read(t, path)
	execute := func(stdin string, env []string, args ...string) (int, string, string) {
		cmd := exec.Command(binary, args...)
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Env = append(os.Environ(), env...)
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		if _, ok := err.(*exec.ExitError); err != nil && !ok {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errs.String()
	}
	env := document("env", "", map[string]entry{"trial": {Repository: "workspace/disposable-repo"}})
	envPath := filepath.Join(filepath.Dir(path), "env.json")
	if err := os.WriteFile(envPath, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	// Where there is no Keychain the command stops before it asks for a
	// token: the store that the configuration selects cannot be used.
	onKeychain := func(want string) string {
		if runtime.GOOS != "darwin" {
			return "the Keychain store needs macOS"
		}
		return want
	}
	for name, tc := range map[string]struct {
		stdin string
		env   []string
		args  []string
		code  int
		want  string
	}{
		"the token as an argument":          {"", nil, []string{"auth", marker}, exitUsage, "auth: it takes no argument"},
		"the token after the configuration": {"", nil, []string{"auth", "--config", path, marker}, exitUsage, "auth: it takes no argument"},
		"the token after a joined flag":     {"", nil, []string{"auth", "--config=" + path, marker}, exitUsage, "auth: it takes no argument"},
		"the token after two dashes":        {"", nil, []string{"auth", "--", marker}, exitUsage, "auth: it takes no argument"},
		"a token flag":                      {"", nil, []string{"auth", "--token", marker}, exitUsage, "its only option is --config PATH"},
		"a joined token flag":               {"", nil, []string{"auth", "--token=" + marker}, exitUsage, "its only option is --config PATH"},
		// A token may begin with a dash, and then it looks like an option.
		"a token that begins with a dash":            {"", nil, []string{"auth", dashed}, exitUsage, "its only option is --config PATH"},
		"such a token after the configuration":       {"", nil, []string{"auth", "--config", path, dashed}, exitUsage, "its only option is --config PATH"},
		"a token that begins with two dashes":        {"", nil, []string{"auth", "-" + dashed}, exitUsage, "its only option is --config PATH"},
		"a token with a sign of equality":            {"", nil, []string{"auth", dashed + "=="}, exitUsage, "its only option is --config PATH"},
		"a token as a second configuration":          {"", nil, []string{"auth", "--config", path, "--config", marker}, exitUsage, "--config is given more than once"},
		"a token as a second, joined configuration":  {"", nil, []string{"auth", "--config=" + path, "--config=" + marker}, exitUsage, "--config is given more than once"},
		"a token as a second configuration, dashed":  {"", nil, []string{"auth", "--config", path, "-config", dashed}, exitUsage, "--config is given more than once"},
		"a token before a configuration without one": {"", nil, []string{"auth", marker, "--config"}, exitUsage, "auth: it takes no argument"},
		"an empty configuration path":                {marker, nil, []string{"auth", "--config", ""}, exitUsage, "--config needs a path"},
		"an empty, joined configuration path":        {marker, nil, []string{"auth", "--config="}, exitUsage, "--config needs a path"},
		"a configuration without a path":             {marker, nil, []string{"auth", "--config"}, exitUsage, "--config needs a path"},
		"the configuration twice":                    {marker, nil, []string{"auth", "--config", path, "--config", path}, exitUsage, "given more than once"},
		"no configuration":                           {marker, nil, []string{"auth", "--config", path + ".missing"}, exitFailure, "does not exist"},
		"a malformed token on standard input":        {"not a token\n", nil, []string{"auth", "--config", path}, exitFailure, onKeychain("not a well-formed token")},
		"nothing on standard input":                  {"", nil, []string{"auth", "--config", path}, exitFailure, onKeychain("no token was given")},
		"two lines on standard input":                {marker + "\n" + stranger + "\n", nil, []string{"auth", "--config", path}, exitFailure, onKeychain("not a well-formed token")},
		"the environment store without a token":      {marker, []string{credential.Variable + "="}, []string{"auth", "--config", envPath}, exitFailure, "HARDLINE_BITBUCKET_TOKEN is not set"},
		"the environment store, malformed":           {"", []string{credential.Variable + "=" + marker + " "}, []string{"auth", "--config", envPath}, exitFailure, "not a well-formed token"},
		"doctor with an argument":                    {"", nil, []string{"doctor", "now"}, exitUsage, "doctor: it takes no argument"},
		"doctor with an empty path":                  {"", nil, []string{"doctor", "--config", ""}, exitUsage, "--config needs a path"},
		"a token in place of the command":            {"", nil, []string{marker}, exitUsage, "there is no such command"},
		"a dashed token in place of the command":     {"", nil, []string{dashed, "auth"}, exitUsage, "there is no such command"},
		"doctor with a token":                        {"", nil, []string{"doctor", marker}, exitUsage, "doctor: it takes no argument"},
		"doctor with a token after the path":         {"", nil, []string{"doctor", "--config", path, marker}, exitUsage, "doctor: it takes no argument"},
		"doctor with a dashed token":                 {"", nil, []string{"doctor", dashed}, exitUsage, "its only option is --config PATH"},
		"doctor with a token flag":                   {"", nil, []string{"doctor", "--token=" + marker}, exitUsage, "its only option is --config PATH"},
		"doctor with a token as a second path":       {"", nil, []string{"doctor", "--config", path, "--config", marker}, exitUsage, "--config is given more than once"},
		"doctor with a dashed token, joined":         {"", nil, []string{"doctor", "--config=" + path, "--config=" + dashed}, exitUsage, "--config is given more than once"},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := execute(tc.stdin, tc.env, tc.args...)
			if code != tc.code || stdout != "" || !strings.Contains(stderr, tc.want) {
				t.Errorf("%v = %d, %q, %q; want %d and %q", tc.args[:1], code, stdout, stderr, tc.code, tc.want)
			}
			for _, secret := range []string{marker, stranger, marker[:20], marker[len(marker)-20:]} {
				if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) {
					t.Errorf("the output repeats a token:\n%s%s", stdout, stderr)
				}
			}
		})
	}
	t.Run("help is still help", func(t *testing.T) {
		for _, args := range [][]string{{"auth", "-h"}, {"auth", "--help"}, {"doctor", "-h"}, {"doctor", "--config", path, "--help"}} {
			code, stdout, stderr := execute("", nil, args...)
			if code != exitOK || stdout != "" || !strings.Contains(stderr, "Usage:") || strings.Contains(stderr, "hardline: ") {
				t.Errorf("%v = %d, %q, %q", args, code, stdout, stderr)
			}
		}
	})
	t.Run("doctor reports what it finds and reads only", func(t *testing.T) {
		code, stdout, stderr := execute("", []string{credential.Variable + "="}, "doctor", "--config", envPath)
		if code != exitFailure || stderr != "" || !strings.Contains(stdout, "ok    configuration: "+envPath) || !strings.Contains(stdout, "FAIL  credential: the environment variable HARDLINE_BITBUCKET_TOKEN is not set") {
			t.Errorf("doctor = %d, %q, %q", code, stdout, stderr)
		}
		code, stdout, _ = execute("", []string{credential.Variable + "=" + marker}, "doctor", "--config", envPath)
		if code != exitFailure || !strings.Contains(stdout, "ok    credential: ") || !strings.Contains(stdout, "FAIL  account: it is not bound to its identity. Run: hardline auth") {
			t.Errorf("doctor with a token and no binding = %d, %q", code, stdout)
		}
		code, stdout, _ = execute("", nil, "doctor", "--config", path+".missing")
		if code != exitFailure || !strings.Contains(stdout, "FAIL  configuration: ") || !strings.Contains(stdout, "hardline init") {
			t.Errorf("doctor without a configuration = %d, %q", code, stdout)
		}
		absent(t, path+".missing")
	})
	if read(t, path) != created || read(t, envPath) != env {
		t.Error("a configuration was changed")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 2 {
		t.Errorf("the directory holds %d files, want the two configurations", len(entries))
	}
}
