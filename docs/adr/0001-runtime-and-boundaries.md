# ADR 0001 · Go, native Git and a read-only snapshot API

**Status** · Superseded by [ADR 0002](0002-personal-review-gateway.md) on 25 December 2026. The project became a personal review gateway that acts as its owner. The read-only snapshot service described here was not built, and its offline experiment was removed. The choice of Go stands, for the reasons given in ADR 0002. The text below is kept as the historical record; its links to the product requirements and the research notes now lead to the rewritten documents.

**Original status** · Accepted for the offline experiment and proposed first release

**Date** · 25 December 2026

## Context

The critical path consists of a few authenticated HTTP reads, pagination, bounded local Git subprocesses and repeatable JSON serialization. The pilot has one Linux host, two concurrent captures and an operator-managed mirror. Client languages and review models vary. The most expensive failures are mixing revisions, silent omissions and granting excessive access. No throughput benchmark currently justifies a specialized runtime.

## Options

| Requirement | Go | Rust |
| --- | --- | --- |
| Minimal first implementation | [net/http](https://pkg.go.dev/net/http), [httptest](https://pkg.go.dev/net/http/httptest), JSON and [os/exec](https://pkg.go.dev/os/exec) cover the experiment using the standard library. | A typical stack uses [axum](https://docs.rs/axum/latest/axum/), [reqwest](https://docs.rs/reqwest/latest/reqwest/) and [Tokio processes](https://docs.rs/tokio/latest/tokio/process/), plus serialization. Each is viable, with additional dependency and runtime decisions. |
| Failure modeling | Typed structs, explicit errors and exhaustive fixture cases are straightforward. Zero values can hide unknown states. Validate before sealing. | Enums and exhaustive matching fit partial results and unsupported capabilities especially well. Ownership helps express immutable data. |
| Memory and cancellation | Bound bytes and worker counts, propagate deadlines and account for garbage collection and subprocess memory. | Explicit ownership can help control allocation lifetime. Async cancellation still requires careful handling of external Git processes. |
| Deployment | One service binary plus system Git. Existing Go forge clients are candidates for reuse. | One service binary plus system Git is equally plausible. Both need an operator-managed mirror, TLS trust and OS permissions. |

## Decision

Use **Go** for the first slice. Its standard library covers the entire synthetic HTTP and Git test without module downloads. Spend the initial complexity budget on provider semantics and conformance fixtures. This decision assumes an I/O-heavy small pilot. No result here establishes a speed or security advantage over Rust.

Use the system Git implementation for graph traversal and diffing. Pin supported Git versions and diff settings in the release profile. The operator owns updates and mirror freshness. Prefer a typed adapter over passing vendor payloads to clients. Evaluate [existing SCM libraries](../RESEARCH.md) against pagination, anchor and truncation tests before adopting one. The production implementation may need a reviewed canonical JSON dependency.

Keep the common contract in HTTP/JSON over a restricted Unix socket. A model-specific MCP tool set is an optional client. A broad GitHub compatibility layer would require matching provider-specific authentication, pagination, error shapes and mutation behavior. Only pursue a named read-only subset when a specific consumer can be tested end to end.

## Consequences and revisit triggers

* Git remains a runtime dependency. A mirror that lacks a required object prevents a review. Bound Git processes separately from the service heap.
* A Go implementation must explicitly distinguish unknown totals from zero and partial coverage from success. Refuse to seal invalid combinations.
* Revisit Rust if representative profiles show the Go process exceeding a measured memory or latency budget after Git and network costs are isolated, or if an embedded Git implementation becomes necessary.
* Revisit the server itself if the [pilot comparison](../PRD.md) shows that a shared bundle meets the same permissions, freshness and replay needs.
