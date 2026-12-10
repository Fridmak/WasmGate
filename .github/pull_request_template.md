## Summary

- 

## Type

- [ ] Bug fix
- [ ] Feature / behavior change
- [ ] Refactor / cleanup
- [ ] Docs / agent tooling
- [ ] Security / hardening

## Checklist

- [ ] Scope is a single logical change; unrelated refactors are not mixed in.
- [ ] Tests added/updated for behavior changes, or explanation provided below.
- [ ] Relevant checks run locally (see `AGENTS.md` / `scripts/check.ps1 -List`).
- [ ] Paired docs updated in the same change when needed: `README.md` + `README.ru.md`, `docs/en/...` + `docs/ru/...`.
- [ ] gRPC contract impact considered; if `agent_control.proto` changed, Go bindings regenerated (`make proto`) and C# build passes.
- [ ] Config/schema/default behavior impact documented when applicable.
- [ ] Security/trust-boundary impact considered (admin API, mTLS/certs, signing, auth, limits, validation).
- [ ] No hot-path regression by design: data-plane relay path keeps zero-copy/allocation discipline where required.

## Verification

Commands run and results:

```text
...
```

## Risks / Rollout

- Compatibility:
- Migration/rollout:
- Follow-up:
