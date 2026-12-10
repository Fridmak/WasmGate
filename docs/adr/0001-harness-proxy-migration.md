# ADR-0001: Harness-proxy migration for the plugin surface

- Status: Accepted
- Date: 2026-12-08
- Related: `docs/plans/harness-proxy-migration.md` (working plan, local only)

## Context

The data plane is an L4 TCP proxy with an ABI v4 WebAssembly plugin surface
(`once`, `headers`, `stream`, lifecycle). To give plugins more capability
(per-request policy, streaming, secret masking, header ops, routing metadata)
without weakening the kernel, we migrate the kernel into a "harness": it owns
transport, framing, accounting and the sandbox; plugins return policy decisions
and bounded effects.

## Decision

1. Two internal seams are introduced: `internal/proxy/framer` (protocol framing,
   owns a pooled buffer, one payload part per unit) and `internal/proxy/session`
   (per-connection exchange loop, sequential, two goroutines, hands off to
   `relay.Join` when framing is no longer needed).
2. New plugin powers are additions of event phases, cap-gated IN/OUT sections
   and kernel operations. The ABI stays v4. Unknown OUT sections are rejected,
   unknown cap bits are rejected at load (fail-fast). Guests remain freestanding
   with zero imports: no sockets, filesystem, clocks, randomness, WASI.
3. `hook_budget_per_conn` is required and greater than zero for every listener
   with a plugin. It bounds cumulative guest hook time per connection. `on_accept`
   and `on_close` are never gated by the budget; `on_close` runs exactly once per
   accepted connection.
4. Backward compatibility is not a goal (no users yet). Rollback is a redeploy of
   the previous config+binary pair. `KnownFields(true)` stays.
5. HTTP/2 parsing, per-exchange routing (rung 3) and the
   `unsupported_framing: opaque` fallback are out of scope for this release.
6. Performance policy: no hardcoded targets. The L4 splice path must stay within
   its own pre-change noise band; each capability reports its cost as a ratio
   against the baseline it builds on.
7. Session owns the connection and the engine calls; a `BodyAdapter` owns framing
   and unit production. `framed` (chunked units, in-place mutation) and
   `buffered` (whole message, arbitrary replacement, kernel-recomputed
   `Content-Length`) are separate adapters, chosen per listener at load. A
   listener resolves exactly one adapter, so the two body mechanisms cannot mix.
8. State ownership is explicit. `envelope` (default) passes state through the
   IN/OUT section and returns instances to the pool; `pinned` keeps the instance
   for the connection and the state in guest memory. Isolation between connections
   is an invariant proven by a test, not a warning in the documentation.
9. Holdback for framed redaction is in scope (supersedes the earlier
   detection-only decision): withholding the last `holdback_bytes` of each unit
   is what turns a probabilistic cross-boundary leak into a guarantee, at a cost
   of that many bytes per direction and tail latency only. Detection-only remains
   the default (`holdback_bytes: 0`).
10. An author toolchain ships as part of the deliverable: a `no_std` SDK whose
    primitives all map to existing sections, a local runner that uses the
    production engine, and a plugin template. The SDK adds no import; it is a
    parsing library, not a host bridge.

## Consequences

- `httpinspect.Exchange` is deleted once the Session passes its ported tests and
  the golden corpus (recorded on `2ff37ac` in a separate worktree) replays with
  zero differences.
- Config gains `data_mode: http`, `body_mode`, `state_model` and mode-specific
  keys; `headers` semantics are pinned by golden transcripts, not by a runtime
  switch.
- The measurement log (`benchmarks/measurement-log.md`) records noise bands,
  ratios and the recommended budget value; the plan itself contains no numbers.
- Two body mechanisms mean two cost profiles: `buffered` trades request latency
  for an exact rewrite, `framed` keeps streaming and pays `holdback_bytes` per
  direction for its guarantee. Both are opt-in and measured separately.
