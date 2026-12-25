package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/credential"
)

// runAuth takes a token, checks it with the forge, stores it and binds what
// is not bound yet.
//
// Nothing is stored or written before the token has shown, on the forge,
// that it belongs to the account of this configuration. Then, under the
// lock of the configuration and only when the file still says what was
// checked, the token is stored and the identities are recorded.
func (p *program) runAuth(args []string) int {
	flags := newFlags("auth", p.stderr)
	var configPath once
	flags.Var(&configPath, "config", "")
	// An argument here may be a token that was pasted by mistake. It is
	// refused without being repeated.
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		return exitUsage
	case flags.NArg() > 0:
		return usageError(p.stderr, "auth takes no argument: the token is typed at the prompt or read from standard input, never given on the command line")
	}
	if configPath.given && configPath.value == "" {
		return usageError(p.stderr, "--config needs a path")
	}
	path, err := configFile(configPath)
	if err != nil {
		return failure(p.stderr, err)
	}
	snapshot, err := config.Load(path)
	if err != nil {
		return failure(p.stderr, err)
	}

	// The candidate token, from the store that the configuration selects.
	var vault credential.Vault
	var token credential.Secret
	if snapshot.Account().Credential() == config.CredentialEnv {
		token, err = credential.FromEnvironment()
	} else if vault, err = p.vault(snapshot); err == nil {
		token, err = p.readToken()
	}
	if err != nil {
		return p.refused(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := bitbucket.New(token, version, p.network)
	viewer, err := client.Viewer(ctx)
	if err != nil {
		return p.refused(fmt.Errorf("the token was not verified: %w", err))
	}
	// A token of another account reads no repository and is not stored.
	wasBound := snapshot.Account().ActorID() != ""
	if wasBound && !strings.EqualFold(viewer, snapshot.Account().ActorID()) {
		return p.refused(errAnotherAccount)
	}

	found := config.Bindings{Account: viewer, Repositories: map[string]string{}}
	type miss struct {
		repository config.Repository
		err        error
	}
	var missed []miss
	for _, r := range snapshot.Repositories() {
		if r.ID() != "" {
			continue
		}
		id, err := client.Repository(ctx, r.Name())
		if err != nil {
			missed = append(missed, miss{r, err})
			continue
		}
		found.Repositories[r.Alias()] = id
	}
	if ctx.Err() != nil {
		return p.refused(errors.New("the command was interrupted"))
	}

	attempted, stored := false, false
	err = config.Bind(snapshot, found, func() error {
		if vault == nil {
			return nil
		}
		attempted = true
		if err := vault.Save(ctx, token); err != nil {
			return err
		}
		stored = true
		return nil
	})
	var ke *credential.KeychainError
	switch {
	case err == nil:
	case stored:
		// The two stores cannot be changed in one step.
		fmt.Fprintf(p.stderr, "hardline: the token is stored in the Keychain, but the configuration was not updated: %v\n", err)
		fmt.Fprintln(p.stderr, "Run hardline auth again to record the identities.")
		return exitFailure
	case attempted && errors.As(err, &ke) && ke.Uncertain:
		fmt.Fprintf(p.stderr, "hardline: %v\n", err)
		fmt.Fprintln(p.stderr, "The configuration was not changed. The Keychain may hold the new token or the earlier one.")
		fmt.Fprintln(p.stderr, "Run hardline doctor to see whether the stored token works, or run hardline auth again.")
		return exitFailure
	default:
		return p.refused(err)
	}

	fmt.Fprintf(p.stdout, "Bitbucket accepts the token for the account %s.\n", viewer)
	if vault != nil {
		fmt.Fprintf(p.stdout, "The token is stored in the Keychain, for the configuration %s.\n", snapshot.Path())
	} else {
		fmt.Fprintf(p.stdout, "The token stays in the environment variable %s and is stored nowhere.\n", credential.Variable)
	}
	if !wasBound {
		fmt.Fprintln(p.stdout, "Bound the account to that identity.")
	}
	for _, alias := range slices.Sorted(maps.Keys(found.Repositories)) {
		r, _ := repositoryOf(snapshot, alias)
		fmt.Fprintf(p.stdout, "Bound repository %q (%s) to %s.\n", alias, r.Name(), found.Repositories[alias])
	}
	if len(snapshot.Repositories()) == 0 {
		fmt.Fprintln(p.stdout, "No repository is configured. Add one with: hardline init --repo ALIAS=WORKSPACE/NAME --allow comment,approve")
	}
	if len(missed) == 0 {
		return exitOK
	}
	for _, m := range missed {
		fmt.Fprintf(p.stderr, "hardline: repository %q (%s) was not bound: %v\n", m.repository.Alias(), m.repository.Name(), m.err)
	}
	fmt.Fprintln(p.stderr, "It stays without an identity and is not reachable. Correct what is wrong and run hardline auth again.")
	return exitFailure
}

func repositoryOf(cfg *config.Config, alias string) (config.Repository, bool) {
	for _, r := range cfg.Repositories() {
		if r.Alias() == alias {
			return r, true
		}
	}
	return config.Repository{}, false
}

// readToken obtains the token from the owner: typed at a prompt that does
// not show it when standard input is a terminal, and otherwise one line of
// standard input.
func (p *program) readToken() (credential.Secret, error) {
	file, ok := p.stdin.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return credential.Read(p.stdin)
	}
	fmt.Fprint(p.stderr, "Bitbucket API token (it is not shown): ")
	line, err := term.ReadPassword(int(file.Fd()))
	fmt.Fprintln(p.stderr)
	switch {
	case err != nil:
		return credential.Secret{}, errors.New("the token could not be read from the terminal")
	case len(line) == 0:
		return credential.Secret{}, credential.ErrNoInput
	}
	return credential.Parse(string(line))
}
