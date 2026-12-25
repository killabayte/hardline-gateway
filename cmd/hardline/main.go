// Command hardline is the gateway through which a local agent conducts a
// code review as its owner.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/killabayte/hardline-gateway/internal/config"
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
  hardline mcp [--config PATH]
  hardline version
  hardline help

Commands:
  init     Create the private configuration. With --repo, add one repository
           to it, in dry-run mode, permitting the comma-separated ACTIONS.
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

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one command and returns the exit status. In the mcp command
// standard output carries the protocol, so run itself never writes to it there.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	command, rest := args[0], args[1:]
	switch command {
	case "init":
		return runInit(rest, stdout, stderr)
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

func runInit(args []string, stdout, stderr io.Writer) int {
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
	if err := config.AddRepository(path, alias, name, actions); err != nil {
		return failure(stderr, err)
	}
	permitted := "nothing"
	if len(actions) > 0 {
		names := make([]string, len(actions))
		for i, a := range actions {
			names[i] = string(a)
		}
		permitted = strings.Join(names, ", ")
	}
	fmt.Fprintf(stdout, "Added repository %q (%s) to %s.\n", alias, name, path)
	fmt.Fprintf(stdout, "  mode        dry-run\n  allow       %s\n  disclosure  on\n", permitted)
	fmt.Fprintln(stdout, "No command sets live mode: edit the configuration to enable it.")
	fmt.Fprintln(stdout, "A repository is reachable only once the account and the repository are bound to their remote identities. This version cannot bind them yet.")
	return exitOK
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
