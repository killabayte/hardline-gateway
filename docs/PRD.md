# Product requirements

**Hardline Gateway**, Hardline for short · Code review on your behalf. · 25 December 2026. This document replaces the read-only snapshot proposal that the repository started with.

## Job to be done

A developer is a reviewer on pull requests in a remote forge. They have local agents, such as Claude Code or Codex, that already know how they review. They want an agent to do a review as them: read the change and its discussion, comment, and record a verdict under their own account.

Existing forge MCP servers expose provider operations, sometimes with configurable tool restrictions. Review-bundle tools can prepare review input, collect draft findings and support publication. Among the tools examined, we found none that combines delegated verdicts under the owner's rules with pinned review input, a bound publication preview and a durable record of delivery and publication. The [research notes](RESEARCH.md) have the comparison.

## Promise

> Hardline lets a local agent review a proposed change and act on your behalf, within rules you set, while keeping a record of what it reviewed and what it published.

The owner determines the reviewing style. Hardline determines what an agent is permitted to publish and records what happened.

## Who it is for

One person, on their own machine, with their own forge account. The first provider is Bitbucket Cloud. The design keeps other providers possible and builds none of them yet.

## Scope

| | Contents |
| --- | --- |
| **MVP** | One local agent, driven by the shipped skill and an owner profile, reviews one disposable Bitbucket Cloud pull request, publishes one visible summary, approves it and can show exactly what happened. Tools: `open_review`, `read_patch`, `list_threads`, `set_draft`, `show_draft`, `submit_review`. Decisions: `keep` and `approve`. Dry-run and live modes, the journal, `log` and `reconcile`. |
| **First release** | The MVP plus: requesting changes and withdrawing a verdict, anchored single-line comments and replies, reading surrounding source at the reviewed revision, the queue of reviews assigned to the owner, and decline under an explicit grant. |
| **Backlog** | Resolving and reopening discussions, editing and deleting the owner's own comments, tasks, multiline comments. No commitment before the owner has used the gateway. |

The [roadmap](ROADMAP.md) turns this into issues.

## Not planned

Merging. Creating or editing pull requests. Pipelines. Changes from forks. Webhooks and polling daemons. A multi-user service. Bitbucket Data Center or any second provider. A local mirror or checkout. Model calls inside the gateway. Each of these needs a concrete use case first.

## Requirements

| Requirement | Meaning |
| --- | --- |
| Acts as the owner | Comments and verdicts are published under the owner's account with the owner's personal token. |
| Within rules | Only configured repositories are reachable, reads included. Every published effect needs an explicit permission. A new repository starts in dry-run. |
| Reviewed means delivered | An approval needs the complete change and its discussion delivered to the agent. There is no override. |
| Preview equals publication | The agent submits a previewed plan by its review and plan identifiers and can add nothing at submission. |
| An honest record | The journal says for every step whether it was confirmed, rejected, unknown or not attempted. Nothing is retried or withdrawn automatically. |
| Disclosed by default | Published comments carry a footer that an AI agent reviewed on the owner's behalf, unless the owner turns it off for a repository. |
| No model inside | The gateway makes no inference calls. Judgment lives in the agent, its skill and the owner's profile. |
| Room to grow | A new provider is one adapter behind a small interface. A new review operation is a typed part of the draft. |

The [system design](SYSTEM-DESIGN.md) specifies each of these.

## Acceptance of the MVP

**TC-01 — An agent approves a reviewed Bitbucket Cloud change on behalf of its owner.**

This is the only mandatory live case of the MVP. Failure paths are exercised with fixtures and a recording forge, never with exploratory live writes. The live case runs once, on the final candidate, with Claude Code as the client.

### What the owner provides

* One disposable Bitbucket Cloud repository with no production consequences and no automatic merge.
* One open, deliberately small pull request between branches of the same disposable repository, authored by another account. It contains an obviously correct, reviewable text change, has no existing review comments and has no existing verdict from the owner.
* The owner's account as a reviewer with permission to comment and approve.
* A trial configuration for that repository that permits `comment` and `approve`, with disclosure enabled.
* A short-lived personal API token, restricted to the trial workspace where possible, with exactly the four scopes listed in the [system design](SYSTEM-DESIGN.md#credential-and-egress).

The owner enters the token locally through `hardline auth`. It is never pasted into an agent's conversation.

### Steps

| Step | Expected result |
| --- | --- |
| 1. Configure the repository in dry-run mode and run `doctor`. | The gateway identifies the intended owner and repository. Nothing is changed. |
| 2. Ask the agent to review the nominated change using the sample profile. | The agent opens the review, reads the complete patch and discussion, and reaches an approval decision. |
| 3. Preview and submit the dry-run review. | Exactly one rendered summary and one approval are proposed. Bitbucket remains unchanged. |
| 4. The owner explicitly enables live mode for the disposable repository. The agent opens a fresh review, reads all required patch and discussion pages again, sets a fresh draft containing one summary and approval, and obtains a fresh preview. | The dry-run plan cannot authorize publication. The live preview describes the two expected effects. |
| 5. Submit the live review once. | One general summary with the disclosure appears under the owner's identity, followed by one approval. |
| 6. Read back the pull request and the journal. | The actor, revisions, comment identifier, personal approval and successful verification agree. The pull request remains open. |
| 7. Resubmit the same `review_id` and `plan_id`. | The gateway returns the recorded outcome. No further comment, verdict request or other change occurs. |

**Pass:** exactly one visible comment, an approved participant state for the intended owner, an unchanged reviewed comparison, an open pull request, a matching journal and no duplicate write.

If the external environment prevents completion, the gap is reported and the MVP is not declared passed.
