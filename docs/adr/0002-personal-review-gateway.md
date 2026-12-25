# ADR 0002 · A personal review gateway that acts as its owner

**Status** · Accepted. Supersedes [ADR 0001](0001-runtime-and-boundaries.md).

**Date** · 25 December 2026

## Context

The repository began as a design for a read-only service: several local readers, one daemon, an operator's Git mirror, immutable snapshots of a pull request. It excluded posting, approvals and any credential acting as a person.

The owner's actual need is the opposite end of that line. Local agents that know how the owner reviews must be able to review a remote pull request and act under the owner's account: comment, approve, request changes, decline. Bitbucket Cloud is the first provider and must not be the last. The work has to stay simple to extend.

Access to the Bitbucket API from an agent is a commodity: Atlassian and at least six community MCP servers provide it, some with configurable restrictions on tools. The [research notes](../RESEARCH.md) list them. Among those examined, none combines delegated verdicts under the owner's rules with pinned review input, a bound publication preview and a durable record of delivery and publication.

## Decision

**Product.** Build Hardline: a local gateway through which an agent conducts a review as its owner, within the owner's rules, with a record of what it reviewed and what it published. The unit is a review, with pinned input, a preview, policy enforcement and an honest publication record. It is not an endpoint.

**Shape.** One executable, started by each MCP client over stdio, plus a few commands for the owner. No daemon, socket, principals, service account, mirror or network listener. Review input and drafts live in the memory of one process. Only the publication journal is durable.

**Runtime.** Go, with the official MCP Go SDK and the standard library where practical. A small, long-lived local program that holds a credential, speaks HTTP, coordinates across processes and keeps a durable journal suits a compiled executable. Dependencies are added for concrete needs, such as native credential storage.

**Trust boundary.** The owner's personal token stays in the gateway: Keychain by default, never in configuration, tool output or logs. The transport can send only the permitted operations to one fixed origin. Unconfigured repositories are denied, reads included. Every published effect needs an explicit permission. A new repository starts in dry-run. Approval needs the complete change delivered to the agent. Merge does not exist in the program. An agent with an unrestricted shell under the owner's account is outside what the first release can contain, and the documentation says so.

**Provider seam.** A small typed `Forge` interface. The core owns review semantics, policy, publication order, the journal and recovery. An adapter owns its API, revision resolution, comparison semantics, anchors and the translation of a draft into steps. Capabilities state what an operation guarantees. Code is read through the forge API, so the core has no Git-specific algorithm. Two kinds of tests guard the seam: core scenarios on a recording fake, and adapter contract tests on recorded HTTP fixtures.

**Publication guarantees.** One logical submission with recorded effects. Every step is journalled as confirmed, rejected, unknown or not attempted. A write is never retried automatically. A verdict is never withdrawn automatically. On Bitbucket Cloud the gateway checks the revisions before each write and reports a detected race. It does not claim that an approval applies exclusively to the revision reviewed.

**Disclosure.** On by default, per repository: published comments say that an AI agent reviewed on behalf of the account owner.

## Alternatives considered

| Alternative | Why not |
| --- | --- |
| Use an existing Bitbucket MCP server | It exposes provider operations, at best behind scopes, permission groups or an allowlist of endpoints. Those examined have no review unit with pinned input, no preview bound to the publication and no record of what was delivered, and their tools are shaped like one provider. |
| Use revpack | It prepares review input and publishes comments, replies and summaries, guided by a human or from scripts. Its documented publication does not include the delegated verdicts needed here. |
| Keep the daemon, socket and mirror of ADR 0001 | They serve several isolated readers on a shared host. The need is one person on their own machine. |
| A content hash as the review identifier | A review is a session of one process. An opaque random handle is enough. The publication plan has its own digest for replay protection. |
| A local Git mirror for the comparison | It adds an operator's duty and ties the core to Git. The forge already supplies the comparison it shows to human reviewers. |
| Withdraw an approval automatically after a detected race | The request could remove what the owner did meanwhile through another client, and it cannot undo a merge. |
| An override to approve on partial coverage | If the gateway cannot establish that the agent received the change, it should not approve. |
| TypeScript | Viable, and Node is commonly installed. Go was preferred for one self-contained executable that holds a credential. |
| A plugin loader or provider registry | No second provider exists to shape it. The interface and the contract tests are the extension point. |

## Consequences

* The owner needs a personal API token whose scope is wider than a review. The restriction lives in the gateway's transport and policy.
* Every adapter must state its guarantees. A provider with a native, revision-bound review can promise more than Bitbucket Cloud. The core must report whichever it gets.
* A restart of the MCP process loses open reviews and drafts. The agent opens a fresh review. Published effects are in the journal.
* An uncertain write needs the owner: `hardline reconcile` after a look at the forge.
* The first release cannot review changes from forks, and it reads source only through the forge.
* The offline Git experiment of ADR 0001 is removed. Its useful invariants return as core and adapter tests.

## Revisit when

* A second provider is commissioned: check the interface against its real guarantees before changing the core.
* The owner needs isolation from an agent with shell access: consider a separate account or a service for the credential.
* Reading through the forge API proves too slow or too thin for good reviews: let an adapter use a local checkout internally.
