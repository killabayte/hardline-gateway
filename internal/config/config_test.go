//go:build darwin || linux

package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// object writes a JSON object from members whose values are raw JSON. A
// change with an empty value removes a member, any other value replaces it.
func object(base, changes map[string]string) string {
	members := map[string]string{}
	for k, v := range base {
		members[k] = v
	}
	for k, v := range changes {
		if v == "" {
			delete(members, k)
		} else {
			members[k] = v
		}
	}
	keys := make([]string, 0, len(members))
	for k := range members {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = `"` + k + `": ` + members[k]
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func account(changes map[string]string) string {
	return object(map[string]string{
		"provider":   `"bitbucket-cloud"`,
		"actor_id":   `"{11111111-2222-3333-4444-555555555555}"`,
		"credential": `"keychain"`,
	}, changes)
}

func repository(changes map[string]string) string {
	return object(map[string]string{
		"repository":    `"workspace/disposable-repo"`,
		"repository_id": `"{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"`,
		"mode":          `"dry-run"`,
		"allow":         `["comment", "approve"]`,
		"disclosure":    `true`,
	}, changes)
}

func document(account, repositories string) string {
	return `{"account": ` + account + `, "repositories": ` + repositories + `}`
}

// trial is a configuration with one repository under the alias "trial".
func trial(changes map[string]string) string {
	return document(account(nil), `{"trial": `+repository(changes)+`}`)
}

// unbound is a configuration as hardline init leaves it: one repository, and
// neither the account nor the repository has a remote identity yet.
func unbound() string {
	return document(
		account(map[string]string{"actor_id": `""`}),
		`{"trial": `+repository(map[string]string{"repository_id": `""`})+`}`)
}

// private writes content to a new private file and returns its path.
func private(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustLoad(t *testing.T, content string) *Config {
	t.Helper()
	cfg, err := Load(private(t, content))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadValid(t *testing.T) {
	path := private(t, trial(nil))
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Path() != path {
		t.Errorf("Path() = %q, want %q", cfg.Path(), path)
	}
	a := cfg.Account()
	if a.Provider() != "bitbucket-cloud" || a.Credential() != "keychain" || a.ActorID() != "{11111111-2222-3333-4444-555555555555}" {
		t.Errorf("account = %+v", a)
	}
	r, err := cfg.Repository("trial")
	if err != nil {
		t.Fatal(err)
	}
	if r.Alias() != "trial" || r.Name() != "workspace/disposable-repo" || r.ID() != "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}" {
		t.Errorf("repository = %+v", r)
	}
	if r.Mode() != ModeDryRun {
		t.Errorf("Mode() = %q, want dry-run", r.Mode())
	}
	if !r.Disclosure() {
		t.Error("Disclosure() = false, want true")
	}
}

func TestLoadAcceptsEveryDocumentedValue(t *testing.T) {
	everyAction := `["comment", "approve", "request_changes", "withdraw_approval", "withdraw_request_changes", "decline"]`
	for name, content := range map[string]string{
		"no repositories":     document(account(nil), `{}`),
		"account not bound":   document(account(map[string]string{"actor_id": `""`}), `{}`),
		"credential from env": document(account(map[string]string{"credential": `"env"`}), `{}`),
		"capital hex in ids":  document(account(map[string]string{"actor_id": `"{ABCDEF01-2222-3333-4444-555555555555}"`}), `{}`),
		"nothing permitted":   trial(map[string]string{"allow": `[]`}),
		"every action":        trial(map[string]string{"allow": everyAction}),
		"live mode":           trial(map[string]string{"mode": `"live"`}),
		"repository unbound":  trial(map[string]string{"repository_id": `""`}),
		"two repositories":    document(account(nil), `{"one": `+repository(nil)+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})+`}`),
		"surrounding spaces":  "\n  " + trial(nil) + "\n\n",
	} {
		t.Run(name, func(t *testing.T) { mustLoad(t, content) })
	}
}

func TestLoadDisclosure(t *testing.T) {
	for name, tc := range map[string]struct {
		change string
		want   bool
	}{
		"omitted is on":   {"", true},
		"true is on":      {"true", true},
		"false stays off": {"false", false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := mustLoad(t, trial(map[string]string{"disclosure": tc.change}))
			if got := cfg.repos["trial"].Disclosure(); got != tc.want {
				t.Errorf("Disclosure() = %v, want %v", got, tc.want)
			}
		})
	}
}

// Every case here must be refused, with the field named and without any
// value of the file in the message. The values that are wrong hold the word
// SECRET wherever a value can be chosen freely.
func TestLoadRejects(t *testing.T) {
	long := strings.Repeat("a", 65)
	other := repository(map[string]string{"repository": `"workspace/other"`, "repository_id": `""`})
	cases := []struct {
		name    string
		content string
		field   string
		problem string
	}{
		// The file as a whole.
		{"empty file", ``, "", "is empty"},
		{"only spaces", "  \n", "", "is empty"},
		{"cut short", `{"account": `, "", "is not valid JSON"},
		{"plain text", `SECRET`, "", "is not valid JSON"},
		{"a list", `[]`, "", "must hold one JSON object"},
		{"null", `null`, "", "must hold one JSON object"},
		{"a string", `"SECRET"`, "", "must hold one JSON object"},
		{"a second object", trial(nil) + ` {}`, "", "has data after"},
		{"text after the object", trial(nil) + ` SECRET`, "", "has data after"},
		{"unknown field", `{"account": ` + account(nil) + `, "repositories": {}, "token": "SECRET"}`, "", `unknown field "token"`},
		{"unknown field with a strange name", `{"account": ` + account(nil) + `, "repositories": {}, "SECRET value": 1}`, "", "unknown field (a name that is not shown)"},
		{"account twice", `{"account": ` + account(nil) + `, "account": ` + account(nil) + `, "repositories": {}}`, "", `has "account" twice`},
		{"no account", `{"repositories": {}}`, "account", "is required"},
		{"no repositories", `{"account": ` + account(nil) + `}`, "repositories", "is required"},
		{"account is null", document(`null`, `{}`), "account", "must be an object"},
		{"account is a string", document(`"SECRET"`, `{}`), "account", "must be an object"},
		{"repositories is null", document(account(nil), `null`), "repositories", "must be an object"},
		{"repositories is a list", document(account(nil), `[]`), "repositories", "must be an object"},

		// The account.
		{"no provider", document(account(map[string]string{"provider": ""}), `{}`), "account.provider", "is required"},
		{"another provider", document(account(map[string]string{"provider": `"SECRET"`}), `{}`), "account.provider", "must be"},
		{"provider is null", document(account(map[string]string{"provider": `null`}), `{}`), "account.provider", "must be a string"},
		{"provider is a number", document(account(map[string]string{"provider": `7`}), `{}`), "account.provider", "must be a string"},
		{"no credential", document(account(map[string]string{"credential": ""}), `{}`), "account.credential", "is required"},
		{"a token as the credential", document(account(map[string]string{"credential": `"SECRET-token"`}), `{}`), "account.credential", "must be"},
		{"credential is null", document(account(map[string]string{"credential": `null`}), `{}`), "account.credential", "must be a string"},
		{"no actor_id", document(account(map[string]string{"actor_id": ""}), `{}`), "account.actor_id", "is required"},
		{"actor_id is not a UUID", document(account(map[string]string{"actor_id": `"SECRET"`}), `{}`), "account.actor_id", "UUID in braces"},
		{"actor_id without braces", document(account(map[string]string{"actor_id": `"11111111-2222-3333-4444-555555555555"`}), `{}`), "account.actor_id", "UUID in braces"},
		{"actor_id is null", document(account(map[string]string{"actor_id": `null`}), `{}`), "account.actor_id", "must be a string"},
		{"unknown account field", document(account(map[string]string{"token": `"SECRET"`}), `{}`), "account", `unknown field "token"`},
		{"Provider beside provider", document(account(map[string]string{"Provider": `"bitbucket-cloud"`}), `{}`), "account", `unknown field "Provider"`},
		{"provider twice", document(`{"provider": "bitbucket-cloud", "provider": "bitbucket-cloud", "actor_id": "", "credential": "keychain"}`, `{}`), "account", `has "provider" twice`},

		// The aliases.
		{"alias with a capital", document(account(nil), `{"Trial": `+repository(nil)+`}`), "repositories", "alias that is not valid"},
		{"alias starting with a dash", document(account(nil), `{"-trial": `+repository(nil)+`}`), "repositories", "alias that is not valid"},
		{"empty alias", document(account(nil), `{"": `+repository(nil)+`}`), "repositories", "alias that is not valid"},
		{"alias too long", document(account(nil), `{"`+long+`": `+repository(nil)+`}`), "repositories", "alias that is not valid"},
		{"alias with a space", document(account(nil), `{"SECRET alias": `+repository(nil)+`}`), "repositories", "alias that is not valid"},
		{"alias twice", document(account(nil), `{"trial": `+repository(nil)+`, "trial": `+other+`}`), "repositories", `has "trial" twice`},
		{"repository is a string", document(account(nil), `{"trial": "SECRET"}`), "repositories.trial", "must be an object"},
		{"repository is null", document(account(nil), `{"trial": null}`), "repositories.trial", "must be an object"},

		// One repository.
		{"unknown repository field", trial(map[string]string{"token": `"SECRET"`}), "repositories.trial", `unknown field "token"`},
		{"Mode beside mode", trial(map[string]string{"Mode": `"live"`}), "repositories.trial", `unknown field "Mode"`},
		{"Mode instead of mode", trial(map[string]string{"mode": "", "Mode": `"live"`}), "repositories.trial", `unknown field "Mode"`},
		{"mode twice", document(account(nil), `{"trial": {"repository": "workspace/disposable-repo", "repository_id": "", "mode": "dry-run", "mode": "live", "allow": []}}`), "repositories.trial", `has "mode" twice`},
		{"no repository name", trial(map[string]string{"repository": ""}), "repositories.trial.repository", "is required"},
		{"name without a workspace", trial(map[string]string{"repository": `"SECRET"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name with three parts", trial(map[string]string{"repository": `"a/b/c"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name that climbs", trial(map[string]string{"repository": `"../SECRET"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name that is two dots", trial(map[string]string{"repository": `"workspace/.."`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name with a space", trial(map[string]string{"repository": `"workspace/SECRET name"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name without a workspace part", trial(map[string]string{"repository": `"/name"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name without a name part", trial(map[string]string{"repository": `"workspace/"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name is a URL", trial(map[string]string{"repository": `"https://SECRET@bitbucket.org/workspace/name"`}), "repositories.trial.repository", "WORKSPACE/NAME"},
		{"name is null", trial(map[string]string{"repository": `null`}), "repositories.trial.repository", "must be a string"},
		{"no repository_id", trial(map[string]string{"repository_id": ""}), "repositories.trial.repository_id", "is required"},
		{"repository_id is not a UUID", trial(map[string]string{"repository_id": `"SECRET"`}), "repositories.trial.repository_id", "UUID in braces"},
		{"repository_id is null", trial(map[string]string{"repository_id": `null`}), "repositories.trial.repository_id", "must be a string"},
		{"no mode", trial(map[string]string{"mode": ""}), "repositories.trial.mode", "is required"},
		{"mode in capitals", trial(map[string]string{"mode": `"LIVE"`}), "repositories.trial.mode", "must be"},
		{"another mode", trial(map[string]string{"mode": `"SECRET"`}), "repositories.trial.mode", "must be"},
		{"mode is null", trial(map[string]string{"mode": `null`}), "repositories.trial.mode", "must be a string"},
		{"mode is true", trial(map[string]string{"mode": `true`}), "repositories.trial.mode", "must be a string"},
		{"no allow", trial(map[string]string{"allow": ""}), "repositories.trial.allow", "is required"},
		{"allow is null", trial(map[string]string{"allow": `null`}), "repositories.trial.allow", "must be a list of strings"},
		{"allow is a string", trial(map[string]string{"allow": `"comment"`}), "repositories.trial.allow", "must be a list of strings"},
		{"allow holds a number", trial(map[string]string{"allow": `[1]`}), "repositories.trial.allow", "must be a list of strings"},
		{"allow holds null", trial(map[string]string{"allow": `["comment", null]`}), "repositories.trial.allow", "must be a list of strings"},
		{"allow holds merge", trial(map[string]string{"allow": `["comment", "merge"]`}), "repositories.trial.allow", "entry 2 is not an action"},
		{"allow holds keep", trial(map[string]string{"allow": `["keep"]`}), "repositories.trial.allow", "entry 1 is not an action"},
		{"allow holds an unknown name", trial(map[string]string{"allow": `["SECRET"]`}), "repositories.trial.allow", "entry 1 is not an action"},
		{"allow holds a capital", trial(map[string]string{"allow": `["Approve"]`}), "repositories.trial.allow", "entry 1 is not an action"},
		{"allow repeats an action", trial(map[string]string{"allow": `["comment", "approve", "comment"]`}), "repositories.trial.allow", `has "comment" twice`},
		{"disclosure is null", trial(map[string]string{"disclosure": `null`}), "repositories.trial.disclosure", "must be true or false"},
		{"disclosure is a string", trial(map[string]string{"disclosure": `"true"`}), "repositories.trial.disclosure", "must be true or false"},
		{"disclosure is a number", trial(map[string]string{"disclosure": `1`}), "repositories.trial.disclosure", "must be true or false"},

		// One repository, one policy.
		{"one repository under two aliases", document(account(nil), `{"one": `+repository(map[string]string{"repository_id": `""`})+`, "two": `+repository(map[string]string{"repository": `"Workspace/Disposable-Repo"`, "repository_id": `""`})+`}`), "repositories.two.repository", `"one" already configures`},
		{"live without an account identity", document(account(map[string]string{"actor_id": `""`}), `{"trial": `+repository(map[string]string{"mode": `"live"`})+`}`), "repositories.trial.mode", `must be "dry-run" while the account is not bound`},
		{"live without a repository identity", trial(map[string]string{"mode": `"live"`, "repository_id": `""`}), "repositories.trial.mode", `must be "dry-run" while the repository is not bound`},
		{"one identity under two aliases", document(account(nil), `{"one": `+repository(nil)+`, "two": `+repository(map[string]string{"repository": `"workspace/other"`})+`}`), "repositories.two.repository_id", `"one" already has`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := private(t, tc.content)
			cfg, err := Load(path)
			if err == nil {
				t.Fatalf("Load accepted the file: %+v", cfg)
			}
			if cfg != nil {
				t.Errorf("Load returned a configuration together with an error")
			}
			var le *LoadError
			if !errors.As(err, &le) {
				t.Fatalf("error is %T, want *LoadError: %v", err, err)
			}
			if le.Path != path {
				t.Errorf("Path = %q, want %q", le.Path, path)
			}
			if le.Field != tc.field {
				t.Errorf("Field = %q, want %q (%v)", le.Field, tc.field, err)
			}
			if !strings.Contains(le.Problem, tc.problem) {
				t.Errorf("Problem = %q, want it to contain %q", le.Problem, tc.problem)
			}
			if le.Fix == "" {
				t.Errorf("the error does not say what to do: %v", err)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("the error repeats a value of the file: %v", err)
			}
		})
	}
}

func TestLoadRefusesAFileThatIsNotPrivate(t *testing.T) {
	loadError := func(t *testing.T, path string) *LoadError {
		t.Helper()
		_, err := Load(path)
		var le *LoadError
		if !errors.As(err, &le) {
			t.Fatalf("Load(%s) = %v, want a *LoadError", path, err)
		}
		if le.Path != path {
			t.Errorf("Path = %q, want %q", le.Path, path)
		}
		return le
	}

	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")
		le := loadError(t, path)
		if !errors.Is(le, fs.ErrNotExist) || !strings.Contains(le.Fix, "hardline init") {
			t.Errorf("got %v", le)
		}
	})
	for _, mode := range []fs.FileMode{0o640, 0o604, 0o644, 0o660, 0o606, 0o601} {
		t.Run("mode "+mode.String(), func(t *testing.T) {
			path := private(t, trial(nil))
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			le := loadError(t, path)
			if !strings.Contains(le.Problem, "open to other users") || !strings.Contains(le.Fix, "chmod 600") {
				t.Errorf("got %v", le)
			}
			if info, _ := os.Stat(path); info.Mode().Perm() != mode {
				t.Errorf("Load changed the mode to %v", info.Mode().Perm())
			}
		})
	}
	t.Run("readable by the owner only", func(t *testing.T) {
		path := private(t, trial(nil))
		if err := os.Chmod(path, 0o400); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err != nil {
			t.Errorf("Load refused mode 0400: %v", err)
		}
	})
	t.Run("symbolic link", func(t *testing.T) {
		target := private(t, trial(nil))
		link := filepath.Join(t.TempDir(), "config.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if le := loadError(t, link); !strings.Contains(le.Problem, "symbolic link") {
			t.Errorf("got %v", le)
		}
	})
	t.Run("directory", func(t *testing.T) {
		if le := loadError(t, t.TempDir()); !strings.Contains(le.Problem, "not a regular file") {
			t.Errorf("got %v", le)
		}
	})
	t.Run("too large", func(t *testing.T) {
		path := private(t, trial(nil)+strings.Repeat(" ", maxSize))
		if le := loadError(t, path); !strings.Contains(le.Problem, "larger than 1 MiB") {
			t.Errorf("got %v", le)
		}
	})
	t.Run("owned by another user", func(t *testing.T) {
		path := private(t, trial(nil))
		real := currentUID
		currentUID = func() int { return real() + 1 }
		defer func() { currentUID = real }()
		if le := loadError(t, path); !strings.Contains(le.Problem, "not owned by the current user") {
			t.Errorf("got %v", le)
		}
	})
}

func TestRepositoryIsDeniedByDefault(t *testing.T) {
	unboundAccount := account(map[string]string{"actor_id": `""`})
	unboundRepository := repository(map[string]string{"repository_id": `""`})

	t.Run("unknown alias", func(t *testing.T) {
		_, err := mustLoad(t, trial(nil)).Repository("other")
		var want *UnknownRepositoryError
		if !errors.As(err, &want) || want.Alias != "other" {
			t.Errorf("got %v", err)
		}
	})
	t.Run("the name is not an alias", func(t *testing.T) {
		_, err := mustLoad(t, trial(nil)).Repository("workspace/disposable-repo")
		var want *UnknownRepositoryError
		if !errors.As(err, &want) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("account not bound", func(t *testing.T) {
		_, err := mustLoad(t, document(unboundAccount, `{"trial": `+repository(nil)+`}`)).Repository("trial")
		var want *NotBoundError
		if !errors.As(err, &want) || want.Alias != "" {
			t.Errorf("got %v", err)
		}
	})
	t.Run("repository not bound", func(t *testing.T) {
		_, err := mustLoad(t, document(account(nil), `{"trial": `+unboundRepository+`}`)).Repository("trial")
		var want *NotBoundError
		if !errors.As(err, &want) || want.Alias != "trial" {
			t.Errorf("got %v", err)
		}
	})
	t.Run("unknown alias while nothing is bound", func(t *testing.T) {
		_, err := mustLoad(t, document(unboundAccount, `{}`)).Repository("trial")
		var want *UnknownRepositoryError
		if !errors.As(err, &want) {
			t.Errorf("got %v", err)
		}
	})
}

func TestPermits(t *testing.T) {
	r, err := mustLoad(t, trial(map[string]string{"allow": `["comment", "approve"]`, "mode": `"live"`})).Repository("trial")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []Action{ActionComment, ActionApprove} {
		if err := r.Permits(a); err != nil {
			t.Errorf("Permits(%s) = %v, want nil", a, err)
		}
	}
	// Live mode grants nothing by itself, and neither does an action that
	// goes with a permitted one.
	for _, a := range []Action{ActionRequestChanges, ActionWithdrawApproval, ActionWithdrawRequestChanges, ActionDecline, "merge", ""} {
		err := r.Permits(a)
		var want *NotPermittedError
		if !errors.As(err, &want) || want.Alias != "trial" || want.Action != a {
			t.Errorf("Permits(%q) = %v, want a *NotPermittedError", a, err)
		}
	}
}

func TestParseAction(t *testing.T) {
	want := []string{"comment", "approve", "request_changes", "withdraw_approval", "withdraw_request_changes", "decline"}
	var got []string
	for _, a := range Actions() {
		got = append(got, string(a))
	}
	if !slices.Equal(got, want) {
		t.Errorf("Actions() = %v, want %v", got, want)
	}
	for _, name := range want {
		if a, err := ParseAction(name); err != nil || string(a) != name {
			t.Errorf("ParseAction(%q) = %q, %v", name, a, err)
		}
	}
	for _, name := range []string{"merge", "keep", "", "Approve", " approve", "approve "} {
		_, err := ParseAction(name)
		var want *UnknownActionError
		if !errors.As(err, &want) {
			t.Errorf("ParseAction(%q) = %v, want an *UnknownActionError", name, err)
		}
	}
}
