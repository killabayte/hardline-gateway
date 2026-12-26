//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/killabayte/hardline-gateway/internal/bitbucket/bitbuckettest"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/credential"
)

// Two accounts on the stand-in for the forge, each with its token.
const (
	marker   = "ATATT3xHARDLINE-MARKER-kV7qZ2mN8pL4wX9c_Rt5.Yb~Hs+Jd/Ef=="
	stranger = "ATATT3xHARDLINE-STRANGER-0123456789abcdefghijklmnopqrstu"
	earlier  = "ATATT3xHARDLINE-EARLIER-zyxwvutsrqponmlkjihgfedcba987654"
	revoked  = "ATATT3xHARDLINE-REVOKED-000000000000000000000000000000"

	actorID    = "{11111111-2222-3333-4444-555555555555}"
	strangerID = "{99999999-8888-7777-6666-555555555555}"
	trialID    = "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"
	otherID    = "{bbbbbbbb-cccc-dddd-eeee-ffffffffffff}"
	remoteText = "REMOTE-TEXT-that-the-forge-sent"
)

// secrets are the texts that no output of a command may hold.
var secrets = func() []string {
	out := []string{"REMOTE-TEXT", "elsewhere.example"}
	for _, token := range []string{marker, stranger, earlier, revoked} {
		out = append(out, token, token[:20],
			base64.StdEncoding.EncodeToString([]byte(token))[:24],
			base64.StdEncoding.EncodeToString([]byte("x:" + token))[4:28],
			base64.StdEncoding.EncodeToString([]byte("Bearer " + token))[12:36])
	}
	return out
}()

// forge is a stand-in for Bitbucket Cloud with two accounts and some
// repositories. Everything it sends besides the identities is hostile text.
type forge struct {
	*bitbuckettest.Fixture
	mu           sync.Mutex
	repositories map[string]string // WORKSPACE/NAME in lower case to its identity
	status       map[string]int    // a path to the status it answers with
	before       func(path string) // runs before each answer
	more         map[string]string // further tokens of the first account
}

func startForge(t *testing.T, repositories map[string]string) *forge {
	t.Helper()
	f := &forge{repositories: repositories, status: map[string]int{}}
	f.Fixture = bitbuckettest.Start(t, "api.bitbucket.org", http.HandlerFunc(f.serve))
	return f
}

func (f *forge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	before, status := f.before, f.status[r.URL.Path]
	f.mu.Unlock()
	if before != nil {
		before(r.URL.Path)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	hostile := `{"type": "error", "error": {"message": "` + remoteText + ` ` + r.Header.Get("Authorization") + `"}}`
	accounts := map[string]string{"Bearer " + marker: actorID, "Bearer " + stranger: strangerID}
	f.mu.Lock()
	for token := range f.more {
		accounts["Bearer "+token] = actorID
	}
	f.mu.Unlock()
	account, known := accounts[r.Header.Get("Authorization")]
	switch {
	case status != 0:
		w.Header().Set("Location", "https://elsewhere.example/?"+r.Header.Get("Authorization"))
		w.WriteHeader(status)
		io.WriteString(w, hostile)
	case !known:
		w.WriteHeader(401)
		io.WriteString(w, hostile)
	case r.URL.Path == "/2.0/user":
		fmt.Fprintf(w, `{"type": "user", "uuid": %q, "display_name": %q, "links": {"self": {"href": "https://elsewhere.example/"}}}`, strings.ToUpper(account), remoteText)
	case strings.HasPrefix(r.URL.Path, "/2.0/repositories/"):
		name := strings.TrimPrefix(r.URL.Path, "/2.0/repositories/")
		f.mu.Lock()
		id, ok := f.repositories[strings.ToLower(name)]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, hostile)
			return
		}
		fmt.Fprintf(w, `{"type": "repository", "uuid": %q, "full_name": %q, "description": %q}`, strings.ToUpper(id), name, remoteText)
	default:
		w.WriteHeader(404)
		io.WriteString(w, hostile)
	}
}

// paths returns the requests that arrived, as "METHOD PATH", after checking
// that each was a GET for the origin.
func (f *forge) paths(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, r := range f.Requests() {
		if r.Method != "GET" || r.Host != "api.bitbucket.org" || r.ServerName != "api.bitbucket.org" {
			t.Errorf("a request arrived as %s for %s", r.Method, r.Host)
		}
		out = append(out, r.URI)
	}
	for _, address := range f.Dials() {
		if address != "api.bitbucket.org:443" {
			t.Errorf("a connection was opened to %s", address)
		}
	}
	return out
}

// vaults stands in for the Keychain: one token for each location of a
// configuration.
type vaults struct {
	mu     sync.Mutex
	tokens map[string]string
	opened []string
	saves  int
	loads  int
	// save, when set, decides the outcome of a store. It runs where the
	// Keychain would: under the lock of the configuration.
	save func(location string) error
}

type vault struct {
	all      *vaults
	location string
}

func (v *vaults) open(location string) (credential.Vault, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.tokens == nil {
		v.tokens = map[string]string{}
	}
	v.opened = append(v.opened, location)
	return &vault{v, location}, nil
}

func (v *vault) Load(context.Context) (credential.Secret, error) {
	v.all.mu.Lock()
	defer v.all.mu.Unlock()
	v.all.loads++
	text, ok := v.all.tokens[v.location]
	if !ok {
		return credential.Secret{}, credential.ErrNotStored
	}
	return credential.Parse(text)
}

func (v *vault) Save(_ context.Context, token credential.Secret) error {
	v.all.mu.Lock()
	save := v.all.save
	v.all.mu.Unlock()
	if save != nil {
		if err := save(v.location); err != nil {
			return err
		}
	}
	v.all.mu.Lock()
	defer v.all.mu.Unlock()
	v.all.saves++
	v.all.tokens[v.location] = token.Reveal()
	return nil
}

// bench is one configuration file with a forge and a Keychain to run
// commands against.
type bench struct {
	t      *testing.T
	path   string
	forge  *forge
	vaults *vaults
}

type entry struct {
	Repository   string   `json:"repository"`
	RepositoryID string   `json:"repository_id"`
	Mode         string   `json:"mode"`
	Allow        []string `json:"allow"`
	Disclosure   bool     `json:"disclosure"`
}

func document(store, actor string, repositories map[string]entry) string {
	if repositories == nil {
		repositories = map[string]entry{}
	}
	for alias, e := range repositories {
		if e.Mode == "" {
			e.Mode = "dry-run"
		}
		if e.Allow == nil {
			e.Allow = []string{"comment", "approve"}
		}
		repositories[alias] = e
	}
	data, err := json.MarshalIndent(map[string]any{
		"account":      map[string]string{"provider": "bitbucket-cloud", "actor_id": actor, "credential": store},
		"repositories": repositories,
	}, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

// newBench writes a private configuration and starts a forge that knows two
// repositories.
func newBench(t *testing.T, content string) *bench {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "hardline")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b := &bench{t: t, path: filepath.Join(dir, "config.json"), vaults: &vaults{tokens: map[string]string{}}}
	b.write(content)
	b.forge = startForge(t, map[string]string{"workspace/disposable-repo": trialID, "workspace/other": otherID})
	return b
}

func (b *bench) write(content string) {
	b.t.Helper()
	if err := os.WriteFile(b.path, []byte(content), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) location() string {
	b.t.Helper()
	location, err := config.Location(b.path)
	if err != nil {
		b.t.Fatal(err)
	}
	return location
}

// keep puts a token in the Keychain for this configuration.
func (b *bench) keep(token string) { b.vaults.tokens[b.location()] = token }

func (b *bench) kept() string { return b.vaults.tokens[b.location()] }

// run executes one command for this configuration. Whatever the command
// does, neither its output nor the configuration may hold a token or a text
// that the forge sent.
func (b *bench) run(stdin string, args ...string) (code int, stdout, stderr string) {
	b.t.Helper()
	var out, errs bytes.Buffer
	p := &program{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errs, network: b.forge.Network, keychain: b.vaults.open, journal: noJournal}
	code = p.run(append(args, "--config", b.path))
	stdout, stderr = out.String(), errs.String()
	if testing.Verbose() {
		b.t.Logf("$ hardline %s\n%s%s(exit status %d)", strings.Join(args, " "), stdout, stderr, code)
	}
	held := stdout + stderr
	if data, err := os.ReadFile(b.path); err == nil {
		held += string(data)
	}
	for _, secret := range secrets {
		if strings.Contains(held, secret) {
			b.t.Errorf("%v shows %q:\n%s%s", args, secret, stdout, stderr)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(b.path))
	if len(entries) > 1 {
		b.t.Errorf("%v left %d files beside the configuration", args, len(entries)-1)
	}
	return code, stdout, stderr
}

func (b *bench) load() *config.Config {
	b.t.Helper()
	cfg, err := config.Load(b.path)
	if err != nil {
		b.t.Fatalf("the configuration does not load: %v", err)
	}
	return cfg
}

func (b *bench) identities() (account string, repositories map[string]string) {
	cfg := b.load()
	repositories = map[string]string{}
	for _, r := range cfg.Repositories() {
		repositories[r.Alias()] = r.ID()
	}
	return cfg.Account().ActorID(), repositories
}

func unboundTwo() string {
	return document("keychain", "", map[string]entry{
		"other": {Repository: "Workspace/Other", Allow: []string{"comment"}},
		"trial": {Repository: "workspace/disposable-repo", Disclosure: true},
	})
}

func boundTrial(mode string) string {
	return document("keychain", actorID, map[string]entry{"trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID, Mode: mode, Disclosure: true}})
}

func TestAuthStoresTheTokenAndBindsWhatIsNotBound(t *testing.T) {
	b := newBench(t, unboundTwo())
	// A token in the environment belongs to the other store and is ignored.
	t.Setenv(credential.Variable, stranger)

	code, stdout, stderr := b.run(marker+"\n", "auth")
	if code != exitOK || stderr != "" {
		t.Fatalf("auth = %d, %q, %q", code, stdout, stderr)
	}
	for _, want := range []string{
		"Bitbucket accepts the token for the account " + actorID,
		"The token is stored in the Keychain, for the configuration " + b.path,
		"Bound the account to that identity.",
		`Bound repository "other" (Workspace/Other) to ` + otherID,
		`Bound repository "trial" (workspace/disposable-repo) to ` + trialID,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the output lacks %q:\n%s", want, stdout)
		}
	}
	if b.kept() != marker || b.vaults.saves != 1 || b.vaults.loads != 0 {
		t.Errorf("the Keychain was stored to %d times and read %d times, and holds the token: %v", b.vaults.saves, b.vaults.loads, b.kept() == marker)
	}
	account, repositories := b.identities()
	if account != actorID || repositories["trial"] != trialID || repositories["other"] != otherID {
		t.Errorf("identities = %s, %v", account, repositories)
	}
	cfg := b.load()
	for _, r := range cfg.Repositories() {
		if r.Mode() != config.ModeDryRun {
			t.Errorf("repository %s is in mode %s after its first binding", r.Alias(), r.Mode())
		}
	}
	if got, want := b.forge.paths(t), []string{"/2.0/user", "/2.0/repositories/Workspace/Other", "/2.0/repositories/workspace/disposable-repo"}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	for _, r := range b.forge.Requests() {
		if r.Authorization != "Bearer "+marker {
			t.Error("a request carried another token than the one that was entered")
		}
	}
}

// One repository cannot be read: the rest is done and said, and the command
// fails.
func TestAuthBindsWhatItCanAndSaysWhatItCouldNot(t *testing.T) {
	b := newBench(t, document("keychain", "", map[string]entry{
		"missing": {Repository: "workspace/missing"},
		"trial":   {Repository: "workspace/disposable-repo"},
		"denied":  {Repository: "workspace/denied"},
	}))
	b.forge.status["/2.0/repositories/workspace/denied"] = 403

	code, stdout, stderr := b.run(marker, "auth")
	if code != exitFailure {
		t.Fatalf("auth = %d, %q, %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, `Bound repository "trial"`) || strings.Contains(stdout, "missing") {
		t.Errorf("stdout = %q", stdout)
	}
	for _, want := range []string{
		`repository "missing" (workspace/missing) was not bound: Bitbucket found nothing there (status 404)`,
		`repository "denied" (workspace/denied) was not bound: Bitbucket denied the access (status 403)`,
		"run hardline auth again",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	account, repositories := b.identities()
	if account != actorID || repositories["trial"] != trialID || repositories["missing"] != "" || repositories["denied"] != "" {
		t.Errorf("identities = %s, %v", account, repositories)
	}
	if b.kept() != marker {
		t.Error("the verified token was not stored")
	}
}

// A refusal before anything is stored leaves the earlier token and the
// configuration exactly as they were.
func TestAuthRefusesAndChangesNothing(t *testing.T) {
	sameIdentity := func(f *forge) { f.repositories["workspace/other"] = trialID }
	for name, tc := range map[string]struct {
		content  string
		input    string
		forge    func(*forge)
		want     string
		requests []string
	}{
		"no input":                   {unboundTwo(), "", nil, "no token was given", nil},
		"an empty line":              {unboundTwo(), "\n", nil, "no token was given", nil},
		"a short word":               {unboundTwo(), "secret\n", nil, "not a well-formed token", nil},
		"two tokens":                 {unboundTwo(), marker + "\n" + marker + "\n", nil, "not a well-formed token", nil},
		"a token in spaces":          {unboundTwo(), " " + marker + " \n", nil, "not a well-formed token", nil},
		"a token with a name":        {unboundTwo(), "token: " + marker + "\n", nil, "not a well-formed token", nil},
		"a token and an email":       {unboundTwo(), "someone@example.com:" + marker + "\n", nil, "not a well-formed token", nil},
		"a token that is refused":    {unboundTwo(), revoked + "\n", nil, "Bitbucket did not accept the token (status 401)", []string{"/2.0/user"}},
		"a forge that fails":         {unboundTwo(), marker, func(f *forge) { f.status["/2.0/user"] = 503 }, "unexpected status (status 503)", []string{"/2.0/user"}},
		"a forge that redirects":     {unboundTwo(), marker, func(f *forge) { f.status["/2.0/user"] = 302 }, "does not follow", []string{"/2.0/user"}},
		"a forge that limits":        {unboundTwo(), marker, func(f *forge) { f.status["/2.0/user"] = 429 }, "try again later", []string{"/2.0/user"}},
		"the token of another":       {boundTrial("dry-run"), stranger, nil, "belongs to another account", []string{"/2.0/user"}},
		"another, with more to bind": {document("keychain", actorID, map[string]entry{"trial": {Repository: "workspace/disposable-repo"}}), stranger, nil, "belongs to another account", []string{"/2.0/user"}},
		"two names for one repository": {unboundTwo(), marker, sameIdentity, "is the identity that", []string{
			"/2.0/user", "/2.0/repositories/Workspace/Other", "/2.0/repositories/workspace/disposable-repo"}},
		// The account answers, one repository answers, and then the forge
		// says that the token is not valid. That is no repository that
		// cannot be read: the token is refused and the earlier one stays.
		"a token that a repository refuses": {unboundTwo(), marker,
			func(f *forge) { f.status["/2.0/repositories/workspace/disposable-repo"] = 401 },
			"refused it for the repository workspace/disposable-repo: Bitbucket did not accept the token (status 401)", []string{
				"/2.0/user", "/2.0/repositories/Workspace/Other", "/2.0/repositories/workspace/disposable-repo"}},
		"a token that the first repository refuses": {unboundTwo(), marker,
			func(f *forge) { f.status["/2.0/repositories/Workspace/Other"] = 401 },
			"the token was not verified", []string{"/2.0/user", "/2.0/repositories/Workspace/Other"}},
		"a bound account and a token that a repository refuses": {
			document("keychain", actorID, map[string]entry{"other": {Repository: "workspace/other"}, "trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID}}),
			marker, func(f *forge) { f.status["/2.0/repositories/workspace/other"] = 401 },
			"the token was not verified", []string{"/2.0/user", "/2.0/repositories/workspace/other"}},
		"a name for a repository that is bound": {
			document("keychain", actorID, map[string]entry{"other": {Repository: "workspace/other"}, "trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID}}),
			marker, sameIdentity, `is the identity that "other" already has`, []string{"/2.0/user", "/2.0/repositories/workspace/other"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, tc.content)
			b.keep(earlier)
			if tc.forge != nil {
				tc.forge(b.forge)
			}
			code, stdout, stderr := b.run(tc.input, "auth")
			if code != exitFailure || stdout != "" || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "Nothing was changed.") {
				t.Errorf("auth = %d, %q, %q; want a refusal with %q", code, stdout, stderr, tc.want)
			}
			if read(t, b.path) != tc.content {
				t.Error("the configuration was changed")
			}
			if b.kept() != earlier || b.vaults.saves != 0 {
				t.Error("the stored token was replaced")
			}
			if got := b.forge.paths(t); !slices.Equal(got, tc.requests) {
				t.Errorf("requests = %v, want %v", got, tc.requests)
			}
		})
	}
}

// A configuration that grants live publication has identities. When the
// owner clears one, nothing binds a new one before the entry is back in
// dry-run: the live permissions are never handed to whatever is found.
func TestAClearedIdentityDoesNotPassLivePermissionsOn(t *testing.T) {
	for name, content := range map[string]string{
		"the repository identity is cleared": document("keychain", actorID, map[string]entry{
			"trial": {Repository: "workspace/disposable-repo", Mode: "live", Allow: []string{"comment", "approve", "decline"}}}),
		"the account identity is cleared": document("keychain", "", map[string]entry{
			"trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID, Mode: "live"}}),
		"both are cleared": document("keychain", "", map[string]entry{
			"trial": {Repository: "workspace/disposable-repo", Mode: "live"}}),
		"with the environment store": document("env", "", map[string]entry{
			"trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID, Mode: "live"}}),
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, content)
			b.keep(earlier)
			t.Setenv(credential.Variable, marker)
			for _, args := range [][]string{{"auth"}, {"init", "--repo", "second=workspace/other"}, {"doctor"}} {
				code, stdout, stderr := b.run(stranger+"\n", args...)
				if said := stdout + stderr; code != exitFailure || !strings.Contains(said, `must be "dry-run" while`) || !strings.Contains(said, "a new binding never starts live") {
					t.Errorf("%v = %d, %q, %q", args, code, stdout, stderr)
				}
			}
			if read(t, b.path) != content || b.kept() != earlier || b.vaults.saves != 0 || len(b.vaults.opened) != 0 {
				t.Error("something was changed, or the Keychain was opened")
			}
			if got := b.forge.paths(t); len(got) != 0 {
				t.Errorf("requests = %v, want none", got)
			}
		})
	}
	t.Run("back in dry-run it binds, and stays in dry-run", func(t *testing.T) {
		b := newBench(t, document("keychain", "", map[string]entry{"trial": {Repository: "workspace/disposable-repo", Allow: []string{"comment", "decline"}}}))
		// The owner now has another account. The binding is new, so it
		// starts without live permissions whatever was there before.
		if code, stdout, stderr := b.run(stranger, "auth"); code != exitOK {
			t.Fatalf("auth = %d, %q, %q", code, stdout, stderr)
		}
		cfg := b.load()
		if r := cfg.Repositories()[0]; cfg.Account().ActorID() != strangerID || r.ID() != trialID || r.Mode() != config.ModeDryRun {
			t.Errorf("after the new binding: %s, %+v", cfg.Account().ActorID(), r)
		}
	})
}

// What was checked on the forge belongs to the configuration as it was read.
// When the file says anything else by the time of the write, the command
// refuses: nothing is stored and nothing is recorded.
func TestAuthRefusesAConfigurationThatChangedMeanwhile(t *testing.T) {
	start := unboundTwo()
	for name, edited := range map[string]string{
		"another credential store": document("env", "", map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment"}},
			"trial": {Repository: "workspace/disposable-repo", Disclosure: true}}),
		"another repository under the alias": document("keychain", "", map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment"}},
			"trial": {Repository: "workspace/renamed", Disclosure: true}}),
		"the alias removed": document("keychain", "", map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment"}}}),
		"more permissions": document("keychain", "", map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment", "decline"}},
			"trial": {Repository: "workspace/disposable-repo", Disclosure: true}}),
		"disclosure switched off": document("keychain", "", map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment"}},
			"trial": {Repository: "workspace/disposable-repo"}}),
		"bound to another account meanwhile": document("keychain", strangerID, map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment"}},
			"trial": {Repository: "workspace/disposable-repo", Disclosure: true}}),
		"bound and set live meanwhile": document("keychain", actorID, map[string]entry{
			"other": {Repository: "Workspace/Other", Allow: []string{"comment"}},
			"trial": {Repository: "workspace/disposable-repo", RepositoryID: trialID, Mode: "live", Disclosure: true}}),
	} {
		for _, during := range []string{"/2.0/user", "/2.0/repositories/workspace/disposable-repo"} {
			t.Run(name+" during "+filepath.Base(during), func(t *testing.T) {
				b := newBench(t, start)
				b.keep(earlier)
				// The edit happens while the forge is being asked.
				b.forge.before = func(path string) {
					if path == during {
						b.write(edited)
					}
				}
				code, stdout, stderr := b.run(marker, "auth")
				if code != exitFailure || stdout != "" || !strings.Contains(stderr, "changed while the command was working") || !strings.Contains(stderr, "Nothing was changed. Run the command again.") {
					t.Errorf("auth = %d, %q, %q", code, stdout, stderr)
				}
				if read(t, b.path) != edited {
					t.Error("the edited configuration was changed")
				}
				if b.kept() != earlier || b.vaults.saves != 0 {
					t.Error("the token was stored for a configuration that was not checked")
				}
			})
		}
	}
}

func TestAuthWhenTheKeychainFails(t *testing.T) {
	t.Run("certainly not stored", func(t *testing.T) {
		b := newBench(t, unboundTwo())
		b.keep(earlier)
		b.vaults.save = func(string) error {
			return &credential.KeychainError{Storing: true, Problem: "the Keychain tool /usr/bin/security could not be started"}
		}
		code, stdout, stderr := b.run(marker, "auth")
		if code != exitFailure || stdout != "" || !strings.Contains(stderr, "could not be stored in the Keychain") || !strings.Contains(stderr, "Nothing was changed.") {
			t.Errorf("auth = %d, %q, %q", code, stdout, stderr)
		}
		if read(t, b.path) != unboundTwo() || b.kept() != earlier {
			t.Error("something was changed")
		}
	})
	t.Run("perhaps stored", func(t *testing.T) {
		b := newBench(t, unboundTwo())
		b.keep(earlier)
		b.vaults.save = func(location string) error {
			b.vaults.tokens[location] = marker // the tool did its work and then did not say so
			return &credential.KeychainError{Storing: true, Problem: "the Keychain did not answer in time or the command was interrupted", Uncertain: true}
		}
		code, stdout, stderr := b.run(marker, "auth")
		if code != exitFailure || stdout != "" || strings.Contains(stderr, "Nothing was changed.") {
			t.Errorf("auth = %d, %q, %q", code, stdout, stderr)
		}
		for _, want := range []string{"The configuration was not changed.", "may hold the new token or the earlier one", "hardline doctor"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr lacks %q:\n%s", want, stderr)
			}
		}
		if read(t, b.path) != unboundTwo() {
			t.Error("the configuration was changed")
		}
	})
	t.Run("no Keychain on this system", func(t *testing.T) {
		b := newBench(t, unboundTwo())
		var out, errs bytes.Buffer
		asked := &failingReader{t: t}
		p := &program{stdin: asked, stdout: &out, stderr: &errs, network: b.forge.Network,
			keychain: func(string) (credential.Vault, error) { return nil, credential.ErrUnsupported }}
		if code := p.run([]string{"auth", "--config", b.path}); code != exitFailure || !strings.Contains(errs.String(), "needs macOS") || !strings.Contains(errs.String(), `"env"`) {
			t.Errorf("auth = %d, %q, %q", code, out.String(), errs.String())
		}
		if len(b.forge.paths(t)) != 0 || read(t, b.path) != unboundTwo() {
			t.Error("a request was made or the configuration was changed")
		}
	})
}

// failingReader fails the test when a command reads its standard input.
type failingReader struct{ t *testing.T }

func (r *failingReader) Read([]byte) (int, error) {
	r.t.Error("the command asked for a token")
	return 0, io.EOF
}

// The token is stored and then the configuration cannot be written. The two
// cannot be changed in one step, and the command says which one was.
func TestAuthSaysWhenTheTokenIsStoredAndTheConfigurationIsNot(t *testing.T) {
	b := newBench(t, unboundTwo())
	b.keep(earlier)
	dir := filepath.Dir(b.path)
	b.vaults.save = func(string) error { return os.Chmod(dir, 0o500) } // no new file can be made after the store
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	code, stdout, stderr := b.run(marker, "auth")
	os.Chmod(dir, 0o700)
	if code != exitFailure || stdout != "" || strings.Contains(stderr, "Nothing was changed") {
		t.Errorf("auth = %d, %q, %q", code, stdout, stderr)
	}
	for _, want := range []string{"the token is stored in the Keychain, but the configuration was not updated", "Run hardline auth again"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if b.kept() != marker || b.vaults.saves != 1 {
		t.Error("the token is not the one that the command says is stored")
	}
	if read(t, b.path) != unboundTwo() {
		t.Error("the configuration was changed")
	}
}

func TestAuthWithTheEnvironmentStore(t *testing.T) {
	content := document("env", "", map[string]entry{"trial": {Repository: "workspace/disposable-repo"}})
	run := func(b *bench) (int, string, string) {
		var out, errs bytes.Buffer
		// The token is not asked for and the Keychain is not opened.
		p := &program{stdin: &failingReader{t: b.t}, stdout: &out, stderr: &errs, network: b.forge.Network, keychain: func(string) (credential.Vault, error) {
			b.t.Error("the Keychain was opened")
			return nil, errors.New("no Keychain")
		}}
		code := p.run([]string{"auth", "--config", b.path})
		for _, secret := range secrets {
			if strings.Contains(out.String()+errs.String()+read(b.t, b.path), secret) {
				b.t.Errorf("the output or the configuration shows %q", secret)
			}
		}
		return code, out.String(), errs.String()
	}
	t.Run("binds and stores nothing", func(t *testing.T) {
		b := newBench(t, content)
		t.Setenv(credential.Variable, marker)
		code, stdout, stderr := run(b)
		if code != exitOK || stderr != "" || !strings.Contains(stdout, "stays in the environment variable HARDLINE_BITBUCKET_TOKEN and is stored nowhere") {
			t.Fatalf("auth = %d, %q, %q", code, stdout, stderr)
		}
		if account, repositories := b.identities(); account != actorID || repositories["trial"] != trialID {
			t.Errorf("identities = %s, %v", account, repositories)
		}
	})
	for name, value := range map[string]string{"empty": "", "malformed": "  " + marker, "a short word": "secret"} {
		t.Run("the variable is "+name, func(t *testing.T) {
			b := newBench(t, content)
			b.keep(marker) // a token of the other store, which must not be used in its place
			t.Setenv(credential.Variable, value)
			code, stdout, stderr := run(b)
			if code != exitFailure || stdout != "" || !strings.Contains(stderr, "HARDLINE_BITBUCKET_TOKEN") || !strings.Contains(stderr, "Nothing was changed.") {
				t.Errorf("auth = %d, %q, %q", code, stdout, stderr)
			}
			if len(b.forge.paths(t)) != 0 || read(t, b.path) != content {
				t.Error("a request was made or the configuration was changed")
			}
		})
	}
}

// A new token for the same account replaces the earlier one. The bound
// configuration is not written at all, live mode included.
func TestAuthReplacesTheToken(t *testing.T) {
	content := "\n" + boundTrial("live") + "\n"
	b := newBench(t, content)
	b.keep(earlier)
	code, stdout, stderr := b.run(marker+"\r\n", "auth")
	if code != exitOK || stderr != "" || strings.Contains(stdout, "Bound") {
		t.Fatalf("auth = %d, %q, %q", code, stdout, stderr)
	}
	if b.kept() != marker || read(t, b.path) != content {
		t.Error("the token was not replaced, or the configuration was written")
	}
	if got := b.forge.paths(t); !slices.Equal(got, []string{"/2.0/user"}) {
		t.Errorf("requests = %v, want the account alone", got)
	}
}

// Two commands verify at the same moment and write one after the other.
func TestAuthAtTheSameMoment(t *testing.T) {
	together := func(b *bench) (codes [2]int, stderrs [2]string) {
		// Both commands have their token verified before either goes on.
		var arrived sync.WaitGroup
		arrived.Add(2)
		release := make(chan struct{})
		go func() { arrived.Wait(); close(release) }()
		b.forge.before = func(path string) {
			if path == "/2.0/user" {
				arrived.Done()
				<-release
			}
		}
		var done sync.WaitGroup
		for i := range 2 {
			done.Add(1)
			go func() {
				defer done.Done()
				var out, errs bytes.Buffer
				p := &program{stdin: strings.NewReader(marker), stdout: &out, stderr: &errs, network: b.forge.Network, keychain: b.vaults.open, journal: noJournal}
				codes[i] = p.run([]string{"auth", "--config", b.path})
				stderrs[i] = errs.String()
			}()
		}
		done.Wait()
		return codes, stderrs
	}
	t.Run("a first binding is made by one", func(t *testing.T) {
		b := newBench(t, unboundTwo())
		codes, stderrs := together(b)
		if codes[0]+codes[1] != exitFailure {
			t.Fatalf("exit statuses %v, want one success and one refusal:\n%s%s", codes, stderrs[0], stderrs[1])
		}
		if refused := stderrs[0] + stderrs[1]; !strings.Contains(refused, "changed while the command was working") {
			t.Errorf("the refusal = %q", refused)
		}
		if b.vaults.saves != 1 || b.kept() != marker {
			t.Errorf("the token was stored %d times, want once", b.vaults.saves)
		}
		if account, repositories := b.identities(); account != actorID || repositories["trial"] != trialID || repositories["other"] != otherID {
			t.Errorf("identities = %s, %v", account, repositories)
		}
	})
	t.Run("a token is replaced by both, in turn", func(t *testing.T) {
		content := boundTrial("live")
		b := newBench(t, content)
		codes, stderrs := together(b)
		if codes != [2]int{exitOK, exitOK} {
			t.Fatalf("exit statuses %v, want two successes:\n%s%s", codes, stderrs[0], stderrs[1])
		}
		if b.vaults.saves != 2 || read(t, b.path) != content {
			t.Errorf("the token was stored %d times, want twice, and the configuration is unchanged: %v", b.vaults.saves, read(t, b.path) == content)
		}
	})
}

// Two configurations hold two accounts. Each has its own token, and neither
// command ever looks at the token of the other.
func TestTwoConfigurationsKeepTheirTokensApart(t *testing.T) {
	one := newBench(t, document("keychain", "", map[string]entry{"trial": {Repository: "workspace/disposable-repo"}}))
	two := newBench(t, document("keychain", "", map[string]entry{"other": {Repository: "workspace/other"}}))
	two.forge, two.vaults = one.forge, one.vaults // one forge and one Keychain for both

	if code, _, stderr := one.run(marker, "auth"); code != exitOK {
		t.Fatalf("auth for the first = %d, %q", code, stderr)
	}
	// The second has no token yet, and the token of the first is not taken.
	before := len(one.forge.Requests())
	code, stdout, _ := two.run("", "doctor")
	if code != exitFailure || !strings.Contains(stdout, "FAIL  credential: no token is stored for this configuration in the Keychain") {
		t.Errorf("doctor for the second = %d, %q", code, stdout)
	}
	if len(one.forge.Requests()) != before {
		t.Error("a request was made without a token of its own")
	}
	if code, _, stderr := two.run(stranger, "auth"); code != exitOK {
		t.Fatalf("auth for the second = %d, %q", code, stderr)
	}
	if one.kept() != marker || two.kept() != stranger || one.location() == two.location() || len(one.vaults.tokens) != 2 {
		t.Fatalf("the Keychain holds %d tokens and they are in their places: %v", len(one.vaults.tokens), one.kept() == marker && two.kept() == stranger)
	}
	if a, _ := one.identities(); a != actorID {
		t.Errorf("the first is bound to %s", a)
	}
	if a, _ := two.identities(); a != strangerID {
		t.Errorf("the second is bound to %s", a)
	}

	before = len(one.forge.Requests())
	for i, b := range []*bench{one, two} {
		if code, stdout, _ := b.run("", "doctor"); code != exitOK {
			t.Errorf("doctor %d = %d, %q", i+1, code, stdout)
		}
	}
	sent := one.forge.Requests()[before:]
	if len(sent) != 4 || sent[0].Authorization != "Bearer "+marker || sent[1].Authorization != "Bearer "+marker || sent[2].Authorization != "Bearer "+stranger || sent[3].Authorization != "Bearer "+stranger {
		t.Errorf("%d requests, and not each with the token of its own configuration", len(sent))
	}

	// The same file under another spelling is the same configuration.
	spelled := *one
	spelled.path = filepath.Dir(one.path) + "/./../hardline/config.json"
	if code, stdout, _ := spelled.run("", "doctor"); code != exitOK {
		t.Errorf("doctor through another spelling = %d, %q", code, stdout)
	}
}
