// Package mcpserver serves the Model Context Protocol to one agent.
//
// It offers the tools that read a review, which are open_review, read_patch
// and list_threads, and those that prepare what is said of it: set_draft,
// show_draft and submit_review. The last one simulates a submission or
// publishes it, as the mode of the repository says, and publishes with what
// the server was started with. Nothing in this package can change anything
// at the forge by itself. Everything that a tool
// returns of a change was written by other people. It leaves this package as
// the value of a named member of a result and as nothing else: no
// description, no name of a member and no text of a failure is made of it.
package mcpserver

import (
	"context"
	"crypto/rand"
	stdjson "encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/journal"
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
	maxFiles = journal.MaxFiles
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
	// and the type of the result. ownLimit is what a tool may fill, which is
	// exactly the rest.
	protocolRoom = 1 << 10
	ownLimit     = journal.MaxAnswer
	// maxIdentity bounds the name and the version of the server as the SDK
	// encodes them, with every escape. The other half of the room is more
	// than the SDK puts around them.
	maxIdentity = protocolRoom / 2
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
	// The server goes by it as long as it runs. Before a submission the
	// file is read once more, and has to say the same.
	Config *config.Config
	// ValidChange reports whether a text can be the identifier of a change
	// at the provider. It asks nobody.
	ValidChange func(change string) bool
	// MaxDiscussion is how many comments a discussion has at most that the
	// provider gives whole. Without it nothing is approved.
	MaxDiscussion int
	// Plan turns a draft into the steps of the provider. It asks nobody.
	Plan review.Planner
	// Connect returns the account of the owner with the credential of the
	// configuration. It may read the credential. It sends nothing.
	Connect func(ctx context.Context) (Forge, error)
	// Journal has the submissions of the user.
	Journal *journal.Store
	// Publish returns what publishes on one repository, and on no other, with
	// an account that Connect returned and that was shown to have the
	// identity actor. It is asked for a repository in live mode alone. Nil:
	// the server publishes nothing, and refuses to submit for such a one.
	Publish func(account Forge, repo forge.Repo, actor string) (review.Publisher, error)
}

// ErrIdentity: the name and the version of the server take more room in a
// result than is kept for them.
var ErrIdentity = errors.New("the version of this build is longer than the MCP server of Hardline takes")

// Run serves one client on standard input and output. It returns when the
// client closes the connection or ctx is cancelled. When ctx is cancelled,
// the calls under way are given up with it: nothing more is asked of the
// forge, a capture that waits for its turn does not begin, and no review
// is opened.
//
// Standard output belongs to the protocol: nothing else may write to it
// while Run is active. Starting the server and listing its tools read no
// credential and send nothing.
//
// A step of a publication that was sent already is waited for, and what
// became of it is recorded, before Run returns: when ctx is cancelled and
// when the client is gone. Nothing more is sent then. The SDK does this: it
// ends the calls of a client that is gone, and returns after the last call.
func Run(ctx context.Context, o Options) error { return run(ctx, o, &mcp.StdioTransport{}) }

func run(ctx context.Context, o Options, transport mcp.Transport) error {
	server, err := New(ctx, o)
	if err != nil {
		return err
	}
	return server.Run(ctx, transport)
}

// New returns the server, for a transport of the caller's choice. Its tools
// work while ctx has not ended, whatever becomes of a connection. Its
// handles are made from the system's source of randomness, which nothing
// replaces: no option, no variable of the environment and no configuration.
func New(ctx context.Context, o Options) (*mcp.Server, error) {
	g, err := newGateway(ctx, o, rand.Reader)
	if err != nil {
		return nil, err
	}
	return g.server(), nil
}

// newGateway returns the state of a server that lives as long as life.
func newGateway(life context.Context, o Options, random io.Reader) (*gateway, error) {
	// The SDK writes the name and the version into every result, as it
	// encodes them. They come with the build and have to leave the room
	// that is kept for the SDK to the rest of what it adds.
	identity, err := stdjson.Marshal(&mcp.Implementation{Name: Name, Version: o.Version})
	if err != nil || len(identity) > maxIdentity {
		return nil, ErrIdentity
	}
	return &gateway{life: life, options: o, store: review.NewStore(review.Limits{
		Reviews: maxReviews, Content: maxContent, Files: maxFiles, Talk: journal.MaxTalk, Comments: o.MaxDiscussion,
		PatchPage: patchPage, ThreadPage: threadPage,
		Body: maxBody, Title: maxTitle, Description: maxDescription, Name: maxName,
		PatchFits: patchFits, ThreadsFit: threadsFit,
	}, random)}, nil
}

// server returns the MCP server of the gateway.
func (g *gateway) server() *mcp.Server {
	server := mcp.NewServer(
		&mcp.Implementation{Name: Name, Version: g.options.Version},
		// The tools and nothing else. Without this the SDK advertises a
		// logging capability, and a list of tools that may change.
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}},
	)
	for _, t := range g.tools() {
		server.AddTool(&mcp.Tool{Name: t.name, Description: t.description, InputSchema: t.schema()}, t.handler(g.life))
	}
	return server
}

// gateway is the state of one server: the open reviews, and the account
// once it is known to be the right one.
type gateway struct {
	// life ends when the server is told to stop. Every call ends with it.
	life    context.Context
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
	// For a caller that gave up, the credential is not read and the forge
	// is not asked, whatever either makes of a context that has ended.
	if err := ctx.Err(); err != nil {
		return nil, &forge.Refusal{Reason: forge.Unavailable, Cause: err}
	}
	account, err := g.options.Connect(ctx)
	if gone := ctx.Err(); gone != nil {
		return nil, &forge.Refusal{Reason: forge.Unavailable, Cause: gone}
	}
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
