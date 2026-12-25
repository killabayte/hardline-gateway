# Diffpin

A self-hosted, read-only API for giving local review agents the same pull request, down to the commits and the comments they saw.

**Status** · Design and one offline Go experiment. No deployable server, live forge integration or model dependency yet.

## Why a server?

Suppose PR #7 adds `feature.txt`. While it is open, the target branch adds `target-only.txt`. A comparison of the two tips makes the target file look deleted. A local Git user can fix the comparison with a merge base. Git alone cannot tell an agent which revisions the forge associated with PR #7, whether a discussion was resolved, or whether the comments it received stopped on page one.

Diffpin would resolve one configured PR into an immutable review input. A second agent could ask for that same input by ID even after another push. Neither agent would need the upstream credential. The server would name any missing evidence, so a failed comment request could never mean “no comments”.

**Skip the server** if two local refs are sufficient. For a single agent that needs a rich local bundle, try [revpack](https://github.com/stefanvictora/revpack) first. The case for Diffpin is separate access policies and repeatable reads across consumers.

## Try the experiment

From the repository root, with Go 1.22+ and Git 2.29+ on a Unix-like system, run

```sh
go test -count=1 -v ./proof
```

The test prints the JSON from `GET /v1/repos/demo/pulls/7/snapshot`. Both HTTP handlers run in memory. A temporary Git repository supplies the commits. The test needs no account, network, model, running service or third-party Go module.

Look for `feature.txt` alone, distinct `base_tip` and `merge_base`, and two comments. The subtests cover replay, edited comments, a missing page, a moving head, a short hash and rejection before any upstream read. The fixture accepts one fixed route and a simplified Bitbucket Cloud response. It exercises file names and comment text only.

## Intended workflow

1. An operator maps a local alias to one permitted project and a trusted read-only Git mirror.
2. A local client resolves a PR number, checks coverage and passes the resulting `review_id` to its review skills.
3. Each authorized skill reads the same pinned patches and discussions, then writes its findings locally. A new resolve can reveal stale findings before a human uses them.

Bring your own agent, model, or existing subscription where its terms and client support this workflow. Diffpin would make no inference calls. A local client may still transmit source to its model provider.

The [OpenAI prebuilt reviewer](https://developers.openai.com/api/docs/guides/agents-api/prebuilt-agents/code-review) inspired the pinned inputs. Its documented GitHub connection does not establish support for this API or a substitute MCP server.

## Project notes

| Question | Document |
| --- | --- |
| Who needs this and when should we stop? | [Product requirements](docs/PRD.md) |
| What already exists? | [Alternatives and provider evidence](docs/RESEARCH.md) |
| How do snapshots, pagination and access work? | [System design](docs/SYSTEM-DESIGN.md) |
| Why Go, native Git and a small HTTP contract? | [ADR 0001](docs/adr/0001-runtime-and-boundaries.md) |
| What runs today? | [Offline contract test](proof/snapshot_test.go) |
