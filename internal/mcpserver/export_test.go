package mcpserver

import (
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewWith returns the server with handles made from the given bits, so that
// a test knows them.
func NewWith(o Options, random io.Reader) *mcp.Server { return serverOf(o, random) }

// The limits, for the tests that go to their edges.
const (
	ResultLimit  = resultLimit
	ProtocolRoom = protocolRoom
	MaxReviews   = maxReviews
	MaxFiles     = maxFiles
	PatchPage    = patchPage
	ThreadPage   = threadPage
	MaxBody      = maxBody
)
