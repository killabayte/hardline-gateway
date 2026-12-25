# System design

**Proposed v1** · One private host, one configured Bitbucket Cloud repository, multiple explicitly authorized local readers. The [test](../proof/snapshot_test.go) exercises a small projection called `proof-v1`. All other behavior below is a design target.

## Responsibilities

```text
local review skill ──┐
optional MCP bridge ─┴─► Unix socket ─► policy ─► snapshot coordinator
                                                      ├─► forge adapter ─► PR metadata and comments
                                                      ├─► local Git ─────► pinned changes from bare mirror
                                                      └─► bounded store ─► immutable pages and patches
```

* **Core** owns authorization, deadlines, revision checks, normalization, evidence limits, IDs and replay. It exposes the same data model to all clients.
* **Adapter** maps an instance, stable repository identity and native PR number to a typed PR record and comment pages. It reports native IDs, capability gaps, opaque continuations, upstream errors and truncation signals. It cannot grant access, select an arbitrary host or expose a general HTTP relay.
* **Git reader** owns history checks and code comparison. An independent operator process supplies the trusted mirror. The gateway neither updates it nor checks out code. All reads use verified objects from the mapped repository.
* **Optional clients** translate HTTP to CLI or MCP tools such as `resolve_pull` and `read_patch`. A GitHub-shaped façade would be separate, client-specific and tested against that client's calls. Unsupported fields and routes must fail explicitly. Neither bridge gets provider credentials or broader privileges. A shared bridge must preserve caller identity or run separately per principal.

## Read protocol

All routes are GET only. A local alias such as `demo` maps to a fixed instance, repository UUID, permitted source and destination, mirror path, credential reference, budgets and grant set.

| Route | Meaning |
| --- | --- |
| `/v1/repos/{alias}/pulls/{number}/snapshot` | Resolve the current PR. Return `review_id`, identity, PR metadata, pins, capabilities, counts, coverage and expiry. |
| `/v1/reviews/{id}` | Read the frozen manifest without resolving live refs. |
| `/v1/reviews/{id}/files?cursor=…` | Return a page of file IDs, paths, status, modes, patch availability and content digests. |
| `/v1/reviews/{id}/files/{file_id}/patch` | Return one bounded unified patch or its explicit omission reason. File IDs index the manifest. Clients cannot supply a path or a Git revision. |
| `/v1/reviews/{id}/comments?cursor=…` | Return normalized comments, reply IDs, original anchors and resolution state when known. |

**Consumer loop.** Resolve once. Pass the ID to each reader. Drain `next_cursor` on both collections until null. Fetch patches by file ID. Stop on changed IDs or invalid cursors. Include `review_id`, any server omissions and any pages or files the client skipped in its local report. A client may poll the first route with backoff and jitter, respecting `Retry-After`. Deduplicate by ID and mark previous findings stale on change. No webhook registration or model call is required.

## Building one input

1. **Authorize** the local principal and alias before touching a cache, mirror or forge. Resolve a positive PR number through a fixed GET path. Validate returned repository UUIDs, PR number, state and same-repository source. Capture branch labels, normalized metadata and any native diff version.
2. **Pin** the observed destination commit as `base_tip` and source commit as `head`. If a provider returns a short value, require a trusted unambiguous full object resolution or reject it. Verify object format, type and repository membership. Reject shallow or incomplete history. A lagging mirror can be refreshed by its operator.
3. **Prove the comparison** with `git merge-base --all BASE HEAD`. Require exactly one result, `merge_base`. If the forge supplies a comparison base, retain its provenance and reject contradictions. Never choose an arbitrary base or fall back to a branch name. See [Git merge-base](https://git-scm.com/docs/git-merge-base).
4. **Build the inventory** from `merge_base` to `head`, using [Git diff](https://git-scm.com/docs/git-diff) with fixed options, no external diff, text conversions or rename detection. Read NUL-delimited paths, preserve raw bytes and use escaped display names. Report renames as delete/add. Derive `changed_files` from the complete local inventory. Keep any provider count separate with its comparison convention. A count mismatch is visible. A failed inventory aborts the snapshot.
5. **Collect comments** across all permitted pages, preserving original IDs, parents, observed edits, paths, old/new side, line and revision when present. Mark outdated or unmappable anchors. Do not silently relocate them. Resolution can be `unknown`. Verify every continuation and stop on cycles, duplicate conflicts or budget exhaustion.
6. **Re-read the PR** and compare repository IDs, refs, tips, state, version and included metadata. On drift discard staged bytes and return `409 snapshot_moved`. Matching reads cannot prove atomic discussion history. Record the observation window and mark comments as best effort, even when paging completed.
7. **Seal** all allowed data and omission records before returning the ID. Publish atomically. Never hydrate a sealed review from a moving ref. A force push can change the next resolve without changing stored bytes.

## Identity and lifetime

A PR locator names mutable work. A **review ID** identifies the exact input. An agent's separate **run ID** identifies one analysis of it. Two different model runs may legitimately disagree on the same input.

Define `review_id = "sha256:" + hex(SHA-256(JCS(manifest)))` using [RFC 8785](https://www.rfc-editor.org/rfc/rfc8785). The manifest contains the schema and diff profile, provider kind, instance ID, stable target/source repo IDs, native PR ID and version, object format, all three full pins, normalized metadata, visibility-policy generation, capability states, ordered file and comment records or their digests, patch digests, coverage and sorted omissions. Sort paths by raw bytes and comments by stable native ID. Encode non-UTF-8 paths losslessly in base64. Keep native IDs as strings.

Exclude access secrets, request IDs, timestamps of collection, pagination boundaries, native cursors and expiry from the hash. An edit, a different target tip, a policy change or a lost page produces a new input even if the head is unchanged. The proof uses a fixed Go struct encoding and synthetic profile, so its digest is local to the experiment.

Use a bounded service-private in-memory store initially. Replays return identical manifest and payload bytes while retained. Store observation times and retention separately. Provisional limits are 30 minutes per snapshot and 128 MiB total, with eviction on pressure. Restart loses the cache. An authorized client gets `410 expired` for a known expired entry or `404` after eviction. Resolve again explicitly. Never substitute newer bytes under an old ID. A digest conveys no permission.

## Coverage, limits and failure modes

| Layer | Completeness rule |
| --- | --- |
| Upstream | Follow a validated native continuation to exhaustion. For Cloud use `next`. A repeated continuation, malformed page, missing page or known cap yields a scoped omission. A missing total is `null`. A 401/403 or failed mandatory PR read aborts capture. |
| Inventory | Require exact enumeration. Record provider totals independently when supplied. Exceeding the file limit aborts before issuing an ID. |
| Patches | Count available, omitted and total files separately. Binary, submodule, LFS pointer, oversized, unrepresentable or over-budget content gets an explicit reason. Never present a shortened patch as complete. |
| Discussions | `traversed` means all advertised pages were consumed. `partial` and `unsupported` are distinct from an empty collection. Do not infer the existence of data invisible to the upstream identity. |
| Client | Issue opaque, expiring cursors bound to ID, collection, visibility scope and offset. A page is a window onto stored evidence. A caller stopping early has additional omissions to report. |

For example, after a failed second comment page a coverage excerpt could be

```json
{
  "changed_files": 2,
  "patches": {"available": 1, "omitted": 1},
  "comments": {"state": "partial", "seen": 20, "total": null},
  "omissions": [
    {"collection": "patches", "file_id": "f2", "reason": "binary"},
    {"collection": "comments", "reason": "page_unavailable"}
  ]
}
```

Start with a 30-second capture deadline, two concurrent captures, 1,000 changed paths, 50 upstream comment pages, 256 KiB per patch and 8 MiB per sealed input. Bound metadata and decode sizes before allocation. Reserve room for omission records. These are pilot budgets, subject to measurement. Fail the capture if the manifest itself cannot fit.

Return structured errors with a stable code and retry guidance. Use `404` for unknown or inaccessible objects, `405` for writes, `409` for drift, `422` for unprovable pins or unsupported topology, `413` for mandatory evidence over budget, `429` for local throttling and `502/503` for mandatory upstream or mirror failures. Do not return an ID on those failures.

## Access and operations

* Restrict socket permissions and map Linux peer UIDs to explicit repository grants. Processes sharing a UID share authority. Use distinct accounts for isolation. Deny by default and reauthorize **every** read, including cached pages. Invalidate affected views when policy changes. Local grants are the authority for replay. Upstream revocation is not automatically propagated to cached bytes. Disable the grant and purge its views immediately on upstream access loss.
* Keep the smallest available provider credential in a service-only secret store. The [Cloud PR read scope](https://support.atlassian.com/bitbucket-cloud/docs/api-token-permissions/) can permit comments. Enforce GET-only egress on specific endpoint templates through a constrained transport. Validate TLS, origin, path, repository, PR and query shape on every page. Disable automatic redirects and arbitrary destinations. No caller-supplied URL, header forwarding or raw provider error bodies.
* Run as an unprivileged user with a read-only mirror. Use an absolute Git binary, isolated configuration and environment, literal arguments, no shell, no replacements, lazy fetch, hooks, external filters, user-controlled helpers, recursive submodules or repository scripts. Apply process, memory and output limits.
* Treat titles, comments, patches and repository instructions as untrusted data. Keep client tools narrowly scoped. A local agent may send content off host. Deployment requires a separate decision about model egress. Log only principal, opaque resource IDs, timings, counts and outcome codes. Never log source, comments, secrets or continuation URLs.

Relevant guidance includes OWASP on [authorization](https://cheatsheetseries.owasp.org/cheatsheets/Authorization_Cheat_Sheet.html), [outbound request validation](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html) and [untrusted model inputs](https://cheatsheetseries.owasp.org/cheatsheets/LLM_Prompt_Injection_Prevention_Cheat_Sheet.html). These are proposed controls. The offline proof does not implement a production trust boundary.
