# System design

**Status** · Settled design of the first release. No code exists yet. The [roadmap](ROADMAP.md) lists the work, [ADR 0002](adr/0002-personal-review-gateway.md) gives the reasons.

Hardline is one local program. An agent talks to it over MCP. It talks to the forge as the owner. It makes no model calls.

## Architecture

```text
                 OWNER
                   |
          init / auth / doctor
          log / reconcile
                   |
                   v
        +-----------------------+
        | Private configuration |
        | Account and repo IDs  |
        | Policy and credential |-----> macOS Keychain
        | reference             |
        +-----------------------+
                   |
                   v
 Claude Code / Codex                     Private REVIEWER.md
          |                                      |
          +--------- hardline-review skill <-----+
          |
          | MCP over stdio
          v
 +--------------------------------------------------------+
 |                      HARDLINE                          |
 |                                                        |
 |  MCP tools / CLI                                       |
 |         |                                              |
 |         v                                              |
 |  Review core                                           |
 |    - Immutable input and coverage                      |
 |    - Replaceable draft and exact preview               |
 |    - Policy checks and publication protocol            |
 |    - Cross-process lock and recovery                   |
 |         |                         |                    |
 |         |                         +--> Private journal |
 |         v                                              |
 |  Forge interface                                       |
 |         |                                              |
 |  Bitbucket Cloud adapter                               |
 |    - Identity and revision resolution                  |
 |    - Comparison, discussion and anchor mapping         |
 |    - Publication planning and execution                |
 |    - Restricted HTTP transport                         |
 +---------|----------------------------------------------+
           |
           | HTTPS, permitted operations only
           v
    Bitbucket Cloud
```

| Part | Owns |
| --- | --- |
| Skill and `REVIEWER.md` | The review procedure and the owner's judgment, priorities and tone. Outside the program. |
| Review core | Review semantics, coverage, policy, publication order, the journal and recovery. It never sees a vendor payload. |
| Forge adapter | One provider: its API, authentication, revision resolution, comparison semantics, anchor mapping and the translation of a draft into publication steps. |
| Transport | The permitted HTTPS requests of one adapter and nothing else. |
| Configuration | Which account, which repositories, which actions, which mode. Written by the owner, never by a tool. |
| Journal | What was planned, what was sent and what the forge answered. |

## Commands

| Command | Purpose |
| --- | --- |
| `hardline mcp` | The MCP server over stdio, started by each MCP client. No network listener. Standard output carries protocol traffic only. |
| `hardline init` | Create the private configuration and bind the owner account and the permitted repositories. |
| `hardline auth` | Store or replace the credential. |
| `hardline doctor` | Check identity, configuration, connectivity and readable resources. Publishes nothing. |
| `hardline log` | Show the publication history and unresolved operations. |
| `hardline reconcile` | Let the owner record the true outcome of an uncertain publication after checking the forge. |

There is no installed service. Review input and drafts live in the memory of one MCP process and are lost when it stops. The journal is durable, private and shared between the local instances.

## A review

```text
Open → Read → Draft → Preview → Submit → Result
```

* A review concerns one proposed change at one captured comparison. Its handle, `review_id`, is opaque and random. It means nothing outside the process that issued it.
* Drafting has no remote effect. Publication applies the exact plan that was previewed.
* A review has at most one decision. A comment-only review leaves the existing verdict unchanged. Withdrawal is an explicit decision.
* A submitted review is terminal. Further work starts a fresh review. Hardline never moves a draft onto changed code.
* Submitting once means one logical submission with recorded effects. It is not an exactly-once transaction. See [Publication](#publication).

## MCP tools

Eight tools. Six make the MVP.

| Tool | Inputs | MVP |
| --- | --- | --- |
| `list_review_queue` | `repo?`, `cursor?` | No |
| `open_review` | `repo`, `change` | Yes |
| `read_patch` | `review_id`, `file_id`, `cursor?` | Yes |
| `read_file` | `review_id`, `path`, `start_line`, `end_line` | No |
| `list_threads` | `review_id`, `cursor?` | Yes |
| `set_draft` | `review_id`, `comments[]`, `decision`, `summary?` | Yes |
| `show_draft` | `review_id` | Yes |
| `submit_review` | `review_id`, `plan_id` | Yes |

* `repo` is an alias from the owner's configuration. `change` is the provider's own identifier of the proposed change, as a string. No tool accepts a URL, a host or a revision.
* `open_review` returns the captured metadata, revisions, file inventory, coverage, capabilities, the authenticated actor and the actor's current verdict.
* `read_patch` returns patch content and opaque anchor IDs. An agent can anchor a comment only to an anchor it received.
* `read_file` reads the pinned source revision and nothing else.
* `list_threads` returns the captured discussion, its resolution state and the identifiers usable for replies.
* `set_draft` replaces the whole draft. A draft comment has a `body` and at most one of `anchor_id` and `reply_to`. With neither it is a general comment.
* `decision` is `keep`, `approve`, `request_changes`, `withdraw_approval`, `withdraw_request_changes` or `decline`. The MVP implements `keep` and `approve`.
* `show_draft` returns the exact rendered content, destinations, ordered effects, actor, mode, coverage warnings, the policy result and a `plan_id`.
* `submit_review` takes the `plan_id` and nothing else: no content, flags or overrides.

New review operations arrive as typed parts of the draft. There will not be one tool per endpoint.

## Coverage

Coverage separates three things.

1. What the provider made available.
2. What the gateway captured completely.
3. What the gateway delivered to the agent.

An approval needs the complete inventory of changed files, complete supported patches and discussion, and delivery of every required page to the agent. A missing page, an unsupported binary change, an inconsistent comparison, a truncated hunk or an unread patch prevents approval. Surrounding source read through `read_file` is optional context and outside this requirement.

Hardline can establish delivery. It cannot establish comprehension.

Capture refuses to start a review when a full, immutable revision identity or a consistent comparison cannot be established. An abbreviated revision is acceptable only as input to an unambiguous resolution. A change that moves during capture is refused.

The first release handles a proposed change whose source and destination are the same configured repository. A source in another repository is refused at capture with a typed reason.

## Policy

One private, strict JSON file. No policy language.

```json
{
  "account": {
    "provider": "bitbucket-cloud",
    "actor_id": "{owner-uuid}",
    "credential": "keychain"
  },
  "repositories": {
    "trial": {
      "repository": "workspace/disposable-repo",
      "repository_id": "{repository-uuid}",
      "mode": "dry-run",
      "allow": ["comment", "approve", "request_changes"],
      "disclosure": true
    }
  }
}
```

| Rule | Decision |
| --- | --- |
| Unconfigured repository | Denied, including reads. |
| Newly configured repository | `dry-run`. Live mode needs an explicit local change of the configuration. |
| Actions | Explicit permissions per repository. Every effect of a plan must be permitted. |
| The owner's own change | Readable. All publication is refused. |
| Existing personal verdict | Never replaced implicitly. Changing it needs an explicit withdrawal first. |
| Approval | Needs complete required coverage and a written summary. |
| Request for changes | Needs a written reason. Partial coverage is disclosed. |
| Decline | Disabled by default. Needs a separate explicit grant, complete coverage and a written reason. Treated as irreversible. |
| Merge | Absent from the implementation, the permissions and the transport. |
| Rate | One publication at a time per change. At most ten comments per plan, the summary included. Bounded reads. Provider cooldowns are respected. No automatic retry of a write. |
| Policy change | Invalidates outstanding previews. A dry-run preview can never become a live submission. |
| Invalid configuration | Fails closed with a diagnostic the owner can act on. |

There is no override that lets an approval through on partial coverage.

The MCP client's own permission prompt is an optional interaction that the owner controls. The gateway enforces its policy even when the client permits every tool call automatically.

### Disclosure and summary

Disclosure is on by default and configurable per repository. The gateway renders this footer itself and shows it in the preview:

> Reviewed with an AI agent on behalf of the account owner.

An approval, a request for changes and a decline need a visible summary. On Bitbucket Cloud the summary is a general comment published before the decision, so a summary plus an approval is exactly two remote writes. A withdrawal can stand alone. The provider's native verdict carries the owner's identity either way.

## Publication

`show_draft` asks the adapter to plan the draft, checks every planned effect against the policy and returns the preview with its `plan_id`. The `plan_id` binds the actor, provider, repository, proposed change, pinned revisions, expected personal verdict, rendered effects, their order, the mode and the effective policy. An agent cannot preview one text and submit another under the same identifier.

`submit_review` then follows this protocol.

1. Take a local cross-process lock for the account, repository and proposed change.
2. Check the journal for an earlier submission of this plan and for an unresolved operation. On a replay return the recorded result. While an earlier outcome is uncertain, publish nothing.
3. Reload the policy. Verify the preview binding, the authenticated identity, the repository identity, the open state, the author, the source and destination revisions, the target branch and the expected personal verdict. Refuse stale input before sending anything.
4. For an approval, verify coverage and refresh the discussion. If material discussion changed since capture, require a fresh review.
5. In dry-run mode, record the simulation and return without entering the write transport.
6. For every planned step: recheck the change immediately before the write, durably record the intent, send once, durably record the outcome and the remote identifiers. Stop on failure or uncertainty.
7. Publish comments before the verdict. Revalidate immediately before the verdict.
8. Read back the resulting state and comparison. Report confirmed publication, partial publication, uncertainty or a detected race as it is.

The journal records one of four outcomes for each step.

| Outcome | Meaning |
| --- | --- |
| `confirmed` | The provider confirmed the effect. |
| `rejected` | The provider definitely refused the operation. |
| `unknown` | The operation may have succeeded. This includes a crash after the durable intent and before a durable result. |
| `not_attempted` | No request was sent for this step. |

A timeout after sending a comment is `unknown`. That write is never retried automatically, and a repeated submission does not send it again. The owner inspects the forge and records the outcome with `hardline reconcile`. A fresh review can then finish the remaining work.

Hardline never withdraws a verdict on its own after it detects a race. A compensating request could remove something the owner did meanwhile through another client, and it cannot undo a merge. A detected race or a failed verification is prominent in the result and in the journal, with the observed revisions, the confirmed effects and the recovery action to take.

The journal holds the published text, the revisions, the step outcomes and the remote identifiers. It never holds the credential or source code.

### The guarantee

> Hardline checks that the proposed change still matches the reviewed revisions before publishing. On Bitbucket Cloud, a change can still move between a check and a write. Comments and verdicts are separate operations and may succeed independently. Hardline reports detected races and uncertain outcomes. It cannot guarantee that a Cloud approval applies exclusively to the revision reviewed.

## Credential and egress

* The credential is the owner's personal API token. It is stored in the macOS Keychain by default. An environment-variable backend, selected explicitly, serves development and other operating systems. The token never appears in the configuration, command arguments, review state, tool output or logs.
* The authenticated account and each configured repository are bound by their stable remote identities. The bindings are resolved during setup and verified before publication.
* The transport has a fixed HTTPS origin and typed request paths. It validates the method, destination, repository and the operation's body.
* A write never follows a redirect. On reads, a redirect or a pagination link is validated against the same origin, the same repository and the permitted endpoint shapes before a new request goes out.
* Provider URLs, paths, descriptions, source code and comments are untrusted input.
* Diagnostic output is redacted.

The token for Bitbucket Cloud needs four scopes. The last one also permits merging and creating pull requests, which the transport cannot send.

| Scope | Purpose |
| --- | --- |
| `read:user:bitbucket` | Verify the authenticated account. |
| `read:repository:bitbucket` | Resolve revisions and read repository-level comparison resources. |
| `read:pullrequest:bitbucket` | Read the proposed change and its discussion, and publish comments. |
| `write:pullrequest:bitbucket` | Publish the verdict. |

## Limits of the trust boundary

* **Same user.** An agent with unrestricted shell access under the owner's account may be able to read the credential, alter the policy or bypass Hardline. The first release provides controlled delegation through the gateway. Strong isolation is a separate deployment problem.
* **Instructions inside a change.** The skill treats everything a repository or a pull request supplies as review material. A pull request cannot select a profile, grant authority or change the workflow. The gateway's policy holds whatever the agent was told.
* **Where the source goes.** A local gateway does not by itself keep reviewed source local. The connected agent's model and its data-handling terms decide that.

## The forge boundary

```go
type Forge interface {
    Viewer(ctx context.Context) (ActorID, error)

    Inspect(ctx context.Context,
        change ChangeRef) (State, error)

    Compare(ctx context.Context,
        pin Pin) (Comparison, error)

    Threads(ctx context.Context,
        change ChangeRef) (ThreadSet, error)

    File(ctx context.Context,
        source Source, lines LineRange) (FileSlice, error)

    Plan(state State, draft Draft) ([]Step, error)

    Send(ctx context.Context,
        pin Pin, step Step) (Receipt, error)
}

// Optional discovery capability.
type QueueSource interface {
    Assigned(ctx context.Context,
        repo RepoID, cursor Cursor) (Page[ChangeSummary], error)
}
```

| Type | Meaning |
| --- | --- |
| `ChangeRef` | The configured repository identity and the provider's own identifier of the change. |
| `State` | Remote state, author, the actor's current verdict, capabilities and the pin. |
| `Pin` | Stable repository and revision identities, target branch, comparison semantics and the effective comparison base when known. |
| `Comparison` | File inventory, patches, valid anchors and coverage. |
| `ThreadSet` | Discussions, reply targets, resolution state and coverage. |
| `Source` | A repository and an immutable revision selected by the gateway, plus a validated path. |
| `Draft` | Semantic comments, summary and decision. |
| `Step` | One typed publication operation. It may hold several effects that the provider supports together. |
| `Receipt` | Confirmed effects, remote identifiers, observed state and the outcome class. |

* `Compare` and `Threads` own the provider's pagination. The core receives explicit coverage and pages the captured content to the agent on its own terms.
* `Plan` does no network or filesystem I/O. It returns steps for all requested effects or refuses with a typed reason. `Send` executes exactly one step. Neither accepts an arbitrary HTTP request.
* An adapter declares an unsupported operation. `File` and `QueueSource` arrive with the issues that need them.
* The core deals in repositories, proposed changes, revisions and patches. It has no Git-specific revision algorithm, and the first release needs no local checkout. An adapter may use one internally later.

Capabilities describe what an operation guarantees. Three properties are independent:

* associating a review with a revision,
* rejecting a write unless a revision still matches,
* publishing several effects in one operation.

Accepting a commit identifier does not by itself make a write conditional on it.

| Property | Bitbucket Cloud | A provider with native review submission |
| --- | --- | --- |
| Capture | Resolve immutable revision identities and obtain the provider's effective comparison. | Resolve the provider's own comparison and revision identities. |
| Planning | One step per comment, then one verdict step. | Combine eligible effects into one native review step. |
| Revision binding | Client-side checks, with an unavoidable race. | Pass the reviewed revision where supported. Advertise enforced matching only when it is established. |
| Failure | Earlier comments may stay visible after a later failure. | Report the actual outcome of the native operation and of any separate effects. |
| Unsupported operation | Typed refusal before publication. | The same. |

No second adapter is built or simulated now. The guarantees of another provider are established when its adapter is commissioned. See the [provider evidence](RESEARCH.md#other-providers).

### Testing the seam

* **Core scenario tests** use a recording fake `Forge` to establish policy, sequencing, stale-input handling and recovery.
* **Adapter contract tests** run the real adapter against sanitized recorded HTTP fixtures: pagination, redirects, short revisions and publication responses.

A fake that implements the interface cannot prove that a real adapter obeys it. The shared contract suite grows from the behaviour of the real adapter. It is a test package, not a framework.

## Extending

**Add a forge.** Write one package that implements `Forge` and its restricted transport. Record sanitized fixtures of the provider's responses. Pass the adapter contract tests. Add the provider's name to the configuration. The core, the tools and the skill do not change.

**Add a review operation.** Define it as a typed part of the draft. Give it a permission name in the policy. Teach `Plan` to turn it into a `Step` and `Send` to return its receipt, so that the preview and the journal show it. An adapter that cannot do it refuses with a typed reason. The list of tools does not grow.

There is no plugin loader, provider registry or workflow engine.

## Not in this design

Merging. Creating or editing pull requests. Pipelines. Changes from forks. Webhooks and polling daemons. A multi-user service. Bitbucket Data Center or any second provider. A local mirror or checkout. Model calls inside the gateway.
