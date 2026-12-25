package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
)

// runDoctor checks, in this order, the configuration, the token, the account
// and each repository. It reads only: no file is written, nothing is stored
// and the forge gets GET requests alone.
//
// A check that fails ends the checks that need it. Without a valid
// configuration there is no token to look for, without a token no request,
// and without the right account no repository is asked for.
func (p *program) runDoctor(args []string) int {
	flags := newFlags("doctor", p.stderr)
	var configPath once
	flags.Var(&configPath, "config", "")
	if code, ok := parse(flags, args, p.stderr); !ok {
		return code
	}
	if configPath.given && configPath.value == "" {
		return usageError(p.stderr, "--config needs a path")
	}
	path, err := configFile(configPath)
	if err != nil {
		return failure(p.stderr, err)
	}

	passed := func(check, detail string) { fmt.Fprintf(p.stdout, "ok    %s: %s\n", check, detail) }
	stop := func(check, problem string) int {
		fmt.Fprintf(p.stdout, "FAIL  %s: %s\n", check, problem)
		fmt.Fprintln(p.stdout, "The checks after this one were not made, because they need it.")
		return exitFailure
	}

	cfg, err := config.Load(path)
	if err != nil {
		return stop("configuration", err.Error())
	}
	passed("configuration", cfg.Path())

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	token, store, err := p.token(ctx, cfg)
	if err != nil {
		return stop("credential", err.Error())
	}
	passed("credential", "a token is in the "+store)

	bound := cfg.Account().ActorID()
	if bound == "" {
		return stop("account", "it is not bound to its identity. Run: hardline auth")
	}
	client := bitbucket.New(token, version, p.network)
	switch viewer, err := client.Viewer(ctx); {
	case err != nil:
		return stop("account", err.Error())
	case !strings.EqualFold(viewer, bound):
		return stop("account", errAnotherAccount.Error()+". Run: hardline auth")
	}
	passed("account", "Bitbucket accepts the token for "+bound)

	failed := false
	fail := func(alias, problem string) {
		failed = true
		fmt.Fprintf(p.stdout, "FAIL  repository %s: %s\n", alias, problem)
	}
	repositories := cfg.Repositories()
	if len(repositories) == 0 {
		passed("repositories", "none is configured, so every access is denied")
	}
	for _, r := range repositories {
		if r.ID() == "" {
			fail(r.Alias(), r.Name()+" is not bound to its identity. Run: hardline auth")
			continue
		}
		switch id, err := client.Repository(ctx, r.Name()); {
		case err != nil:
			fail(r.Alias(), r.Name()+": "+err.Error())
		case !strings.EqualFold(id, r.ID()):
			// The name is the same and the repository behind it is not.
			fail(r.Alias(), r.Name()+" is another repository now than the one this configuration is bound to")
		default:
			passed("repository "+r.Alias(), fmt.Sprintf("%s is readable and is %s (%s)", r.Name(), r.ID(), r.Mode()))
		}
	}
	if failed {
		return exitFailure
	}
	fmt.Fprintln(p.stdout, "Every check passed. Nothing was changed.")
	return exitOK
}
