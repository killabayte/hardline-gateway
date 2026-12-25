// Package mcpserver serves the Model Context Protocol to one agent.
package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Name is the name the server gives itself to a client.
const Name = "hardline"

// Run serves one client on standard input and output. It returns when the
// client closes the connection or ctx is cancelled.
//
// The server has no tools yet and advertises no capability. Standard output
// belongs to the protocol: nothing else may write to it while Run is active.
func Run(ctx context.Context, version string) error {
	server := mcp.NewServer(
		&mcp.Implementation{Name: Name, Version: version},
		// Without this the SDK advertises a logging capability by default.
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}},
	)
	return server.Run(ctx, &mcp.StdioTransport{})
}
