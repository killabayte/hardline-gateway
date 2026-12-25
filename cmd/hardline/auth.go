package main

import (
	"context"
	"errors"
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
	path, code, ok := p.configOnly("auth", args)
	if !ok {
		return code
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
		var answer *bitbucket.Error
		if errors.As(err, &answer) && answer.Kind == bitbucket.Unauthorized {
			// This is not a repository that cannot be read: the forge says
			// that the token is not valid. Such a token is not stored, and
			// the one that may be stored stays.
			return p.refused(fmt.Errorf("the token was not verified: Bitbucket took it for the account and then refused it for the repository %s: %w", r.Name(), err))
		}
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
	if err != nil {
		return p.notBound(err, attempted, stored)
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

// notBound reports a failure of the last step of auth, the store of the
// token and the write of the identities, and says exactly which of the two
// was done.
func (p *program) notBound(err error, attempted, stored bool) int {
	var ke *credential.KeychainError
	switch {
	case errors.Is(err, config.ErrUnverified):
		// Everything was done, and the written file could not be read back.
		fmt.Fprintf(p.stderr, "hardline: %v\n", err)
		if stored {
			fmt.Fprintln(p.stderr, "The token is stored in the Keychain and the identities are written to the configuration.")
		} else {
			fmt.Fprintln(p.stderr, "The identities are written to the configuration.")
		}
		fmt.Fprintln(p.stderr, "Check the result with: hardline doctor")
		return exitFailure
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
	}
	return p.refused(err)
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
	// The terminal is set to hand over every key and to show none. Left to
	// collect the line itself, it takes no more than 1024 bytes on macOS,
	// which is less than a token may have.
	fd := int(file.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return credential.Secret{}, errors.New("the terminal could not be set to hide the token")
	}
	// A signal would end the command with the terminal as it is now, so the
	// terminal is put back before the command ends. Ctrl-C needs none of
	// this: it arrives as a key.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	over := make(chan struct{})
	go func() {
		select {
		case <-signals:
			term.Restore(fd, state)
			fmt.Fprintln(p.stderr, "\nhardline: the command was interrupted\nNothing was changed.")
			os.Exit(exitFailure)
		case <-over:
		}
	}()
	token, err := func() (credential.Secret, error) {
		// The terminal is put back whatever happens here.
		defer close(over)
		defer signal.Stop(signals)
		defer term.Restore(fd, state)
		fmt.Fprint(p.stderr, "Bitbucket API token (it is not shown): ")
		return credential.ReadTyped(file)
	}()
	fmt.Fprintln(p.stderr)
	return token, err
}
