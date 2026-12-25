package config

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Create writes a new configuration that has no repositories. It never
// replaces a file: when anything is at path already, it returns ErrExists and
// leaves it as it is.
func Create(path string) error {
	unlock, err := prepare(path)
	if err != nil {
		return err
	}
	defer unlock()
	return create(path, empty())
}

// AddRepository adds one repository to the configuration, in dry-run mode
// and with disclosure on, permitting the given actions. It creates the
// configuration when there is none.
//
// Every other setting is kept as it is, a live mode included. A configuration
// that does not load is not changed. Two calls at the same moment, also from
// two processes, do not lose each other's repository.
func AddRepository(path, alias, name string, allow []Action) error {
	if !validAlias(alias) {
		return fmt.Errorf("the alias is not valid: %s", aliasRule)
	}
	if !validName(name) {
		return fmt.Errorf("the repository %s", nameRule)
	}
	for i, a := range allow {
		if !slices.Contains(actions, a) {
			return &UnknownActionError{Name: string(a)}
		}
		if slices.Contains(allow[:i], a) {
			return fmt.Errorf("the action %q is given twice", string(a))
		}
	}

	// The lock is held from before the configuration is read until the new
	// one is in place and checked.
	unlock, err := prepare(path)
	if err != nil {
		return err
	}
	defer unlock()

	cfg, err := Load(path)
	missing := errors.Is(err, fs.ErrNotExist)
	switch {
	case missing:
		cfg = empty()
	case err != nil:
		return err
	}
	if _, ok := cfg.repos[alias]; ok {
		return fmt.Errorf("configuration %s: %q: %w", path, alias, ErrAliasExists)
	}
	for _, r := range cfg.repos {
		if strings.EqualFold(r.name, name) {
			return fmt.Errorf("configuration %s: the repository is already configured as %q", path, r.alias)
		}
	}

	next := &Config{account: cfg.account, repos: maps.Clone(cfg.repos)}
	next.repos[alias] = Repository{
		alias:      alias,
		name:       name,
		mode:       ModeDryRun,
		allow:      slices.Clone(allow),
		disclosure: true,
	}
	if missing {
		return create(path, next)
	}
	return replace(path, next)
}

func empty() *Config {
	return &Config{
		account: Account{provider: ProviderBitbucketCloud, credential: CredentialKeychain},
		repos:   map[string]Repository{},
	}
}

// prepare makes sure that the directory of the configuration exists and
// locks it against other Hardline processes that change the configuration.
func prepare(path string) (unlock func(), err error) {
	if !supported {
		return nil, errUnsupported
	}
	dir := directory(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot create the configuration directory: %w", err)
	}
	return lockDir(dir)
}

// directory returns the directory part of the path of the configuration,
// exactly as it is written.
//
// The lock, the temporary file and the configuration have to be in one
// directory, and only the filesystem knows which one that is. filepath.Dir
// would simplify "link/.." away by the text alone, and when link is a
// symbolic link the result names another directory than the one that holds
// the file.
func directory(path string) string {
	dir, _ := filepath.Split(path)
	if dir == "" {
		return "."
	}
	return dir
}

// create writes a configuration where there is none. The file appears
// complete or not at all, and a file that is already there, or that another
// program creates at the same moment, is never replaced.
func create(path string, cfg *Config) error {
	data, err := candidate(cfg)
	if err != nil {
		return err
	}
	tmp, err := writeTemp(directory(path), data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// A hard link fails when the name is taken. A rename would replace it.
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("configuration %s: %w", path, ErrExists)
		}
		return fmt.Errorf("cannot create configuration %s: %w", path, err)
	}
	return verify(path)
}

// replace writes a new version of the configuration that was just loaded.
func replace(path string, cfg *Config) error {
	data, err := candidate(cfg)
	if err != nil {
		return err
	}
	tmp, err := writeTemp(directory(path), data)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("cannot update configuration %s: %w", path, err)
	}
	return verify(path)
}

// candidate returns the bytes of a configuration, after checking that the
// loader will accept them: their size and their content.
func candidate(cfg *Config) ([]byte, error) {
	data, err := encode(cfg)
	if err != nil {
		return nil, fmt.Errorf("cannot write the configuration: %w", err)
	}
	if len(data) > maxSize {
		return nil, errors.New("nothing was written, because the configuration would be larger than 1 MiB, which Hardline does not load")
	}
	if _, err := decode(data); err != nil {
		var le *LoadError
		if errors.As(err, &le) {
			return nil, fmt.Errorf("nothing was written, because the result would not load: %s: %s", le.Field, le.Problem)
		}
		return nil, fmt.Errorf("nothing was written, because the result would not load: %w", err)
	}
	return data, nil
}

// verify loads what was written, through the same checks as every reader.
func verify(path string) error {
	_, err := Load(path)
	return err
}

// The file as it is written. Loading does not use these types: it reads the
// file with the strict parser.
type fileJSON struct {
	Account      accountJSON               `json:"account"`
	Repositories map[string]repositoryJSON `json:"repositories"`
}

type accountJSON struct {
	Provider   string `json:"provider"`
	ActorID    string `json:"actor_id"`
	Credential string `json:"credential"`
}

type repositoryJSON struct {
	Repository   string   `json:"repository"`
	RepositoryID string   `json:"repository_id"`
	Mode         string   `json:"mode"`
	Allow        []string `json:"allow"`
	Disclosure   bool     `json:"disclosure"`
}

func encode(cfg *Config) ([]byte, error) {
	out := fileJSON{
		Account: accountJSON{
			Provider:   cfg.account.provider,
			ActorID:    cfg.account.actorID,
			Credential: cfg.account.credential,
		},
		Repositories: make(map[string]repositoryJSON, len(cfg.repos)),
	}
	for alias, r := range cfg.repos {
		allow := make([]string, len(r.allow))
		for i, a := range r.allow {
			allow[i] = string(a)
		}
		out.Repositories[alias] = repositoryJSON{
			Repository:   r.name,
			RepositoryID: r.id,
			Mode:         string(r.mode),
			Allow:        allow,
			Disclosure:   r.disclosure,
		}
	}
	data, err := json.Marshal(out, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
