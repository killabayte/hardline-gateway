package main

import (
	"context"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
	provider "github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/mcpserver"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// serving returns what the MCP server is started with: the configuration,
// and the way to the account of the owner at Bitbucket with the token of
// that configuration, to read with it and to publish. Whether anything is
// published is decided by the mode that the owner has written into the
// configuration of the repository.
func (p *program) serving(cfg *config.Config) mcpserver.Options {
	return mcpserver.Options{
		Version:       version,
		Config:        cfg,
		ValidChange:   bitbucket.ValidChange,
		MaxDiscussion: bitbucket.MaxDiscussion,
		Plan:          bitbucket.Plan,
		Journal:       p.submissions(),
		Connect: func(ctx context.Context) (mcpserver.Forge, error) {
			token, _, err := p.token(ctx, cfg)
			if err != nil {
				return nil, err
			}
			return account{bitbucket.New(token, version, p.network)}, nil
		},
		Publish: func(verified mcpserver.Forge, repo provider.Repo, actor string) (review.Publisher, error) {
			// With the very token that was shown to be of the account.
			return verified.(account).client.Publisher(repo, actor)
		},
	}
}

// account is the account of the owner at Bitbucket, as the MCP server asks
// for it.
type account struct{ client *bitbucket.Client }

func (a account) Viewer(ctx context.Context) (string, error) { return a.client.Viewer(ctx) }

func (a account) Reader(repo provider.Repo) (review.Source, error) {
	scoped, err := a.client.Scoped(repo)
	if err != nil {
		return nil, err
	}
	return scoped, nil
}
