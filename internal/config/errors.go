package config

import (
	"errors"
	"fmt"
	"strings"
)

// LoadError says why a configuration file was refused: which file, which
// field when the problem has one, what is wrong and what to do about it.
//
// It never contains a value read from the file. A value in the wrong place
// may be a secret.
type LoadError struct {
	Path    string
	Field   string
	Problem string
	Fix     string

	cause error
}

func (e *LoadError) Error() string {
	var b strings.Builder
	b.WriteString("configuration ")
	b.WriteString(e.Path)
	if e.Field != "" {
		b.WriteString(": ")
		b.WriteString(e.Field)
	}
	b.WriteString(": ")
	b.WriteString(e.Problem)
	if e.Fix != "" {
		b.WriteString(". ")
		b.WriteString(e.Fix)
	}
	return b.String()
}

// Unwrap returns the underlying error, so that a missing file can be told
// apart with errors.Is(err, fs.ErrNotExist).
func (e *LoadError) Unwrap() error { return e.cause }

// invalid reports a problem with the content of the file.
func invalid(field, problem string) *LoadError {
	return &LoadError{Field: field, Problem: problem, Fix: "Correct the file and try again."}
}

// at records which file an error from decoding belongs to.
func at(err error, path string) error {
	var le *LoadError
	if errors.As(err, &le) {
		le.Path = path
	}
	return err
}

// UnknownActionError reports a permission name that does not exist.
type UnknownActionError struct{ Name string }

func (e *UnknownActionError) Error() string {
	return fmt.Sprintf("%q is not an action; the actions are %s", e.Name, actionList())
}

// UnknownRepositoryError reports an alias that the configuration does not
// have. Such a repository is denied, reads included.
type UnknownRepositoryError struct{ Alias string }

func (e *UnknownRepositoryError) Error() string {
	return fmt.Sprintf("repository %q is not configured, so every access to it is denied", e.Alias)
}

// NotBoundError reports that the account, or the repository named by Alias,
// has no remote identity yet. Access is denied until the owner binds it.
type NotBoundError struct {
	// Alias is empty when the account itself is not bound.
	Alias string
}

func (e *NotBoundError) Error() string {
	if e.Alias == "" {
		return "the account is not bound to its remote identity, so every access is denied until the owner binds it"
	}
	return fmt.Sprintf("repository %q is not bound to its remote identity, so every access to it is denied until the owner binds it", e.Alias)
}

// NotPermittedError reports an action that the repository does not grant.
type NotPermittedError struct {
	Alias  string
	Action Action
}

func (e *NotPermittedError) Error() string {
	return fmt.Sprintf("repository %q does not permit %q", e.Alias, string(e.Action))
}

// IdentityMismatchError reports that the forge gave another identity than the
// one the configuration is bound to. A binding is never replaced: the owner
// clears it in the file to bind anew.
type IdentityMismatchError struct {
	// Alias is empty when the account itself does not match.
	Alias string
}

func (e *IdentityMismatchError) Error() string {
	if e.Alias == "" {
		return "the configuration is bound to another account"
	}
	return fmt.Sprintf("repository %q is bound to another identity", e.Alias)
}

// ErrChanged reports that the configuration is no longer the one that a
// command checked against the forge. What the command found belongs to the
// earlier configuration and is not recorded in the present one.
var ErrChanged = errors.New("the configuration changed while the command was working")

// ErrUnverified reports that the configuration was written and that reading
// it back failed. The new configuration is in place all the same: a command
// that gets this error has changed the file.
var ErrUnverified = errors.New("the configuration was written, but it could not be read back")

// ErrExists reports that a configuration is already there. It is never
// replaced by a new one.
var ErrExists = errors.New("the configuration already exists and was left unchanged")

// ErrAliasExists reports that the configuration already has the alias.
var ErrAliasExists = errors.New("the alias is already configured")

// actionList returns the permission names as an English list.
func actionList() string {
	names := make([]string, len(actions))
	for i, a := range actions {
		names[i] = string(a)
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
