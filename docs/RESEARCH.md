# Prior art and provider evidence

Checked on 25 December 2026 against public documentation and source. Nothing here was tested against a live account. What is marked **unverified** stays an assumption until documentation, a sanitized recording of the provider's actual behaviour or the [live trial](PRD.md#acceptance-of-the-mvp) settles it. A synthetic fixture shows how Hardline handles a response. It cannot show that Bitbucket returns that response.

## What already exists

| Tool | What it offers | Why it is not enough here |
| --- | --- | --- |
| Atlassian's own MCP servers: the [Rovo MCP tools for Bitbucket Cloud](https://developer.atlassian.com/cloud/rovo-mcp/guides/supported-tools/) (the [earlier Cloud tool set](https://support.atlassian.com/bitbucket-cloud/docs/interacting-with-bitbucket-via-mcp/) was narrower) and the [MCP server plugin of Data Center 11](https://confluence.atlassian.com/bitbucketserver/mcp-server-for-bitbucket-1822723944.html) | Forge operations for agents, including approve, request changes, decline, merge, comments and tasks. Access is restricted by scopes, by permission groups that an organization admin enables, and in Data Center by a configurable endpoint allowlist. | Provider operations, one at a time. No review as a unit with pinned input, no preview bound to the publication, no record of what was delivered to the agent. Merge sits in the same group as approve. |
| Community Bitbucket Cloud MCP servers: [ethanratnofsky/bitbucket-mcp](https://github.com/ethanratnofsky/bitbucket-mcp), [mgcrea/mcp-bitbucket](https://github.com/mgcrea/mcp-bitbucket), [marcusyoda/bitbucket-mcp](https://github.com/marcusyoda/bitbucket-mcp), [lawp09/bitbucket-mcp](https://github.com/lawp09/bitbucket-mcp), [ameforge/bitbucket-mcp](https://github.com/ameforge/bitbucket-mcp), [redlinelabs-dev/bitbucket-mcp](https://github.com/redlinelabs-dev/bitbucket-mcp) | Approve, request changes, decline and comment with the user's token. Several restrict writes: a write allowlist checked on path and body, no redirect followed with credentials, no automatic retry of a write, write tools hidden unless enabled, a confirmation flag. Good ideas worth keeping. | One tool per endpoint, shaped like Bitbucket. No verdict tied to the revision that was read, no preview bound to the publication, no contract that another provider could fill. |
| [revpack](https://github.com/stefanvictora/revpack) | The closest workflow: a local review bundle for GitHub, GitLab and Bitbucket Cloud, draft findings and replies written by the agent, an AI attribution footer. Publication is either guided in a terminal, where a human selects what goes out and a stale bundle is refused, or run by explicit commands in scripts and CI. | Its documented publication covers comments, replies, summaries and notes. It names no approval, request for changes or decline, so it does not deliver the delegated verdicts needed here. |

Hardline reuses the official MCP SDK and ordinary HTTP. It forks none of these servers and is not a general MCP proxy.

## Bitbucket Cloud

| Fact | Source | Consequence |
| --- | --- | --- |
| App-password brownouts began on 9 June 2026. Atlassian scheduled full removal for 28 July 2026. A personal API token with scopes authenticates with HTTP Basic as `email:token` or as a Bearer token. Expiry is mandatory, one year at most. A token can be limited to one workspace and cannot be read again. | [REST introduction](https://developer.atlassian.com/cloud/bitbucket/rest/intro/), [API tokens](https://support.atlassian.com/bitbucket-cloud/docs/api-tokens/), [using API tokens](https://support.atlassian.com/bitbucket-cloud/docs/using-api-tokens/), [revised deprecation notice](https://community.atlassian.com/forums/discussion/3237429/deprecation-notice-bitbucket-cloud-app-password-brownout-schedule-and-next-steps) | The owner's token is the credential. It has to be replaced at least once a year. |
| `read:pullrequest:bitbucket` covers every pull request read and also creating, editing and deleting comments, resolving threads and managing tasks. | [API description](https://api.bitbucket.org/swagger.json), read on 25 December 2026 | Commenting needs no write scope. The policy, not the token, decides whether an agent may comment. |
| Approving, requesting changes and declining need both `read:pullrequest:bitbucket` and `write:pullrequest:bitbucket`. The write scope alone is not enough. The same pair permits merging, creating and updating pull requests. | Same, and the [pull request reference](https://developer.atlassian.com/cloud/bitbucket/rest/api-group-pullrequests/) | The token is wider than a review. The transport must be unable to send the rest. |
| `GET /user` needs `read:user:bitbucket`. Source files, repository-level diffs, diffstat, commits and merge bases need `read:repository:bitbucket`. Scopes do not imply each other. | Same | Four scopes in all, listed in the [system design](SYSTEM-DESIGN.md#credential-and-egress). |
| Approve and request-changes take no revision. A participant carries `state` (`approved`, `changes_requested` or none), `role` and `participated_on`. | Same | No native pin. The check before a write is client-side and leaves a race. |
| The pull request `diff` and `diffstat` operations redirect to repository-level comparisons. With `topic=true` a two-commit comparison is the diff between the source and its merge base with the destination. | Same | Capture asks for the repository-level comparison itself, by two full revisions, and follows no redirect. The comparison semantics are recorded in the pin. |
| A repository-level comparison is named `A..B`, and the first commit is the one with the changes: the opposite of `git diff`. `diff` answers with the raw text of the diff, has no pagination and documents status `555` for a diff that took too long. `diffstat` is paginated and documents `555` as well. One of its entries has a `status` (`added`, `removed`, `modified`, `renamed`), `lines_added`, `lines_removed` and an `old` and a `new` file with a `path` and optional `attributes` (`link`, `executable`, `subrepository`, `binary`, `lfs`). Rename detection and binary files are on unless a parameter turns them off. | Same | The source revision is sent first. The list of changed files is the measure for the patches. Capture reads one page of it and refuses a list that has more. A `555` is reported as a comparison that is too large. |
| `GET commit/{commit}` answers with the full `hash` of a commit and with the `uuid` of its repository. `GET refs/branches` takes a filter `q` and answers with each branch's `name` and `target`, a commit with a full `hash`. In a request the repository may be named by its UUID in braces in place of its name. | Same, and the [REST introduction](https://developer.atlassian.com/cloud/bitbucket/rest/intro/) | An abbreviation is resolved through `commit/` and confirmed against the branch that the pull request names. What says nothing of its repository is asked for by the repository's UUID. |
| One comment operation serves general comments, replies (`parent`) and inline comments (`inline.path`, `from`, `to`, `start_from`, `start_to`). Hardline uses ordinary comment creation and treats each successful creation as a separate published effect. | Same | On Cloud a review is several writes. They can succeed independently. |
| A `pending` flag exists on comments, and the web interface batches comments into a review. | Same, and the [batched comments announcement](https://www.atlassian.com/blog/bitbucket/batch-comments) | **Unverified** whether a client can create and publish pending comments through the API. The design does not rely on it. |
| Declining a pull request cannot be undone. A new pull request has to be opened for the same branch. | [Decline a pull request](https://support.atlassian.com/bitbucket-cloud/docs/decline-a-pull-request/) | Decline is treated as irreversible. The API reference lists no reopen operation; any undocumented API behaviour is **unverified** and not relied on. |
| Commit hashes in pull request payloads may be abbreviated (12 characters in Atlassian's examples). Other people's published payloads show 12 characters on both sides of real pull requests, also in the links of the payload. | [Pull request reference](https://developer.atlassian.com/cloud/bitbucket/rest/api-group-pullrequests/) | Resolve to a full identity or refuse capture. A full identity cannot be read off the pull request. |

Still open: the exact redirect targets of `diff` and `diffstat`, how soon a comment and an approval are visible on read-back, what the API answers for an approval of one's own or an already approved pull request, the rate-limit responses, and whether a workspace-limited token can call `GET /user`. Each stays unverified until documentation, a sanitized recording or TC-01 establishes it. No exploratory write, such as approving one's own pull request or approving twice, is made to settle a research question.

### What capture assumes

Capture is tested against answers in the documented form, with diffs that a local `git` wrote. All of the following is **unverified** against Bitbucket itself.

Capture refuses detectable conflicts between the pull request, the resolved commits, the branch tips, the list of changed files and the patches. Its interpretation of the resulting comparison depends on the documented, unverified provider assumptions below. Agreement between these answers cannot independently establish equivalence to the comparison that Bitbucket displays.

The second column says what capture does where it can notice that an assumption does not hold, and where it cannot.

| Assumption | If it does not hold |
| --- | --- |
| `GET commit/` accepts an abbreviation and answers with the one commit that it names. What it answers for an abbreviation of several commits is not documented. | An answer that is no commit of the bound repository, or whose hash does not begin with the abbreviation, refuses the capture. Hardline does not rely on that answer alone: the branch has to end at the same commit. **Not noticed:** for an abbreviation of several commits, the forge could answer with the commit that the branch ends at now where the pull request meant another. Both witnesses then agree on that other identity. |
| An open pull request names the commits that its two branches end at now. This may be false for a destination branch that moved after the pull request was last updated. | A commit that its branch does not end at refuses the capture as unresolved. Such a pull request cannot be reviewed until this is settled. The confirmation by the branch depends on this assumption, also for a full revision: one that the pull request gives in all 40 characters is not asked for at `commit/`, and still has to be the commit that its branch ends at. |
| A filtered list of branches gives the `repository` of each `target`, takes `name = "…" OR name = "…"`, and reads `\"` and `\\` inside a quoted name as Hardline writes them. | The capture is refused. The answer has to hold exactly the two branches by their exact names, so a filter that is read otherwise never selects another branch. |
| A request may name the workspace by its name and the repository by its UUID. | The requests fail and the capture is refused as unavailable. |
| A repository-level comparison by two full revisions answers directly, `diff` as `text/plain`. | A redirect is not followed and another media type is refused. |
| With `topic=true`, the comparison of the two revisions is what the pull request shows. | **Not noticed.** The list and the diff can agree with each other in everything and still be another comparison than the one the web page shows. Capture would take it as complete. The review is of the difference between the two revisions that the pin names, which the preview states. |
| The list of changed files and the diff agree: one section per listed file, the same counts of lines, the same renames. This includes a file that changed in its mode alone. | A patch that contradicts the list in what it shows refuses the capture. A listed file without a patch, or with one that was cut short, is a gap. |
| Git writes a path with a control character, a quote or a backslash in quotes, and one with a byte outside ASCII in quotes or plainly, as it is set up. Which of the two Bitbucket does is not known. | Both are read. A path in quotes is a gap of its file, since this release does not unquote. |
| `attributes` is absent, null, one word or a list of words. | Another form, also a list with an element that is no word, refuses the capture as malformed. A word that is not known is a gap of its file. A nested repository that the list does not mark is still known by its mode in the patch, and is a gap. |

### What the discussion assumes

The discussion is read from one request, `GET pullrequests/{id}/comments?pagelen=100`, and tested against answers in the form of the [API description](https://api.bitbucket.org/swagger.json), read on 26 December 2026. No comment of a real pull request was read. All of the following is **unverified** against Bitbucket itself. The order of the comments is what the description documents. Everything else is the reading of a schema, and nothing here was observed at the live provider.

| Assumption | If it does not hold |
| --- | --- |
| The request may name the repository by its UUID, takes `pagelen=100`, and answers with one page of general comments, inline comments and replies together. | The request fails, or the answer is not a first page in the documented form, and the capture is refused. |
| The comments come oldest first. | Nothing depends on it. Threads are built from the `parent` of each comment, wherever in the page it stands, and their order is the order of their first comments in the answer. |
| A page that holds everything has no `next`, and its `size`, where it gives one, is the number of its comments. | A page with a `next` or a larger `size` is a discussion captured in part. **Not noticed:** a page that names neither and still leaves comments out. Capture would take it as whole. This includes a page of exactly 100 comments. |
| `pagelen` in the answer is the size of the page that was served. The forge may serve fewer than were asked for. | Any value from the number of comments on the page up to 100 is accepted. Another value refuses the capture. |
| A deleted comment stays in the list with `deleted: true`, so its answers keep their parent. | Answers whose parent is not in the page become fragments, and the discussion is captured in part. |
| A comment that is not deleted has `content.raw`, the text as its author wrote it. | A comment without it refuses the capture as malformed. The text of a deleted comment is not kept, whatever the answer holds. |
| The list holds the pending comments of the account that asks, with `pending: true`, and none of another account. | A pending comment is handed out marked as such. **Not noticed:** a pending comment of somebody else, or one without the mark. |
| `user`, `created_on` and `updated_on` may be missing, as for a deleted account. | They are optional. A `user` whose `uuid` is not a UUID refuses the capture. |
| A thread is resolved where its first comment has a `resolution`. An answer does not carry one. | **Not noticed.** A resolution on an answer alone is not read, and the thread is handed out as unresolved. |
| `parent.id` names a comment of the same pull request. | A parent that is not in the page makes a fragment. A comment whose `pullrequest.id` is another one refuses the capture. |
| `summary.raw` of a pull request is its description as written, and `description` is the same text where `summary` is missing. | A pull request with neither is handed out with an empty description. |

### What the verdict of the owner assumes

The verdict that the bound account has given on a pull request is read from the member `participants` of `GET pullrequests/{id}`, in the form of the same API description. No answer about a real pull request was read, so this is **unverified** as well.

| Assumption | If it does not hold |
| --- | --- |
| The answer for one pull request holds `participants`, also where the list is empty. | A pull request without the list, or with null in its place, cannot be opened. |
| Every entry has `user.uuid`, `approved` and `state`, with null for no verdict. | The capture is refused as malformed. |
| `state` and `approved` agree. | The capture is refused as malformed. |
| The list is complete: every account that has given a verdict is in it. | **Not noticed.** An earlier verdict of the owner that the list leaves out reads as none. |

### What publishing assumes

The two writes are sent and their answers are read in the form of the same [API description](https://api.bitbucket.org/swagger.json), read on 26 December 2026. It documents `201`, `403` and `404` for a new comment, and `200`, `401` and `404` for an approval. The tests run against a local stand-in that answers in this form. Nothing was written at the live provider, so all of the following is **unverified** until TC-01.

| Assumption | If it does not hold |
| --- | --- |
| Both requests take the repository by its UUID, as the reads do. | They are answered with a refusal or a redirect. Nothing is published, and the outcome is `rejected` or `unknown`. |
| `POST comments` takes `{"content":{"raw":TEXT}}` and answers `201` with the new comment: its `id`, its `user.uuid` and its `content.raw`. | The comment may be there, and its outcome is `unknown`. Nothing more is sent, and the owner reconciles. |
| `content.raw` in the answer and in the list is the text that was sent, to the byte, also its line feeds and the space at its ends. | The same: a text that comes back changed is not taken for the one that was previewed, and there is no approval after it. |
| `403` and `404` for a comment, and `401` and `404` for an approval, say that nothing was published. | **Not noticed.** The step is recorded as `rejected`, and the owner may publish it once more. |
| A comment is in the list at the latest when that is read for the third time, about two seconds after the first. All readings together end within three seconds. | The approval is not sent, also where the comment would have been there a moment later. The result is `partial`, with the summary published. |
| `POST approve` answers `200` with the participant: `user.uuid`, `approved` and `state`. | The approval may be there, and its outcome is `unknown`. |
| The pull request shows the approval among its `participants` as soon as it was answered. | The outcome stays `confirmed`, and the verification says `changed`, with `verdict`. |
| What is documented for no write: another status, such as `400`, `409`, `429` or a `5xx`, and a `403` to an approval, for example for a token without the write scope. | Nothing is assumed of these. The outcome is `unknown`, also where the forge did nothing, and the owner reconciles. |

Approving does not name a revision, as said above. A push between the last look and the approval is noticed only afterwards.

## Other providers

None of these is built. They show that the review contract must not assume Bitbucket's shape. All three are from documentation and untested.

| Provider | Documented behaviour | What it means for the seam |
| --- | --- | --- |
| GitHub, [pull request reviews](https://docs.github.com/en/rest/pulls/reviews) | One call creates a review with an event (`APPROVE`, `REQUEST_CHANGES`, `COMMENT`), a body, a batch of comments and an optional `commit_id` that defaults to the latest commit. | A step may hold several effects. Whether `commit_id` rejects a stale write is not stated, so it must not be advertised as enforced. |
| GitLab, [merge request approvals](https://docs.gitlab.com/api/merge_request_approvals/) | Approve takes an optional `sha`. A mismatch with the head, or a diff that changed since that version, returns `409`. | A provider can reject a verdict on a moved change. That is a capability, declared per adapter. |
| Bitbucket Data Center, [pull request participants](https://developer.atlassian.com/server/bitbucket/rest/v1100/api-group-pull-requests/) | Setting the participant status takes `lastReviewedCommit` and fails if the latest commit differs. A separate operation completes a review with a comment, a status and that commit. | The same product family differs between Cloud and Data Center. Each needs its own adapter. |

## Runtime

The official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) is at v1.9.1 (7 December 2026). It supports the MCP revision of 28 July 2026, typed tools and a stdio transport. The reasons for Go are in [ADR 0002](adr/0002-personal-review-gateway.md).
