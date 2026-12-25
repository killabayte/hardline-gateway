# Prior art and provider evidence

Checked on 25 December 2026 against public documentation and source. Nothing here was tested against a live account. What is marked **unverified** is an assumption until the [live trial](PRD.md#acceptance-of-the-mvp) or an adapter's fixtures settle it.

## What already exists

| Tool | What it offers | Why it is not enough here |
| --- | --- | --- |
| Atlassian's MCP tools for [Bitbucket Cloud](https://support.atlassian.com/bitbucket-cloud/docs/interacting-with-bitbucket-via-mcp/) and the [MCP server plugin of Data Center 11](https://confluence.atlassian.com/bitbucketserver/mcp-server-for-bitbucket-1822723944.html) | Forge access for agents. The Cloud tool table covers creating and reading pull requests, comments, tasks and pipeline analysis. The Data Center plugin adds approve, decline and merge. | Access to endpoints, limited by token scope. No review as a unit, no owner policy beyond scopes, no record of what the agent read. |
| Community Bitbucket Cloud MCP servers: [ethanratnofsky/bitbucket-mcp](https://github.com/ethanratnofsky/bitbucket-mcp), [mgcrea/mcp-bitbucket](https://github.com/mgcrea/mcp-bitbucket), [marcusyoda/bitbucket-mcp](https://github.com/marcusyoda/bitbucket-mcp), [lawp09/bitbucket-mcp](https://github.com/lawp09/bitbucket-mcp), [ameforge/bitbucket-mcp](https://github.com/ameforge/bitbucket-mcp), [redlinelabs-dev/bitbucket-mcp](https://github.com/redlinelabs-dev/bitbucket-mcp) | Approve, request changes, decline and comment with the user's token. Good ideas worth keeping: a write allowlist checked on path and body, no redirect followed with credentials, no automatic retry of a write, write tools hidden unless enabled. | One tool per endpoint, shaped like Bitbucket. No verdict tied to the revision that was read, no preview bound to the publication, no contract that another provider could fill. |
| [revpack](https://github.com/stefanvictora/revpack) | The closest workflow: a local review bundle for GitHub, GitLab and Bitbucket Cloud, draft findings and replies written by the agent, publication refused from a stale bundle, an AI attribution footer. | A human publishes, in a terminal. Its README names comments, replies and summaries, and no approval, request for changes or decline. |

Hardline reuses the official MCP SDK and ordinary HTTP. It forks none of these servers and is not a general MCP proxy.

## Bitbucket Cloud

| Fact | Source | Consequence |
| --- | --- | --- |
| App passwords stopped working on 9 June 2026. A personal API token with scopes authenticates with HTTP Basic as `email:token` or as a Bearer token. Expiry is mandatory, one year at most. A token can be limited to one workspace and cannot be read again. | [REST introduction](https://developer.atlassian.com/cloud/bitbucket/rest/intro/), [API tokens](https://support.atlassian.com/bitbucket-cloud/docs/api-tokens/), [deprecation notice](https://www.atlassian.com/blog/bitbucket/bitbucket-cloud-transitions-to-api-tokens-enhancing-security-with-app-password-deprecation) | The owner's token is the credential. It has to be replaced at least once a year. |
| `read:pullrequest:bitbucket` covers every pull request read and also creating, editing and deleting comments, resolving threads and managing tasks. | [API description](https://api.bitbucket.org/swagger.json), read on 25 December 2026 | Commenting needs no write scope. The policy, not the token, decides whether an agent may comment. |
| `write:pullrequest:bitbucket` is needed to approve, request changes and decline. The same scope permits merging, creating and updating pull requests. | Same | The token is wider than a review. The transport must be unable to send the rest. |
| `GET /user` needs `read:user:bitbucket`. Source files, repository-level diffs, diffstat, commits and merge bases need `read:repository:bitbucket`. Scopes do not imply each other. | Same | Four scopes in all, listed in the [system design](SYSTEM-DESIGN.md#credential-and-egress). |
| Approve and request-changes take no revision. A participant carries `state` (`approved`, `changes_requested` or none), `role` and `participated_on`. | Same | No native pin. The check before a write is client-side and leaves a race. |
| The pull request `diff` and `diffstat` operations redirect to repository-level comparisons. With `topic=true` a two-commit comparison is the diff between the source and its merge base with the destination. | Same | Reads follow a redirect only after validating it. The comparison semantics are recorded in the pin. |
| One comment operation serves general comments, replies (`parent`) and inline comments (`inline.path`, `from`, `to`, `start_from`, `start_to`). Every comment is published at once. | Same | On Cloud a review is several writes. They can succeed independently. |
| A `pending` flag exists on comments, and the web interface batches comments into a review. | Same, and the [batched comments announcement](https://www.atlassian.com/blog/bitbucket/batch-comments) | **Unverified** whether a client can create and publish pending comments through the API. The design does not rely on it. |
| A declined pull request cannot be reopened through the API. | README of `mgcrea/mcp-bitbucket` | **Unverified.** Decline is treated as irreversible. |
| Commit hashes in pull request payloads may be abbreviated (12 characters in Atlassian's examples). | [Pull request reference](https://developer.atlassian.com/cloud/bitbucket/rest/api-group-pullrequests/) | Resolve to a full identity or refuse capture. |

Still to establish with fixtures or in the trial: the exact redirect targets of `diff` and `diffstat`, how soon an approval is visible on read-back, what the API answers for an approval of one's own or an already approved pull request, the rate-limit responses, and whether a workspace-limited token can call `GET /user`.

## Other providers

None of these is built. They show that the review contract must not assume Bitbucket's shape. All three are from documentation and untested.

| Provider | Documented behaviour | What it means for the seam |
| --- | --- | --- |
| GitHub, [pull request reviews](https://docs.github.com/en/rest/pulls/reviews) | One call creates a review with an event (`APPROVE`, `REQUEST_CHANGES`, `COMMENT`), a body, a batch of comments and an optional `commit_id` that defaults to the latest commit. | A step may hold several effects. Whether `commit_id` rejects a stale write is not stated, so it must not be advertised as enforced. |
| GitLab, [merge request approvals](https://docs.gitlab.com/api/merge_request_approvals/) | Approve takes an optional `sha`. A mismatch with the head, or a diff that changed since that version, returns `409`. | A provider can reject a verdict on a moved change. That is a capability, declared per adapter. |
| Bitbucket Data Center, [pull request participants](https://developer.atlassian.com/server/bitbucket/rest/v1100/api-group-pull-requests/) | Setting the participant status takes `lastReviewedCommit` and fails if the latest commit differs. A separate operation completes a review with a comment, a status and that commit. | The same product family differs between Cloud and Data Center. Each needs its own adapter. |

## Runtime

The official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) is at v1.9.1 (7 December 2026). It supports the MCP revision of 28 July 2026, typed tools and a stdio transport. The reasons for Go are in [ADR 0002](adr/0002-personal-review-gateway.md).
