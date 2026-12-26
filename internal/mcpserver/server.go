// Package mcpserver serves the Model Context Protocol to one agent.
//
// It offers the tools that read a review: open_review, read_patch and
// list_threads. Everything that a tool returns of a change was written by
// other people. It leaves this package as the value of a named member of a
// result and as nothing else: no description, no name of a member and no
// text of a failure is made of it.
package mcpserver

import (
	"context"
	"crypto/rand"
	"io"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// Name is the name the server gives itself to a client.
const Name = "hardline"

// The limits of this release. Sizes are in bytes.
const (
	// One process holds so many reviews and so much captured content.
	maxReviews = 16
	maxContent = 64 << 20
	// One review takes so many changed files.
	maxFiles = 200
	// One page has so much patch text, or so much text of comments.
	patchPage  = 16 << 10
	threadPage = 16 << 10
	// So much is kept of the text of one comment, of the title and of the
	// description of a change, and of the name that an account shows.
	maxBody        = 8 << 10
	maxTitle       = 1 << 10
	maxDescription = 8 << 10
	maxName        = 256
	// resultLimit bounds one result of a tool as it is written: the whole
	// result in JSON, with its structured content, the copy of that as text
	// and every escape. The envelope of the protocol around it is not
	// counted.
	resultLimit = 64 << 10
	// protocolRoom is kept free of that for what the SDK adds to a result
	// after a tool has returned it: the name and the version of the server
	// and the type of the result. ownLimit is what a tool may fill.
	protocolRoom = 1 << 10
	ownLimit     = resultLimit - protocolRoom
)

// Forge is the account of the owner at the provider, with the credential
// that it was connected with.
type Forge interface {
	// Viewer returns the identity of the account that the credential
	// authenticates.
	Viewer(ctx context.Context) (string, error)
	// Reader returns what reads the changes of one repository, and of no
	// other.
	Reader(repo forge.Repo) (review.Source, error)
}

// Options are what the server is started with.
type Options struct {
	// Version names this build.
	Version string
	// Config is the configuration as it was loaded when the process began.
	// It is not read again.
	Config *config.Config
	// ValidChange reports whether a text can be the identifier of a change
	// at the provider. It asks nobody.
	ValidChange func(change string) bool
	// Connect returns the account of the owner with the credential of the
	// configuration. It may read the credential. It sends nothing.
	Connect func(ctx context.Context) (Forge, error)
}

// Run serves one client on standard input and output. It returns when the
// client closes the connection or ctx is cancelled.
//
// Standard output belongs to the protocol: nothing else may write to it
// while Run is active. Starting the server and listing its tools read no
// credential and send nothing.
func Run(ctx context.Context, o Options) error {
	return New(o).Run(ctx, &mcp.StdioTransport{})
}

// New returns the server, for a transport of the caller's choice. Its
// handles are made from the system's source of randomness, which nothing
// replaces: no option, no variable of the environment and no configuration.
func New(o Options) *mcp.Server { return serverOf(o, rand.Reader) }

func serverOf(o Options, random io.Reader) *mcp.Server {
	server := mcp.NewServer(
		&mcp.Implementation{Name: Name, Version: o.Version},
		// The tools and nothing else. Without this the SDK advertises a
		// logging capability, and a list of tools that may change.
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}},
	)
	g := &gateway{options: o, store: review.NewStore(review.Limits{
		Reviews: maxReviews, Content: maxContent, Files: maxFiles,
		PatchPage: patchPage, ThreadPage: threadPage,
		Body: maxBody, Title: maxTitle, Description: maxDescription, Name: maxName,
		PatchFits: patchFits, ThreadsFit: threadsFit,
	}, random)}
	for _, t := range g.tools() {
		server.AddTool(&mcp.Tool{Name: t.name, Description: t.description, InputSchema: t.schema()}, t.handler())
	}
	return server
}

// gateway is the state of one server: the open reviews, and the account
// once it is known to be the right one.
type gateway struct {
	options Options
	store   *review.Store

	mu sync.Mutex
	// account is the connection whose credential was shown to belong to
	// the bound account. It is kept with that credential, so that what was
	// shown of one token never stands for another.
	account Forge
	// foreign: the credential was shown to belong to another account.
	foreign bool
}

// verified returns the account of the owner, once its credential has been
// shown to belong to the account that the configuration is bound to.
//
// The forge is asked the first time that a call gets this far, and again
// only while it has not answered: a failure to ask is not remembered, and
// the call that met it is not tried again by itself. An answer is
// remembered for as long as the process lives, also when it is that the
// token belongs to somebody else.
func (g *gateway) verified(ctx context.Context) (Forge, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.account != nil:
		return g.account, nil
	case g.foreign:
		return nil, said(textAnotherAccount)
	}
	account, err := g.options.Connect(ctx)
	if err != nil || account == nil {
		return nil, said(textCredential)
	}
	viewer, err := account.Viewer(ctx)
	if err != nil {
		return nil, said(textViewer + because(err))
	}
	if !strings.EqualFold(viewer, g.options.Config.Account().ActorID()) {
		g.foreign = true
		return nil, said(textAnotherAccount)
	}
	g.account = account
	return account, nil
}
