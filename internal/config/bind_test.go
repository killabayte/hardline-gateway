//go:build darwin || linux

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	actor      = "{11111111-2222-3333-4444-555555555555}"
	repoID     = "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"
	otherID    = "{bbbbbbbb-cccc-dddd-eeee-ffffffffffff}"
	strangerID = "{99999999-8888-7777-6666-555555555555}"
)

// loaded writes the configuration to a private file and loads it.
func loaded(t *testing.T, content string) (*Config, string) {
	t.Helper()
	path := private(t, content)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg, path
}

// never is a commit that must not run.
func never(t *testing.T) func() error {
	return func() error {
		t.Error("the credential would have been stored")
		return nil
	}
}

func TestBind(t *testing.T) {
	snapshot, path := loaded(t, document(
		account(map[string]string{"actor_id": `""`}),
		`{"one": `+repository(map[string]string{"repository_id": `""`, "allow": `["decline"]`, "disclosure": `false`})+
			`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`))

	committed := 0
	err := Bind(snapshot, Bindings{
		Account:      strings.ToUpper(actor),
		Repositories: map[string]string{"one": strings.ToUpper(repoID)},
	}, func() error {
		committed++
		// Every check has passed and nothing is written yet.
		if now, err := Load(path); err != nil || !same(now, snapshot) {
			t.Errorf("the configuration was written before the credential was stored (%v)", err)
		}
		if !lockedElsewhere(t, filepath.Dir(path)) {
			t.Error("the credential is stored without the lock")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if committed != 1 {
		t.Errorf("the credential was stored %d times, want once", committed)
	}
	if got := perm(t, path); got != 0o600 {
		t.Errorf("file mode = %04o, want 0600", got)
	}
	onlyConfig(t, filepath.Dir(path))

	after, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	// Identities are recorded in one spelling.
	if got := after.Account().ActorID(); got != actor {
		t.Errorf("actor_id = %s, want %s", got, actor)
	}
	one, two := after.repos["one"], after.repos["two"]
	if one.ID() != repoID || one.Mode() != ModeDryRun || one.Disclosure() || one.Permits(ActionDecline) != nil || one.Name() != "workspace/disposable-repo" {
		t.Errorf("one = %+v", one)
	}
	if two.ID() != "" || two.Name() != "workspace/other" || two.Mode() != ModeDryRun || !two.Disclosure() {
		t.Errorf("two = %+v, want it as it was", two)
	}
	if after.Account().Credential() != CredentialKeychain || len(after.repos) != 2 {
		t.Errorf("something else changed: %+v", after)
	}
}

// A second binding of the same identities changes nothing, not even the
// bytes of a file that the owner laid out by hand.
func TestBindOfTheSameIdentitiesLeavesTheFileAlone(t *testing.T) {
	content := "\n\n  " + trial(nil) + "\n\n"
	snapshot, path := loaded(t, content)
	committed := 0
	err := Bind(snapshot, Bindings{Account: strings.ToUpper(actor), Repositories: map[string]string{"trial": strings.ToUpper(repoID)}}, func() error {
		committed++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if committed != 1 {
		t.Errorf("the credential was stored %d times, want once: a token is replaced also when nothing is bound", committed)
	}
	if read(t, path) != content {
		t.Error("the file was written again")
	}
}

func TestBindRefusesBeforeAnythingChanges(t *testing.T) {
	bound := document(account(nil), `{"one": `+repository(nil)+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`)
	open := document(account(map[string]string{"actor_id": `""`}),
		`{"one": `+repository(map[string]string{"repository_id": `""`})+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`)
	for name, tc := range map[string]struct {
		content string
		found   Bindings
		want    func(error) bool
	}{
		"another account": {bound, Bindings{Account: strangerID}, func(err error) bool {
			var m *IdentityMismatchError
			return errors.As(err, &m) && m.Alias == ""
		}},
		"another repository identity": {bound, Bindings{Account: actor, Repositories: map[string]string{"one": strangerID}}, func(err error) bool {
			var m *IdentityMismatchError
			return errors.As(err, &m) && m.Alias == "one"
		}},
		"an identity that another alias has": {bound, Bindings{Account: actor, Repositories: map[string]string{"two": strings.ToUpper(repoID)}}, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), `is the identity that "one" already has`) && strings.Contains(err.Error(), "nothing was written")
		}},
		"one identity found for two aliases": {open, Bindings{Account: actor, Repositories: map[string]string{"one": otherID, "two": strings.ToUpper(otherID)}}, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "is the identity that") && strings.Contains(err.Error(), "nothing was written")
		}},
		"an alias that is not configured": {open, Bindings{Account: actor, Repositories: map[string]string{"three": otherID}}, func(err error) bool {
			var u *UnknownRepositoryError
			return errors.As(err, &u)
		}},
		"no account identity":              {open, Bindings{}, func(err error) bool { return err != nil }},
		"an account identity without form": {open, Bindings{Account: "11111111-2222-3333-4444-555555555555"}, func(err error) bool { return err != nil }},
		"a repository identity without form": {open, Bindings{Account: actor, Repositories: map[string]string{"one": "main"}}, func(err error) bool {
			return err != nil
		}},
		"an empty repository identity": {open, Bindings{Account: actor, Repositories: map[string]string{"one": ""}}, func(err error) bool { return err != nil }},
	} {
		t.Run(name, func(t *testing.T) {
			snapshot, path := loaded(t, tc.content)
			err := Bind(snapshot, tc.found, never(t))
			if !tc.want(err) {
				t.Fatalf("Bind = %v", err)
			}
			if read(t, path) != tc.content {
				t.Error("the configuration was changed")
			}
			onlyConfig(t, filepath.Dir(path))
		})
	}
}

// What a command found on the forge belongs to the configuration it read.
// When the file says anything else by the time of the write, nothing is
// recorded and no credential is stored.
func TestBindRefusesAConfigurationThatChanged(t *testing.T) {
	start := document(
		account(map[string]string{"actor_id": `""`}),
		`{"one": `+repository(map[string]string{"repository_id": `""`})+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`)
	one := func(changes map[string]string) string {
		base := map[string]string{"repository_id": `""`}
		for k, v := range changes {
			base[k] = v
		}
		return document(
			account(map[string]string{"actor_id": `""`}),
			`{"one": `+repository(base)+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`)
	}
	for name, edited := range map[string]string{
		"another credential store": document(
			account(map[string]string{"actor_id": `""`, "credential": `"env"`}),
			`{"one": `+repository(map[string]string{"repository_id": `""`})+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`),
		"the account bound meanwhile": document(
			account(nil),
			`{"one": `+repository(map[string]string{"repository_id": `""`})+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`),
		"another repository under the alias": one(map[string]string{"repository": `"workspace/renamed"`}),
		"the repository bound meanwhile":     one(map[string]string{"repository_id": `"` + strangerID + `"`}),
		"more permissions":                   one(map[string]string{"allow": `["comment", "approve", "decline"]`}),
		"fewer permissions":                  one(map[string]string{"allow": `[]`}),
		"permissions in another order":       one(map[string]string{"allow": `["approve", "comment"]`}),
		"disclosure switched off":            one(map[string]string{"disclosure": `false`}),
		"the alias removed": document(
			account(map[string]string{"actor_id": `""`}),
			`{"two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`),
		"an alias added": document(
			account(map[string]string{"actor_id": `""`}),
			`{"one": `+repository(map[string]string{"repository_id": `""`})+`, "three": `+repository(map[string]string{"repository": `"workspace/third"`, "repository_id": `""`})+
				`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`),
	} {
		t.Run(name, func(t *testing.T) {
			snapshot, path := loaded(t, start)
			if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
				t.Fatal(err)
			}
			err := Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"one": repoID}}, never(t))
			if !errors.Is(err, ErrChanged) {
				t.Fatalf("Bind = %v, want ErrChanged", err)
			}
			if read(t, path) != edited {
				t.Error("the configuration was changed")
			}
			onlyConfig(t, filepath.Dir(path))
		})
	}
	t.Run("live mode set meanwhile", func(t *testing.T) {
		// Only a bound configuration can be live, so this one starts bound.
		snapshot, path := loaded(t, trial(nil))
		edited := trial(map[string]string{"mode": `"live"`})
		if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Bind(snapshot, Bindings{Account: actor}, never(t)); !errors.Is(err, ErrChanged) {
			t.Fatalf("Bind = %v, want ErrChanged", err)
		}
		if read(t, path) != edited {
			t.Error("the configuration was changed")
		}
	})
	t.Run("the file removed", func(t *testing.T) {
		snapshot, path := loaded(t, start)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := Bind(snapshot, Bindings{Account: actor}, never(t)); err == nil {
			t.Fatal("Bind succeeded without a configuration")
		}
		holdsNothing(t, filepath.Dir(path))
	})
	t.Run("the directory removed", func(t *testing.T) {
		snapshot, path := loaded(t, start)
		if err := os.RemoveAll(filepath.Dir(path)); err != nil {
			t.Fatal(err)
		}
		if err := Bind(snapshot, Bindings{Account: actor}, never(t)); err == nil {
			t.Fatal("Bind succeeded without a directory")
		}
		if _, err := os.Lstat(filepath.Dir(path)); err == nil {
			t.Error("the directory was created again")
		}
	})
	t.Run("the file no longer valid", func(t *testing.T) {
		snapshot, path := loaded(t, start)
		if err := os.WriteFile(path, []byte(`{"account": {}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var le *LoadError
		if err := Bind(snapshot, Bindings{Account: actor}, never(t)); !errors.As(err, &le) {
			t.Fatalf("Bind = %v, want the refusal of the loader", err)
		}
	})
	t.Run("the file opened to others", func(t *testing.T) {
		snapshot, path := loaded(t, start)
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Bind(snapshot, Bindings{Account: actor}, never(t)); err == nil || !strings.Contains(err.Error(), "open to other users") {
			t.Fatalf("Bind = %v", err)
		}
	})
	t.Run("only the layout changed", func(t *testing.T) {
		snapshot, path := loaded(t, start)
		if err := os.WriteFile(path, []byte("\n  "+start+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Bind(snapshot, Bindings{Account: actor}, nil); err != nil {
			t.Fatalf("Bind = %v: the configuration says the same as before", err)
		}
	})
}

// When the credential cannot be stored the configuration stays as it was.
func TestBindWritesNothingWhenTheCredentialIsNotStored(t *testing.T) {
	content := unbound()
	snapshot, path := loaded(t, content)
	failed := errors.New("the store failed")
	err := Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, func() error { return failed })
	if !errors.Is(err, failed) {
		t.Fatalf("Bind = %v, want the failure of the store", err)
	}
	if read(t, path) != content {
		t.Error("the configuration was changed")
	}
	onlyConfig(t, filepath.Dir(path))
}

// Several commands that finish at the same moment write one after the other.
func TestBindAtTheSameMoment(t *testing.T) {
	const writers = 16
	together := func(bind func() error) []error {
		errs := make([]error, writers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = bind()
			}()
		}
		close(start)
		wg.Wait()
		return errs
	}
	var inside, overlaps, commits atomic.Int32
	commit := func() error {
		if inside.Add(1) > 1 {
			overlaps.Add(1)
		}
		commits.Add(1)
		inside.Add(-1)
		return nil
	}

	t.Run("a first binding is made once", func(t *testing.T) {
		commits.Store(0)
		snapshot, path := loaded(t, unbound())
		bound, stale := 0, 0
		for _, err := range together(func() error {
			return Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, commit)
		}) {
			switch {
			case err == nil:
				bound++
			case errors.Is(err, ErrChanged):
				stale++
			default:
				t.Errorf("Bind = %v", err)
			}
		}
		// The others found a configuration that was bound meanwhile.
		if bound != 1 || stale != writers-1 || commits.Load() != 1 {
			t.Errorf("%d bound, %d refused as stale, %d stored a credential; want 1, %d and 1", bound, stale, commits.Load(), writers-1)
		}
		after, err := Load(path)
		if err != nil || after.Account().ActorID() != actor || after.repos["trial"].ID() != repoID {
			t.Errorf("after = %+v (%v)", after, err)
		}
		onlyConfig(t, filepath.Dir(path))
	})
	t.Run("a token is replaced by each, in turn", func(t *testing.T) {
		commits.Store(0)
		content := trial(map[string]string{"mode": `"live"`})
		snapshot, path := loaded(t, content)
		for _, err := range together(func() error { return Bind(snapshot, Bindings{Account: actor}, commit) }) {
			if err != nil {
				t.Errorf("Bind = %v", err)
			}
		}
		if commits.Load() != writers {
			t.Errorf("%d stored a credential, want %d", commits.Load(), writers)
		}
		if read(t, path) != content {
			t.Error("the configuration was changed")
		}
	})
	if overlaps.Load() != 0 {
		t.Errorf("%d credentials were stored while another was being stored", overlaps.Load())
	}
}

func TestAddBoundRepository(t *testing.T) {
	t.Run("stale", func(t *testing.T) {
		snapshot, path := loaded(t, trial(nil))
		edited := trial(map[string]string{"allow": `["comment"]`})
		if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := AddBoundRepository(snapshot, "second", "workspace/other", otherID, nil); !errors.Is(err, ErrChanged) {
			t.Fatalf("AddBoundRepository = %v, want ErrChanged", err)
		}
		if read(t, path) != edited {
			t.Error("the configuration was changed")
		}
	})
	for name, tc := range map[string]struct {
		content         string
		alias, repo, id string
		allow           []Action
		want            string
	}{
		"the account is not bound":    {unbound(), "second", "workspace/other", otherID, nil, "its account is not bound"},
		"the alias exists":            {trial(nil), "trial", "workspace/other", otherID, nil, "already configured"},
		"the repository exists":       {trial(nil), "second", "Workspace/Disposable-Repo", otherID, nil, `already configured as "trial"`},
		"the identity exists":         {trial(nil), "second", "workspace/other", strings.ToUpper(repoID), nil, `by the identity of the one already configured as "trial"`},
		"no identity":                 {trial(nil), "second", "workspace/other", "", nil, "not a UUID in braces"},
		"an identity without form":    {trial(nil), "second", "workspace/other", "main", nil, "not a UUID in braces"},
		"an alias with a capital":     {trial(nil), "Second", "workspace/other", otherID, nil, "alias is not valid"},
		"a name that climbs":          {trial(nil), "second", "../other", otherID, nil, "WORKSPACE/NAME"},
		"an action that is not there": {trial(nil), "second", "workspace/other", otherID, []Action{"merge"}, "not an action"},
	} {
		t.Run(name, func(t *testing.T) {
			snapshot, path := loaded(t, tc.content)
			err := AddBoundRepository(snapshot, tc.alias, tc.repo, tc.id, tc.allow)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("AddBoundRepository = %v, want an error containing %q", err, tc.want)
			}
			if read(t, path) != tc.content {
				t.Error("the configuration was changed")
			}
			onlyConfig(t, filepath.Dir(path))
		})
	}
}

// Without an account identity a repository comes in unbound. When the
// account was bound in the meantime, the command has to start again and ask
// the forge.
func TestAddRepositoryRefusesABoundAccount(t *testing.T) {
	content := trial(nil)
	path := private(t, content)
	if err := AddRepository(path, "second", "workspace/other", nil); !errors.Is(err, ErrChanged) {
		t.Fatalf("AddRepository = %v, want ErrChanged", err)
	}
	if read(t, path) != content {
		t.Error("the configuration was changed")
	}
}

func TestCanAdd(t *testing.T) {
	cfg := mustLoad(t, trial(nil))
	if err := cfg.CanAdd("second", "workspace/other", []Action{ActionComment}); err != nil {
		t.Errorf("CanAdd = %v", err)
	}
	for name, tc := range map[string]struct{ alias, repo string }{
		"the alias exists":      {"trial", "workspace/other"},
		"the repository exists": {"second", "workspace/DISPOSABLE-repo"},
		"a bad alias":           {"Second", "workspace/other"},
		"a bad name":            {"second", "other"},
	} {
		if err := cfg.CanAdd(tc.alias, tc.repo, nil); err == nil {
			t.Errorf("%s: CanAdd accepted it", name)
		}
	}
	if len(cfg.repos) != 1 {
		t.Errorf("CanAdd changed the configuration: %v", cfg.repos)
	}
}

func TestRepositories(t *testing.T) {
	cfg := mustLoad(t, document(account(nil),
		`{"zeta": `+repository(nil)+`, "alpha": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`))
	got := cfg.Repositories()
	if len(got) != 2 || got[0].Alias() != "alpha" || got[1].Alias() != "zeta" {
		t.Fatalf("Repositories = %+v, want alpha then zeta", got)
	}
	if got[0].ID() != "" || got[1].ID() != repoID {
		t.Errorf("the identities = %q and %q", got[0].ID(), got[1].ID())
	}
}

// The location is one name for one file, however the path is spelled, and
// two files never share it.
func TestLocation(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, dir := range []string{a, filepath.Join(b, "sub")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../b/sub", filepath.Join(a, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, filepath.Join(root, "same")); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	want, inA := filepath.Join(real, "b", "config.json"), filepath.Join(real, "a", "config.json")

	t.Chdir(a)
	for _, path := range []string{
		filepath.Join(b, "config.json"),
		root + "/a/link/../config.json", // as text this is a file in a
		root + "/same/config.json",
		root + "/b/./sub/../config.json",
		root + "/b//config.json",
		"link/../config.json",
		"../b/config.json",
		"./link/../config.json",
	} {
		got, err := Location(path)
		if err != nil || got != want {
			t.Errorf("Location(%q) = %q, %v; want %q", path, got, err, want)
		}
	}

	for _, path := range []string{"config.json", "./config.json", root + "/a/config.json"} {
		got, err := Location(path)
		if err != nil || got != inA {
			t.Errorf("Location(%q) = %q, %v; want %q", path, got, err, inA)
		}
	}
	if other, err := Location(filepath.Join(b, "other.json")); err != nil || other == want {
		t.Errorf("another file has the location %q (%v)", other, err)
	}
	for _, path := range []string{"", b + "/", b + "/.", b + "/..", filepath.Join(root, "missing", "config.json")} {
		if got, err := Location(path); err == nil {
			t.Errorf("Location(%q) = %q, want an error", path, got)
		}
	}
}
