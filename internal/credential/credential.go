package credential

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
)

// Variable is the environment variable that holds the token when the
// configuration selects the "env" store.
const Variable = "HARDLINE_BITBUCKET_TOKEN"

// ErrNotStored reports that the selected store holds no token.
var ErrNotStored = errors.New("no token is stored for this configuration")

// ErrStoredMalformed reports that the store holds something that is not a
// token.
var ErrStoredMalformed = errors.New("what is stored for this configuration is not a well-formed token")

// ErrUnsupported reports that this system has no Keychain.
var ErrUnsupported = errors.New(`the Keychain store needs macOS; on this system set account.credential to "env" in the configuration and give the token in ` + Variable)

// FromEnvironment returns the token in the environment variable. Nothing
// else is consulted when it is missing.
func FromEnvironment() (Secret, error) {
	text, ok := os.LookupEnv(Variable)
	if !ok || text == "" {
		return Secret{}, fmt.Errorf("the environment variable %s is not set: %w", Variable, ErrNotStored)
	}
	token, err := Parse(text)
	if err != nil {
		return Secret{}, fmt.Errorf("the environment variable %s: %w", Variable, ErrStoredMalformed)
	}
	return token, nil
}

// Vault is the place of the token of one configuration.
type Vault interface {
	// Load returns the stored token, or ErrNotStored.
	Load(ctx context.Context) (Secret, error)
	// Save stores the token in place of the one that may be there.
	Save(ctx context.Context, token Secret) error
}

// KeychainError reports that the Keychain did not do what was asked. It says
// nothing that the keychain tool printed.
type KeychainError struct {
	// Storing is true for a failed Save and false for a failed Load.
	Storing bool
	// Problem is one of a fixed set of descriptions.
	Problem string
	// Uncertain is true when a Save may have replaced the token all the same.
	Uncertain bool
}

func (e *KeychainError) Error() string {
	if e.Storing {
		return "the token could not be stored in the Keychain: " + e.Problem
	}
	return "the token could not be read from the Keychain: " + e.Problem
}

// The item of a configuration in the Keychain. The service is the same for
// all; the account carries a digest of the location of the configuration
// file, so two configurations never share or replace a token.
const service = "hardline"

func slot(location string) string {
	sum := sha256.Sum256([]byte(location))
	return "bitbucket-cloud-" + hex.EncodeToString(sum[:])
}
