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
5. HTTP/2 parsing, per-exchange routing (rung 3), holdback redaction and the
   `unsupported_framing: opaque` fallback are out of scope for this release.
6. Performance policy: no hardcoded targets. The L4 splice path must stay within
   its own pre-change noise band; each capability reports its cost as a ratio
   against the baseline it builds on.

## Consequences

- `httpinspect.Exchange` is deleted once the Session passes its ported tests and
  the golden corpus (recorded on `2ff37ac` in a separate worktree) replays with
  zero differences.
- Config gains `data_mode: http` and mode-specific keys; `headers` semantics are
  pinned by golden transcripts, not by a runtime switch.
- The measurement log (`benchmarks/measurement-log.md`) records noise bands,
  ratios and the recommended budget value; the plan itself contains no numbers.
