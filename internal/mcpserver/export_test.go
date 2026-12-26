package mcpserver

import (
	"context"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewWith returns the server with handles made from the given bits, so that
// a test knows them.
func NewWith(life context.Context, o Options, random io.Reader) (*mcp.Server, error) {
	g, err := newGateway(life, o, random)
	if err != nil {
		return nil, err
	}
	return g.server(), nil
}

// The limits, for the tests that go to their edges.
const (
	ResultLimit  = resultLimit
	OwnLimit     = ownLimit
	ProtocolRoom = protocolRoom
	MaxIdentity  = maxIdentity
	MaxReviews   = maxReviews
	MaxFiles     = maxFiles
	PatchPage    = patchPage
	ThreadPage   = threadPage
	MaxBody      = maxBody
)
