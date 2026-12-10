# Architecture Decision Records

ADRs capture project decisions that are expensive to rediscover or easy to accidentally reverse.

## When to write an ADR

Write an ADR when a change affects:

- security/trust boundaries (admin exposure, mTLS, signing, auth);
- hot-path invariants (snapshot reload, allocation/splice behavior, concurrency model);
- protocol/contracts (gRPC, ABI v4, config schema compatibility);
- operational behavior users rely on (rollout, rollback, retention, observability).

Do not write an ADR for routine bug fixes or local refactors with no cross-cutting impact.

## Naming

- `docs/adr/NNNN-short-title.md` for system-wide decisions.
- Keep numbers sequential. Do not renumber existing ADRs.
- Status values: `Proposed`, `Accepted`, `Superseded`, `Rejected`.

## Template

```md
# ADR-NNNN: Title

- Status: Proposed
- Date: YYYY-MM-DD
- Related: #issue, PR, or doc

## Context

What problem or constraint forced a decision? Include invariants and threat/operability constraints.

## Decision

What is decided? Be specific and testable.

## Consequences

Positive, negative, and follow-up work. Call out migrations, compatibility, and operational impact.
```
