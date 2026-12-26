// Package config loads and maintains the owner's private policy file.
//
// The file says which account Hardline acts for, which repositories an agent
// may reach and what it may publish there. Whatever the file does not grant
// is denied.
package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// Action names one kind of publication that a repository can permit.
type Action string

// The permission names. A known name authorizes an effect only where the
// implementation and the provider support that effect.
const (
	ActionComment                Action = "comment"
	ActionApprove                Action = "approve"
	ActionRequestChanges         Action = "request_changes"
	ActionWithdrawApproval       Action = "withdraw_approval"
	ActionWithdrawRequestChanges Action = "withdraw_request_changes"
	ActionDecline                Action = "decline"
)

var actions = []Action{
	ActionComment,
	ActionApprove,
	ActionRequestChanges,
	ActionWithdrawApproval,
	ActionWithdrawRequestChanges,
	ActionDecline,
}

// Actions returns every permission name in a fixed order.
func Actions() []Action { return slices.Clone(actions) }

// ParseAction returns the action that has the given permission name.
func ParseAction(name string) (Action, error) {
	if a := Action(name); slices.Contains(actions, a) {
		return a, nil
	}
	return "", &UnknownActionError{Name: name}
}

// Admits reports whether a configuration of this release can have an account
// and a repository like these, both bound, with exactly those grants. It
// goes by the rules that a file is read by.
func Admits(provider, actor, alias, name, id string, mode Mode, grants []string) bool {
	store, inMode := CredentialEnv, string(mode)
	_, err := build(&rawFile{
		account:         &rawAccount{provider: &provider, credential: &store, actorID: &actor},
		hasRepositories: true,
		repositories:    []rawRepository{{alias: alias, repository: &name, repositoryID: &id, mode: &inMode, allow: &grants}},
	})
	return err == nil && actor != "" && id != ""
}

// Mode says whether a submission for a repository reaches the forge.
type Mode string

const (
	// ModeDryRun records a simulation and changes nothing on the forge.
	ModeDryRun Mode = "dry-run"
	// ModeLive publishes. No command sets it: the owner edits the file.
	ModeLive Mode = "live"
)

// maxSize bounds the configuration file, for the reader and for the writer.
const maxSize = 1 << 20

// The values the account section accepts.
const (
	ProviderBitbucketCloud = "bitbucket-cloud"
	CredentialKeychain     = "keychain"
	CredentialEnv          = "env"
)

// Config is a loaded policy. Its data is reachable only through its methods,
// so a caller can neither skip a lookup nor change what was loaded.
type Config struct {
	path     string
	location string
	account  Account
	repos    map[string]Repository
}

// Account describes the account that Hardline acts for.
type Account struct {
	provider   string
	credential string
	actorID    string
}

// Provider returns the name of the forge.
func (a Account) Provider() string { return a.provider }

// Credential returns the name of the credential store.
func (a Account) Credential() string { return a.credential }

// ActorID returns the configured remote identity of the account. It is empty
// until the account is bound. A value here is a configured binding and is no
// evidence that the forge has confirmed it.
func (a Account) ActorID() string { return a.actorID }

// Repository is the policy of one configured repository.
type Repository struct {
	alias      string
	name       string
	id         string
	mode       Mode
	allow      []Action
	disclosure bool
}

// Alias returns the local name an agent uses for the repository.
func (r Repository) Alias() string { return r.alias }

// Name returns the repository as WORKSPACE/NAME.
func (r Repository) Name() string { return r.name }

// ID returns the configured remote identity of the repository.
func (r Repository) ID() string { return r.id }

// Mode returns the publication mode. It is separate from the permissions:
// Permits says what may be planned, the mode says whether it is sent.
func (r Repository) Mode() Mode { return r.mode }

// Disclosure reports whether published text carries the disclosure footer.
func (r Repository) Disclosure() bool { return r.disclosure }

// Permits returns nil when the repository explicitly grants the action, and
// a *NotPermittedError otherwise.
func (r Repository) Permits(a Action) error {
	if slices.Contains(r.allow, a) {
		return nil
	}
	return &NotPermittedError{Alias: r.alias, Action: a}
}

// Path returns the file the configuration was loaded from, as the path was
// given.
func (c *Config) Path() string { return c.path }

// Location returns the one name of the file that the configuration was
// loaded from, see the function Location. The content was read at this
// name, and the stored credential belongs to it.
func (c *Config) Location() string { return c.location }

// Account returns the configured account.
func (c *Config) Account() Account { return c.account }

// Repository returns the policy of the repository with the given alias.
//
// It is the only way to a repository, and it denies by default: an alias that
// is not configured gives an *UnknownRepositoryError, and an account or a
// repository without a remote identity gives a *NotBoundError.
func (c *Config) Repository(alias string) (Repository, error) {
	r, ok := c.repos[alias]
	if !ok {
		return Repository{}, &UnknownRepositoryError{Alias: alias}
	}
	if c.account.actorID == "" {
		return Repository{}, &NotBoundError{}
	}
	if r.id == "" {
		return Repository{}, &NotBoundError{Alias: alias}
	}
	return r, nil
}

// Repositories returns every configured repository, bound or not, in the
// order of the aliases. It serves the owner's commands, which bind and check
// them. It grants no access: an agent's request goes through Repository.
func (c *Config) Repositories() []Repository {
	out := make([]Repository, 0, len(c.repos))
	for _, alias := range slices.Sorted(maps.Keys(c.repos)) {
		out = append(out, c.repos[alias])
	}
	return out
}

// Location returns the one name of the configuration file at path: absolute,
// with every symbolic link in its directory resolved and, where the volume
// takes two spellings for one name, in the spelling that the volume stores.
// The directory has to exist.
//
// Two spellings of one file have one location, and the stored credential
// belongs to it. A configuration that is moved is another location.
func Location(path string) (string, error) {
	dir, base := filepath.Split(path)
	if base == "" || base == "." || base == ".." {
		return "", errors.New("the path of the configuration does not name a file")
	}
	if dir == "" {
		dir = "."
	}
	real, err := realDirectory(dir)
	if err != nil {
		return "", errors.New("cannot resolve the directory of the configuration")
	}
	name, err := realName(real, base)
	if err != nil {
		return "", err
	}
	return filepath.Join(real, name), nil
}

// DefaultPath returns the place of the configuration when no path is given:
// hardline/config.json in the user's configuration directory.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot find the user configuration directory (%v); pass --config PATH", err)
	}
	return filepath.Join(dir, "hardline", "config.json"), nil
}

// Load reads the configuration at path. The file has to be private and
// strictly valid. Nothing is loaded from a file that fails a check.
func Load(path string) (*Config, error) {
	// The file is read at its location, so that the content and the place
	// it is said to come from are those of one file, also when a symbolic
	// link on the way changes at this moment.
	location, lerr := Location(path)
	target := path
	if lerr == nil {
		target = location
	}
	data, err := readPrivate(target)
	if err != nil {
		return nil, at(err, path)
	}
	if lerr != nil {
		return nil, &LoadError{Path: path, Problem: "cannot be located (" + lerr.Error() + ")"}
	}
	cfg, err := decode(data)
	if err != nil {
		return nil, at(err, path)
	}
	cfg.path, cfg.location = path, location
	return cfg, nil
}
