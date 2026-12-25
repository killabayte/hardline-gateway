# Product requirements

**Draft · 25 December 2026** · Working name **Diffpin**. The first release is a proposal. Only the [offline experiment](../proof/snapshot_test.go) exists.

## Job to be done

A developer with an existing local review skill wants to review a Bitbucket pull request. Today they must identify the target and source commits, obtain a suitable diff, collect discussion pages and decide what changed since their previous pass. Their second agent repeats that work and may see a different push. Giving both processes an unrestricted provider credential is undesirable.

The developer should be able to say “review demo #7” once, pass the resulting ID to both agents and compare their findings against the same evidence. The operator controls which repository each process may read. A reviewer can tell which files and discussions were omitted.

## Release boundary

| Decision | First release |
| --- | --- |
| Deployment | One operator, one bare-metal Linux host, one service and a private Unix socket. A container is optional. |
| Provider | One explicitly configured Bitbucket Cloud repository, same-repository open PRs by number. An operator maintains a separate full local Git mirror. |
| Inputs | PR title, description, state, identities, target and source branch labels, three full commit IDs, changed paths, bounded text patches and visible comments with original anchors when available. |
| Outputs | Versioned read-only HTTP/JSON, immutable input ID, per-collection coverage and explicit omissions. Predictions and findings stay with the caller. |
| Local use | A skill can fetch once or poll a known PR voluntarily. No registration with a hosted review platform or mandatory paid inference API. |
| Access | Explicit per-principal repository grants, minimal upstream permissions, GET-only operations and a separate service account. No untrusted checkout, credentials in agent tools or write-back. |

Cloud gives us one documented, independently testable PR and pagination format. Self-hosting applies to the gateway. Cloud still requires network access to Atlassian. If the first pilot requires a disconnected network, substitute a version-pinned Data Center adapter **before** building a live integration. Do not build two at once.

Excluded from v1 are arbitrary URLs, automatic discovery, forks, public listeners, push notifications, executing repository code, fetching LFS objects or submodules, model orchestration, inline posting, approvals, merge operations and full GitHub emulation. Plain Git has no native PR record. A future adapter must declare unavailable features explicitly.

## Acceptance tests for a pilot

| Scenario | Required outcome |
| --- | --- |
| A target-only commit lands after the split | The file inventory equals the local merge-base-to-head diff with the documented rename policy. The target tip is preserved separately. |
| A second client reads the first client's ID after a push | An equally authorized client sees identical bytes until expiry. A fresh resolve yields a new ID. Mixing revisions during collection returns a conflict. |
| A comment is edited with unchanged SHAs | The new input has a different ID. Old discussions remain bound to their previous snapshot for its lifetime. |
| A page fails, a patch exceeds budget or a binary changes | Every omission names its scope and reason. Missing totals stay unknown. The consumer must disclose partial coverage. |
| A caller loses its grant, guesses an ID or requests an unlisted source | No cached data or upstream access is granted. A write request cannot reach the provider. |
| Git history is shallow, ambiguous or missing objects | No review ID is issued. A caller sees an actionable reason. |
| A client uses its own local inference setup | Both consumers can use the same HTTP contract with zero gateway model calls and without receiving a forge secret. |

## Validation and stop rule

1. **Now** · Verify divergent history, page loss, drift and replay using only synthetic fixtures. A test pass establishes feasibility for these cases alone.
2. **Next** · Compare two different local consumers on five synthetic PRs against Git plus [revpack](https://github.com/stefanvictora/revpack). Include a push between consumers and an edited thread. Record mismatched IDs, missing files, unreported omissions, credential distribution and manual steps. Aim for zero silent losses, no provider credentials in either consumer and identical same-ID content in every replay.
3. **Before live use** · Demonstrate revocation, storage expiry and bounds, then validate one adapter against an explicitly authorized disposable test tenant. Verify provider fields and scope behavior against its actual responses.

Stop or contribute to an existing tool if sharing a local bundle meets the same access and replay requirements. Add a second adapter only after a user demonstrates a second provider need and the same consumer can run unchanged. See [the comparison](RESEARCH.md).
