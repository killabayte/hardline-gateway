// Command hardline is the gateway through which a local agent conducts a
// code review as its owner.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/credential"
	"github.com/killabayte/hardline-gateway/internal/mcpserver"
)

// version names this build. A release sets it when it links the executable.
var version = "0.1.0-dev"

const (
	exitOK      = 0
	exitFailure = 1 // the command could not do its work
	exitUsage   = 2 // the command line is wrong
)

const usage = `Hardline: code review on your behalf.

Usage:
  hardline init [--config PATH]
  hardline init [--config PATH] --repo ALIAS=WORKSPACE/NAME [--allow ACTIONS]
  hardline auth [--config PATH]
  hardline doctor [--config PATH]
  hardline mcp [--config PATH]
  hardline version
  hardline help

Commands:
  init     Create the private configuration. With --repo, add one repository
           to it, in dry-run mode, permitting the comma-separated ACTIONS.
  auth     Take your Bitbucket API token, check it with Bitbucket, store it
           and bind the account and the repositories to their identities.
           The token is typed at a prompt or read from standard input. It
           is never an argument.
  doctor   Check the configuration, the token, the account and every
           repository. It reads only and changes nothing.
  mcp      Serve the Model Context Protocol on standard input and output.
           An MCP client starts this command.
  version  Print the version.
  help     Print this text.

Actions: comment, approve, request_changes, withdraw_approval,
withdraw_request_changes, decline.

Without --config the configuration is hardline/config.json in your user
configuration directory. No command sets live mode: you enable it for a
repository by editing the configuration.
`

// program is one run of the command: its streams, and how it reaches the
// forge and the Keychain.
//
// A release reaches the real network and the real Keychain. The two fields
// are there for tests, which put a local stand-in behind them. No argument,
// environment variable or configuration value sets them.
type program struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	network        bitbucket.Network
	keychain       func(location string) (credential.Vault, error)
}

func main() {
	p := &program{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, keychain: credential.Keychain}
	os.Exit(p.run(os.Args[1:]))
}

// run executes one command and returns the exit status. In the mcp command
// standard output carries the protocol, so run itself never writes to it there.
func (p *program) run(args []string) int {
	stdout, stderr := p.stdout, p.stderr
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	command, rest := args[0], args[1:]
	switch command {
	case "init":
		return p.runInit(rest)
	case "auth":
		return p.runAuth(rest)
	case "doctor":
		return p.runDoctor(rest)
	case "mcp":
		return runMCP(rest, stderr)
	case "version", "help", "-h", "--help":
		if len(rest) > 0 {
			return usageError(stderr, command+" takes no arguments")
		}
		if command == "version" {
			fmt.Fprintf(stdout, "hardline %s\n", version)
		} else {
			fmt.Fprint(stdout, usage)
		}
		return exitOK
	}
	return usageError(stderr, fmt.Sprintf("unknown command %q", command))
}

func (p *program) runInit(args []string) int {
	stdout, stderr := p.stdout, p.stderr
	flags := newFlags("init", stderr)
	var configPath, repo, allow once
	flags.Var(&configPath, "config", "")
	flags.Var(&repo, "repo", "")
	flags.Var(&allow, "allow", "")
	if code, ok := parse(flags, args, stderr); !ok {
		return code
	}
	// Everything about the command line is settled before a configuration
	// is read or written.
	switch {
	case configPath.given && configPath.value == "":
		return usageError(stderr, "--config needs a path")
	case allow.given && !repo.given:
		return usageError(stderr, "--allow needs --repo")
	}
	var alias, name string
	var actions []config.Action
	if repo.given {
		var ok bool
		alias, name, ok = strings.Cut(repo.value, "=")
		if !ok || alias == "" || name == "" {
			return usageError(stderr, "--repo takes ALIAS=WORKSPACE/NAME")
		}
		for _, part := range list(allow.value) {
			action, err := config.ParseAction(part)
			if err != nil {
				return usageError(stderr, "--allow: "+err.Error())
			}
			actions = append(actions, action)
		}
	}

	path, err := configFile(configPath)
	if err != nil {
		return failure(stderr, err)
	}
	if !repo.given {
		if err := config.Create(path); err != nil {
			return failure(stderr, err)
		}
		fmt.Fprintf(stdout, "Created %s.\n", path)
		fmt.Fprintln(stdout, "It configures no repository, so every access is denied.")
		fmt.Fprintln(stdout, "Add one with: hardline init --repo ALIAS=WORKSPACE/NAME --allow comment,approve")
		return exitOK
	}

	// Without a bound account the repository comes in without an identity,
	// and hardline auth binds both. With one, the forge is asked now, and
	// the repository comes in bound or not at all.
	id := ""
	snapshot, err := config.Load(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), err == nil && snapshot.Account().ActorID() == "":
		if err := config.AddRepository(path, alias, name, actions); err != nil {
			return p.refused(err)
		}
	case err != nil:
		return failure(stderr, err)
	default:
		if id, err = p.resolve(snapshot, alias, name, actions); err != nil {
			return p.refused(err)
		}
		if err := config.AddBoundRepository(snapshot, alias, name, id, actions); err != nil {
			return p.refused(err)
		}
	}
	permitted := "nothing"
	if len(actions) > 0 {
		names := make([]string, len(actions))
		for i, a := range actions {
			names[i] = string(a)
		}
		permitted = strings.Join(names, ", ")
	}
	identity := id
	if identity == "" {
		identity = "not bound yet"
	}
	fmt.Fprintf(stdout, "Added repository %q (%s) to %s.\n", alias, name, path)
	fmt.Fprintf(stdout, "  identity    %s\n  mode        dry-run\n  allow       %s\n  disclosure  on\n", identity, permitted)
	fmt.Fprintln(stdout, "No command sets live mode: edit the configuration to enable it.")
	if id == "" {
		fmt.Fprintln(stdout, "The repository is not reachable until the account and the repository are bound to their identities. Run: hardline auth")
	}
	return exitOK
}

// resolve asks the forge for the identity of a repository that is to be
// added to a configuration with a bound account. The stored token has to
// authenticate as that account.
func (p *program) resolve(snapshot *config.Config, alias, name string, actions []config.Action) (string, error) {
	// What can be refused without the forge is refused first.
	if err := snapshot.CanAdd(alias, name, actions); err != nil {
		return "", err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	token, _, err := p.token(ctx, snapshot)
	if err != nil {
		return "", err
	}
	client := bitbucket.New(token, version, p.network)
	viewer, err := client.Viewer(ctx)
	if err != nil {
		return "", fmt.Errorf("the account was not verified: %w", err)
	}
	if !strings.EqualFold(viewer, snapshot.Account().ActorID()) {
		return "", errAnotherAccount
	}
	id, err := client.Repository(ctx, name)
	if err != nil {
		return "", fmt.Errorf("the repository %s was not verified: %w", name, err)
	}
	return id, nil
}

var errAnotherAccount = errors.New("the token belongs to another account than the one this configuration is bound to")

// token returns the token of the configuration from the store that the
// configuration selects, and the name of that store. The other store is not
// consulted, whatever it holds.
func (p *program) token(ctx context.Context, cfg *config.Config) (credential.Secret, string, error) {
	if cfg.Account().Credential() == config.CredentialEnv {
		token, err := credential.FromEnvironment()
		return token, "environment variable " + credential.Variable, err
	}
	vault, err := p.vault(cfg)
	if err != nil {
		return credential.Secret{}, "", err
	}
	token, err := vault.Load(ctx)
	if errors.Is(err, credential.ErrNotStored) || errors.Is(err, credential.ErrStoredMalformed) {
		err = fmt.Errorf("%w in the Keychain. Run: hardline auth", err)
	}
	return token, "Keychain", err
}

// vault returns the place of the token of the configuration in the Keychain.
func (p *program) vault(cfg *config.Config) (credential.Vault, error) {
	location, err := config.Location(cfg.Path())
	if err != nil {
		return nil, err
	}
	return p.keychain(location)
}

// refused reports a failure that left everything as it was.
func (p *program) refused(err error) int {
	fmt.Fprintf(p.stderr, "hardline: %v\n", err)
	if errors.Is(err, config.ErrChanged) {
		fmt.Fprintln(p.stderr, "Nothing was changed. Run the command again.")
	} else {
		fmt.Fprintln(p.stderr, "Nothing was changed.")
	}
	return exitFailure
}

func runMCP(args []string, stderr io.Writer) int {
	flags := newFlags("mcp", stderr)
	var configPath once
	flags.Var(&configPath, "config", "")
	if code, ok := parse(flags, args, stderr); !ok {
		return code
	}
	if configPath.given && configPath.value == "" {
		return usageError(stderr, "--config needs a path")
	}
	path, err := configFile(configPath)
	if err != nil {
		return failure(stderr, err)
	}
	// An invalid configuration serves nothing.
	if _, err := config.Load(path); err != nil {
		return failure(stderr, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = mcpserver.Run(ctx, version)
	if err != nil && ctx.Err() == nil {
		return failure(stderr, err)
	}
	return exitOK
}

func newFlags(command string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet("hardline "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintf(stderr, "\n%s", usage) }
	return flags
}

// parse reads the flags of a command. When it returns false the command is
// over and the first result is its exit status.
func parse(flags *flag.FlagSet, args []string, stderr io.Writer) (int, bool) {
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return exitOK, false
	case err != nil:
		return exitUsage, false
	case flags.NArg() > 0:
		return usageError(stderr, fmt.Sprintf("unexpected argument %q", flags.Arg(0))), false
	}
	return exitOK, true
}

// once is a flag that may be given one time. With the plain flags of the
// standard library a second value silently replaces the first, which would
// let one --allow hide another.
type once struct {
	value string
	given bool
}

func (o *once) String() string { return o.value }

func (o *once) Set(value string) error {
	if o.given {
		return errors.New("the flag is given more than once")
	}
	o.value, o.given = value, true
	return nil
}

// configFile returns the path of the configuration: the one that was given,
// or the default when the flag is absent. An empty path never means the
// default; the callers refuse it before they get here.
func configFile(flag once) (string, error) {
	if flag.given {
		return flag.value, nil
	}
	return config.DefaultPath()
}

// list splits a comma-separated value. An empty value is an empty list.
func list(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}

func usageError(stderr io.Writer, problem string) int {
	fmt.Fprintf(stderr, "hardline: %s\n\n%s", problem, usage)
	return exitUsage
}

func failure(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "hardline: %v\n", err)
	return exitFailure
}
