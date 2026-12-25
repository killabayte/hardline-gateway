package config

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// Bindings are remote identities that a command found on the forge.
type Bindings struct {
	// Account is the identity of the authenticated account.
	Account string
	// Repositories maps an alias to the identity of its repository.
	Repositories map[string]string
}

// Bind records identities in the configuration that snapshot was loaded
// from, and only in that one.
//
// The identities were found on the forge for the configuration as snapshot
// holds it. Under the lock the file is read again, and when it holds anything
// else Bind returns ErrChanged and records nothing: a result is never attached
// to a configuration it was not found for.
//
// A binding is set where there is none. Where the same identity is there
// already nothing changes, and another one is an *IdentityMismatchError. The
// whole result is checked before anything is written, so two aliases never
// end up with one identity.
//
// commit, when it is not nil, runs after every check has passed and before
// the file is written, still under the lock. A command stores the credential
// there. When commit fails the file is not written.
func Bind(snapshot *Config, found Bindings, commit func() error) error {
	if !validID(found.Account) || found.Account == "" {
		return errors.New("the identity of the account is not a UUID in braces")
	}
	for _, id := range found.Repositories {
		if !validID(id) || id == "" {
			return errors.New("the identity of a repository is not a UUID in braces")
		}
	}

	unlock, current, err := reopen(snapshot)
	if err != nil {
		return err
	}
	defer unlock()

	next := current.clone()
	switch bound := next.account.actorID; {
	case bound == "":
		next.account.actorID = strings.ToLower(found.Account)
	case !strings.EqualFold(bound, found.Account):
		return &IdentityMismatchError{}
	}
	for alias, id := range found.Repositories {
		r, ok := next.repos[alias]
		switch {
		case !ok:
			return &UnknownRepositoryError{Alias: alias}
		case r.id == "":
			r.id = strings.ToLower(id)
			next.repos[alias] = r
		case !strings.EqualFold(r.id, id):
			return &IdentityMismatchError{Alias: alias}
		}
	}
	data, err := candidate(next)
	if err != nil {
		return err
	}
	if commit != nil {
		if err := commit(); err != nil {
			return err
		}
	}
	if same(next, current) {
		return nil
	}
	return install(current.location, data)
}

// AddBoundRepository adds one repository with its remote identity, in dry-run
// mode and with disclosure on, to the configuration that snapshot was loaded
// from. Like Bind it returns ErrChanged, and adds nothing, when the file holds
// anything else by now.
func AddBoundRepository(snapshot *Config, alias, name, id string, allow []Action) error {
	if err := checkNew(alias, name, allow); err != nil {
		return err
	}
	if !validID(id) || id == "" {
		return errors.New("the identity of the repository is not a UUID in braces")
	}
	unlock, current, err := reopen(snapshot)
	if err != nil {
		return err
	}
	defer unlock()
	if current.account.actorID == "" {
		return fmt.Errorf("configuration %s: %w: its account is not bound", snapshot.path, ErrChanged)
	}
	next, err := current.with(snapshot.path, alias, name, strings.ToLower(id), allow)
	if err != nil {
		return err
	}
	return replace(current.location, next)
}

// CanAdd reports whether the alias and the repository are free in the
// configuration, before a command asks the forge about the repository.
func (c *Config) CanAdd(alias, name string, allow []Action) error {
	if err := checkNew(alias, name, allow); err != nil {
		return err
	}
	_, err := c.with(c.path, alias, name, "", allow)
	return err
}

// reopen locks the configuration and reads it again. It returns ErrChanged
// when the file no longer holds what snapshot holds, or when the path of
// snapshot leads to another place than the one snapshot was loaded from.
//
// The place matters as much as the content: the credential of a command was
// chosen by the location of snapshot. The lock is taken there, the path has
// to lead there still, and the caller writes there: to the location of the
// configuration that reopen returns, which is the location of snapshot.
func reopen(snapshot *Config) (unlock func(), current *Config, err error) {
	if !supported {
		return nil, nil, errUnsupported
	}
	// The directory is not created here: a configuration was loaded from it.
	unlock, err = lockDir(directory(snapshot.location))
	if err != nil {
		return nil, nil, err
	}
	current, err = Load(snapshot.path)
	switch {
	case err != nil:
	case current.location != snapshot.location:
		err = fmt.Errorf("configuration %s: %w: the path leads to another place now", snapshot.path, ErrChanged)
	case !same(current, snapshot):
		err = fmt.Errorf("configuration %s: %w", snapshot.path, ErrChanged)
	}
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return unlock, current, nil
}

// same reports whether two configurations say the same: the account, every
// repository and every setting of each.
func same(a, b *Config) bool {
	x, errA := encode(a)
	y, errB := encode(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}
